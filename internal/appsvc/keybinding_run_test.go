package appsvc

// 键位动作号跨端语义的端到端回归（2026-12-08 事故：lazer 的全局键位按编号
// 原样写进 g0v0，93 个全局动作挂到了相邻的功能上）。

import (
	"slices"
	"testing"

	"lzsync/internal/fixture"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
)

// TestRunKeyBindingGlobalActionOffset 键位同步在冲突清单、预演、写入、拍板
// 四条路径上都按「两端同值同名」放行：lazer 与 g0v0 的全局键位自动作号 12
// 起不是同一组动作（g0v0 的 GlobalAction 在值 12 处多一个成员，13 起整体
// 大 1），谁也不写谁；同值同名的部分（全局 0..11、规则集键位）照常同步。
// 夹具是事故的缩影：g0v0 的动作 13 = lazer 的动作 12（同一功能、同一个键）。
func TestRunKeyBindingGlobalActionOffset(t *testing.T) {
	global := func(id string, action int, combo string) fixture.SeedKeyBinding {
		return fixture.SeedKeyBinding{Guid: id, ActionInt: action, KeyCombination: combo}
	}
	lazerSeed := fixture.Seed{KeyBindings: []fixture.SeedKeyBinding{
		global("5eeeeeee-a001-0000-0000-000000000001", 11, "21"),  // 两端同值同名，lazer 独有 → 补到 g0v0
		global("5eeeeeee-a002-0000-0000-000000000002", 12, "19"),  // lazer ToggleGameplayMouseButtons / g0v0 TakeAndUploadScreeshot
		global("5eeeeeee-a003-0000-0000-000000000003", 13, "135"), // lazer Back / g0v0 ToggleGameplayMouseButtons
		{Guid: "5eeeeeee-a004-0000-0000-000000000004", RulesetName: "osu", ActionInt: 0, KeyCombination: "108"},
	}}
	g0v0Seed := fixture.Seed{KeyBindings: []fixture.SeedKeyBinding{
		global("5eeeeeee-b001-0000-0000-000000000001", 12, "99"),  // g0v0 的 TakeAndUploadScreeshot
		global("5eeeeeee-b002-0000-0000-000000000002", 13, "19"),  // g0v0 的 ToggleGameplayMouseButtons
		global("5eeeeeee-b003-0000-0000-000000000003", 14, "135"), // g0v0 的 Back
	}}
	b, h, _, _ := newRunBackendPair(t, guard.NewNoScanGuard(),
		fixture.ForkLazer, fixture.VersionLazer, lazerSeed,
		fixture.ForkG0v0, fixture.VersionG0v0, g0v0Seed)
	keys := func(fork string) []string {
		t.Helper()
		rows, err := h.DB().Query(`SELECT content_key FROM presence WHERE fork_id=? AND kind='key_binding'`, fork)
		if err != nil {
			t.Fatalf("读 %s 键位投影: %v", fork, err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var ck string
			if err := rows.Scan(&ck); err != nil {
				t.Fatalf("扫 %s 键位投影: %v", fork, err)
			}
			out = append(out, ck)
		}
		slices.Sort(out)
		return out
	}
	targetsOf := func(preview RunPreview) map[string]RunTargetPreview {
		t.Helper()
		out := map[string]RunTargetPreview{}
		for _, tp := range preview.Targets {
			out[tp.ForkID] = tp
		}
		return out
	}

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	targets := targetsOf(preview)
	// 可写的只有两端同值同名的两条补缺（全局 11、osu 动作 0），都补到 g0v0。
	for fork, want := range map[string]int{"lazer": 0, "g0v0": 2} {
		if got := targets[fork].Items; got != want {
			t.Errorf("%s 预演可写入 = %d（%v），期望 %d——编号错位的全局键位不得出项", fork, got, targets[fork].Breakdown, want)
		}
	}
	// 推不过去的单位无处可拍板：不进待处理（否则点不进去也消不掉），计不支持。
	// 共 3 个：两端各执一词的全局 12、13，与 g0v0 独有的全局 14。
	if c, u := preview.Pending.Conflicts, preview.Pending.Unsupported; c != 0 || u != 3 {
		t.Errorf("预演待处理 = 冲突 %d / 不支持 %d，期望 0 / 3", c, u)
	}
	// 错位的单位无端可拍板：不进冲突清单（否则一键处置会把它们写过去）。
	conflicts, err := b.Compare.ListConflicts()
	if err != nil {
		t.Fatalf("ListConflicts: %v", err)
	}
	for _, c := range conflicts {
		if c.Kind == string(hub.KindKeyBinding) {
			t.Errorf("编号错位的键位单位进了冲突清单：%+v", c)
		}
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	for _, fr := range report.Forks {
		if fr.Error != "" {
			t.Errorf("%s 执行出错: %s", fr.ForkID, fr.Error)
		}
		applied := 0
		if fr.Deploy != nil {
			applied = len(fr.Deploy.Applied)
		}
		if applied != targets[fr.ForkID].Items {
			t.Errorf("%s 实际写入 %d，预演 %d——预演与结果不一致", fr.ForkID, applied, targets[fr.ForkID].Items)
		}
	}
	osuName := "osu"
	wantLazer := []string{
		hub.KeyBindingContentKey(nil, nil, 11, "21"),
		hub.KeyBindingContentKey(nil, nil, 12, "19"),
		hub.KeyBindingContentKey(nil, nil, 13, "135"),
		hub.KeyBindingContentKey(&osuName, nil, 0, "108"),
	}
	wantG0v0 := []string{
		hub.KeyBindingContentKey(nil, nil, 11, "21"),
		hub.KeyBindingContentKey(nil, nil, 12, "99"),
		hub.KeyBindingContentKey(nil, nil, 13, "19"),
		hub.KeyBindingContentKey(nil, nil, 14, "135"),
		hub.KeyBindingContentKey(&osuName, nil, 0, "108"),
	}
	slices.Sort(wantLazer)
	slices.Sort(wantG0v0)
	if got := keys("lazer"); !slices.Equal(got, wantLazer) {
		t.Errorf("lazer 键位被改写：\n得到 %v\n期望 %v", got, wantLazer)
	}
	if got := keys("g0v0"); !slices.Equal(got, wantG0v0) {
		t.Errorf("g0v0 键位不符（错位的没拦住，或同名的没补上）：\n得到 %v\n期望 %v", got, wantG0v0)
	}

	// 拍板也写不过去：绕过冲突清单直接指定「以 lazer 为准」，同样不出项。
	preview, err = b.Sync.PrepareSelected([]Selection{{Kind: hub.KindKeyBinding,
		ContentKey: hub.KeyBindingContentKey(nil, nil, 12, "19"), Winner: "lazer"}})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	for fork, tp := range targetsOf(preview) {
		if tp.Items != 0 {
			t.Errorf("拍板后 %s 可写入 = %d（%v），期望 0", fork, tp.Items, tp.Breakdown)
		}
	}
	// 下一轮收敛：没有留下反复出现的可写入项。
	preview, err = b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("二次 PrepareRun: %v", err)
	}
	for fork, tp := range targetsOf(preview) {
		if tp.Items != 0 {
			t.Errorf("补齐后 %s 可写入 = %d（%v），期望 0", fork, tp.Items, tp.Breakdown)
		}
	}

	// 勾选轮（不指定胜者，以中枢值为准）：错位的全局 12 过不了闸门，预演
	// 复核把它记成跳过项，执行期只是原样汇总——完成报告的不支持数不得
	// 在预演的基础上再加一次。
	preview, err = b.Sync.PrepareSelected([]Selection{
		{Kind: hub.KindKeyBinding, ContentKey: hub.KeyBindingContentKey(nil, nil, 11, "21")},
		{Kind: hub.KindKeyBinding, ContentKey: hub.KeyBindingContentKey(nil, nil, 12, "19")},
	})
	if err != nil {
		t.Fatalf("PrepareSelected(不指定胜者): %v", err)
	}
	report, err = b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun(不指定胜者): %v", err)
	}
	if p, r := preview.Pending.Unsupported, report.Pending.Unsupported; p != 3 || r != p {
		t.Errorf("勾选轮不支持数：预演 %d / 完成 %d，期望同为 3（全局 12、13、14）", p, r)
	}
}

// TestRunKeyBindingSingleTargetNotPickable 只有 g0v0 一个目标端时，错位的全局
// 键位连冲突清单都不该进：以 lazer 为准写不进 g0v0，以 g0v0 为准它自己已经
// 持有——两张取值卡都是空操作，进了清单也无处下手。
func TestRunKeyBindingSingleTargetNotPickable(t *testing.T) {
	global := func(id string, action int, combo string) fixture.SeedKeyBinding {
		return fixture.SeedKeyBinding{Guid: id, ActionInt: action, KeyCombination: combo}
	}
	b, _, _, _ := newRunBackendPair(t, guard.NewNoScanGuard(),
		fixture.ForkLazer, fixture.VersionLazer,
		fixture.Seed{KeyBindings: []fixture.SeedKeyBinding{global("5eeeeeee-c001-0000-0000-000000000001", 12, "19")}},
		fixture.ForkG0v0, fixture.VersionG0v0,
		fixture.Seed{KeyBindings: []fixture.SeedKeyBinding{global("5eeeeeee-d001-0000-0000-000000000001", 12, "99")}})
	setForkRole(t, b, "lazer", true, false)
	setForkRole(t, b, "g0v0", false, true)

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if c, u := preview.Pending.Conflicts, preview.Pending.Unsupported; c != 0 || u != 1 {
		t.Errorf("待处理 = 冲突 %d / 不支持 %d，期望 0 / 1", c, u)
	}
	conflicts, err := b.Compare.ListConflicts()
	if err != nil {
		t.Fatalf("ListConflicts: %v", err)
	}
	for _, c := range conflicts {
		if c.Kind == string(hub.KindKeyBinding) {
			t.Errorf("无处下手的键位单位进了冲突清单：%+v", c)
		}
	}
	for _, winner := range []string{"lazer", "g0v0"} {
		p, err := b.Sync.PrepareSelected([]Selection{{Kind: hub.KindKeyBinding,
			ContentKey: hub.KeyBindingContentKey(nil, nil, 12, "19"), Winner: winner}})
		if err != nil {
			t.Fatalf("PrepareSelected(以 %s 为准): %v", winner, err)
		}
		for _, tp := range p.Targets {
			if tp.Items != 0 {
				t.Errorf("以 %s 为准后 %s 可写入 = %d（%v），期望 0", winner, tp.ForkID, tp.Items, tp.Breakdown)
			}
		}
	}
}
