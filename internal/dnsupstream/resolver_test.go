package dnsupstream

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"sync"
	"testing"
	"time"
)

type fakeSource struct {
	mu      sync.Mutex
	servers []string
	err     error
	calls   int
}

func (f *fakeSource) Servers(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.servers, f.err
}

func (f *fakeSource) setServers(servers []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.servers = servers
}

func TestResolverFiltersUnusableServers(t *testing.T) {
	cases := []struct {
		name    string
		servers []string
		local   []netip.Addr
		want    []string
	}{
		{
			name:    "keeps public resolvers",
			servers: []string{"1.1.1.1", "8.8.8.8"},
			want:    []string{"1.1.1.1", "8.8.8.8"},
		},
		{
			name:    "drops loopback",
			servers: []string{"127.0.0.1", "1.1.1.1"},
			want:    []string{"1.1.1.1"},
		},
		{
			name:    "drops ipv6 loopback",
			servers: []string{"::1", "2606:4700:4700::1111"},
			want:    []string{"2606:4700:4700::1111"},
		},
		{
			name:    "drops unspecified",
			servers: []string{"0.0.0.0", "::", "1.1.1.1"},
			want:    []string{"1.1.1.1"},
		},
		{
			name:    "drops link local",
			servers: []string{"169.254.1.1", "1.1.1.1"},
			want:    []string{"1.1.1.1"},
		},
		{
			name:    "drops the machine itself",
			servers: []string{"192.168.1.20", "1.1.1.1"},
			local:   []netip.Addr{netip.MustParseAddr("192.168.1.20")},
			want:    []string{"1.1.1.1"},
		},
		{
			name:    "drops garbage",
			servers: []string{"not-an-ip", "1.1.1.1"},
			want:    []string{"1.1.1.1"},
		},
		{
			name:    "drops duplicates",
			servers: []string{"1.1.1.1", "1.1.1.1"},
			want:    []string{"1.1.1.1"},
		},
		{
			name:    "empty upstream stays empty",
			servers: nil,
			want:    []string{},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			local := testCase.local
			resolver := NewResolver(Options{
				Source:         &fakeSource{servers: testCase.servers},
				LocalAddresses: func() ([]netip.Addr, error) { return local, nil },
			})
			if err := resolver.Refresh(context.Background()); err != nil {
				t.Fatalf("Refresh(): %v", err)
			}
			if got := resolver.Servers(); !reflect.DeepEqual(got, testCase.want) {
				t.Fatalf("servers = %v, want %v", got, testCase.want)
			}
		})
	}
}

func TestResolverNotifiesOnlyOnChange(t *testing.T) {
	source := &fakeSource{servers: []string{"1.1.1.1"}}
	var changes [][]string
	resolver := NewResolver(Options{
		Source:         source,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		OnChange: func(servers []string) {
			changes = append(changes, servers)
		},
	})

	if err := resolver.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh(): %v", err)
	}
	if err := resolver.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh(): %v", err)
	}
	if len(changes) != 1 {
		t.Fatalf("changes = %v, want one notification for the first refresh", changes)
	}

	source.setServers([]string{"9.9.9.9"})
	if err := resolver.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh(): %v", err)
	}
	if len(changes) != 2 {
		t.Fatalf("changes = %v, want a second notification after the upstream changed", changes)
	}
	if !reflect.DeepEqual(changes[1], []string{"9.9.9.9"}) {
		t.Fatalf("second change = %v, want [9.9.9.9]", changes[1])
	}
}

func TestResolverReportsSourceError(t *testing.T) {
	wantErr := errors.New("boom")
	resolver := NewResolver(Options{
		Source:         &fakeSource{err: wantErr},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
	})
	if err := resolver.Refresh(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("Refresh() error = %v, want %v", err, wantErr)
	}
}

func TestResolverReportsLocalAddressError(t *testing.T) {
	wantErr := errors.New("no interface")
	resolver := NewResolver(Options{
		Source:         &fakeSource{servers: []string{"1.1.1.1"}},
		LocalAddresses: func() ([]netip.Addr, error) { return nil, wantErr },
	})
	if err := resolver.Refresh(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("Refresh() error = %v, want %v", err, wantErr)
	}
}

func TestResolverWatchRefreshesUntilContextIsDone(t *testing.T) {
	source := &fakeSource{servers: []string{"1.1.1.1"}}
	var changesMu sync.Mutex
	var changes [][]string
	resolver := NewResolver(Options{
		Source:         source,
		LocalAddresses: func() ([]netip.Addr, error) { return nil, nil },
		OnChange: func(servers []string) {
			changesMu.Lock()
			defer changesMu.Unlock()
			changes = append(changes, servers)
		},
	})
	changeCount := func() int {
		changesMu.Lock()
		defer changesMu.Unlock()
		return len(changes)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- resolver.Watch(ctx, 5*time.Millisecond) }()

	waitForCondition(t, func() bool { return changeCount() >= 1 })
	source.setServers([]string{"9.9.9.9"})
	waitForCondition(t, func() bool { return changeCount() >= 2 })

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Watch(): %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Watch did not stop after the context was canceled")
	}
}

func waitForCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition did not become true")
}
