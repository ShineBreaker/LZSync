package nativeui

// 资料库页（library_view.go）的 Tester 测试：四类行渲染、搜索 / 分段、
// 勾选与行内处置卡、封面异步加载、3,000 行虚拟化。
// 每个 ui.NewTester 测试末尾断言 Untracked / StaticEffects 为空。

import (
	"encoding/base64"
	"fmt"
	"image/color"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/hub"
)

// newLibraryTester 建只含资料库页的 Tester，并等到首轮 Library 取数完成。
func newLibraryTester(t *testing.T, fake *fakeBackend, kind hub.EntityKind) (*ui.Tester, *AppState) {
	t.Helper()
	a := New(fake, Options{})
	st := a.State
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(DarkTheme())
		LibraryView(st, kind)
	}, 960, 640)
	settle(t, tt, func() bool { return fake.called("Library") >= 1 })
	tt.Frame()
	tt.Frame()
	return tt, st
}

// accessDescriptions 无障碍树里每项的 (名称, 描述)。
func accessDescriptions(tt *ui.Tester) [][2]string {
	var out [][2]string
	for _, ai := range tt.AccessAll() {
		out = append(out, [2]string{ai.Name, ai.Description})
	}
	return out
}

func TestLibraryViewKinds(t *testing.T) {
	deletedAt := int64(1759400000000)
	cases := []struct {
		kind hub.EntityKind
		item appsvc.LibraryItem
	}{
		{hub.KindBeatmapSet, appsvc.LibraryItem{
			Kind: hub.KindBeatmapSet, ContentKey: "bs1",
			Summary: "Camellia - Exit This Earth's Atomosphere", IdentityKey: "online:1656406",
			Deleted: true, DeletedAt: deletedAt,
			Forks: []appsvc.ForkCoverage{
				{ForkID: "lazer", State: "has"},
				{ForkID: "delta", State: "incoming"},
				{ForkID: "g0v0", State: "conflict", Reason: "取值不同"},
				{ForkID: "stable", State: "none", Reason: "库不支持"},
			},
		}},
		{hub.KindCollection, appsvc.LibraryItem{
			Kind: hub.KindCollection, ContentKey: "col1", Summary: "becky. - 我的收藏",
			IdentityKey: "meta:col1",
			Forks:       []appsvc.ForkCoverage{{ForkID: "lazer", State: "has"}},
		}},
		{hub.KindSkin, appsvc.LibraryItem{
			Kind: hub.KindSkin, ContentKey: "skin1", Summary: "白猫 - Minimal Skin",
			Forks: []appsvc.ForkCoverage{{ForkID: "delta", State: "has"}},
		}},
		{hub.KindScore, appsvc.LibraryItem{
			Kind: hub.KindScore, ContentKey: "score1", Summary: "xi - Freedom Dive",
			IdentityKey: "online:99",
			Forks:       []appsvc.ForkCoverage{{ForkID: "g0v0", State: "incoming"}},
		}},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			fake := newFakeBackend()
			fake.library[tc.kind] = []appsvc.LibraryItem{tc.item}
			fake.baseline = "lazer"
			tt, _ := newLibraryTester(t, fake, tc.kind)

			title, sub := SplitSummary(tc.item.Summary)
			if !tt.HasText(title) {
				t.Errorf("缺标题 %q：%v", title, tt.Texts())
			}
			if sub != "" && !tt.HasText(sub) {
				t.Errorf("缺副标题 %q：%v", sub, tt.Texts())
			}
			if id := libOnlineID(tc.item.IdentityKey); id != "" && !tt.HasText("#"+id) {
				t.Errorf("缺在线编号 #%s：%v", id, tt.Texts())
			}
			if tc.item.Deleted && !tt.HasText("删除于 "+FormatDate(tc.item.DeletedAt)) {
				t.Errorf("缺删除日期：%v", tt.Texts())
			}

			// 覆盖点：工具提示 = 端名 + 状态词（冲突不附原因）。
			var descs []string
			for _, d := range accessDescriptions(tt) {
				if d[1] != "" {
					descs = append(descs, d[1])
				}
			}
			joined := strings.Join(descs, "\n")
			for _, fc := range tc.item.Forks {
				want := fc.ForkID + ": " + CoverageWord(LangZH, fc.State, fc.Reason, false)
				if !strings.Contains(joined, want) {
					t.Errorf("覆盖点缺 %q：%q", want, joined)
				}
				if fc.State == "conflict" && strings.Contains(joined, want+" · ") {
					t.Errorf("冲突端不应附原因：%q", joined)
				}
			}
			assertClean(t, tt)
		})
	}
}

func TestLibraryViewSearchAndSegments(t *testing.T) {
	fake := newFakeBackend()
	kind := hub.KindCollection
	fake.library[kind] = []appsvc.LibraryItem{
		{Kind: kind, ContentKey: "a", Summary: "Alpha Song"},
		{Kind: kind, ContentKey: "b", Summary: "beta tune"},
		{Kind: kind, ContentKey: "c", Summary: "Gamma", State: "conflict"},
		{Kind: kind, ContentKey: "d", Summary: "Delta", Deleted: true, DeletedAt: 1759400000000},
	}
	tt, st := newLibraryTester(t, fake, kind)

	// 三段齐全（全部 / 待处理 / 已删除），计数正确。
	for _, want := range []string{"全部 4", "待处理 1", "已删除 1"} {
		if !tt.HasText(want) {
			t.Fatalf("缺分段 %q：%v", want, tt.Texts())
		}
	}

	// 搜索：大小写不敏感的子串匹配。
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("点搜索框：%v", err)
	}
	tt.Type("ALPHA")
	tt.Frame()
	if !tt.HasText("Alpha Song") || tt.HasText("beta tune") {
		t.Fatalf("搜索过滤不对：%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape) // 清空搜索
	tt.Frame()
	if !tt.HasText("beta tune") {
		t.Fatalf("清空搜索后未还原：%v", tt.Texts())
	}

	// 待处理：只剩冲突 + 待确认。
	if err := tt.Click("待处理 1"); err != nil {
		t.Fatalf("点待处理：%v", err)
	}
	tt.Frame()
	if !tt.HasText("Gamma") || tt.HasText("Alpha Song") || tt.HasText("Delta") {
		t.Fatalf("待处理过滤不对：%v", tt.Texts())
	}

	// 已删除：只剩删除行。
	if err := tt.Click("已删除 1"); err != nil {
		t.Fatalf("点已删除：%v", err)
	}
	tt.Frame()
	if !tt.HasText("Delta") || tt.HasText("Gamma") || tt.HasText("Alpha Song") {
		t.Fatalf("已删除过滤不对：%v", tt.Texts())
	}

	// 重载后当前分段消失 → 干净回落到「全部」。
	fake.library[kind] = []appsvc.LibraryItem{
		{Kind: kind, ContentKey: "a", Summary: "Alpha Song"},
		{Kind: kind, ContentKey: "b", Summary: "beta tune"},
	}
	st.Bump()
	settle(t, tt, func() bool { return fake.called("Library") >= 2 })
	tt.Frame()
	tt.Frame()
	if tt.HasText("已删除") || tt.HasText("待处理") {
		t.Fatalf("零计数分段应消失：%v", tt.Texts())
	}
	if !tt.HasText("Alpha Song") || !tt.HasText("beta tune") {
		t.Fatalf("未回落到全部：%v", tt.Texts())
	}
	assertClean(t, tt)
}

func TestLibraryViewStagingAndDecisions(t *testing.T) {
	fake := newFakeBackend()
	kind := hub.KindBeatmapSet
	fake.baseline = "lazer"
	fake.library[kind] = []appsvc.LibraryItem{
		{Kind: kind, ContentKey: "conf", Summary: "Artist A - Conflicted", State: "conflict"},
		{Kind: kind, ContentKey: "conf2", Summary: "Artist B - ToConfirm", State: "confirm"},
		{Kind: kind, ContentKey: "del", Summary: "Artist C - Gone", Deleted: true, State: "ok", DeletedAt: 1759400000000},
	}
	fake.units[string(kind)+"|conf"] = appsvc.ConflictDetail{
		Kind: string(kind), ContentKey: "conf",
		Variants: []appsvc.ConflictVariant{
			{ForkID: "lazer", Has: true, Value: "v-lazer"},
			{ForkID: "delta", Has: true, Value: "v-delta"},
		},
	}
	tt, st := newLibraryTester(t, fake, kind)

	// 勾选框（无障碍名称「暂存 <摘要>」）：勾选入暂存（select），再点移出。
	box, ok := tt.AccessByRole(ui.RoleCheckBox, "暂存 Artist A - Conflicted")
	if !ok {
		t.Fatalf("找不到勾选框：%v", tt.AccessAll())
	}
	tt.ClickAt(ui.Point{X: box.Bounds.X + box.Bounds.W/2, Y: box.Bounds.Y + box.Bounds.H/2})
	if e, ok := st.Staged.Get(kind, "conf"); !ok || e.Action != StageSelect {
		t.Fatalf("勾选后暂存 = %+v, %v", e, ok)
	}
	box, _ = tt.AccessByRole(ui.RoleCheckBox, "暂存 Artist A - Conflicted")
	if !box.Checked {
		t.Errorf("暂存后勾选框应显示已勾选")
	}
	tt.ClickAt(ui.Point{X: box.Bounds.X + box.Bounds.W/2, Y: box.Bounds.Y + box.Bounds.H/2})
	if _, ok := st.Staged.Get(kind, "conf"); ok {
		t.Fatal("取消勾选后应移出暂存")
	}

	// 冲突行：展开 → 懒取 UnitConflict → 选端 → 收起。
	if err := tt.Click("Conflicted"); err != nil {
		t.Fatalf("点冲突行：%v", err)
	}
	settle(t, tt, func() bool { return fake.called("UnitConflict") >= 1 && tt.HasText("v-lazer") })
	if !tt.HasText("保留差异") {
		t.Fatalf("冲突卡缺「保留差异」：%v", tt.Texts())
	}
	if err := tt.Click("v-lazer"); err != nil {
		t.Fatalf("点取值卡：%v", err)
	}
	if e, ok := st.Staged.Get(kind, "conf"); !ok || e.Action != StageWinner || e.Winner != "lazer" {
		t.Fatalf("选端后暂存 = %+v, %v", e, ok)
	}
	if tt.HasText("保留差异") {
		t.Fatalf("选端后详情应收起：%v", tt.Texts())
	}

	// 再展开（详情已缓存）→ 保留差异。
	if err := tt.Click("Conflicted"); err != nil {
		t.Fatalf("再点冲突行：%v", err)
	}
	tt.Frame()
	if err := tt.Click("保留差异"); err != nil {
		t.Fatalf("点保留差异：%v", err)
	}
	if e, ok := st.Staged.Get(kind, "conf"); !ok || e.Action != StageKeep {
		t.Fatalf("保留差异后暂存 = %+v, %v", e, ok)
	}

	// 待确认：更新为新版本 / 不是同一谱面。
	if err := tt.Click("ToConfirm"); err != nil {
		t.Fatalf("点待确认行：%v", err)
	}
	tt.Frame()
	if !tt.HasText("更新为新版本") || !tt.HasText("不是同一谱面") {
		t.Fatalf("待确认卡不全：%v", tt.Texts())
	}
	if err := tt.Click("更新为新版本"); err != nil {
		t.Fatalf("点更新：%v", err)
	}
	if e, ok := st.Staged.Get(kind, "conf2"); !ok || e.Action != StageSelect {
		t.Fatalf("更新后暂存 = %+v, %v", e, ok)
	}
	if err := tt.Click("ToConfirm"); err != nil {
		t.Fatalf("再点待确认行：%v", err)
	}
	tt.Frame()
	if err := tt.Click("不是同一谱面"); err != nil {
		t.Fatalf("点否决：%v", err)
	}
	if e, ok := st.Staged.Get(kind, "conf2"); !ok || e.Action != StageReject {
		t.Fatalf("否决后暂存 = %+v, %v", e, ok)
	}

	// 已删除行：恢复。
	if err := tt.Click("Gone"); err != nil {
		t.Fatalf("点删除行：%v", err)
	}
	tt.Frame()
	if err := tt.Click("恢复"); err != nil {
		t.Fatalf("点恢复：%v", err)
	}
	if e, ok := st.Staged.Get(kind, "del"); !ok || e.Action != StageSelect {
		t.Fatalf("恢复后暂存 = %+v, %v", e, ok)
	}
	assertClean(t, tt)
}

func TestLibraryViewCover(t *testing.T) {
	fake := newFakeBackend()
	kind := hub.KindBeatmapSet
	fake.library[kind] = []appsvc.LibraryItem{
		{Kind: kind, ContentKey: "cov", Summary: "Artist - Good Cover"},
		{Kind: kind, ContentKey: "bad", Summary: "Artist - Broken Cover"},
	}
	png := testPNG(4, 4, color.RGBA{R: 255, A: 255})
	fake.covers["cov"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	fake.covers["bad"] = "data:image/png;base64,@@@@"

	tt, st := newLibraryTester(t, fake, kind)
	settle(t, tt, func() bool { return st.Cover.Get("cov") != nil })
	settle(t, tt, func() bool { return fake.called("CoverImage") >= 2 })
	tt.Frame()

	if st.Cover.Get("bad") != nil {
		t.Error("坏封面不应缓存位图")
	}
	if !tt.HasText("Good Cover") || !tt.HasText("Broken Cover") {
		t.Fatalf("封面行仍应显示标题：%v", tt.Texts())
	}
	assertClean(t, tt)
}

func TestLibraryViewVirtualization(t *testing.T) {
	fake := newFakeBackend()
	kind := hub.KindBeatmapSet
	items := make([]appsvc.LibraryItem, 3000)
	for i := range items {
		items[i] = appsvc.LibraryItem{
			Kind:       kind,
			ContentKey: fmt.Sprintf("k%04d", i),
			Summary:    fmt.Sprintf("Artist - Beatmap %04d", i),
		}
	}
	fake.library[kind] = items

	tt, _ := newLibraryTester(t, fake, kind)
	// 只构建可见行：第一屏有开头，没有结尾。
	if !tt.HasText("Beatmap 0000") {
		t.Fatalf("首屏缺第一行：%v", tt.Texts())
	}
	if tt.HasText("Beatmap 2999") {
		t.Fatalf("虚拟化失效：最后一行也被构建")
	}

	maxSeen := func() int {
		max := -1
		for _, x := range tt.Texts() {
			var i int
			if _, err := fmt.Sscanf(x, "Beatmap %04d", &i); err == nil && i > max {
				max = i
			}
		}
		return max
	}
	before := maxSeen()
	for range 10 {
		tt.Scroll(ui.Point{X: 400, Y: 320}, 0, 800)
	}
	if got := maxSeen(); got <= before {
		t.Fatalf("滚动后没有更靠后的行：before=%d now=%d", before, got)
	}

	// 搜索在 3,000 行里定位到末行。
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("点搜索框：%v", err)
	}
	tt.Type("2999")
	tt.Frame()
	if !tt.HasText("Beatmap 2999") || tt.HasText("Beatmap 0000") {
		t.Fatalf("大数据集搜索不对：%v", tt.Texts())
	}
	assertClean(t, tt)
}
