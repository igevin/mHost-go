package adblock

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// 抓取的边界（与源项目一致）：
//
//	超时 30 秒、响应体上限 64 MiB、URL 长度上限 2048。
//
// 订阅地址是用户填的、服务器是别人的：一个卡住的来源不能把刷新拖死，一个
// 失控的来源不能把内存吃光。源项目用 ureq 的 LimitReader 守住大小上限，
// 本项目用 io.LimitReader 做同一件事 —— Content-Length 撒谎、chunked 传输
// 没有长度，都会被读的过程中撞到上限。
const (
	// DefaultFetchTimeout 是单次抓取的超时。
	DefaultFetchTimeout = 30 * time.Second
	// DefaultMaxResponseBytes 是响应体大小上限。
	DefaultMaxResponseBytes int64 = 64 * 1024 * 1024
	// MaxURLLength 是订阅地址的长度上限。
	MaxURLLength = 2048
	// MaxRedirects 是单次抓取允许跟随的最大 HTTP 重定向次数（#184）。
	MaxRedirects = 10
	// UserAgent 标识本应用（有些订阅服务会拒绝空 UA）。
	UserAgent = "mHost-go/1.0"
)

// FetcherOptions 是抓取器的可调参数。零值字段用默认值。
type FetcherOptions struct {
	// Timeout 是单次抓取的超时；零值用 DefaultFetchTimeout。
	Timeout time.Duration
	// MaxBytes 是响应体大小上限；零值用 DefaultMaxResponseBytes。
	MaxBytes int64
	// Client 是底层的 HTTP 客户端（测试里可以换）；nil 用默认客户端。
	Client *http.Client
}

// Fetcher 抓取远程 blocklist。
type Fetcher struct {
	client    *http.Client
	maxBytes  int64
	userAgent string
}

// NewFetcher 用默认参数创建抓取器。
func NewFetcher() *Fetcher {
	return NewFetcherWithOptions(FetcherOptions{})
}

// NewFetcherWithOptions 用指定参数创建抓取器。
func NewFetcherWithOptions(options FetcherOptions) *Fetcher {
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = DefaultFetchTimeout
	}
	maxBytes := options.MaxBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxResponseBytes
	}
	client := options.Client
	if client == nil {
		client = &http.Client{}
	}
	// 不改调用方传进来的客户端：超时用 context 控制（见 Fetch），这里的
	// 拷贝只用来兜底那些没走 context 的路径；同时挂上重定向校验，防止
	// 跳转到非法协议（如 file:// / ftp://）、超长 URL 或无限循环（#184）。
	ownClient := *client
	if ownClient.Timeout == 0 {
		ownClient.Timeout = timeout
	}
	prevRedirect := ownClient.CheckRedirect
	ownClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= MaxRedirects {
			return fmt.Errorf("stopped after %d redirects", MaxRedirects)
		}
		if err := validateSourceURL(req.URL.String()); err != nil {
			return fmt.Errorf("redirect target rejected: %w", err)
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}
	return &Fetcher{client: &ownClient, maxBytes: maxBytes, userAgent: UserAgent}
}

// FetchResult 是一次成功抓取的结果。
type FetchResult struct {
	// Body 是响应体（已确认是合法 UTF-8）。NotModified 时为空。
	Body []byte
	// ETag 是响应里的 ETag（没有则为空）。
	ETag string
	// LastModified 是响应里的 Last-Modified（没有则为空）。
	LastModified string
	// NotModified 表示服务器答了 304：内容没变，Body 为空。
	NotModified bool
}

// Fetch 抓取一个 blocklist，只返回内容。
func (f *Fetcher) Fetch(ctx context.Context, rawURL string) ([]byte, error) {
	result, err := f.FetchWithMetadata(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	return result.Body, nil
}

// FetchWithMetadata 抓取一个 blocklist，连同 ETag 一起返回。
//
// 校验顺序：URL 合法性 → 发请求 → 状态码 → 大小上限 → UTF-8。越靠前的
// 校验越便宜，越早挡住越省事。
func (f *Fetcher) FetchWithMetadata(ctx context.Context, rawURL string) (FetchResult, error) {
	return f.FetchConditional(ctx, rawURL, "")
}

// FetchConditional 带 If-None-Match 抓取：服务器答 304 时 NotModified 为
// true、Body 为空，调用方保留原有内容即可。
//
// etag 为空就是普通抓取。自动刷新每次到期都把整份列表重下一遍是浪费
// （可达数十 MiB），ETag 存了不用还会给用户「已支持增量更新」的错觉。
func (f *Fetcher) FetchConditional(ctx context.Context, rawURL string, etag string) (FetchResult, error) {
	return f.FetchWithConditions(ctx, rawURL, etag, "")
}

// FetchWithConditions 带 If-None-Match 与 If-Modified-Since 条件抓取：
// 服务器答 304 时 NotModified 为 true、Body 为空，兼容只发 ETag 或只发
// Last-Modified 的静态托管源（#184）。
func (f *Fetcher) FetchWithConditions(ctx context.Context, rawURL, etag, ifModifiedSince string) (FetchResult, error) {
	if err := validateSourceURL(rawURL); err != nil {
		return FetchResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, f.client.Timeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return FetchResult{}, fmt.Errorf("build the request for %s: %w", rawURL, err)
	}
	request.Header.Set("User-Agent", f.userAgent)
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	if ifModifiedSince != "" {
		request.Header.Set("If-Modified-Since", ifModifiedSince)
	}

	response, err := f.client.Do(request)
	if err != nil {
		return FetchResult{}, fmt.Errorf("fetch %s: %w", rawURL, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		_ = response.Body.Close()
	}()

	if response.StatusCode == http.StatusNotModified {
		// 304 没有 body：不要往下走去读它。
		return FetchResult{
			NotModified:  true,
			ETag:         response.Header.Get("ETag"),
			LastModified: response.Header.Get("Last-Modified"),
		}, nil
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return FetchResult{}, fmt.Errorf("fetch %s failed: HTTP %d", rawURL, response.StatusCode)
	}
	// 便宜的前置检查：服务器老实报了 Content-Length 且超过上限，一个字节
	// 都不用读。
	if response.ContentLength > f.maxBytes {
		return FetchResult{}, fmt.Errorf(
			"fetch %s failed: body length %d exceeds the limit %d",
			rawURL, response.ContentLength, f.maxBytes,
		)
	}
	// 读的过程里再守一次：多读一个字节，撞到上限就报错（而不是把超限的
	// 内容截断当成成功 —— 截断的 blocklist 看着能用，其实少拦了一大片）。
	body, err := io.ReadAll(io.LimitReader(response.Body, f.maxBytes+1))
	if err != nil {
		return FetchResult{}, fmt.Errorf("read the body of %s: %w", rawURL, err)
	}
	if int64(len(body)) > f.maxBytes {
		return FetchResult{}, fmt.Errorf(
			"fetch %s failed: the body exceeds the limit %d bytes", rawURL, f.maxBytes,
		)
	}
	if !utf8.Valid(body) {
		return FetchResult{}, fmt.Errorf("fetch %s failed: the body is not valid UTF-8", rawURL)
	}
	return FetchResult{
		Body:         body,
		ETag:         response.Header.Get("ETag"),
		LastModified: response.Header.Get("Last-Modified"),
	}, nil
}

// validateSourceURL 校验订阅地址：只允许 http(s)、必须有主机、长度有限。
// ValidateSourceURL 校验订阅地址：只有 http 与 https，长度有上限，必须有
// host。界面在添加来源时就要用它 —— 把校验留到抓取那一步，用户要等一次
// 抓取失败才知道地址写错了。
func ValidateSourceURL(rawURL string) error {
	return validateSourceURL(rawURL)
}

func validateSourceURL(rawURL string) error {
	if strings.TrimSpace(rawURL) == "" {
		return fmt.Errorf("source url is empty")
	}
	if len(rawURL) > MaxURLLength {
		return fmt.Errorf("source url length %d exceeds the limit %d", len(rawURL), MaxURLLength)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("source url %q is not a valid URL: %w", rawURL, err)
	}
	switch parsed.Scheme {
	case "http", "https":
	case "":
		return fmt.Errorf("source url %q has no scheme (use https://)", rawURL)
	default:
		return fmt.Errorf("source url %q uses the %q scheme; only http and https are supported", rawURL, parsed.Scheme)
	}
	if parsed.Host == "" {
		return fmt.Errorf("source url %q has no host", rawURL)
	}
	return nil
}
