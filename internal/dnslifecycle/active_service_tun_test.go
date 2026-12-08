package dnslifecycle

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// TUN 开启后默认路由指向 utun* 等虚拟接口，映射不到硬件端口；活动服务识别
// 必须通过 `scutil --nwi` 回退到真正联网且在白名单内的物理网络服务，而不能
// 直接把用户挡在 DNS 模式之外（#168）。
func TestNetworkSetup_ActiveServiceUnderTUN(t *testing.T) {
	hardwarePorts := `Hardware Port: Wi-Fi
Device: en0

Hardware Port: USB 10/100/1000 LAN
Device: en5

Hardware Port: Bluetooth PAN
Device: en9
`
	tests := []struct {
		name        string
		responses   map[string]string
		wantService string
		wantErrPart string
	}{
		{
			name: "utun default route falls back to reachable Wi-Fi in scutil --nwi",
			responses: map[string]string{
				"route -n get default":               "   route to: default\n  interface: utun5\n",
				"networksetup -listallhardwareports": hardwarePorts,
				"/usr/sbin/scutil --nwi": `Network information

IPv4 network interface information
     en0 : flags      : 0x5 (IPv4,DNS)
           address    : 192.168.1.100
           reach      : 0x00000002 (Reachable)
   utun5 : flags      : 0x5 (IPv4,DNS)
           address    : 198.18.0.1
           reach      : 0x00000002 (Reachable)

   REACH : flags 0x00000002 (Reachable)

Network interfaces: en0 utun5
`,
			},
			wantService: "Wi-Fi",
		},
		{
			name: "utun respects scutil --nwi service order when multiple physical ports are active",
			responses: map[string]string{
				"route -n get default":               "  interface: utun5\n",
				"networksetup -listallhardwareports": hardwarePorts,
				"/usr/sbin/scutil --nwi": `IPv4 network interface information
     en5 : flags      : 0x5 (IPv4,DNS)
           address    : 10.0.0.12
           reach      : 0x00000002 (Reachable)
     en0 : flags      : 0x5 (IPv4,DNS)
           address    : 192.168.1.100
           reach      : 0x00000002 (Reachable)
   utun5 : flags      : 0x5 (IPv4,DNS)
           address    : 198.18.0.1
           reach      : 0x00000002 (Reachable)

Network interfaces: en5 en0 utun5
`,
			},
			wantService: "USB 10/100/1000 LAN",
		},
		{
			name: "skips not reachable physical interface and picks the reachable one",
			responses: map[string]string{
				"route -n get default":               "  interface: utun3\n",
				"networksetup -listallhardwareports": hardwarePorts,
				"/usr/sbin/scutil --nwi": `IPv4 network interface information
     en0 : flags      : 0x5 (IPv4,DNS)
           address    : 192.168.1.100
           reach      : 0x00000000 (Not Reachable)
     en5 : flags      : 0x5 (IPv4,DNS)
           address    : 10.0.0.12
           reach      : 0x00000002 (Reachable)

Network interfaces: en0 en5 utun3
`,
			},
			wantService: "USB 10/100/1000 LAN",
		},
		{
			name: "supports IPv6-only active physical interface under utun",
			responses: map[string]string{
				"route -n get default":               "  interface: utun5\n",
				"networksetup -listallhardwareports": hardwarePorts,
				"/usr/sbin/scutil --nwi": `IPv4 network interface information
   No IPv4 network information

IPv6 network interface information
     en0 : flags      : 0x6 (IPv6,DNS)
           address    : 2001:db8::10
           reach      : 0x00000002 (Reachable)

Network interfaces: en0 utun5
`,
			},
			wantService: "Wi-Fi",
		},
		{
			name: "falls back to Network interfaces summary line when per-protocol blocks are absent",
			responses: map[string]string{
				"route -n get default":               "  interface: utun5\n",
				"networksetup -listallhardwareports": hardwarePorts,
				"/usr/sbin/scutil --nwi":             "Network interfaces: utun0 en0 utun5\n",
			},
			wantService: "Wi-Fi",
		},
		{
			name: "errors instead of guessing when utun has no active physical service",
			responses: map[string]string{
				"route -n get default":               "  interface: utun5\n",
				"networksetup -listallhardwareports": hardwarePorts,
				"/usr/sbin/scutil --nwi": `IPv4 network interface information
   utun5 : flags      : 0x5 (IPv4,DNS)
           address    : 198.18.0.1
           reach      : 0x00000002 (Reachable)

Network interfaces: utun5
`,
			},
			wantErrPart: `active device "utun5"`,
		},
		{
			name: "does not bypass allowlist when default route is a non-allowlisted hardware port",
			responses: map[string]string{
				"route -n get default":               "  interface: en9\n",
				"networksetup -listallhardwareports": hardwarePorts,
				"/usr/sbin/scutil --nwi":             "Network interfaces: en0 en9\n",
			},
			wantErrPart: "allowlist",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dns := NewNetworkSetupWithRunner(&fakeRunner{responses: tt.responses})
			service, err := dns.ActiveService(context.Background())
			if tt.wantErrPart != "" {
				if err == nil {
					t.Fatalf("ActiveService() = %q, nil; want error containing %q", service, tt.wantErrPart)
				}
				if !strings.Contains(err.Error(), tt.wantErrPart) {
					t.Fatalf("error = %v, want substring %q", err, tt.wantErrPart)
				}
				return
			}
			if err != nil {
				t.Fatalf("ActiveService(): %v", err)
			}
			if service != tt.wantService {
				t.Fatalf("service = %q, want %q", service, tt.wantService)
			}
		})
	}
}

func TestNetworkSetup_CaptureUnderTUNReadsPhysicalServiceDNS(t *testing.T) {
	runner := &fakeRunner{responses: map[string]string{
		"route -n get default":               "  interface: utun5\n",
		"networksetup -listallhardwareports": "Hardware Port: Wi-Fi\nDevice: en0\n",
		"/usr/sbin/scutil --nwi": `IPv4 network interface information
     en0 : flags      : 0x5 (IPv4,DNS)
           address    : 192.168.1.100
           reach      : 0x00000002 (Reachable)
   utun5 : flags      : 0x5 (IPv4,DNS)
           address    : 198.18.0.1
           reach      : 0x00000002 (Reachable)

Network interfaces: en0 utun5
`,
		"networksetup -getdnsservers Wi-Fi": "There aren't any DNS Servers set\n",
	}}
	state, err := NewNetworkSetupWithRunner(runner).Capture(context.Background())
	if err != nil {
		t.Fatalf("Capture(): %v", err)
	}
	if state.Service != "Wi-Fi" || state.Kind != KindDHCPEmpty {
		t.Fatalf("state = %+v, want Wi-Fi DHCP", state)
	}
}

func TestNetworkSetup_ActiveServiceHasBoundedTimeout(t *testing.T) {
	dns := NewNetworkSetupWithRunner(blockingRunner{})
	dns.commandTimeout = 20 * time.Millisecond
	started := time.Now()
	_, err := dns.ActiveService(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want DeadlineExceeded", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("ActiveService took %v", elapsed)
	}
}
