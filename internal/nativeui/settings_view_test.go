package nativeui

// 设置页（settings_view.go）的 Tester 测试：基础行渲染、语言切换、基准端保存、
// 高级项改动即存、日志空态与刷新。每个 Tester 测试末尾断言 Untracked /
// StaticEffects 为空。

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
)

// newSettingsTester 打开设置页并等首屏取数（Settings / SyncScope / Advanced /
// Logs）渲染落地。只看调用计数不行：goroutine 侧调用先于 c.Post 回来。
func newSettingsTester(t *testing.T, fake *fakeBackend) (*ui.Tester, *App) {
	t.Helper()
	tt, a := newAppTester(t, fake)
	// 设置页比 720 高：放大窗口让高级行与日志都在可点范围内。
	tt.Resize(1080, 1420)
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("打开设置页: %v", err)
	}
	settle(t, tt, func() bool {
		return a.State.Route.Peek() == RouteSettings &&
			tt.HasExactText(fake.settings.DataDir) && tt.HasExactText("备份保留")
	})
	return tt, a
}

// callsNow 假后端至今记录的方法名（失败信息用）。
func callsNow(fake *fakeBackend) []string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return slices.Clone(fake.calls)
}

// advancedNow 假后端当前的 AdvancedSettings（最近一次 SetAdvanced 的落盘值）。
func advancedNow(fake *fakeBackend) appsvc.AdvancedSettings {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.advanced
}

// baselineNow 假后端当前的基准端。
func baselineNow(fake *fakeBackend) string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.baseline
}

// editText 聚焦标着 label 的单行输入，全选后替换为 text（空串 = 清空）。
func editText(t *testing.T, tt *ui.Tester, label, text string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("聚焦 %q: %v", label, err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	if text == "" {
		tt.Key(0, ui.KeyBackspace)
		return
	}
	tt.Type(text)
}

// fakeSettings 基础行的取数结果：三行存储路径、引擎、链接支持、守卫名单。
func fakeSettings() appsvc.SettingsInfo {
	return appsvc.SettingsInfo{
		Mode:             "real",
		DataDir:          "/data/lzsync",
		HubDBPath:        "/data/lzsync/hub.db",
		BackupsDir:       "/data/lzsync/backups",
		BackupsCount:     3,
		GuardNames:       []string{"osu!.exe", "osu!lazer.exe"},
		LinkSymlink:      true,
		LinkHardlink:     false,
		LinkNote:         "不可用时自动降级复制",
		NativeLibPath:    "/usr/lib/librealm.so",
		NativeLibVersion: "20.1.1",
		BaselineFork:     "lazer",
	}
}

// fakeScope 两端注册（lazer + delta），基准端下拉的候选。
func fakeScope() appsvc.SyncScope {
	return appsvc.SyncScope{Forks: []appsvc.ForkRole{{ForkID: "lazer"}, {ForkID: "delta"}}}
}

func TestSettingsInitialRender(t *testing.T) {
	fake := newFakeBackend()
	fake.settings = fakeSettings()
	fake.scope = fakeScope()
	tt, _ := newSettingsTester(t, fake)

	for _, want := range []string{
		"设置", "语言", "中文", "基准端", "lazer",
		"/data/lzsync", "/data/lzsync/hub.db", "/data/lzsync/backups", "3 个",
		"引擎", "正常", "链接支持", "符号链接 ✓", "硬链接 ✕", "游戏进程守卫",
		"osu!.exe", "osu!lazer.exe",
		"高级", "备份保留", "全部保留", "链接策略", "自动",
		"每批上限 · beatmap_set", "每批上限 · score", "每批上限 · skin", "每批上限 · collection",
		"补充进程名 · lazer", "补充进程名 · delta", "game.ini 键",
		"日志", "刷新", "暂无日志",
	} {
		if !tt.HasExactText(want) {
			t.Errorf("设置页缺 %q：%v", want, tt.Texts())
		}
	}
	assertClean(t, tt)
}

func TestSettingsLanguageSwitch(t *testing.T) {
	fake := newFakeBackend()
	fake.settings = fakeSettings()
	fake.scope = fakeScope()
	tt, a := newSettingsTester(t, fake)
	if !tt.HasExactText("数据目录") {
		t.Fatalf("首屏应为中文：%v", tt.Texts())
	}

	beforeSettings := fake.called("Settings")
	if err := tt.Click("中文"); err != nil {
		t.Fatalf("打开语言下拉: %v", err)
	}
	if err := tt.Click("English"); err != nil {
		t.Fatalf("选 English: %v", err)
	}
	if a.State.Lang.Peek() != LangEN {
		t.Fatalf("Lang = %v，应为 en", a.State.Lang.Peek())
	}
	// 语言切换整页重绘并重取（main.ts 的 lzsync:lang → paintPage）。
	settle(t, tt, func() bool {
		return fake.called("Settings") > beforeSettings && tt.HasExactText("Data directory")
	})

	for _, want := range []string{
		"Settings", "Language", "Baseline fork", "Data directory", "Hub database",
		"Engine", "Normal", "Link support", "Symlink ✓", "Game process guard",
		"Advanced", "Backups kept", "Keep all", "Link mode", "Auto",
		"Logs", "Refresh", "No log lines yet",
	} {
		if !tt.HasExactText(want) {
			t.Errorf("英文设置页缺 %q：%v", want, tt.Texts())
		}
	}
	if tt.HasExactText("数据目录") || tt.HasExactText("备份目录") {
		t.Errorf("切到英文后仍有中文行名：%v", tt.Texts())
	}
	assertClean(t, tt)
}

func TestSettingsBaseline(t *testing.T) {
	fake := newFakeBackend()
	fake.settings = fakeSettings()
	fake.scope = fakeScope()
	tt, a := newSettingsTester(t, fake)

	// 触发器显示当前基准端；打开后选 delta。
	beforeSettings := fake.called("Settings")
	if err := tt.Click("lazer"); err != nil {
		t.Fatalf("打开基准端下拉: %v", err)
	}
	if err := tt.Click("delta"); err != nil {
		t.Fatalf("选 delta: %v", err)
	}
	settle(t, tt, func() bool { return fake.called("SetBaseline") == 1 && a.State.Data.Peek() > 0 })

	if got := baselineNow(fake); got != "delta" {
		t.Errorf("SetBaseline 收到的基准端 = %q，应为 delta", got)
	}
	// Bump 触发重取：页面照常重建（假后端只记 baseline，不改进 SettingsInfo）。
	settle(t, tt, func() bool { return fake.called("Settings") > beforeSettings })
	if !tt.HasExactText("基准端") {
		t.Errorf("重取后基础行应仍在：%v", tt.Texts())
	}
	assertClean(t, tt)
}

func TestSettingsAdvancedEdits(t *testing.T) {
	fake := newFakeBackend()
	fake.settings = fakeSettings()
	fake.scope = fakeScope()
	fake.advanced = appsvc.AdvancedSettings{
		BackupKeep:      5,
		LinkMode:        "auto",
		BatchSizes:      map[string]int{"beatmap_set": 20},
		GuardExtra:      map[string][]string{"lazer": {"osu!custom.exe"}},
		IniKeysDisabled: []string{"ShowStoryboard"},
		IniKeys: []appsvc.IniKeyInfo{
			{Key: "Fullscreen"},
			{Key: "Skin"},
			{Key: "ShowStoryboard", Disabled: true},
			{Key: "RedKey", RedLight: true},
		},
	}
	tt, _ := newSettingsTester(t, fake)

	// 显示谓词（红灯 / 已关闭 / Skin / ShowStoryboard）：Fullscreen 不出现。
	for _, want := range []string{"Skin", "ShowStoryboard", "RedKey", "关闭 1 个", "5 份"} {
		if !tt.HasExactText(want) {
			t.Errorf("高级行缺 %q：%v", want, tt.Texts())
		}
	}
	if tt.HasExactText("Fullscreen") {
		t.Errorf("不该列出 Fullscreen：%v", tt.Texts())
	}

	// 备份保留：5 → 3
	editText(t, tt, "备份保留", "3")
	settle(t, tt, func() bool { return advancedNow(fake).BackupKeep == 3 })

	// 链接策略：自动 → 复制
	if err := tt.Click("链接策略"); err != nil {
		t.Fatalf("打开链接策略下拉: %v", err)
	}
	if err := tt.Click("复制"); err != nil {
		t.Fatalf("选复制: %v", err)
	}
	settle(t, tt, func() bool { return advancedNow(fake).LinkMode == "copy" })

	// 每批上限：beatmap_set 20 → 25；score 空 → 800 → 空（删除该键）
	editText(t, tt, "每批上限 · beatmap_set", "25")
	settle(t, tt, func() bool { return advancedNow(fake).BatchSizes["beatmap_set"] == 25 })
	editText(t, tt, "每批上限 · score", "800")
	settle(t, tt, func() bool { return advancedNow(fake).BatchSizes["score"] == 800 })
	editText(t, tt, "每批上限 · score", "")
	settle(t, tt, func() bool {
		_, ok := advancedNow(fake).BatchSizes["score"]
		return !ok
	})
	if got := advancedNow(fake).BatchSizes["beatmap_set"]; got != 25 {
		t.Errorf("早前的批次上限丢了：beatmap_set = %d", got)
	}

	// 补充进程名：trim 并过滤空串
	editText(t, tt, "补充进程名 · lazer", " osu!a.exe ,, osu!b.exe ")
	settle(t, tt, func() bool {
		return slices.Equal(advancedNow(fake).GuardExtra["lazer"], []string{"osu!a.exe", "osu!b.exe"})
	})

	// game.ini 键：Skin 打开 → 关闭（进 IniKeysDisabled），关闭数 +1
	if err := tt.Click("Skin"); err != nil {
		t.Fatalf("点 Skin 芯片: %v", err)
	}
	settle(t, tt, func() bool { return slices.Contains(advancedNow(fake).IniKeysDisabled, "Skin") })
	adv := advancedNow(fake)
	if !slices.Contains(adv.IniKeysDisabled, "ShowStoryboard") {
		t.Errorf("既有关闭项丢了：%v", adv.IniKeysDisabled)
	}
	if !tt.HasExactText("关闭 2 个") {
		t.Errorf("关闭数未跟新：%v", tt.Texts())
	}

	// 红灯键锁定：点了既不保存也不报错（禁用元素拿不到点击）
	before := len(callsNow(fake))
	_ = tt.Click("RedKey")
	tt.Frame()
	if after := len(callsNow(fake)); after != before {
		t.Errorf("红灯键被改动了：调用数 %d → %d（%v)", before, after, callsNow(fake))
	}
	if slices.Contains(advancedNow(fake).IniKeysDisabled, "RedKey") {
		t.Errorf("红灯键被写进关闭集：%v", advancedNow(fake).IniKeysDisabled)
	}
	assertClean(t, tt)
}

// TestSettingsAdvancedSavesSerialized 两个改动挨得很快：SetAdvanced 串行落盘，在途期间只留
// 最新一份（第二次写带上两次改动，不与第一次并发）；备份保留的单位标签跟随输入。
func TestSettingsAdvancedSavesSerialized(t *testing.T) {
	fake := newFakeBackend()
	fake.settings = fakeSettings()
	fake.scope = fakeScope()
	fake.advanced = appsvc.AdvancedSettings{BackupKeep: 5, LinkMode: "auto"}
	fake.saveGate = make(chan struct{})
	tt, _ := newSettingsTester(t, fake)

	editText(t, tt, "备份保留", "3")
	settle(t, tt, func() bool { return fake.called("SetAdvanced") == 1 }) // 第一次写卡在门上
	editText(t, tt, "每批上限 · beatmap_set", "25")
	for i := 0; i < 50; i++ {
		tt.Frame() // 给并发写（若有）时间起步
	}
	if fake.called("SetAdvanced") != 1 || fake.overlapped {
		t.Fatalf("第一次写在途时不应并发第二次写：SetAdvanced 调用 %d 次", fake.called("SetAdvanced"))
	}
	if !tt.HasExactText("3 份") || tt.HasExactText("5 份") {
		t.Errorf("备份保留标签未跟随输入：%v", tt.Texts())
	}

	close(fake.saveGate)
	settle(t, tt, func() bool {
		return fake.called("SetAdvanced") == 2 && advancedNow(fake).BatchSizes["beatmap_set"] == 25
	})
	if fake.overlapped {
		t.Fatal("两次 SetAdvanced 并发落盘")
	}
	if got := advancedNow(fake); got.BackupKeep != 3 || got.BatchSizes["beatmap_set"] != 25 {
		t.Errorf("第二次写应带上在途期间的改动：%+v", got)
	}
	assertClean(t, tt)
}

func TestSettingsLogs(t *testing.T) {
	fake := newFakeBackend()
	fake.settings = fakeSettings()
	fake.settings.LogFilePath = "/tmp/lzsync/logs/lzsync-20261208.log"
	fake.scope = fakeScope()
	tt, _ := newSettingsTester(t, fake)

	if !tt.HasExactText("暂无日志") {
		t.Fatalf("空日志应显示「暂无日志」：%v", tt.Texts())
	}

	// 最小窗口 720×480：日志区在折叠线之下，滚动页面才够到。
	tt.Resize(720, 480)
	tt.Scroll(ui.Point{X: 400, Y: 240}, 0, 800)

	if !tt.HasText("/tmp/lzsync/logs/lzsync-20261208.log") {
		t.Errorf("应展示日志文件路径：%v", tt.Texts())
	}

	// 调试日志开关：点击即经 SetAdvanced 持久化，且不覆盖已有高级设置
	wantKeep := fake.advanced.BackupKeep
	if err := tt.Click("调试日志"); err != nil {
		t.Fatalf("点调试日志开关: %v", err)
	}
	settle(t, tt, func() bool { return fake.called("SetAdvanced") == 1 })
	fake.mu.Lock()
	saved := fake.advanced
	fake.mu.Unlock()
	if !saved.DebugLog || saved.BackupKeep != wantKeep {
		t.Fatalf("调试日志开关保存异常：%+v", saved)
	}

	fake.mu.Lock()
	fake.logs = []string{"boot: hub opened", "collect: 3 forks"}
	fake.mu.Unlock()
	beforeLogs := fake.called("Logs")
	if err := tt.Click("刷新"); err != nil {
		t.Fatalf("点刷新: %v", err)
	}
	settle(t, tt, func() bool { return fake.called("Logs") > beforeLogs && tt.HasText("boot: hub opened") })

	if !tt.HasText("collect: 3 forks") {
		t.Errorf("刷新后缺日志行：%v", tt.Texts())
	}
	if tt.HasExactText("暂无日志") {
		t.Errorf("有日志时仍显示空态：%v", tt.Texts())
	}

	// 复制日志到剪贴板并弹反馈提示
	if err := tt.Click("复制"); err != nil {
		t.Fatalf("点复制: %v", err)
	}
	if got := tt.Clipboard(); got != "boot: hub opened\ncollect: 3 forks" {
		t.Errorf("剪贴板内容 = %q", got)
	}
	if !tt.HasText("日志已复制") {
		t.Errorf("复制后应弹提示：%v", tt.Texts())
	}
	assertClean(t, tt)
}
