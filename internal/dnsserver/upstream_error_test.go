package dnsserver

import "testing"

// 空上游必须报错，不能静默吞掉。
//
// 真机事故：上游为空时引擎没有上游，每一个未命中规则的域名都得到
// SERVFAIL，用户等于断网，而应用一个字都不说。错误被吞掉是这个事故
// 变得不可诊断的直接原因。
func TestSetUpstreamServersReportsAnEmptyList(t *testing.T) {
	server, err := Start(Options{Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("Start(): %v", err)
	}
	defer server.Close()

	if err := server.SetUpstreamServers([]string{}); err == nil {
		t.Fatal("expected an empty upstream list to be reported")
	}
	if err := server.SetUpstreamServers(nil); err == nil {
		t.Fatal("expected a nil upstream list to be reported")
	}
}

func TestSetUpstreamServersReportsAnInvalidAddress(t *testing.T) {
	server, err := Start(Options{Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("Start(): %v", err)
	}
	defer server.Close()

	if err := server.SetUpstreamServers([]string{"not-an-ip"}); err == nil {
		t.Fatal("expected an invalid upstream address to be reported")
	}
}

func TestSetUpstreamServersKeepsTheOldUpstreamOnFailure(t *testing.T) {
	server, err := Start(Options{Listen: "127.0.0.1:0", Upstreams: []string{"9.9.9.9:53"}})
	if err != nil {
		t.Fatalf("Start(): %v", err)
	}
	defer server.Close()

	if err := server.SetUpstreamServers([]string{}); err == nil {
		t.Fatal("expected an empty upstream list to be reported")
	}
	// 换失败时保留旧上游：总比没有上游强 —— 但错误必须报出来。
	if got := server.UpstreamServers(); len(got) != 1 || got[0] != "9.9.9.9:53" {
		t.Fatalf("upstream = %v, want the previous one", got)
	}
}
