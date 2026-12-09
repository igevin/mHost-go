package adblock

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 抓取必须**有界**：超时、大小上限、URL 校验。订阅地址是用户填的、服务器
// 是别人的，一个失控的来源不能把应用拖死，也不能把内存吃光。

func TestFetchReturnsTheBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Errorf("the request should identify the app")
		}
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	fetcher := NewFetcher()
	body, err := fetcher.Fetch(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if string(body) != "0.0.0.0 ads.example.com\n" {
		t.Fatalf("body = %q", body)
	}
}

func TestFetchRejectsNonSuccessStatus(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError, http.StatusForbidden} {
		t.Run(fmt.Sprintf("status %d", status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			defer server.Close()
			if _, err := NewFetcher().Fetch(context.Background(), server.URL); err == nil {
				t.Fatalf("HTTP %d must be an error", status)
			} else if !strings.Contains(err.Error(), fmt.Sprint(status)) {
				t.Fatalf("error = %v, want it to mention the status", err)
			}
		})
	}
}

// TestFetchRejectsAnOversizedBody 大小上限要在**读之前**和**读的过程中**
// 都守住：Content-Length 撒谎、chunked 传输没有长度，都不能让我们把整个
// 响应读进内存。
func TestFetchRejectsAnOversizedBody(t *testing.T) {
	t.Run("honest content length", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100000")
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()
		fetcher := NewFetcherWithOptions(FetcherOptions{MaxBytes: 1024})
		_, err := fetcher.Fetch(context.Background(), server.URL)
		if err == nil || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("error = %v, want a size-limit error", err)
		}
	})
	t.Run("lying content length", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// 不写 Content-Length（chunked），实际内容超过上限。
			flusher, _ := w.(http.Flusher)
			for i := 0; i < 64; i++ {
				_, _ = w.Write([]byte(strings.Repeat("x", 128)))
				if flusher != nil {
					flusher.Flush()
				}
			}
		}))
		defer server.Close()
		fetcher := NewFetcherWithOptions(FetcherOptions{MaxBytes: 1024})
		if _, err := fetcher.Fetch(context.Background(), server.URL); err == nil {
			t.Fatal("an oversized streamed body must be rejected")
		}
	})
	t.Run("body exactly at the limit", func(t *testing.T) {
		body := strings.Repeat("x", 1024)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(body))
		}))
		defer server.Close()
		fetcher := NewFetcherWithOptions(FetcherOptions{MaxBytes: 1024})
		got, err := fetcher.Fetch(context.Background(), server.URL)
		if err != nil {
			t.Fatalf("a body exactly at the limit must be accepted: %v", err)
		}
		if len(got) != len(body) {
			t.Fatalf("body length = %d, want %d", len(got), len(body))
		}
	})
}

// TestFetchRejectsBadURLs URL 必须是 http(s)、有主机、长度有限。校验在发
// 请求之前做：不该为一个不可能成功的地址去连网络。
func TestFetchRejectsBadURLs(t *testing.T) {
	tests := []struct {
		name string
		url  string
	}{
		{name: "empty", url: ""},
		{name: "not a url", url: "not a url"},
		{name: "file scheme", url: "file:///etc/passwd"},
		{name: "ftp scheme", url: "ftp://example.com/list.txt"},
		{name: "no scheme", url: "example.com/list.txt"},
		{name: "no host", url: "https:///list.txt"},
		{name: "too long", url: "https://example.com/" + strings.Repeat("a", MaxURLLength)},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			if _, err := NewFetcher().Fetch(context.Background(), testCase.url); err == nil {
				t.Fatalf("Fetch(%q) must fail", testCase.url)
			}
		})
	}
}

// TestFetchHonoursTheContext 上下文取消要能中断抓取。
func TestFetchHonoursTheContext(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-release
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()
	defer close(release)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := NewFetcher().Fetch(ctx, server.URL); err == nil {
		t.Fatal("a cancelled context must abort the fetch")
	}
}

// TestFetchRejectsNonUTF8Bodies blocklist 是文本：不是 UTF-8 的内容解析
// 出来是垃圾，必须当失败处理。
func TestFetchRejectsNonUTF8Bodies(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte{0xff, 0xfe, 0x00, 0x41})
	}))
	defer server.Close()
	if _, err := NewFetcher().Fetch(context.Background(), server.URL); err == nil {
		t.Fatal("a non-UTF-8 body must be rejected")
	} else if !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("error = %v, want it to mention UTF-8", err)
	}
}

// TestFetchCapturesTheETag 响应里的 ETag 要拿到（写进来源记录，源项目用它
// 做条件请求）。
func TestFetchCapturesTheETag(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"abc123"`)
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()
	result, err := NewFetcher().FetchWithMetadata(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if result.ETag != `"abc123"` {
		t.Fatalf("etag = %q", result.ETag)
	}
	if string(result.Body) != "0.0.0.0 ads.example.com\n" {
		t.Fatalf("body = %q", result.Body)
	}
}

// TestFetchRedirectValidation 重定向必须逐跳校验 URL 合法性并限制跳数（#184）。
func TestFetchRedirectValidation(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("0.0.0.0 redirected.example.com\n"))
	}))
	defer target.Close()

	tests := []struct {
		name      string
		location  func(serverURL string, hop int) string
		wantError bool
	}{
		{
			name:     "valid http redirect",
			location: func(_ string, _ int) string { return target.URL },
		},
		{
			name:      "redirect to file scheme rejected",
			location:  func(_ string, _ int) string { return "file:///etc/passwd" },
			wantError: true,
		},
		{
			name:      "redirect to ftp scheme rejected",
			location:  func(_ string, _ int) string { return "ftp://example.com/list.txt" },
			wantError: true,
		},
		{
			name:      "redirect to oversized URL rejected",
			location:  func(_ string, _ int) string { return "https://example.com/" + strings.Repeat("a", MaxURLLength) },
			wantError: true,
		},
		{
			name:      "redirect loop rejected",
			location:  func(serverURL string, hop int) string { return fmt.Sprintf("%s/hop/%d", serverURL, hop+1) },
			wantError: true,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			var server *httptest.Server
			hops := 0
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hops++
				w.Header().Set("Location", testCase.location(server.URL, hops))
				w.WriteHeader(http.StatusFound)
			}))
			defer server.Close()

			body, err := NewFetcher().Fetch(context.Background(), server.URL)
			if testCase.wantError {
				if err == nil {
					t.Fatalf("Fetch() succeeded with %q, want redirect error", body)
				}
				return
			}
			if err != nil {
				t.Fatalf("Fetch() unexpected error: %v", err)
			}
			if string(body) != "0.0.0.0 redirected.example.com\n" {
				t.Fatalf("body = %q", body)
			}
		})
	}
}

// TestFetchConditionalLastModified 兼容只发 Last-Modified 的静态托管源（#184）。
func TestFetchConditionalLastModified(t *testing.T) {
	const lastMod = "Wed, 21 Oct 2026 07:28:00 GMT"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-Modified-Since") == lastMod {
			w.Header().Set("Last-Modified", lastMod)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Last-Modified", lastMod)
		_, _ = w.Write([]byte("0.0.0.0 ads.example.com\n"))
	}))
	defer server.Close()

	fetcher := NewFetcher()
	first, err := fetcher.FetchWithConditions(context.Background(), server.URL, "", "")
	if err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	if first.LastModified != lastMod {
		t.Fatalf("LastModified = %q, want %q", first.LastModified, lastMod)
	}
	if first.NotModified {
		t.Fatal("first fetch must not be NotModified")
	}

	second, err := fetcher.FetchWithConditions(context.Background(), server.URL, "", first.LastModified)
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	if !second.NotModified {
		t.Fatal("second fetch with matching If-Modified-Since must be NotModified")
	}
	if len(second.Body) != 0 {
		t.Fatalf("body on 304 = %q, want empty", second.Body)
	}
}
