package nativeui

// 同步台页（sync_view.go）的 Tester 测试：空态自动扫描、客户端排序与徽标、连线 / 板块
// 开关、一轮同步流程与报告、按端隔离的进度、客户端菜单两步确认与未识别指认、收件箱
// 展开与暂存。每个 ui.NewTester 测试末尾断言 Untracked / StaticEffects 为空。

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/deploy"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// pickBackend 在假后端上覆盖系统对话框：PickFile / PickFolder 返回预设路径（原 fake 一律
// 空串）。字段在起 Tester 前设好、运行中只在无在途调用时改。
type pickBackend struct {
	*fakeBackend
	file, folder string
}

func (p *pickBackend) PickFile(string) (string, error) {
	p.record("PickFile")
	return p.file, nil
}

func (p *pickBackend) PickFolder(string) (string, error) {
	p.record("PickFolder")
	return p.folder, nil
}

// syncSections 全部八个板块的开关（Enabled 统一）。
func syncSections(enabled bool) []appsvc.SectionToggle {
	out := make([]appsvc.SectionToggle, 0, len(appsvc.AllSections))
	for _, sec := range appsvc.AllSections {
		out = append(out, appsvc.SectionToggle{Section: sec, Enabled: enabled})
	}
	return out
}

// syncScope lazer / delta 双开 + 八板块全开（默认测试范围）。
func syncScope() appsvc.SyncScope {
	return appsvc.SyncScope{Sections: syncSections(true), Forks: []appsvc.ForkRole{
		{ForkID: "lazer", Source: true, Target: true},
		{ForkID: "delta", Source: true, Target: true},
	}}
}

// newPickTester 同 newAppTester，后端可换成覆盖了对话框的包装。
func newPickTester(t *testing.T, b Backend, fake *fakeBackend) (*ui.Tester, *App) {
	t.Helper()
	a := New(b, Options{})
	tt := ui.NewTester(a.View, 1080, 720)
	settle(t, tt, func() bool { return fake.called("HubCounts") == 1 && len(a.State.Counts.Peek()) == len(fake.counts) })
	return tt, a
}

// syncLoaded 等到同步台装载完成：首个客户端名 / 「＋」节点上屏。
func syncLoaded(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	settle(t, tt, func() bool { return tt.HasExactText(name) })
}

// mustFind 找不到即失败。
func mustFind(t *testing.T, tt *ui.Tester, s string) ui.Rect {
	t.Helper()
	r, ok := tt.Find(s)
	if !ok {
		t.Fatalf("找不到 %q：%v", s, tt.Texts())
	}
	return r
}

// hasExact 缺任一文案即失败。
func hasExact(t *testing.T, tt *ui.Tester, want ...string) {
	t.Helper()
	for _, s := range want {
		if !tt.HasExactText(s) {
			t.Errorf("缺 %q：%v", s, tt.Texts())
		}
	}
}

// clickRole 点角色为 r、名为 name 的控件（与侧栏同名的「同步」等按角色区分）。
func clickRole(t *testing.T, tt *ui.Tester, r ui.AccessRole, name string) {
	t.Helper()
	info, ok := tt.AccessByRole(r, name)
	if !ok {
		t.Fatalf("找不到 %v %q：%v", r, name, tt.Texts())
	}
	tt.ClickAt(info.Bounds.Center())
}

// checked 读开关类控件（连线轨道 / 板块胶囊）的开闭。
func checked(t *testing.T, tt *ui.Tester, name string) bool {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleSwitch, name)
	if !ok {
		t.Fatalf("找不到开关 %q：%v", name, tt.Texts())
	}
	return info.Checked
}

// waitSwitch 等到开关（保存经 goroutine 回主线程后才生效）变成 want。
func waitSwitch(t *testing.T, tt *ui.Tester, name string, want bool) {
	t.Helper()
	settle(t, tt, func() bool {
		info, ok := tt.AccessByRole(ui.RoleSwitch, name)
		return ok && info.Checked == want
	})
}

// hubMain 库卡主按钮（RoleButton，名字随相位变）。
func hubMain(t *testing.T, tt *ui.Tester, name string) ui.AccessInfo {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleButton, name)
	if !ok {
		t.Fatalf("库卡没有 %q 按钮：%v", name, tt.Texts())
	}
	return info
}

func TestSyncEmptyAutoScan(t *testing.T) {
	fake := newFakeBackend()
	tt, a := newAppTester(t, fake)
	st := a.State
	// 空列表 → 本会话自动扫描一次（静默，不弹提示）；只剩「＋」节点与库卡，「同步」不可点
	settle(t, tt, func() bool { return st.ScanTried && fake.called("Scan") == 1 })
	hasExact(t, tt, "+")
	if tt.HasText("未发现客户端") || tt.HasText("扫描完成") {
		t.Fatalf("自动扫描应静默：%v", tt.Texts())
	}
	main := hubMain(t, tt, "同步")
	if !main.Disabled {
		t.Fatalf("无客户端时「同步」应禁用：%+v", main)
	}
	tt.ClickAt(main.Bounds.Center())
	if st.Run.Phase.Peek() != RunIdle || fake.called("PrepareRun") != 0 {
		t.Fatalf("禁用的「同步」不该起步：phase=%v PrepareRun=%d", st.Run.Phase.Peek(), fake.called("PrepareRun"))
	}
	// Bump 重载不再自动扫描
	loads := fake.called("Settings")
	st.Bump()
	settle(t, tt, func() bool { return fake.called("Settings") > loads })
	if fake.called("Scan") != 1 {
		t.Fatalf("自动扫描应只一次：Scan=%d", fake.called("Scan"))
	}

	// 「＋」→ 扫描：0 个 → 引导提示（手动扫描才有反馈）
	if err := tt.Click("+"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("扫描"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return fake.called("Scan") == 2 && tt.HasExactText(T(LangZH, "toast.scanNone")) })

	// 「＋」→ 选择文件夹…：开系统对话框；取消（空串）不注册
	if err := tt.Click("+"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("选择文件夹…"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return fake.called("PickFolder") == 1 })
	if fake.called("Register") != 0 {
		t.Fatalf("取消对话框不应注册：Register=%d", fake.called("Register"))
	}

	// 命中 → 「发现 N 个客户端」并重载
	fake.scan = []forks.LibraryRef{{ForkID: "lazer", RealmPath: "/lazer"}, {ForkID: "delta", RealmPath: "/delta"}}
	if err := tt.Click("+"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("扫描"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return fake.called("Settings") > loads+1 })
	hasExact(t, tt, T(LangZH, "toast.scanFound", 2))
	if fake.called("Scan") != 3 {
		t.Fatalf("Scan=%d", fake.called("Scan"))
	}
	assertClean(t, tt)
}

func TestSyncClientsSortedBadges(t *testing.T) {
	fake := newFakeBackend()
	fake.settings = appsvc.SettingsInfo{BaselineFork: "delta", BackupsDir: "/backups"}
	fake.scope = appsvc.SyncScope{Sections: syncSections(true), Forks: []appsvc.ForkRole{
		{ForkID: "lazer", Source: true, Target: true},
		{ForkID: "delta", Source: true, Target: true},
		{ForkID: "g0v0", Source: true, Target: true},
	}}
	fake.counts = map[string]int{"beatmap_set": 12, "collection": 0, "skin": 3, "score": 40}
	fake.clients = []appsvc.LibraryCard{
		{ForkID: "lazer", UpstreamVersion: 2025, FilesSize: 100 << 20, HealthNote: "库不可读"},
		{ForkID: "g0v0", DiskVersion: 51, FilesSize: 2 << 30, ProcessRunning: true},
		{ForkID: "delta", DiskVersion: 42, FilesSize: 1<<30 + 500<<20},
	}
	tt, a := newAppTester(t, fake)
	syncLoaded(t, tt, "lazer")
	// 基准端 delta 最前，其余字母序：g0v0 < lazer
	d, g, l := mustFind(t, tt, "delta"), mustFind(t, tt, "g0v0"), mustFind(t, tt, "lazer")
	if !(d.Y < g.Y && g.Y < l.Y) {
		t.Fatalf("顺序应为 delta, g0v0, lazer：delta=%v g0v0=%v lazer=%v", d, g, l)
	}
	// 副行：上游版本优先、否则磁盘版本 · files 体积；运行中追加「运行中」；健康原文进副行
	hasExact(t, tt, "v2025 · 100MiB", "库不可读", "v51 · 2.0GiB · 运行中", "v42 · 1.5GiB")
	// 健康徽标「!」的悬浮 = 原文
	var tip bool
	for _, x := range tt.AccessAll() {
		if x.Description == "库不可读" {
			tip = true
		}
	}
	if !tip {
		t.Errorf("健康徽标应带原文悬浮")
	}
	// 库卡：八个板块胶囊（四类带中枢计数）
	for _, s := range []string{"谱面集", "收藏", "皮肤", "成绩", "键位", "规则集设置", "Mod 预设", "game.ini", "12", "0", "3", "40"} {
		hasExact(t, tt, s)
	}
	if countExact(tt, "谱面集") < 2 || countExact(tt, "game.ini") != 1 { // 侧栏 + 胶囊（无计数的胶囊名字与文案合一）
		t.Errorf("板块胶囊数不对：%v", tt.Texts())
	}
	if main := hubMain(t, tt, "同步"); main.Disabled {
		t.Errorf("有客户端且有写入轨时「同步」应可点")
	}
	// 跟随语言
	a.State.Lang.Set(LangEN)
	tt.Frame()
	hasExact(t, tt, "Beatmap Sets", "Collections", "Sync")
	if !tt.HasText("Running") {
		t.Errorf("英文缺运行中：%v", tt.Texts())
	}
	if tt.HasExactText("运行中") || tt.HasExactText("谱面集") {
		t.Errorf("切英文后仍有中文：%v", tt.Texts())
	}
	if _, ok := tt.AccessByRole(ui.RoleSwitch, "lazer Pull"); !ok {
		t.Errorf("英文轨道名缺失")
	}
	a.State.Lang.Set(LangZH)
	tt.Frame()
	if !tt.HasText("运行中") {
		t.Errorf("切回中文缺「运行中」：%v", tt.Texts())
	}
	assertClean(t, tt)
}

func TestSyncLaneAndSectionToggles(t *testing.T) {
	fake := newFakeBackend()
	fake.clients = []appsvc.LibraryCard{{ForkID: "lazer"}, {ForkID: "delta"}}
	fake.scope = syncScope()
	fake.scope.Forks[1] = appsvc.ForkRole{ForkID: "delta"}
	fake.scope.Sections[1].Enabled = false // 收藏关
	tt, _ := newAppTester(t, fake)
	syncLoaded(t, tt, "lazer")
	if !checked(t, tt, "lazer 拉取") || !checked(t, tt, "lazer 写入") || checked(t, tt, "delta 拉取") || checked(t, tt, "delta 写入") {
		t.Fatalf("轨道初始态不对")
	}
	if checked(t, tt, "收藏") || !checked(t, tt, "谱面集") {
		t.Fatalf("板块胶囊初始态不对")
	}

	// 点 delta 拉取 → SetSyncScope 保存；开关即时生效
	clickRole(t, tt, ui.RoleSwitch, "delta 拉取")
	waitSwitch(t, tt, "delta 拉取", true)
	if fake.called("SetSyncScope") != 1 || !fake.scope.Forks[1].Source || fake.scope.Forks[1].Target {
		t.Fatalf("拉取开关未保存：scope=%+v", fake.scope.Forks)
	}
	// 保存失败：toast 原文，开关不动
	fake.errs["SetSyncScope"] = errors.New("保存失败")
	clickRole(t, tt, ui.RoleSwitch, "lazer 拉取")
	settle(t, tt, func() bool { return fake.called("SetSyncScope") == 2 && tt.HasExactText("保存失败") })
	tt.Frame()
	if !checked(t, tt, "lazer 拉取") || !fake.scope.Forks[0].Source {
		t.Fatalf("保存失败不应改动界面：%v", tt.Texts())
	}
	delete(fake.errs, "SetSyncScope")

	// 板块胶囊：点「收藏」翻开
	clickRole(t, tt, ui.RoleSwitch, "收藏")
	waitSwitch(t, tt, "收藏", true)
	if fake.called("SetSyncScope") != 3 || !fake.scope.Sections[1].Enabled || !fake.scope.Sections[0].Enabled {
		t.Fatalf("板块开关未保存：%+v", fake.scope.Sections[:2])
	}
	// 唯一的写入轨关掉 → 「同步」禁用；再开一条即可点
	clickRole(t, tt, ui.RoleSwitch, "lazer 写入")
	waitSwitch(t, tt, "lazer 写入", false)
	if main := hubMain(t, tt, "同步"); !main.Disabled {
		t.Fatalf("无写入轨时「同步」应禁用")
	}
	clickRole(t, tt, ui.RoleSwitch, "delta 写入")
	waitSwitch(t, tt, "delta 写入", true)
	if main := hubMain(t, tt, "同步"); main.Disabled {
		t.Fatalf("有写入轨时「同步」应可点")
	}
	if fake.called("SetSyncScope") != 5 {
		t.Errorf("SetSyncScope=%d", fake.called("SetSyncScope"))
	}
	assertClean(t, tt)
}

// TestSyncScopeTogglesSerialized 开关快速连点：第二次翻转基于第一次的意图而不是尚未写回的
// 页面值，两次 SetSyncScope 串行（第一次在途时第二次不并发），后端最终两处都翻开。
func TestSyncScopeTogglesSerialized(t *testing.T) {
	fake := newFakeBackend()
	fake.clients = []appsvc.LibraryCard{{ForkID: "lazer"}, {ForkID: "delta"}}
	fake.scope = syncScope()
	fake.scope.Forks[1] = appsvc.ForkRole{ForkID: "delta"}
	fake.saveGate = make(chan struct{})
	tt, _ := newAppTester(t, fake)
	syncLoaded(t, tt, "lazer")

	clickRole(t, tt, ui.RoleSwitch, "delta 拉取")
	settle(t, tt, func() bool { return fake.called("SetSyncScope") == 1 }) // 第一次写卡在门上
	clickRole(t, tt, ui.RoleSwitch, "delta 写入")
	for i := 0; i < 50; i++ {
		tt.Frame() // 给并发写（若有）时间起步
	}
	if fake.called("SetSyncScope") != 1 || fake.overlapped {
		t.Fatalf("第一次写在途时不应并发第二次写：SetSyncScope=%d", fake.called("SetSyncScope"))
	}
	if checked(t, tt, "delta 拉取") || checked(t, tt, "delta 写入") {
		t.Fatalf("落盘前开关不应先动：%v", tt.Texts())
	}

	close(fake.saveGate)
	waitSwitch(t, tt, "delta 拉取", true)
	waitSwitch(t, tt, "delta 写入", true)
	settle(t, tt, func() bool { return fake.called("SetSyncScope") == 2 })
	fake.mu.Lock()
	delta := fake.scope.Forks[1]
	fake.mu.Unlock()
	if fake.overlapped {
		t.Fatal("两次 SetSyncScope 并发落盘")
	}
	if !delta.Source || !delta.Target {
		t.Fatalf("第二次写应带上第一次的改动：%+v", delta)
	}
	assertClean(t, tt)
}

// TestSyncMainDisabledPendingOnly 只有待指认（未识别）客户端：「同步」禁用（以已识别客户端数为
// 判据）；待指认行的文件夹名按 Windows 路径切段。
func TestSyncMainDisabledPendingOnly(t *testing.T) {
	fake := newFakeBackend()
	fake.scope = syncScope()
	tt, a := newAppTester(t, fake)
	syncLoaded(t, tt, "+")
	a.State.PendingClients.Set([]forks.LibraryRef{{RealmPath: `C:\osu\mylib`}})
	settle(t, tt, func() bool { return tt.HasExactText("mylib") })
	if tt.HasText(`C:\osu`) {
		t.Errorf("待指认行应只显示文件夹名：%v", tt.Texts())
	}
	if main := hubMain(t, tt, "同步"); !main.Disabled {
		t.Fatalf("只有待指认客户端时「同步」应禁用：%+v", main)
	}
	assertClean(t, tt)
}

func TestSyncBaseName(t *testing.T) {
	for in, want := range map[string]string{
		"/data/backups/delta.20261207T233000.000Z": "delta.20261207T233000.000Z",
		`C:\osu\lazer`:     "lazer",
		`\\srv\share\g0v0`: "g0v0",
		"plain":            "plain",
	} {
		if got := syncBaseName(in); got != want {
			t.Errorf("syncBaseName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSyncRunFlow(t *testing.T) {
	fake := newFakeBackend()
	fake.clients = []appsvc.LibraryCard{{ForkID: "lazer"}, {ForkID: "delta"}}
	fake.scope = syncScope()
	fake.preview = appsvc.RunPreview{
		RunID: "r1",
		Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 3, Breakdown: map[string]int{
			"beatmap_set|create": 2, "beatmap_set|update": 1, "score|skip": 4,
		}}},
		Skipped: []appsvc.RunSkippedFork{{ForkID: "lazer", Reason: "运行中"}},
		Pending: appsvc.PendingSummary{Conflicts: 2, Unsupported: 1},
	}
	fake.report = appsvc.RunReport{
		Forks: []appsvc.ForkRunReport{{ForkID: "delta", Deploy: &deploy.Report{
			Applied:       []deploy.ItemResult{{Action: deploy.ActionCreate}, {Action: deploy.ActionUpdate}, {Action: deploy.ActionCreate}},
			Skipped:       []hub.SkipStat{{Count: 4}},
			BackupPath:    "/backups/delta.20261208T031704.000Z",
			FailedBatches: []deploy.BatchFailure{{}},
		}}},
		Pending: appsvc.PendingSummary{Unsupported: 1},
	}
	tt, a := newAppTester(t, fake)
	st := a.State
	syncLoaded(t, tt, "lazer")
	if tt.HasExactText("+3") || tt.HasText("新增") {
		t.Fatalf("就绪前不该有摘要：%v", tt.Texts())
	}

	// 同步 → 拉取中…（禁用）+ ✕ 中断：后端在途时拦住，✕ → CancelRun，在途调用以错误返回 → 回空闲 + toast
	gate := make(chan struct{})
	fake.prepareGate = gate
	clickRole(t, tt, ui.RoleButton, "同步")
	if st.Run.Phase.Peek() != RunPreparing {
		t.Fatalf("phase=%v", st.Run.Phase.Peek())
	}
	hasExact(t, tt, "拉取中…", "取消")
	if main := hubMain(t, tt, "拉取中…"); !main.Disabled {
		t.Errorf("拉取中主按钮应禁用")
	}
	clickRole(t, tt, ui.RoleButton, "取消")
	if fake.called("CancelRun") != 1 || st.Run.Phase.Peek() != RunPreparing {
		t.Fatalf("✕ 应中断在途调用：CancelRun=%d phase=%v", fake.called("CancelRun"), st.Run.Phase.Peek())
	}
	close(gate)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunIdle && tt.HasExactText("run cancelled") })
	fake.mu.Lock()
	fake.cancelled = false // 假后端的取消标志是粘性的，下一轮前复位
	fake.mu.Unlock()
	// 再跑一轮 → 就绪：写入 N 项 + 「取消」放弃；摘要逐端 + 附注；delta 连线 +N 胶囊
	fake.prepareGate = make(chan struct{})
	clickRole(t, tt, ui.RoleButton, "同步")
	close(fake.prepareGate)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	hasExact(t, tt, "写入 3 项", "取消", "新增 2", "更新 1", "跳过 4", "待处理 2", "不支持 1", "运行中跳过 1", "+3")
	if tt.HasExactText("拉取中…") || countExact(tt, "取消") != 1 {
		t.Errorf("就绪态：%v", tt.Texts())
	}
	if main := hubMain(t, tt, "写入 3 项"); main.Disabled {
		t.Errorf("就绪有项时主按钮应可点")
	}
	// 写入 → 写入中…（禁用）+ ✕ → 完成：胶囊 ✓ 3，摘要收起，主按钮回「同步」
	fake.prepareGate = make(chan struct{})
	clickRole(t, tt, ui.RoleButton, "写入 3 项")
	if st.Run.Phase.Peek() != RunCommitting {
		t.Fatalf("phase=%v", st.Run.Phase.Peek())
	}
	hasExact(t, tt, "写入中…", "取消")
	close(fake.prepareGate)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunDone })
	if len(fake.committed) != 1 || fake.committed[0] != "r1" {
		t.Fatalf("committed=%v", fake.committed)
	}
	hasExact(t, tt, "✓ 3", "新增 2 · 更新 1 · 跳过 4")
	if tt.HasExactText("+3") || tt.HasExactText("新增 2") || tt.HasExactText("取消") {
		t.Errorf("完成态：%v", tt.Texts())
	}
	if !tt.HasText("同步完成：写入 3 项") {
		t.Errorf("完成态应弹出写入完成提示：%v", tt.Texts())
	}
	if main := hubMain(t, tt, "同步"); main.Disabled {
		t.Errorf("完成后「同步」应可点")
	}
	// 点胶囊 → 报告（错误 / 计数 / 备份 / 失败批 + 重续 / 不支持）；「重续」重跑一轮，胶囊与报告随之消失
	if err := tt.Click("✓ 3"); err != nil {
		t.Fatal(err)
	}
	hasExact(t, tt, "新增 2 · 更新 1 · 跳过 4", "备份 delta.20261208T031704.000Z", "1 批回滚", "重续", "不支持 1")
	// 「重续」重跑一轮（拦住在途调用看相位），胶囊与报告随之消失
	fake.prepareGate = make(chan struct{})
	if err := tt.Click("重续"); err != nil {
		t.Fatal(err)
	}
	if st.Run.Phase.Peek() != RunPreparing || fake.called("PrepareRun") != 3 {
		t.Fatalf("重续应重跑：phase=%v PrepareRun=%d", st.Run.Phase.Peek(), fake.called("PrepareRun"))
	}
	if tt.HasExactText("重续") || tt.HasExactText("✓ 3") {
		t.Errorf("重跑后报告应消失：%v", tt.Texts())
	}
	close(fake.prepareGate)
	// 「取消」放弃预览 → 空闲；再跑一轮 0 项 → 已是最新（禁用、无取消），约 2 秒回空闲
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	clickRole(t, tt, ui.RoleButton, "取消")
	if st.Run.Phase.Peek() != RunIdle || tt.HasExactText("写入 3 项") {
		t.Fatalf("取消后 phase=%v texts=%v", st.Run.Phase.Peek(), tt.Texts())
	}
	fake.preview = appsvc.RunPreview{RunID: "r2"}
	clickRole(t, tt, ui.RoleButton, "同步")
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	hasExact(t, tt, "已是最新")
	if main := hubMain(t, tt, "已是最新"); !main.Disabled {
		t.Errorf("已是最新应禁用")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "取消"); ok {
		t.Errorf("0 项时无「取消」：%v", tt.Texts())
	}
	tt.Advance(2100 * time.Millisecond)
	if st.Run.Phase.Peek() != RunIdle || tt.HasExactText("已是最新") {
		t.Fatalf("约 2 秒应回空闲：phase=%v texts=%v", st.Run.Phase.Peek(), tt.Texts())
	}
	assertClean(t, tt)
}

func TestSyncProgressIsolated(t *testing.T) {
	fake := newFakeBackend()
	fake.clients = []appsvc.LibraryCard{{ForkID: "lazer"}, {ForkID: "delta"}, {ForkID: "g0v0"}}
	fake.scope = syncScope()
	tt, a := newAppTester(t, fake)
	syncLoaded(t, tt, "lazer")
	st := a.State
	st.Run.Phase.Set(RunPreparing)
	tt.Frame()
	tt.Frame()
	before := tt.Stats()
	// 任意 goroutine 发事件 → Post 回主线程 → 只有 delta 的轨道记录进度
	fake.hub.Emit(appsvc.ProgressEvent{Stage: "project", ForkID: "delta", Current: 1, Total: 2})
	tt.Frame()
	tt.Frame()
	after := tt.Stats()
	lanes := st.Run.Lanes.Peek()
	if math.Abs(float64(lanes["delta"].Pull)-1.0/6) > 1e-5 || lanes["lazer"] != (LaneProgress{}) || lanes["g0v0"] != (LaneProgress{}) {
		t.Fatalf("lanes = %+v", lanes)
	}
	// 进度只重排 delta 那条连线：整页的测量 / 绘制有界（不是重建行或整页重画）
	measured, painted := after.Measured-before.Measured, after.Painted-before.Painted
	t.Logf("一次进度事件：bindings=%d measured=%d painted=%d", after.Bindings-before.Bindings, measured, painted)
	if measured > 40 || painted > 40 {
		t.Errorf("一次进度事件重排过多：measured=%d painted=%d", measured, painted)
	}
	// 写入方向：committing 记 write 段（0.6..0.8）
	st.Run.Phase.Set(RunCommitting)
	tt.Frame()
	fake.hub.Emit(appsvc.ProgressEvent{Stage: "write", ForkID: "delta", Current: 1, Total: 2})
	tt.Frame()
	tt.Frame()
	if w := st.Run.Lanes.Peek()["delta"].Write; math.Abs(float64(w)-0.7) > 1e-5 {
		t.Fatalf("write = %v", w)
	}
	assertClean(t, tt)
}

func TestSyncClientMenuAndPending(t *testing.T) {
	fake := newFakeBackend()
	fake.settings = appsvc.SettingsInfo{BackupsDir: "/backups"}
	fake.scope = syncScope()
	fake.clients = []appsvc.LibraryCard{{ForkID: "lazer"}, {ForkID: "delta"}}
	pick := &pickBackend{fakeBackend: fake, file: "/backups/delta.20261207T233000.000Z"}
	tt, a := newPickTester(t, pick, fake)
	st := a.State
	syncLoaded(t, tt, "lazer")
	label := T(LangZH, "client.restoreAt", FormatBackupTime(pick.file))

	// ⋯ → 还原…：文件对话框 → 选中后主体就地换成「还原 MM-DD HH:MM」+ [还原][✕]
	if err := tt.Click("⋯ delta"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("还原…"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return tt.HasExactText(label) && fake.called("PickFile") == 1 })
	hasExact(t, tt, "恢复")
	if countExact(tt, "0B") != 1 { // delta 的副行被确认替换，只剩 lazer 的
		t.Errorf("就地确认应替换主体：%v", tt.Texts())
	}
	// ✕ 回原态
	if err := tt.Click("✕"); err != nil {
		t.Fatal(err)
	}
	if tt.HasExactText(label) || countExact(tt, "0B") != 2 || fake.called("RestoreBackup") != 0 {
		t.Fatalf("✕ 后应回原态：%v", tt.Texts())
	}
	// 再选一次并确认 → RestoreBackup → 「已还原」→ 重载
	if err := tt.Click("⋯ delta"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("还原…"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return tt.HasExactText(label) })
	clickRole(t, tt, ui.RoleButton, "恢复")
	settle(t, tt, func() bool { return fake.called("RestoreBackup") == 1 && tt.HasExactText("已还原") })
	settle(t, tt, func() bool { return !tt.HasExactText(label) && countExact(tt, "0B") == 2 })

	// ⋯ → 移除：就地危险确认；✕ 取消；确认 → RemoveFork → 「已移除」→ 行消失
	if err := tt.Click("⋯ delta"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("移除"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return countExact(tt, "移除") == 2 }) // 标签 + 按钮
	if err := tt.Click("✕"); err != nil {
		t.Fatal(err)
	}
	if countExact(tt, "移除") != 0 || len(fake.removed) != 0 {
		t.Fatalf("✕ 后应回原态：%v", tt.Texts())
	}
	if err := tt.Click("⋯ delta"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("移除"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return countExact(tt, "移除") == 2 })
	fake.clients = fake.clients[:1] // 移除后重载不再列出 delta
	clickRole(t, tt, ui.RoleButton, "移除")
	settle(t, tt, func() bool {
		return len(fake.removed) == 1 && fake.removed[0] == "delta" && tt.HasExactText("已移除")
	})
	settle(t, tt, func() bool { return !tt.HasExactText("⋯ delta") && countExact(tt, "移除") == 0 })
	if fake.called("RemoveFork") != 1 {
		t.Errorf("RemoveFork=%d", fake.called("RemoveFork"))
	}

	// ＋ → 选择文件夹…：识别成功 → 「已注册 <端>」→ 重载
	pick.folder = "/picks/delta"
	fake.registered["/picks/delta"] = forks.LibraryRef{ForkID: "delta", RealmPath: "/picks/delta"}
	if err := tt.Click("+"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("选择文件夹…"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return fake.called("Register") == 1 && tt.HasExactText("已注册 delta") })
	// 未识别 → 待指认行（? 头像 + 文件夹名 + 五个指认色点）；点色点即指认 → 摘除 → 「已识别」
	pick.folder = "/picks/mylib"
	fake.registered["/picks/mylib"] = forks.LibraryRef{RealmPath: "/picks/mylib"}
	if err := tt.Click("+"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("选择文件夹…"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return len(st.PendingClients.Peek()) == 1 && tt.HasExactText("mylib") })
	// delta 客户端已移除：delta / ez2lazer / stable 各只剩指认色点的名字
	if countExact(tt, "delta") != 1 || countExact(tt, "ez2lazer") != 1 || countExact(tt, "stable") != 1 {
		t.Errorf("指认色点应可按端名定位：%v", tt.Texts())
	}
	if err := tt.Click("g0v0"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return len(st.PendingClients.Peek()) == 0 && tt.HasExactText("已识别") })
	if fake.assigned["/picks/mylib"] != "g0v0" || tt.HasExactText("mylib") {
		t.Fatalf("指认结果：assigned=%v texts=%v", fake.assigned, tt.Texts())
	}
	assertClean(t, tt)
}

func TestSyncInbox(t *testing.T) {
	fake := newFakeBackend()
	fake.scope = syncScope()
	fake.conflicts = []appsvc.ConflictRow{{
		Kind: "beatmap_set", ContentKey: "k1", Label: "Suna no Wakusei",
		Forks: []string{"lazer", "delta"}, BaselineFork: "delta",
	}}
	fake.library[hub.KindBeatmapSet] = []appsvc.LibraryItem{{
		Kind: hub.KindBeatmapSet, ContentKey: "k2", Summary: "Demo", State: "confirm",
		Forks: []appsvc.ForkCoverage{{ForkID: "g0v0", State: "confirm"}},
	}}
	fake.units["beatmap_set|k1"] = appsvc.ConflictDetail{Variants: []appsvc.ConflictVariant{
		{ForkID: "lazer", Has: true, Value: "2025.1"},
		{ForkID: "delta", Has: true, Value: "2025.2"},
		{ForkID: "g0v0"},
	}}
	tt, a := newAppTester(t, fake)
	st := a.State
	settle(t, tt, func() bool { return len(st.Inbox.Peek()) == 2 && tt.HasExactText("待处理 2") })
	hasExact(t, tt, "谱面集", "Suna no Wakusei", "Demo")
	if cb, ok := tt.AccessByRole(ui.RoleCheckBox, "Suna no Wakusei"); !ok || cb.Bounds.W > 40 {
		t.Fatalf("复选框不应渲染可见标题文本：ok=%v bounds=%+v", ok, cb.Bounds)
	}
	if fake.called("UnitConflict") != 0 {
		t.Fatalf("未展开不该取详情")
	}
	staged := func(kind hub.EntityKind, key string) (StagedEntry, bool) { return st.Staged.Get(kind, key) }

	// 点行展开冲突：首次才取详情；基准端卡排最前；末尾「保留差异」
	if err := tt.Click("谱面集 Suna no Wakusei"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return fake.called("UnitConflict") == 1 && tt.HasExactText("2025.2") })
	hasExact(t, tt, "2025.1", "保留差异", "lazer", "delta")
	if v1, v2 := mustFind(t, tt, "2025.1"), mustFind(t, tt, "2025.2"); !(v2.X < v1.X && v2.Y == v1.Y) {
		t.Errorf("基准端 delta 的卡应排最前：2025.2=%v 2025.1=%v", v2, v1)
	}
	// 点 lazer 卡 → 以 lazer 为准入暂存，行收起，复选框自动勾上
	if err := tt.Click("2025.1"); err != nil {
		t.Fatal(err)
	}
	if e, ok := staged(hub.KindBeatmapSet, "k1"); !ok || e.Action != StageWinner || e.Winner != "lazer" || e.Label != "Suna no Wakusei" {
		t.Fatalf("staged = %+v %v", e, ok)
	}
	if tt.HasExactText("2025.1") || !tt.Checked("Suna no Wakusei") {
		t.Errorf("拍板后应收起并勾选：%v", tt.Texts())
	}
	// 取消勾选 → 摘出暂存；不触发行展开
	clickRole(t, tt, ui.RoleCheckBox, "Suna no Wakusei")
	if _, ok := staged(hub.KindBeatmapSet, "k1"); ok || tt.Checked("Suna no Wakusei") || tt.HasExactText("2025.1") {
		t.Fatalf("取消勾选：%v ok=%v", tt.Texts(), ok)
	}
	// 勾选冲突行 → 默认以基准端（delta）为准入暂存
	clickRole(t, tt, ui.RoleCheckBox, "Suna no Wakusei")
	if e, ok := staged(hub.KindBeatmapSet, "k1"); !ok || e.Action != StageWinner || e.Winner != "delta" || !tt.Checked("Suna no Wakusei") {
		t.Fatalf("勾选冲突行应默认取基准端：%+v %v", e, ok)
	}
	// 再展开：详情已缓存（不重取）→ 「保留差异」
	if err := tt.Click("谱面集 Suna no Wakusei"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return tt.HasExactText("保留差异") })
	if err := tt.Click("保留差异"); err != nil {
		t.Fatal(err)
	}
	if e, ok := staged(hub.KindBeatmapSet, "k1"); !ok || e.Action != StageKeep || tt.HasExactText("保留差异") {
		t.Fatalf("保留差异：%+v %v %v", e, ok, tt.Texts())
	}
	if fake.called("UnitConflict") != 1 {
		t.Errorf("详情应只取一次：UnitConflict=%d", fake.called("UnitConflict"))
	}

	// 待确认行：单卡「更新为新版本」+ 虚线「不是同一谱面」；点卡即暂存并收起
	if err := tt.Click("谱面集 Demo"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return tt.HasExactText("更新为新版本") && tt.HasExactText("不是同一谱面") })
	if err := tt.Click("更新为新版本"); err != nil {
		t.Fatal(err)
	}
	if e, ok := staged(hub.KindBeatmapSet, "k2"); !ok || e.Action != StageSelect || tt.HasExactText("更新为新版本") {
		t.Fatalf("更新为新版本：%+v %v %v", e, ok, tt.Texts())
	}
	if err := tt.Click("谱面集 Demo"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return tt.HasExactText("不是同一谱面") })
	if err := tt.Click("不是同一谱面"); err != nil {
		t.Fatal(err)
	}
	if e, ok := staged(hub.KindBeatmapSet, "k2"); !ok || e.Action != StageReject {
		t.Fatalf("否决配对：%+v %v", e, ok)
	}
	if fake.called("UnitConflict") != 2 {
		t.Errorf("待确认行展开时应查一次取值卡详情：UnitConflict=%d", fake.called("UnitConflict"))
	}

	// 一键全选 / 取消全选：全选保留已手动覆盖的项（k2=reject），将其余项按默认基准入暂存；再点取消全选。
	st.Staged.Remove(hub.KindBeatmapSet, "k1")
	tt.Frame()
	if err := tt.Click("全选"); err != nil {
		t.Fatalf("点全选: %v", err)
	}
	if e1, ok := staged(hub.KindBeatmapSet, "k1"); !ok || e1.Action != StageWinner || e1.Winner != "delta" {
		t.Fatalf("全选后 k1 应按基准 delta 入暂存：%+v %v", e1, ok)
	}
	if e2, ok := staged(hub.KindBeatmapSet, "k2"); !ok || e2.Action != StageReject {
		t.Fatalf("全选应保留 k2 已手动选定的处置：%+v %v", e2, ok)
	}
	if err := tt.Click("取消全选"); err != nil {
		t.Fatalf("点取消全选: %v", err)
	}
	if st.Staged.Len() != 0 {
		t.Fatalf("取消全选后应清空收件箱暂存：%d", st.Staged.Len())
	}
	assertClean(t, tt)
}
