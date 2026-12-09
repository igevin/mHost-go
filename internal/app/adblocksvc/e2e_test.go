package adblocksvc

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/dnsserver"
)

// 全链路回归（#141）：**真实 HTTP 抓取 → 缓存文件 → 编译 → 引擎 → 真实
// DNS 应答**。
//
// 每一段都有自己的测试，但段与段之间的缝以前没人守：#139 那种「抓到了、
// 写了缓存、读回来少一条」的问题只能靠真机发现。这条测试把整条链串起来，
// 上游也是一个真实的 UDP DNS 服务器 —— 中间任何一环把规则弄丢了，它都会
// 红。

const (
	e2eUpstreamAddress = "203.0.113.10"
	e2eUpstreamTTL     = 300
)

// startBlocklistServer 起一个本地 HTTP 服务器，提供两种格式的 blocklist。
func startBlocklistServer(t *testing.T, hosts, domains string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/hosts.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(hosts))
	})
	mux.HandleFunc("/domains.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(domains))
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return "http://" + listener.Addr().String()
}

// startUpstreamDNS 起一个真实的 UDP DNS 上游：任何 A 查询都回 e2eUpstreamAddress。
func startUpstreamDNS(t *testing.T) string {
	t.Helper()
	connection, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			n, client, err := connection.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			response := upstreamAnswer(buffer[:n])
			if response == nil {
				continue
			}
			_, _ = connection.WriteToUDP(response, client)
		}
	}()
	return connection.LocalAddr().String()
}

// upstreamAnswer 给一个 A 查询造应答。
func upstreamAnswer(query []byte) []byte {
	var message dnsmessage.Message
	if err := message.Unpack(query); err != nil || len(message.Questions) == 0 {
		return nil
	}
	question := message.Questions[0]
	answer := dnsmessage.Message{
		Header: dnsmessage.Header{
			ID:                 message.Header.ID,
			Response:           true,
			RecursionDesired:   message.Header.RecursionDesired,
			RecursionAvailable: true,
			RCode:              dnsmessage.RCodeSuccess,
		},
		Questions: []dnsmessage.Question{question},
	}
	if question.Type == dnsmessage.TypeA {
		answer.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{
				Name:  question.Name,
				Type:  dnsmessage.TypeA,
				Class: dnsmessage.ClassINET,
				TTL:   e2eUpstreamTTL,
			},
			Body: &dnsmessage.AResource{A: netip.MustParseAddr(e2eUpstreamAddress).As4()},
		}}
	}
	packed, err := answer.Pack()
	if err != nil {
		return nil
	}
	return packed
}

// ask 向 DNS 服务器发一个真实的 A 查询，返回解出来的应答。
func ask(t *testing.T, addr, name string, queryType dnsmessage.Type) dnsmessage.Message {
	t.Helper()
	question := dnsmessage.Question{
		Name:  dnsmessage.MustNewName(name),
		Type:  queryType,
		Class: dnsmessage.ClassINET,
	}
	query := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: 0x4242, RecursionDesired: true},
		Questions: []dnsmessage.Question{question},
	}
	packed, err := query.Pack()
	if err != nil {
		t.Fatalf("pack query: %v", err)
	}
	connection, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer func() { _ = connection.Close() }()
	if err := connection.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	if _, err := connection.Write(packed); err != nil {
		t.Fatalf("write query: %v", err)
	}
	buffer := make([]byte, 65535)
	n, err := connection.Read(buffer)
	if err != nil {
		t.Fatalf("read response for %s: %v", name, err)
	}
	var response dnsmessage.Message
	if err := response.Unpack(buffer[:n]); err != nil {
		t.Fatalf("unpack response: %v", err)
	}
	if response.Header.ID != query.Header.ID {
		t.Fatalf("response id = %d, want %d", response.Header.ID, query.Header.ID)
	}
	return response
}

// addressOf 取出应答里第一条 A 记录的地址。
func addressOf(t *testing.T, message dnsmessage.Message) string {
	t.Helper()
	if len(message.Answers) != 1 {
		t.Fatalf("answers = %d, want 1 (rcode %v)", len(message.Answers), message.Header.RCode)
	}
	body, ok := message.Answers[0].Body.(*dnsmessage.AResource)
	if !ok {
		t.Fatalf("answer = %+v, want an A record", message.Answers[0])
	}
	return netip.AddrFrom4(body.A).String()
}

// TestEndToEndFetchCacheEngineDNSAnswers 整条链：抓取 → 缓存 → 编译 → 引擎
// → DNS 应答。
func TestEndToEndFetchCacheEngineDNSAnswers(t *testing.T) {
	// 一条超长标签必须在校验时就出局（#139）：抓取 2 条、引擎里就是 2 条。
	hosts := "0.0.0.0 ads.example.test\n" +
		"0.0.0.0 tracker.example.test\n" +
		"0.0.0.0 " + strings.Repeat("a", 64) + ".example.test\n"
	domains := "banner.example.test\npixel.example.test\n"
	blocklist := startBlocklistServer(t, hosts, domains)

	service, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	t.Cleanup(func() { service.Close() })

	zeroSource, err := service.AddSource(SourceInput{
		Name:     "hosts list",
		URL:      blocklist + "/hosts.txt",
		Response: adblock.ResponseZeroAddress,
		Format:   adblock.FormatHosts,
	})
	if err != nil {
		t.Fatalf("add hosts source: %v", err)
	}
	nxSource, err := service.AddSource(SourceInput{
		Name:     "domains list",
		URL:      blocklist + "/domains.txt",
		Response: adblock.ResponseNXDomain,
		Format:   adblock.FormatDomains,
	})
	if err != nil {
		t.Fatalf("add domains source: %v", err)
	}
	for _, id := range []string{zeroSource.ID, nxSource.ID} {
		if err := service.Refresh(context.Background(), id); err != nil {
			t.Fatalf("refresh %s: %v", id, err)
		}
	}

	// 抓取 N 条 → 引擎里就是 N 条（界面上写着「N rules」就必须拦 N 条）。
	view := service.View()
	if view.ZeroAddress != 2 || view.NXDomain != 2 {
		t.Fatalf("engine view = %+v, want 2 zero-address and 2 nxdomain rules", view)
	}
	for _, source := range service.State().Sources {
		if source.RuleCount != 2 {
			t.Fatalf("source %q rule count = %d, want 2", source.Name, source.RuleCount)
		}
	}
	for _, issue := range service.Issues() {
		if issue.Code == "cache_parse_errors" || issue.Code == "source_without_rules" {
			t.Fatalf("issue = %+v, want none: 缓存是我们自己刚写的", issue)
		}
	}

	upstream := startUpstreamDNS(t)
	server, err := dnsserver.Start(dnsserver.Options{
		Listen:                "127.0.0.1:0",
		Upstreams:             []string{upstream},
		AllowLoopbackUpstream: true,
		AdBlock:               service.Engine(),
		RuleTTL:               60,
	})
	if err != nil {
		t.Fatalf("start dns server: %v", err)
	}
	t.Cleanup(func() { _ = server.Close() })
	addr := server.Addr()

	// 关着的时候：全部走上游。
	if got := addressOf(t, ask(t, addr, "tracker.example.test.", dnsmessage.TypeA)); got != e2eUpstreamAddress {
		t.Fatalf("tracker while disabled = %s, want the upstream answer", got)
	}

	// 打开：立刻生效，即使上面那个答案已经进了 DNS 缓存（广告检查在缓存
	// 之前）。
	if err := service.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if got := addressOf(t, ask(t, addr, "tracker.example.test.", dnsmessage.TypeA)); got != "0.0.0.0" {
		t.Fatalf("tracker = %s, want 0.0.0.0", got)
	}
	if got := addressOf(t, ask(t, addr, "ads.example.test.", dnsmessage.TypeA)); got != "0.0.0.0" {
		t.Fatalf("ads = %s, want 0.0.0.0", got)
	}
	// 后缀匹配：子域也拦。
	if got := addressOf(t, ask(t, addr, "sub.ads.example.test.", dnsmessage.TypeA)); got != "0.0.0.0" {
		t.Fatalf("sub.ads = %s, want 0.0.0.0", got)
	}
	// NXDOMAIN 来源。
	if rcode := ask(t, addr, "banner.example.test.", dnsmessage.TypeA).Header.RCode; rcode != dnsmessage.RCodeNameError {
		t.Fatalf("banner rcode = %v, want NXDOMAIN", rcode)
	}
	// AAAA 命中 IPv4 规则：回 NXDOMAIN，不是空答案。
	if rcode := ask(t, addr, "ads.example.test.", dnsmessage.TypeAAAA).Header.RCode; rcode != dnsmessage.RCodeNameError {
		t.Fatalf("ads AAAA rcode = %v, want NXDOMAIN", rcode)
	}
	// HTTPS(65) / SVCB(64) 命中广告规则：一并回 NXDOMAIN，防 ipv4hint 绕过与上游泄露（#183）。
	if rcode := ask(t, addr, "ads.example.test.", dnsmessage.Type(65)).Header.RCode; rcode != dnsmessage.RCodeNameError {
		t.Fatalf("ads HTTPS rcode = %v, want NXDOMAIN", rcode)
	}
	if rcode := ask(t, addr, "banner.example.test.", dnsmessage.Type(64)).Header.RCode; rcode != dnsmessage.RCodeNameError {
		t.Fatalf("banner SVCB rcode = %v, want NXDOMAIN", rcode)
	}
	// 不在列表里的域名照常走上游。
	if got := addressOf(t, ask(t, addr, "ok.example.test.", dnsmessage.TypeA)); got != e2eUpstreamAddress {
		t.Fatalf("ok = %s, want the upstream answer", got)
	}

	// 白名单：最高优先级（HTTPS 也放行）。
	if err := service.AddWhitelist("ads.example.test"); err != nil {
		t.Fatalf("add whitelist: %v", err)
	}
	if got := addressOf(t, ask(t, addr, "ads.example.test.", dnsmessage.TypeA)); got != e2eUpstreamAddress {
		t.Fatalf("whitelisted ads = %s, want the upstream answer", got)
	}
	if rcode := ask(t, addr, "ads.example.test.", dnsmessage.Type(65)).Header.RCode; rcode != dnsmessage.RCodeSuccess {
		t.Fatalf("whitelisted ads HTTPS rcode = %v, want success", rcode)
	}

	stats := service.Stats()
	if stats.HitsZeroAddress == 0 || stats.HitsNXDomain == 0 || stats.HitsWhitelist == 0 {
		t.Fatalf("stats = %+v, want all three counters to have moved", stats)
	}

	// 关掉：立刻恢复（广告应答不进缓存）。
	if err := service.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if got := addressOf(t, ask(t, addr, "tracker.example.test.", dnsmessage.TypeA)); got != e2eUpstreamAddress {
		t.Fatalf("tracker after disabling = %s, want the upstream answer", got)
	}
	if rcode := ask(t, addr, "banner.example.test.", dnsmessage.TypeA).Header.RCode; rcode != dnsmessage.RCodeSuccess {
		t.Fatalf("banner after disabling = %v, want success", rcode)
	}
}
