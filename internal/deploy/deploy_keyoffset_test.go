package deploy

// 键位动作号跨端语义对齐的复现与回归（2026-12-08 事故：g0v0 的全局键位被
// lazer 的键位按编号原样覆盖，93 个全局动作整体错位一格）。

import (
	"context"
	"strings"
	"testing"

	"lzsync/internal/fixture"
	"lzsync/internal/hub"
)

// TestDeployKeyBindingGlobalActionOffset lazer 的全局键位不得按编号原样
// 落进 g0v0。g0v0 的 GlobalAction 在值 12 处多一个成员（TakeAndUpload-
// Screeshot；官方把它放在末尾 120），13 起整体比官方大 1：lazer 的动作 12
// 与 g0v0 的动作 12 是两个不相干的功能。成员总数相同（121），按上界或
// 按成员数判定都会放行——事故形态即「lazer 动作 12 的键挂到了 g0v0 的
// 另一个功能上」。夹具摆事故前形态：g0v0 动作 12 = "99"（g0v0 独有位
// 置）、动作 13 = "19"（与 lazer 动作 12 同一功能、同一个键）。
func TestDeployKeyBindingGlobalActionOffset(t *testing.T) {
	lib := mustLib(t)
	ctx := context.Background()
	refG, err := fixture.Build(ctx, fixture.Spec{
		ForkID: fixture.ForkG0v0, SchemaVersion: fixture.VersionG0v0, DataDir: t.TempDir(),
		Seed: fixture.Seed{KeyBindings: []fixture.SeedKeyBinding{
			{Guid: "5eeeeeee-0001-0000-0000-000000000001", ActionInt: 12, KeyCombination: "99"},
			{Guid: "5eeeeeee-0002-0000-0000-000000000002", ActionInt: 13, KeyCombination: "19"},
		}},
	})
	if err != nil {
		t.Fatalf("fixture.Build(g0v0): %v", err)
	}
	h := openMemHub(t)
	applySettingsSnap(t, h, hub.Snapshot{ForkID: fixture.ForkLazer, CollectedAt: t0, KeyBindings: []hub.KeyBinding{
		{ID: "5eeeeeee-1001-0000-0000-000000000001", ActionInt: 12, KeyCombination: "19"},
	}})

	report := deploySettingsOnce(t, h, refG)

	ro, err := lib.OpenDynamicReadOnly(refG.RealmPath)
	if err != nil {
		t.Fatalf("开只读会话: %v", err)
	}
	defer ro.Close()
	combos := map[int][]string{}
	newSettingsReader(t, ro).eachKeyBinding(func(kb hub.KeyBinding) bool {
		combos[kb.ActionInt] = append(combos[kb.ActionInt], kb.KeyCombination)
		return true
	})
	if got := combos[12]; len(got) != 1 || got[0] != "99" {
		t.Errorf("lazer 的全局键位按编号写进了 g0v0：动作 12 的组合 = %v，期望仅 [99]"+
			"（lazer 的 12 与 g0v0 的 12 不是同一功能；report=%+v skipped=%+v）", got, report.Applied, report.Skipped)
	}
	if got := combos[13]; len(got) != 1 || got[0] != "19" {
		t.Errorf("g0v0 动作 13 的组合 = %v，期望保持 [19]", got)
	}
	// 不写也要如实计数：一条键位被拒，原因点明两端在该编号上不是同一动作。
	if len(report.Applied) != 0 {
		t.Errorf("Applied = %+v，期望 0", report.Applied)
	}
	if len(report.Skipped) != 1 || report.Skipped[0].Count != 1 || !strings.Contains(report.Skipped[0].Reason, "不是同一动作") {
		t.Errorf("Skipped = %+v，期望 1 条「不是同一动作」", report.Skipped)
	}
}
