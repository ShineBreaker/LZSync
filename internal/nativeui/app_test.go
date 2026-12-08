package nativeui

// 壳层（app.go）的 Tester 测试：路由、侧栏徽标 / 计数、暂存条、语言切换、进度订阅。
// 每个 ui.NewTester 测试末尾断言 Untracked / StaticEffects 为空。

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/hub"
)

// newAppTester 建带假后端的 App 与其 Tester（1080×720 与主窗口同尺寸），并等到首屏
// Effect 的收件箱 / 计数刷新落地。
func newAppTester(t *testing.T, fake *fakeBackend) (*ui.Tester, *App) {
	t.Helper()
	a := New(fake, Options{})
	tt := ui.NewTester(a.View, 1080, 720)
	settle(t, tt, func() bool { return fake.called("HubCounts") == 1 && len(a.State.Counts.Peek()) == len(fake.counts) })
	return tt, a
}

// countExact 窗口里整词等于 s 的文本 / 标签个数（页标题与同名导航项会重复）。
func countExact(tt *ui.Tester, s string) int {
	n := 0
	for _, x := range tt.Texts() {
		if x == s {
			n++
		}
	}
	return n
}

func TestAppShellNavigate(t *testing.T) {
	fake := newFakeBackend()
	tt, a := newAppTester(t, fake)
	st := a.State
	if st.Route.Peek() != RouteSync {
		t.Fatalf("首屏应为同步台，现为 %v", st.Route.Peek())
	}
	for _, s := range []string{"LZSync", "同步", "谱面集", "收藏", "皮肤", "成绩", "设置"} {
		if !tt.HasExactText(s) {
			t.Errorf("首屏缺 %q：%v", s, tt.Texts())
		}
	}
	// 首屏 Effect 各拉一次收件箱与计数
	if fake.called("Conflicts") != 1 || fake.called("Library") != 1 {
		t.Fatalf("首屏刷新：Conflicts=%d Library=%d", fake.called("Conflicts"), fake.called("Library"))
	}
	// 四个资料库路由：点导航切页，页标题与导航项同名 → 文本出现两次
	for _, tc := range []struct {
		nav   string
		route Route
	}{{"谱面集", RouteBeatmapSets}, {"收藏", RouteCollections}, {"皮肤", RouteSkins}, {"成绩", RouteScores}} {
		if countExact(tt, tc.nav) != 1 {
			t.Fatalf("切页前 %q 应只出现在侧栏：%v", tc.nav, tt.Texts())
		}
		if err := tt.Click(tc.nav); err != nil {
			t.Fatalf("点 %q: %v", tc.nav, err)
		}
		if st.Route.Peek() != tc.route || countExact(tt, tc.nav) != 2 {
			t.Fatalf("点 %q 后 route=%v texts=%v", tc.nav, st.Route.Peek(), tt.Texts())
		}
	}
	if err := tt.Click("设置"); err != nil {
		t.Fatal(err)
	}
	if st.Route.Peek() != RouteSettings || countExact(tt, "设置") != 2 {
		t.Fatalf("设置页 route=%v texts=%v", st.Route.Peek(), tt.Texts())
	}
	if err := tt.Click("同步"); err != nil {
		t.Fatal(err)
	}
	if st.Route.Peek() != RouteSync || countExact(tt, "同步") != 2 {
		t.Fatalf("回同步台 route=%v texts=%v", st.Route.Peek(), tt.Texts())
	}
	assertClean(t, tt)
}

func TestAppSidebarCounts(t *testing.T) {
	fake := newFakeBackend()
	fake.counts = map[string]int{"beatmap_set": 12, "collection": 3, "skin": 0, "score": 40}
	tt, a := newAppTester(t, fake)
	for _, s := range []string{"12", "3", "0", "40"} {
		if !tt.HasExactText(s) {
			t.Errorf("侧栏计数缺 %q：%v", s, tt.Texts())
		}
	}
	// 后端不再给某键 → 该计数消失
	fake.counts = map[string]int{"beatmap_set": 1}
	a.State.Bump()
	settle(t, tt, func() bool { return a.State.Counts.Peek()["beatmap_set"] == 1 })
	if tt.HasExactText("40") || tt.HasExactText("3") || !tt.HasExactText("1") {
		t.Fatalf("Bump 后计数未刷新：%v", tt.Texts())
	}
	assertClean(t, tt)
}

func TestAppSidebarInboxBadgeAndSpinner(t *testing.T) {
	fake := newFakeBackend()
	fake.conflicts = []appsvc.ConflictRow{
		{Kind: "beatmap_set", ContentKey: "k1", Forks: []string{"delta", "lazer"}},
		{Kind: "collection", ContentKey: "k2", Forks: []string{"g0v0"}},
	}
	tt, a := newAppTester(t, fake)
	st := a.State
	settle(t, tt, func() bool { return len(st.Inbox.Peek()) == 2 })
	if !tt.HasExactText("2") {
		t.Fatalf("收件箱徽标应显示 2：%v", tt.Texts())
	}
	// 拉取 / 写入中显示进度圈（Spinner 靠 After 定时重绘）、徽标让位
	st.Run.Phase.Set(RunPreparing)
	tt.Frame()
	tt.Frame()
	if tt.Timers() == 0 || tt.HasExactText("2") {
		t.Fatalf("preparing 应显示进度圈且无徽标：timers=%d texts=%v", tt.Timers(), tt.Texts())
	}
	st.Run.Phase.Set(RunIdle)
	tt.Frame()
	tt.Frame()
	if !tt.HasExactText("2") {
		t.Fatalf("回 idle 后徽标应回来：%v", tt.Texts())
	}
	// 收件箱清空 → 徽标消失
	fake.conflicts = nil
	st.Bump()
	settle(t, tt, func() bool { return len(st.Inbox.Peek()) == 0 })
	if tt.HasExactText("2") {
		t.Fatalf("收件箱空后不应有徽标：%v", tt.Texts())
	}
	assertClean(t, tt)
}

func TestAppStagedBar(t *testing.T) {
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{RunID: "r2", Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 1}}}
	a := New(fake, Options{})
	var c *ui.Context
	tt := ui.NewTester(func() { c = ui.Current(); a.View() }, 1080, 720)
	st := a.State
	if c == nil {
		t.Fatal("view 内取不到 Context")
	}
	settle(t, tt, func() bool { return fake.called("HubCounts") == 1 })
	if tt.HasText("已选") || tt.HasExactText("✕") {
		t.Fatalf("空暂存不应显示条：%v", tt.Texts())
	}

	// 暂存两项：计数 + 主按钮「同步」+ ✕；✕ 清空
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "a", Action: StageSelect})
	st.Staged.Put(StagedEntry{Kind: hub.KindCollection, ContentKey: "b", Action: StageKeep})
	tt.Frame()
	if !tt.HasExactText("已选 2") || countExact(tt, "同步") != 3 { // 侧栏 + 页标题 + 主按钮
		t.Fatalf("暂存条：%v", tt.Texts())
	}
	if err := tt.Click("✕"); err != nil {
		t.Fatalf("暂存条应可点（高 0 容器溢出可见）：%v", err)
	}
	if st.Staged.Len() != 0 || tt.HasText("已选") {
		t.Fatalf("✕ 后 staged=%d texts=%v", st.Staged.Len(), tt.Texts())
	}

	// 主按钮「同步」与侧栏「同步」同名：按 ✕ 左侧 gap 定位按钮中线点击 → 跑暂存轮
	st.Staged.Put(StagedEntry{Kind: hub.KindCollection, ContentKey: "b", Action: StageKeep})
	tt.Frame()
	x, ok := tt.Find("✕")
	if !ok {
		t.Fatal("找不到 ✕")
	}
	tt.ClickAt(ui.Point{X: x.X - 17, Y: x.Center().Y})
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunDone })
	if st.Run.DoneFlash.Peek() != 1 || len(fake.kept) != 1 {
		t.Fatalf("点主按钮后 flash=%d kept=%v", st.Run.DoneFlash.Peek(), fake.kept)
	}
	tt.Frame()
	if !tt.HasExactText("✓ 1") || tt.HasText("已选") {
		t.Fatalf("闪示态：%v", tt.Texts())
	}
	tt.Advance(1900 * time.Millisecond)
	if st.Run.Phase.Peek() != RunIdle || tt.HasText("✓") {
		t.Fatalf("闪示后应消失：phase=%v texts=%v", st.Run.Phase.Peek(), tt.Texts())
	}

	// 勾选轮：preparing 时「拉取中…」禁用；ready 时按钮变「写入 1 项」+ 目标摘要「delta +1」；
	// ready 时点 ✕ 仅取消预览、不清空暂存；再次起步确认写入完成。
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "a", Action: StageWinner, Winner: "delta"})
	st.Run.StartStaged(c, st)
	if !tt.HasExactText("拉取中…") {
		t.Fatalf("起步后：%v", tt.Texts())
	}
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	if !tt.HasExactText("写入 1 项") || !tt.HasExactText("delta +1") || tt.HasExactText("拉取中…") {
		t.Fatalf("ready 态：%v", tt.Texts())
	}
	if err := tt.Click("✕"); err != nil {
		t.Fatalf("ready 态点 ✕ 取消预览: %v", err)
	}
	if st.Run.Phase.Peek() != RunIdle || st.Staged.Len() != 1 {
		t.Fatalf("ready 态 ✕ 应仅取消预览不清空暂存：phase=%v staged=%d", st.Run.Phase.Peek(), st.Staged.Len())
	}
	st.Run.StartStaged(c, st)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	if err := tt.Click("写入 1 项"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunDone })
	if len(fake.committed) != 1 || fake.committed[0] != "r2" || st.Run.DoneFlash.Peek() != 1 { // 闪示本轮起步时的暂存项数（此时表里只剩这一条）
		t.Fatalf("committed=%v flash=%d", fake.committed, st.Run.DoneFlash.Peek())
	}
	tt.Advance(1900 * time.Millisecond)
	if st.Staged.Len() != 0 || st.Run.Phase.Peek() != RunIdle {
		t.Fatalf("完成后 staged=%d phase=%v", st.Staged.Len(), st.Run.Phase.Peek())
	}
	assertClean(t, tt)
}

func TestAppStagedBarLiveProgressAndCommitError(t *testing.T) {
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{RunID: "r-err", Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 1}}}
	fake.report = appsvc.RunReport{
		Forks: []appsvc.ForkRunReport{{ForkID: "delta", Target: true, Error: "磁盘已满"}},
	}
	a := New(fake, Options{})
	var c *ui.Context
	tt := ui.NewTester(func() { c = ui.Current(); a.View() }, 1080, 720)
	settle(t, tt, func() bool { return fake.called("HubCounts") == 1 })
	st := a.State

	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "a", Action: StageWinner, Winner: "lazer"})
	fake.prepareGate = make(chan struct{})
	st.Run.StartStaged(c, st)
	// 拉取中实时进度文字显示在暂存条内
	fake.hub.Emit(appsvc.ProgressEvent{Service: "run", Stage: "project", ForkID: "lazer", Current: 5, Total: 10, Message: "lazer · 只读投影：5/10"})
	settle(t, tt, func() bool { return tt.HasExactText("lazer · 只读投影：5/10") })
	close(fake.prepareGate)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })

	// 确认写入 → 后端报告单端出错：弹错误提示，不假报「✓ 1」，不清空暂存，保留 RunDone 供查看。
	if err := tt.Click("写入 1 项"); err != nil {
		t.Fatal(err)
	}
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunDone && tt.HasText("磁盘已满") })
	if st.Run.DoneFlash.Peek() != 0 || tt.HasExactText("✓ 1") {
		t.Fatalf("单端出错不应假报成功闪示：flash=%d texts=%v", st.Run.DoneFlash.Peek(), tt.Texts())
	}
	tt.Advance(2500 * time.Millisecond)
	if st.Staged.Len() != 1 || st.Run.Phase.Peek() != RunDone {
		t.Fatalf("单端出错应保留暂存与 RunDone 态：staged=%d phase=%v", st.Staged.Len(), st.Run.Phase.Peek())
	}
	assertClean(t, tt)
}

func TestAppStagedBarUptodate(t *testing.T) {
	// 勾选轮 0 项：「已是最新」成功色禁用，2 秒回 idle
	fake := newFakeBackend()
	a := New(fake, Options{})
	var c *ui.Context
	tt := ui.NewTester(func() { c = ui.Current(); a.View() }, 1080, 720)
	settle(t, tt, func() bool { return fake.called("HubCounts") == 1 })
	st := a.State
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "a", Action: StageSelect})
	tt.Frame()
	st.Run.StartStaged(c, st)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	if !tt.HasExactText("已是最新") || countExact(tt, "同步") != 1 { // 仅侧栏保留「同步」，中枢与暂存条均切为「已是最新」
		t.Fatalf("uptodate 态：%v", tt.Texts())
	}
	tt.Advance(2100 * time.Millisecond)
	if st.Run.Phase.Peek() != RunIdle || tt.HasExactText("已是最新") || countExact(tt, "同步") != 3 { // 侧栏 + 中枢主按钮 + 暂存条主按钮
		t.Fatalf("回 idle 后 phase=%v texts=%v", st.Run.Phase.Peek(), tt.Texts())
	}
	assertClean(t, tt)
}

func TestAppLanguageSwitch(t *testing.T) {
	fake := newFakeBackend()
	fake.counts = map[string]int{"beatmap_set": 1}
	en, a := newAppTester(t, fake)
	a.State.Lang.Set(LangEN)
	en.Frame()
	for _, s := range []string{"Sync", "Beatmap Sets", "Collections", "Skins", "Scores", "Settings", "1"} {
		if !en.HasExactText(s) {
			t.Errorf("英文界面缺 %q：%v", s, en.Texts())
		}
	}
	if en.HasExactText("同步") {
		t.Fatalf("切英文后仍有中文：%v", en.Texts())
	}
	a.State.Lang.Set(LangZH)
	en.Frame()
	if !en.HasExactText("同步") || !en.HasExactText("谱面集") {
		t.Fatalf("切回中文：%v", en.Texts())
	}
	assertClean(t, en)

	// Options.Lang 指定初始语言
	tt := ui.NewTester(New(newFakeBackend(), Options{Lang: LangEN}).View, 1080, 720)
	if !tt.HasExactText("Sync") || tt.HasExactText("同步") {
		t.Fatalf("Options.Lang 未生效：%v", tt.Texts())
	}
	assertClean(t, tt)
}

func TestAppProgressSubscription(t *testing.T) {
	fake := newFakeBackend()
	tt, a := newAppTester(t, fake)
	st := a.State
	if fake.called("OnProgress") != 1 {
		t.Fatalf("OnProgress 订阅 %d 次", fake.called("OnProgress"))
	}
	st.Run.Phase.Set(RunPreparing)
	tt.Frame()
	// 任意 goroutine 发事件 → Post 回主线程 → 轨道更新
	fake.hub.Emit(appsvc.ProgressEvent{Stage: "project", ForkID: "delta", Current: 1, Total: 2})
	tt.Frame()
	tt.Frame()
	lane := st.Run.Lanes.Peek()["delta"]
	if math.Abs(float64(lane.Pull)-1.0/6) > 1e-5 {
		t.Fatalf("lane = %+v", lane)
	}
	assertClean(t, tt)
}
