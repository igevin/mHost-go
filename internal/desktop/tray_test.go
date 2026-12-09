package desktop

import (
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/igevin/mHost-go/internal/adblock"
	"github.com/igevin/mHost-go/internal/app"
	"github.com/igevin/mHost-go/internal/app/adblocksvc"
	"github.com/igevin/mHost-go/internal/app/alphaboot"
	"github.com/igevin/mHost-go/internal/app/dnssvc"
	"github.com/igevin/mHost-go/internal/dnsstatus"
	"github.com/igevin/mHost-go/internal/storage"
)

type fakeTrayTarget struct {
	setMenuCalls    int
	setToolTipCalls int
	lastMenu        *mygo.Menu
	lastToolTip     string
}

func (f *fakeTrayTarget) SetMenu(m *mygo.Menu) {
	f.setMenuCalls++
	f.lastMenu = m
}

func (f *fakeTrayTarget) SetToolTip(tip string) {
	f.setToolTipCalls++
	f.lastToolTip = tip
}

// TestTrayToolTipFormatsStates 表格驱动验证托盘 Tooltip 在各种状态组合下的输出（#176）。
func TestTrayToolTipFormatsStates(t *testing.T) {
	cases := []struct {
		name string
		snap traySnapshot
		want string
	}{
		{
			name: "hosts idle and dns unavailable",
			snap: traySnapshot{AppName: "mHost-go"},
			want: "mHost-go · Hosts: None",
		},
		{
			name: "hosts active and dns running",
			snap: traySnapshot{
				AppName:         "mHost-go",
				HostsActiveName: "Dev",
				DNSAvailable:    true,
				DNSState:        dnsstatus.DisplayRunning,
			},
			want: "mHost-go · Hosts: Dev · DNS: On",
		},
		{
			name: "hosts drifted and dns running with warnings",
			snap: traySnapshot{
				AppName:         "mHost-go",
				HostsActiveName: "Staging",
				HostsDrifted:    true,
				DNSAvailable:    true,
				DNSState:        dnsstatus.DisplayRunning,
				DNSWarnings:     true,
			},
			want: "mHost-go · Hosts: Staging (changed outside) · DNS: On (warnings)",
		},
		{
			name: "dns needs attention",
			snap: traySnapshot{
				AppName:      "mHost-go",
				DNSAvailable: true,
				DNSState:     dnsstatus.DisplayAttention,
			},
			want: "mHost-go · Hosts: None · DNS: Attention",
		},
		{
			name: "dns off",
			snap: traySnapshot{
				AppName:      "mHost-go",
				DNSAvailable: true,
				DNSState:     dnsstatus.DisplayOff,
			},
			want: "mHost-go · Hosts: None · DNS: Off",
		},
		{
			name: "dns collecting initial status",
			snap: traySnapshot{
				AppName:       "mHost-go",
				DNSAvailable:  true,
				DNSCollecting: true,
			},
			want: "mHost-go · Hosts: None · DNS: Checking",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := trayToolTip(tc.snap); got != tc.want {
				t.Fatalf("trayToolTip() = %q, want %q", got, tc.want)
			}
		})
	}
}

func findMenuItemByLabel(items []*mygo.MenuItem, label string) *mygo.MenuItem {
	for _, item := range items {
		if item.Label == label {
			return item
		}
	}
	return nil
}

// TestBuildTrayMenuItemsStructureAndActions 验证托盘菜单结构、状态摘要、
// Hosts 子菜单、DNS 开关与 AdBlock 开关（#176）。
func TestBuildTrayMenuItemsStructureAndActions(t *testing.T) {
	var switchedID string
	var dnsStarted, dnsStopped, dnsRestored, openedWindow, openedDNS bool
	var adBlockToggledTo *bool

	actions := trayActions{
		OpenWindow:         func() { openedWindow = true },
		OpenDNS:            func() { openedDNS = true },
		SwitchHostsProfile: func(id string) { switchedID = id },
		StartDNS:           func() { dnsStarted = true },
		StopDNS:            func() { dnsStopped = true },
		RestoreDNS:         func() { dnsRestored = true },
		ToggleAdBlock:      func(enabled bool) { adBlockToggledTo = &enabled },
	}

	snap := traySnapshot{
		AppName:         "mHost-go",
		HostsActiveName: "Dev",
		HostsProfiles: []trayProfile{
			{ID: "p-dev", Name: "Dev", Active: true},
			{ID: "p-prod", Name: "Prod", Active: false},
		},
		DNSAvailable:     true,
		DNSState:         dnsstatus.DisplayRunning,
		DNSAction:        dnsstatus.ActionStop,
		AdBlockAvailable: true,
		AdBlockEnabled:   false,
	}

	items := buildTrayMenuItems(snap, actions)

	// 顶部只读状态摘要。
	hostsSummary := findMenuItemByLabel(items, "Hosts: Dev")
	if hostsSummary == nil || !hostsSummary.Disabled {
		t.Fatalf("Hosts summary item invalid: %+v", hostsSummary)
	}
	dnsSummary := findMenuItemByLabel(items, "DNS Mode: On")
	if dnsSummary == nil || !dnsSummary.Disabled {
		t.Fatalf("DNS summary item invalid: %+v", dnsSummary)
	}

	// Switch Hosts Profile 子菜单。
	switchMenu := findMenuItemByLabel(items, "Switch Hosts Profile")
	if switchMenu == nil || len(switchMenu.Submenu) != 2 {
		t.Fatalf("Switch Hosts Profile submenu invalid: %+v", switchMenu)
	}
	if !switchMenu.Submenu[0].Checked || switchMenu.Submenu[1].Checked {
		t.Fatalf("Hosts submenu checked states = [%v, %v], want [true, false]",
			switchMenu.Submenu[0].Checked, switchMenu.Submenu[1].Checked)
	}
	switchMenu.Submenu[1].Click(switchMenu.Submenu[1], nil)
	if switchedID != "p-prod" {
		t.Fatalf("switchedID = %q, want p-prod", switchedID)
	}

	// DNS 停止动作。
	stopItem := findMenuItemByLabel(items, "Turn Off DNS Mode")
	if stopItem == nil || stopItem.Click == nil {
		t.Fatalf("Turn Off DNS Mode item missing: %+v", stopItem)
	}
	stopItem.Click(stopItem, nil)
	if !dnsStopped {
		t.Fatal("Turn Off DNS Mode did not invoke StopDNS")
	}

	// AdBlock 复选开关。
	adItem := findMenuItemByLabel(items, "Block Ads")
	if adItem == nil || adItem.Type != mygo.MenuItemCheckbox || adItem.Checked {
		t.Fatalf("Block Ads item invalid: %+v", adItem)
	}
	adItem.Click(adItem, nil)
	if adBlockToggledTo == nil || !*adBlockToggledTo {
		t.Fatalf("Block Ads click toggled to %v, want true", adBlockToggledTo)
	}

	// Open Window 与 RoleQuit。
	openItem := findMenuItemByLabel(items, "Open mHost-go")
	if openItem == nil || openItem.Click == nil {
		t.Fatal("Open mHost-go item missing")
	}
	openItem.Click(openItem, nil)
	if !openedWindow {
		t.Fatal("Open mHost-go did not invoke OpenWindow")
	}
	hasQuit := false
	for _, it := range items {
		if it.Role == mygo.RoleQuit {
			hasQuit = true
		}
	}
	if !hasQuit {
		t.Fatal("RoleQuit item missing from tray menu")
	}

	// 验证另外三种 DNS 动作分支：Start / Restore / Attention 无直接动作。
	snap.DNSState = dnsstatus.DisplayOff
	snap.DNSAction = dnsstatus.ActionStart
	startItem := findMenuItemByLabel(buildTrayMenuItems(snap, actions), "Turn On DNS Mode")
	if startItem == nil {
		t.Fatal("Turn On DNS Mode item missing")
	}
	startItem.Click(startItem, nil)
	if !dnsStarted {
		t.Fatal("Turn On DNS Mode did not invoke StartDNS")
	}

	snap.DNSState = dnsstatus.DisplayAttention
	snap.DNSAction = dnsstatus.ActionRestore
	restoreItem := findMenuItemByLabel(buildTrayMenuItems(snap, actions), "Restore System DNS")
	if restoreItem == nil {
		t.Fatal("Restore System DNS item missing")
	}
	restoreItem.Click(restoreItem, nil)
	if !dnsRestored {
		t.Fatal("Restore System DNS did not invoke RestoreDNS")
	}

	snap.DNSAction = ""
	openDNSItem := findMenuItemByLabel(buildTrayMenuItems(snap, actions), "Open DNS Mode…")
	if openDNSItem == nil {
		t.Fatal("Open DNS Mode… fallback item missing when DNS needs attention")
	}
	openDNSItem.Click(openDNSItem, nil)
	if !openedDNS {
		t.Fatal("Open DNS Mode… did not invoke OpenDNS")
	}
}

// TestTrayControllerSkipsRedundantRebuilds 状态未变化时不重复重建托盘菜单（#176）。
func TestTrayControllerSkipsRedundantRebuilds(t *testing.T) {
	target := &fakeTrayTarget{}
	ctrl := newTrayController(target)
	snap := traySnapshot{
		AppName:         "mHost-go",
		HostsActiveName: "Dev",
		HostsProfiles:   []trayProfile{{ID: "dev", Name: "Dev", Active: true}},
		DNSAvailable:    true,
		DNSState:        dnsstatus.DisplayOff,
		DNSAction:       dnsstatus.ActionStart,
	}

	ctrl.Sync(snap, trayActions{})
	ctrl.Sync(snap, trayActions{})
	if target.setMenuCalls != 1 || target.setToolTipCalls != 1 {
		t.Fatalf("redundant rebuilds detected: menuCalls=%d tipCalls=%d, want 1/1",
			target.setMenuCalls, target.setToolTipCalls)
	}

	// DNS 状态变化后触发第二次更新。
	snap.DNSState = dnsstatus.DisplayRunning
	snap.DNSAction = dnsstatus.ActionStop
	ctrl.Sync(snap, trayActions{})
	if target.setMenuCalls != 2 || target.setToolTipCalls != 2 {
		t.Fatalf("state change did not update tray: menuCalls=%d tipCalls=%d, want 2/2",
			target.setMenuCalls, target.setToolTipCalls)
	}
}

// TestAlphaModelTraySnapshotAndSwitchHostsProfile 验证 AlphaModel 的托盘快照
// 构建以及从托盘切换未加载草稿的 Hosts Profile 时遵循现有安全预览流程（#176）。
func TestAlphaModelTraySnapshotAndSwitchHostsProfile(t *testing.T) {
	svc, _ := newRealHostsService(t, "127.0.0.1 a.local\n")
	// 创建第二个 Profile，确保其草稿初始尚未加载进内存。
	second, err := svc.CreateProfile(t.Context(), "Staging", "10.0.0.2 staging.local\n")
	if err != nil {
		t.Fatalf("create second profile: %v", err)
	}

	adSvc, err := adblocksvc.New(t.TempDir())
	if err != nil {
		t.Fatalf("adblocksvc: %v", err)
	}
	t.Cleanup(adSvc.Close)
	if err := adSvc.SetEnabled(true); err != nil {
		t.Fatalf("enable adblock: %v", err)
	}

	runtime := newFakeDNSRuntime()
	boot := &alphaboot.Result{
		Service: svc,
		DNS:     dnssvc.New(t.TempDir(), storage.NewOSVolume()),
		AdBlock: adSvc,
	}
	model := NewAlphaModel(boot, nil)
	model.DNS.Runtime = runtime
	model.Async = func(fn func()) { fn() }
	model.Dispatch = func(fn func()) { fn() }
	model.Hosts.Async = func(fn func()) { fn() }
	model.Hosts.Dispatch = func(fn func()) { fn() }
	model.DNS.Async = func(fn func()) { fn() }
	model.DNS.Dispatch = func(fn func()) { fn() }
	model.AdBlock.Async = func(fn func()) { fn() }
	model.AdBlock.Dispatch = func(fn func()) { fn() }
	t.Cleanup(func() { _ = model.Close() })

	model.Hosts.Load()
	model.DNS.Verdict = dnsstatus.Verdict{
		State:   dnsstatus.StateOff,
		Title:   "DNS mode is off",
		Actions: []dnsstatus.Action{dnsstatus.ActionStart},
	}
	model.AdBlock.Load()

	snap := model.TraySnapshot()
	if !snap.DNSAvailable || snap.DNSState != dnsstatus.DisplayOff || snap.DNSAction != dnsstatus.ActionStart {
		t.Fatalf("unexpected DNS tray snapshot: %+v", snap)
	}
	if !snap.AdBlockAvailable || !snap.AdBlockEnabled {
		t.Fatalf("unexpected AdBlock tray snapshot: %+v", snap)
	}
	if len(snap.HostsProfiles) < 2 {
		t.Fatalf("HostsProfiles = %+v, want at least 2", snap.HostsProfiles)
	}

	// 从托盘切到尚未加载过草稿的 Staging：应通过 Dispatch 在 UI 线程切到
	// Hosts 页、选中 Staging、进入安全 Apply 流程并唤起主窗口。
	dispatchCalls := 0
	model.Dispatch = func(fn func()) {
		dispatchCalls++
		fn()
	}
	model.SelectedNav = navDNS
	windowShown := false
	actions := model.TrayActions(func() { windowShown = true })
	actions.SwitchHostsProfile(second.ID)

	if dispatchCalls == 0 {
		t.Fatal("tray actions must run through model.Dispatch to trigger UI redraw")
	}
	if !windowShown {
		t.Fatal("switching Hosts profile from tray must reveal the main window for confirmation")
	}
	if model.SelectedNav != navHosts {
		t.Fatalf("SelectedNav = %d, want navHosts", model.SelectedNav)
	}
	if model.Hosts.SelectedID != second.ID {
		t.Fatalf("Hosts.SelectedID = %q, want %q", model.Hosts.SelectedID, second.ID)
	}
	if model.Hosts.Staged == nil && model.Hosts.pendingQuickApply == nil {
		t.Fatal("switching Hosts profile from tray did not start the safe Apply flow")
	}

	// 验证 AdBlock 托盘开关。
	actions.ToggleAdBlock(false)
	if model.AdBlock.State.Enabled {
		t.Fatal("ToggleAdBlock(false) did not disable AdBlock")
	}

	// 验证从托盘发起 DNS 操作失败时自动切到 DNS 页并唤起主窗口。
	runtime.startErr = errString("port 53 held")
	windowShown = false
	model.SelectedNav = navHosts
	actions.StartDNS()
	if !windowShown {
		t.Fatal("failed tray DNS action must reveal the main window so user sees the error")
	}
	if model.SelectedNav != navDNS {
		t.Fatalf("SelectedNav after failed tray DNS action = %d, want navDNS", model.SelectedNav)
	}
}

// TestTrayAdBlockHonestStatusAndTemporaryPause 验证托盘诚实表达「AdBlock 已开但
// DNS 模式未开」的依赖状态，并提供临时暂停与提前恢复快捷菜单项（#187）。
func TestTrayAdBlockHonestStatusAndTemporaryPause(t *testing.T) {
	// 1. AdBlock 开启但 DNS 模式关闭：必须诚实提示 waiting for DNS Mode。
	snapWaiting := traySnapshot{
		AppName:          "mHost-go",
		DNSAvailable:     true,
		DNSState:         dnsstatus.DisplayOff,
		AdBlockAvailable: true,
		AdBlockEnabled:   true,
	}
	itemsWaiting := buildTrayMenuItems(snapWaiting, trayActions{})
	if item := findMenuItemByLabel(itemsWaiting, "Ad Blocking: On (waiting for DNS Mode)"); item == nil || !item.Disabled {
		t.Fatalf("missing honest waiting status in tray menu: %+v", itemsWaiting)
	}

	// 2. AdBlock 开启且 DNS 运行中：显示 On，并提供 Pause Ad Blocking 子菜单（5/10/15/30 min）。
	var pausedFor time.Duration
	var resumed bool
	actions := trayActions{
		PauseAdBlock:  func(d time.Duration) { pausedFor = d },
		ResumeAdBlock: func() { resumed = true },
	}
	snapOn := traySnapshot{
		AppName:          "mHost-go",
		DNSAvailable:     true,
		DNSState:         dnsstatus.DisplayRunning,
		AdBlockAvailable: true,
		AdBlockEnabled:   true,
	}
	itemsOn := buildTrayMenuItems(snapOn, actions)
	if item := findMenuItemByLabel(itemsOn, "Ad Blocking: On"); item == nil || !item.Disabled {
		t.Fatalf("missing Ad Blocking: On summary: %+v", itemsOn)
	}
	pauseMenu := findMenuItemByLabel(itemsOn, "Pause Ad Blocking")
	if pauseMenu == nil || len(pauseMenu.Submenu) != 4 {
		t.Fatalf("Pause Ad Blocking submenu invalid: %+v", pauseMenu)
	}
	// 点击 "For 10 minutes"（第 2 项）。
	pauseMenu.Submenu[1].Click(pauseMenu.Submenu[1], nil)
	if pausedFor != 10*time.Minute {
		t.Fatalf("pausedFor = %v, want 10m", pausedFor)
	}

	// 3. 暂停期间显示剩余分钟与 Resume Ad Blocking 快捷项。
	snapPaused := snapOn
	snapPaused.AdBlockPaused = true
	snapPaused.AdBlockPausedMinutes = 10
	itemsPaused := buildTrayMenuItems(snapPaused, actions)
	if item := findMenuItemByLabel(itemsPaused, "Ad Blocking: Paused (10 min left)"); item == nil || !item.Disabled {
		t.Fatalf("missing paused summary with remaining minutes: %+v", itemsPaused)
	}
	resumeItem := findMenuItemByLabel(itemsPaused, "Resume Ad Blocking")
	if resumeItem == nil || resumeItem.Click == nil {
		t.Fatalf("missing Resume Ad Blocking item: %+v", itemsPaused)
	}
	resumeItem.Click(resumeItem, nil)
	if !resumed {
		t.Fatal("Resume Ad Blocking did not invoke ResumeAdBlock")
	}
}

var _ = adblock.ResponseZeroAddress
var _ = app.AppliedState{}
