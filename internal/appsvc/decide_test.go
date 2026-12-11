package appsvc

// §0.3 三方判定引擎单测（纯函数面：decideUnit/buildUnits/assemblePlans
// 不触 realm——输入面全用内存 decideInput 构造）。覆盖：一端改动传播、
// 两端各改冲突、保护/异值、缺席非候选、收藏逐成员、键位集合删建、
// ini 逐键、谱面版本替换与弱键确认、tombstone 恢复组。

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"lzsync/internal/deploy"
	"lzsync/internal/hub"
)

// decideFixture 构造一份空输入面 + 内存 hub（summarizer 需要 store）。
func decideFixture(t *testing.T) *decideInput {
	t.Helper()
	in, _ := decideFixtureWithHub(t)
	return in
}

// decideFixtureWithHub 同 decideFixture，并暴露 hub store（需要灌 canonical
// 行的测试用）。
func decideFixtureWithHub(t *testing.T) (*decideInput, *hub.Store) {
	t.Helper()
	h, err := hub.Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatalf("hub.Open: %v", err)
	}
	t.Cleanup(func() { h.Close() })
	return &decideInput{
		hub:       h,
		presence:  map[string]map[hub.EntityKind]map[string]string{},
		baseline:  map[unitKey]map[string]string{},
		ini:       map[string]map[string]string{},
		live:      map[string]bool{},
		kinds:     map[hub.EntityKind]bool{},
		tombs:     map[string]map[hub.EntityKind]map[string]int64{},
		evidence:  map[string]bool{},
		hashIdent: map[string]string{},
		canon: &canonicalIndex{
			collections: map[string]string{},
			sets:        map[string]bool{},
			setOrigin:   map[string]string{},
			setRep:      map[string]string{},
			skins:       map[string]string{},
			scores:      map[string]string{},
			units:       map[unitKey][]unitVal{},
		},
		sum: newSummarizer(h),
	}, h
}

// unit 手工装一个判定单位（cur/base 逐端给值）。
func unit(kind, identity, member string, cur map[string]unitVal, base map[string]string) (unitKey, *unitRow) {
	return unitKey{kind, identity, member}, &unitRow{cur: cur, base: base}
}

func TestDecideUnitSingleForkChangePropagates(t *testing.T) {
	// 基线：A/B 都持 v0；A 改成 v1 → v*=v1，B 可写，A 已收敛。
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v0"}},
		map[string]string{"A": "v0", "B": "v0"})
	d := decideUnit(unitKey{"ruleset_setting", "k1", ""}, row, []string{"A", "B"}, []string{"A", "B"})
	if !d.decided || d.fp != "v1" || d.winner != "A" {
		t.Fatalf("判定 = %+v，期望决定值 v1 来源 A", d)
	}
	if !d.writable["B"] {
		t.Error("B 应可写（未改动）")
	}
	if d.conflict || len(d.protected) != 0 || len(d.divergent) != 0 {
		t.Errorf("不应有冲突/保护/异值: %+v", d)
	}
}

func TestDecideUnitTwoForksChangedConflict(t *testing.T) {
	// 基线 v0；A→v1、B→v2 → 候选多值冲突，两端都不动。
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v2"}},
		map[string]string{"A": "v0", "B": "v0"})
	d := decideUnit(unitKey{"ruleset_setting", "k1", ""}, row, []string{"A", "B"}, []string{"A", "B"})
	if !d.conflict || d.decided {
		t.Fatalf("应判冲突: %+v", d)
	}
}

func TestDecideUnitProtectedForkKeepsOwnChange(t *testing.T) {
	// 基线 v0；来源 A→v1，目标 B 自行改成 v2 → B 保护跳过 + 计冲突。
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v2"}},
		map[string]string{"A": "v0", "B": "v0"})
	// sources 只有 A（B 仅目标）：候选 = {v1}。
	d := decideUnit(unitKey{"ruleset_setting", "k1", ""}, row, []string{"A"}, []string{"B"})
	if !d.decided || d.fp != "v1" {
		t.Fatalf("判定 = %+v，期望决定值 v1", d)
	}
	if !d.protected["B"] {
		t.Error("B 自行改动应进保护集")
	}
	if d.writable["B"] {
		t.Error("B 不应可写")
	}
}

func TestDecideUnitNoBaselineDivergentValues(t *testing.T) {
	// 无同步史 + 两端异值 → 候选多值 = 冲突（§0.3 规则 5）。
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v2"}}, nil)
	d := decideUnit(unitKey{"ruleset_setting", "k1", ""}, row, []string{"A", "B"}, []string{"A", "B"})
	if !d.conflict {
		t.Fatalf("无基线双源异值应判冲突: %+v", d)
	}
}

func TestDecideUnitAbsentIsNotCandidate(t *testing.T) {
	// 基线 v0；A 删除（缺席）→ 缺席不是变更来源 → 无候选，两端不动。
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"B": {fp: "v0"}},
		map[string]string{"A": "v0", "B": "v0"})
	d := decideUnit(unitKey{"ruleset_setting", "k1", ""}, row, []string{"A", "B"}, []string{"A", "B"})
	if d.decided || d.conflict {
		t.Fatalf("删除不传播：应无候选: %+v", d)
	}
}

func TestDecideUnitNoBaselineFillMissing(t *testing.T) {
	// 无同步史：A 持 v1，B 缺席 → 唯一候选 v1，B 可补缺。
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}}, nil)
	d := decideUnit(unitKey{"ruleset_setting", "k1", ""}, row, []string{"A"}, []string{"B"})
	if !d.decided || d.provenance != "gap" || !d.writable["B"] {
		t.Fatalf("B 应可补缺: %+v", d)
	}
}

func TestDecideUnitBaselineAbsentTargetIsGap(t *testing.T) {
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}},
		map[string]string{"A": "v1", "B": hub.BaselineAbsent})
	d := decideUnitWithFallback(unitKey{"ruleset_setting", "k1", ""}, row,
		[]string{"A"}, []string{"B"}, nil)
	if !d.decided || d.provenance != "gap" || d.fp != "v1" || !d.writable["B"] {
		t.Fatalf("baseline-absent 目标应进入 gap 补齐: %+v", d)
	}
}

func TestDecideUnitSourceChangeTakesPrecedenceOverGap(t *testing.T) {
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v2"}, "B": {fp: hub.BaselineAbsent}},
		map[string]string{"A": "v1", "B": hub.BaselineAbsent})
	d := decideUnitWithFallback(unitKey{"ruleset_setting", "k1", ""}, row,
		[]string{"A"}, []string{"B"}, nil)
	if !d.decided || d.provenance != "change" || !d.writable["B"] {
		t.Fatalf("来源变化应优先于 gap: %+v", d)
	}
}

func TestDecideUnitGapPreservesAcceptedDifference(t *testing.T) {
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v2"}},
		map[string]string{"A": "v1", "B": "v2"})
	d := decideUnitWithFallback(unitKey{"ruleset_setting", "k1", ""}, row,
		[]string{"A"}, []string{"B"}, nil)
	if d.decided || d.conflict {
		t.Fatalf("无目标缺席且来源未变化时应保留差异: %+v", d)
	}

	_, row = unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v2"}},
		map[string]string{"A": "v1", "B": "v2"})
	row.cur["C"] = unitVal{fp: hub.BaselineAbsent}
	row.base["C"] = hub.BaselineAbsent
	d = decideUnitWithFallback(unitKey{"ruleset_setting", "k1", ""}, row,
		[]string{"A"}, []string{"B", "C"}, nil)
	if !d.decided || !d.protected["B"] || !d.writable["C"] {
		t.Fatalf("gap 补齐不得覆盖已接受差异: %+v", d)
	}
}

func TestDecideUnitCanonicalFallbackFillsGap(t *testing.T) {
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"B": {fp: hub.BaselineAbsent}},
		map[string]string{"B": hub.BaselineAbsent})
	d := decideUnitWithFallback(unitKey{"ruleset_setting", "k1", ""}, row,
		[]string{"A"}, []string{"B"}, []unitVal{{fp: "v1", payload: `{"Value":"v1"}`, source: "lazer"}})
	if !d.decided || d.provenance != "gap" || d.winner != "" || d.source != "lazer" || d.payload == "" || !d.writable["B"] {
		t.Fatalf("canonical fallback 应补齐空目标: %+v", d)
	}
}

func TestDecideUnitGapDoesNotResurrectDeletedTarget(t *testing.T) {
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}, "B": {fp: hub.BaselineAbsent}, "C": {fp: hub.BaselineAbsent}},
		map[string]string{"A": "v1", "B": "v1", "C": hub.BaselineAbsent})
	d := decideUnitWithFallback(unitKey{"ruleset_setting", "k1", ""}, row,
		[]string{"A"}, []string{"B", "C"}, nil)
	if !d.decided || d.writable["B"] || !d.protected["B"] || !d.writable["C"] {
		t.Fatalf("gap 补齐不得复活已删除目标: %+v", d)
	}
}

func TestDecideUnitTombstoneWithBaselineIsRestorePending(t *testing.T) {
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}},
		map[string]string{"A": "v1", "B": "v1"})
	tombs := map[string]map[hub.EntityKind]map[string]int64{
		"B": {hub.KindRulesetSetting: {"k1": 1}},
	}
	d := decideUnitWithTombs(unitKey{"ruleset_setting", "k1", ""}, row,
		[]string{"A"}, []string{"B"}, nil, tombs, nil)
	if !d.decided || d.provenance != "gap" || !d.writable["B"] {
		t.Fatalf("有基线且命中 tombstone 的缺席目标应进入恢复候选: %+v", d)
	}
}

func TestAssembleChangedSourceStillReportsTargetTombstone(t *testing.T) {
	in := decideFixture(t)
	in.kinds[hub.KindRulesetSetting] = true
	in.sources = []string{"A"}
	in.targets = []string{"B"}
	in.live = map[string]bool{"B": true}
	in.tombs["B"] = map[hub.EntityKind]map[string]int64{
		hub.KindRulesetSetting: {"k1": 1},
	}
	uk, row := unit(string(hub.KindRulesetSetting), "k1", "",
		map[string]unitVal{
			"A": {fp: "v2", payload: `{"RulesetName":"osu","Variant":0,"Key":"k1","Value":"v2"}`},
		},
		map[string]string{"A": "v1", "B": "v1"})
	decs := map[unitKey]*unitDecision{
		uk: decideUnitWithTombs(uk, row, in.sources, in.targets, nil, in.tombs, nil),
	}
	out := assemblePlans(in, map[unitKey]*unitRow{uk: row}, decs)
	if len(out.plans["B"]) != 0 || out.pending.Restore != 1 {
		t.Fatalf("来源变化不能绕过目标 tombstone: plans=%+v pending=%+v", out.plans["B"], out.pending)
	}
}

func TestDecideUnitGapMarksNewDivergentValue(t *testing.T) {
	_, row := unit("ruleset_setting", "k1", "",
		map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v2"}, "C": {fp: hub.BaselineAbsent}},
		map[string]string{"A": "v1", "C": hub.BaselineAbsent})
	d := decideUnitWithFallback(unitKey{"ruleset_setting", "k1", ""}, row,
		[]string{"A"}, []string{"B", "C"}, nil)
	if !d.decided || !d.divergent["B"] || d.protected["B"] {
		t.Fatalf("gap 中无基线异值应标记 divergent: %+v", d)
	}
}

func TestDecideUnitSettingAppearingFromBaselineAbsentConflictsNotOverwrites(t *testing.T) {
	// 新接入配置文件的端（如 ez2lazer / stable）此前基线为 BaselineAbsent，
	// 首次带自有设置值出现且与既有端不同 → 必须判冲突、绝不静默覆盖既有端。
	_, row := unit(hub.BaselineKindGameIni, "ShowFpsDisplay", "",
		map[string]unitVal{"lazer": {fp: "True"}, "ez2lazer": {fp: "False"}},
		map[string]string{"lazer": "True", "ez2lazer": hub.BaselineAbsent})
	d := decideUnitWithFallback(unitKey{hub.BaselineKindGameIni, "ShowFpsDisplay", ""}, row,
		[]string{"ez2lazer", "lazer"}, []string{"ez2lazer", "lazer"}, nil)
	if !d.conflict || d.decided || d.writable["lazer"] {
		t.Fatalf("首次出现的设置异值应判冲突而不覆盖 lazer: %+v", d)
	}
}

func TestAssembleCollectionPerMember(t *testing.T) {
	// 基线：A/B 都持成员 {m1}；A 加了 m2 → B 应得含 m2 的 update，
	// PayloadJSON 携带应有成员集 {m1,m2}。
	in := decideFixture(t)
	in.kinds[hub.KindCollection] = true
	in.sources = []string{"A"}
	in.targets = []string{"A", "B"}
	in.live = map[string]bool{"A": true, "B": true}
	in.canon.collections["夹"] = `{"ID":"id-1","Name":"夹","BeatmapMD5Hashes":["m1","m2"],"LastModified":"2024-01-01T00:00:00Z"}`

	units := map[unitKey]*unitRow{}
	units[unitKey{string(hub.KindCollection), "夹", ""}] = &unitRow{
		cur:  map[string]unitVal{"A": {fp: "held"}, "B": {fp: "held"}},
		base: map[string]string{"A": "held", "B": "held"},
	}
	units[unitKey{string(hub.KindCollection), "夹", "m1"}] = &unitRow{
		cur:  map[string]unitVal{"A": {fp: "1"}, "B": {fp: "1"}},
		base: map[string]string{"A": "1", "B": "1"},
	}
	units[unitKey{string(hub.KindCollection), "夹", "m2"}] = &unitRow{
		cur:  map[string]unitVal{"A": {fp: "1"}},
		base: map[string]string{"A": "0", "B": "0"}, // 上轮两端都无 m2
	}
	decs := decideAll(units, in.sources, in.targets)
	out := assemblePlans(in, units, decs)

	if out.pending.Conflicts != 0 {
		t.Fatalf("不应有冲突: %+v", out.pending)
	}
	items := out.plans["B"]
	if len(items) != 1 || items[0].Action != deploy.ActionUpdate {
		t.Fatalf("B 计划 = %+v，期望 1 条 update", items)
	}
	var c hub.Collection
	if err := jsonUnmarshal(items[0].PayloadJSON, &c); err != nil {
		t.Fatalf("载荷解码: %v", err)
	}
	if len(c.BeatmapMD5Hashes) != 2 {
		t.Errorf("应有成员集 = %v，期望 {m1,m2}", c.BeatmapMD5Hashes)
	}
	if len(out.plans["A"]) != 0 {
		t.Errorf("A 不应有计划项: %+v", out.plans["A"])
	}
}

// TestAssembleCollectionMemberDeletePropagates B6/B3：成员增删是取值变化——
// 来源端删成员（基线有、现值缺席）应传播：目标端未改动时出整夹 update，
// 决定成员集去掉该成员（与加成员同径）；目标端自行改动时受保护不出项。
func TestAssembleCollectionMemberDeletePropagates(t *testing.T) {
	in := decideFixture(t)
	in.kinds[hub.KindCollection] = true
	in.sources = []string{"A"}
	in.targets = []string{"A", "B"}
	in.live = map[string]bool{"A": true, "B": true}
	in.canon.collections["夹"] = `{"ID":"id-1","Name":"夹","BeatmapMD5Hashes":["m1"],"LastModified":"2024-01-01T00:00:00Z"}`

	units := map[unitKey]*unitRow{}
	units[unitKey{string(hub.KindCollection), "夹", ""}] = &unitRow{
		cur:  map[string]unitVal{"A": {fp: "held"}, "B": {fp: "held"}},
		base: map[string]string{"A": "held", "B": "held"},
	}
	units[unitKey{string(hub.KindCollection), "夹", "m1"}] = &unitRow{
		cur:  map[string]unitVal{"A": {fp: "0"}, "B": {fp: "1"}}, // A 已删 m1
		base: map[string]string{"A": "1", "B": "1"},
	}
	decs := decideAll(units, in.sources, in.targets)
	out := assemblePlans(in, units, decs)
	if out.pending.Conflicts != 0 {
		t.Fatalf("不应有冲突: %+v", out.pending)
	}
	items := out.plans["B"]
	if len(items) != 1 || items[0].Action != deploy.ActionUpdate {
		t.Fatalf("B 计划 = %+v，期望 1 条 update（移出 m1）", items)
	}
	var c hub.Collection
	if err := jsonUnmarshal(items[0].PayloadJSON, &c); err != nil {
		t.Fatalf("载荷解码: %v", err)
	}
	if len(c.BeatmapMD5Hashes) != 0 {
		t.Errorf("决定成员集 = %v，期望空集（m1 已传播删除）", c.BeatmapMD5Hashes)
	}
	if len(out.plans["A"]) != 0 {
		t.Errorf("A 不应有计划项: %+v", out.plans["A"])
	}
}

func TestAssembleKeyBindingSetCreateDelete(t *testing.T) {
	// 三端：基线 lazer/delta={c1}、g0v0={c1,c3}；lazer 改成 {c1,c2}
	//（唯一变更来源）→ 决定集 {c1,c2}。delta 未变 → 只补 create c2；
	// g0v0 未变但持多余 c3 → create c2 + delete c3（集合值同步）。
	//（交集预检要求注册 fork——用真实 ForkID。）
	in := decideFixture(t)
	in.kinds[hub.KindKeyBinding] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "delta", "g0v0"}
	in.live = map[string]bool{"lazer": true, "delta": true, "g0v0": true}

	rn := "osu"
	variant := 0
	kbPayload := `{"ID":"g","RulesetName":"osu","Variant":0,"ActionInt":1,"KeyCombination":"c1"}`
	ik := hub.KeyBindingIdentityKey(&rn, &variant, 1)
	units := map[unitKey]*unitRow{
		{string(hub.KindKeyBinding), ik, ""}: {
			cur: map[string]unitVal{
				"lazer": {fp: `["c1","c2"]`, payload: kbPayload},
				"delta": {fp: `["c1"]`, payload: kbPayload},
				"g0v0":  {fp: `["c1","c3"]`, payload: kbPayload},
			},
			base: map[string]string{"lazer": `["c1"]`, "delta": `["c1"]`, "g0v0": `["c1","c3"]`},
		},
	}
	decs := decideAll(units, in.sources, in.targets)
	out := assemblePlans(in, units, decs)
	if out.pending.Conflicts != 0 {
		t.Fatalf("不应有冲突: %+v", out.pending)
	}

	assertCreatesDeletes := func(fork string, wantCreate, wantDelete int) {
		t.Helper()
		var creates, deletes int
		for _, it := range out.plans[fork] {
			switch it.Action {
			case deploy.ActionCreate:
				creates++
				if it.PayloadJSON == "" {
					t.Errorf("%s create 项缺决定值载荷", fork)
				}
			case deploy.ActionDelete:
				deletes++
			}
		}
		if creates != wantCreate || deletes != wantDelete {
			t.Errorf("%s 计划 = %+v，期望 create×%d + delete×%d",
				fork, out.plans[fork], wantCreate, wantDelete)
		}
	}
	assertCreatesDeletes("delta", 1, 0)
	assertCreatesDeletes("g0v0", 1, 1)
}

func TestAssembleKeyBindingTombstoneBlocksGapCreate(t *testing.T) {
	in := decideFixture(t)
	in.kinds[hub.KindKeyBinding] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"delta"}
	in.live = map[string]bool{"delta": true}
	ruleset := "osu"
	variant := 0
	identity := hub.KeyBindingIdentityKey(&ruleset, &variant, 1)
	payload := `{"ID":"g","RulesetName":"osu","Variant":0,"ActionInt":1,"KeyCombination":"c2"}`
	units := map[unitKey]*unitRow{
		{string(hub.KindKeyBinding), identity, ""}: {
			cur:  map[string]unitVal{"lazer": {fp: encodeSetFP([]string{"c2"}), payload: payload}},
			base: map[string]string{"lazer": encodeSetFP([]string{"c1"})},
		},
	}
	in.tombs["delta"] = map[hub.EntityKind]map[string]int64{
		hub.KindKeyBinding: {hub.KeyBindingContentKey(&ruleset, &variant, 1, "c2"): 1},
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	if len(out.plans["delta"]) != 0 || out.pending.Restore != 1 {
		t.Fatalf("键位 tombstone 应阻止自动补齐并进入恢复组: plans=%+v pending=%+v", out.plans["delta"], out.pending)
	}
}

func TestAssembleKeyBindingTombstoneWithBaselineRemainsRestorePending(t *testing.T) {
	in := decideFixture(t)
	in.kinds[hub.KindKeyBinding] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"delta"}
	in.live = map[string]bool{"delta": true}
	ruleset := "osu"
	variant := 0
	identity := hub.KeyBindingIdentityKey(&ruleset, &variant, 1)
	payload := `{"ID":"g","RulesetName":"osu","Variant":0,"ActionInt":1,"KeyCombination":"c2"}`
	uk, row := unit(string(hub.KindKeyBinding), identity, "",
		map[string]unitVal{"lazer": {fp: encodeSetFP([]string{"c2"}), payload: payload}},
		map[string]string{"lazer": encodeSetFP([]string{"c1"}), "delta": encodeSetFP([]string{"c1"})})
	in.tombs["delta"] = map[hub.EntityKind]map[string]int64{
		hub.KindKeyBinding: {hub.KeyBindingContentKey(&ruleset, &variant, 1, "c2"): 1},
	}
	dec := decideUnitWithTombs(uk, row, in.sources, in.targets, nil, in.tombs, nil)
	if !dec.decided || !dec.writable["delta"] || dec.protected["delta"] {
		t.Fatalf("键位整组缺席且命中 tombstone 应允许进入恢复判定: %+v", dec)
	}
	out := assemblePlans(in, map[unitKey]*unitRow{uk: row}, map[unitKey]*unitDecision{uk: dec})
	if len(out.plans["delta"]) != 0 || out.pending.Restore != 1 {
		t.Fatalf("键位来源变化命中 tombstone 应进入恢复组: plans=%+v pending=%+v", out.plans["delta"], out.pending)
	}
}

func TestAssembleKeyBindingGapTombstoneWithBaselineRemainsRestorePending(t *testing.T) {
	in := decideFixture(t)
	in.kinds[hub.KindKeyBinding] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"delta"}
	in.live = map[string]bool{"delta": true}
	ruleset := "osu"
	variant := 0
	identity := hub.KeyBindingIdentityKey(&ruleset, &variant, 1)
	payload := `{"ID":"g","RulesetName":"osu","Variant":0,"ActionInt":1,"KeyCombination":"c1"}`
	uk, row := unit(string(hub.KindKeyBinding), identity, "",
		map[string]unitVal{"lazer": {fp: encodeSetFP([]string{"c1"}), payload: payload}},
		map[string]string{"lazer": encodeSetFP([]string{"c1"}), "delta": encodeSetFP([]string{"c1"})})
	in.tombs["delta"] = map[hub.EntityKind]map[string]int64{
		hub.KindKeyBinding: {hub.KeyBindingContentKey(&ruleset, &variant, 1, "c1"): 1},
	}
	dec := decideUnitWithTombs(uk, row, in.sources, in.targets, nil, in.tombs, nil)
	if !dec.decided || dec.provenance != "gap" || !dec.writable["delta"] {
		t.Fatalf("来源未变化的键位 gap 命中 tombstone 应进入恢复判定: %+v", dec)
	}
	out := assemblePlans(in, map[unitKey]*unitRow{uk: row}, map[unitKey]*unitDecision{uk: dec})
	if len(out.plans["delta"]) != 0 || out.pending.Restore != 1 {
		t.Fatalf("键位 gap 命中 tombstone 应进入恢复组: plans=%+v pending=%+v", out.plans["delta"], out.pending)
	}
}

func TestAssembleGameIniPerKey(t *testing.T) {
	// 逐键判定：k1 只有 A 改了 → B 补缺；k2 两端异值无基线 → 冲突不写。
	in := decideFixture(t)
	in.gameIni = true
	in.sources = []string{"A"}
	in.targets = []string{"A", "B"}
	in.live = map[string]bool{"A": true, "B": true}
	in.ini = map[string]map[string]string{
		"A": {"k1": "v1", "k2": "x"},
		"B": {"k2": "y"}, // k1 在 B 缺席 → 可补缺
	}
	units, _ := buildUnits(in)
	decs := decideAll(units, in.sources, in.targets)
	out := assemblePlans(in, units, decs)

	iv, ok := out.ini["B"]["k1"]
	if !ok || iv.Value != "v1" || iv.SourceFork != "A" {
		t.Fatalf("B 的 k1 决定值 = %+v(ok=%v)，期望 {v1,A}", iv, ok)
	}
	if _, ok := out.ini["B"]["k2"]; ok {
		t.Errorf("k2 冲突不应写: %+v", out.ini["B"])
	}
	if out.pending.Conflicts < 1 {
		t.Errorf("k2 应计冲突: %+v", out.pending)
	}
}

func TestAssembleBeatmapVersionReplace(t *testing.T) {
	// 基线：两端都持 v1；A 换成 v2 → B 得 version-replace（旧键 v1）。
	in := decideFixture(t)
	in.kinds[hub.KindBeatmapSet] = true
	in.sources = []string{"A"}
	in.targets = []string{"A", "B"}
	in.live = map[string]bool{"A": true, "B": true}
	in.evidence["online:42"] = true
	in.canon.sets["h2"] = true

	uk := unitKey{string(hub.KindBeatmapSet), "online:42", ""}
	units := map[unitKey]*unitRow{
		uk: {
			cur:  map[string]unitVal{"A": {fp: `["h2"]`}, "B": {fp: `["h1"]`}},
			base: map[string]string{"A": `["h1"]`, "B": `["h1"]`},
		},
	}
	decs := decideAll(units, in.sources, in.targets)
	out := assemblePlans(in, units, decs)
	items := out.plans["B"]
	if len(items) != 1 || items[0].Action != deploy.ActionVersionReplace ||
		items[0].ContentKey != "h2" || items[0].OldContentKey != "h1" ||
		items[0].SourceFork != "A" {
		t.Fatalf("B 计划 = %+v，期望 version-replace h1→h2 来源 A", items)
	}
}

func TestAssembleBeatmapWeakIdentityNeedsConfirm(t *testing.T) {
	// 弱键身份未确认 → 版本替换不入计划、计 NeedsConfirm。
	in := decideFixture(t)
	in.kinds[hub.KindBeatmapSet] = true
	in.sources = []string{"A"}
	in.targets = []string{"A", "B"}
	in.live = map[string]bool{"A": true, "B": true}
	in.canon.sets["h2"] = true
	// evidence 不含 meta: 键 → 弱键未确认。

	units := map[unitKey]*unitRow{
		{string(hub.KindBeatmapSet), "meta:a|t|u", ""}: {
			cur:  map[string]unitVal{"A": {fp: `["h2"]`}, "B": {fp: `["h1"]`}},
			base: map[string]string{"A": `["h1"]`, "B": `["h1"]`},
		},
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	if len(out.plans["B"]) != 0 {
		t.Fatalf("弱键未确认不应出计划: %+v", out.plans["B"])
	}
	if out.pending.NeedsConfirm != 1 {
		t.Errorf("NeedsConfirm = %d，期望 1", out.pending.NeedsConfirm)
	}
}

func TestAssembleTombstoneGoesToRestore(t *testing.T) {
	// 目标端 tombstone 命中 → 恢复组计数，不出计划项（删除不复活）。
	in := decideFixture(t)
	in.kinds[hub.KindSkin] = true
	in.sources = []string{"A"}
	in.targets = []string{"A", "B"}
	in.live = map[string]bool{"A": true, "B": true}
	in.canon.skins["sk1"] = `{"ID":"11111111-2222-3333-4444-555555555555","Hash":"sk1","Name":"s"}`
	in.tombs["B"] = map[hub.EntityKind]map[string]int64{
		hub.KindSkin: {"sk1": 123},
	}
	units := map[unitKey]*unitRow{
		{string(hub.KindSkin), "sk1", ""}: {
			cur: map[string]unitVal{"A": {fp: "held"}},
		},
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	if len(out.plans["B"]) != 0 {
		t.Fatalf("tombstone 命中不应出计划: %+v", out.plans["B"])
	}
	if out.pending.Restore != 1 {
		t.Errorf("Restore = %d，期望 1", out.pending.Restore)
	}
}

func TestBaselineRowsFreeze(t *testing.T) {
	// 基线推进：冲突单位整体冻结；protected 端冻结；非 fresh 端不写行。
	units := map[unitKey]*unitRow{
		{"ruleset_setting", "ok", ""}:   {cur: map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v0"}}},
		{"ruleset_setting", "cfl", ""}:  {cur: map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v2"}}},
		{"ruleset_setting", "prot", ""}: {cur: map[string]unitVal{"A": {fp: "v1"}, "B": {fp: "v2"}}},
	}
	decs := map[unitKey]*unitDecision{
		{"ruleset_setting", "ok", ""}:   {decided: true, fp: "v1", writable: map[string]bool{"B": true}, protected: map[string]bool{}, divergent: map[string]bool{}},
		{"ruleset_setting", "cfl", ""}:  {conflict: true, writable: map[string]bool{}, protected: map[string]bool{}, divergent: map[string]bool{}},
		{"ruleset_setting", "prot", ""}: {decided: true, fp: "v1", writable: map[string]bool{}, protected: map[string]bool{"B": true}, divergent: map[string]bool{}},
	}
	fresh := map[string]bool{"A": true, "B": true}
	rows := baselineRows(units, decs, nil, func(string) map[string]bool { return fresh }, false, 7)
	got := map[string]string{}
	for _, r := range rows {
		got[r.ForkID+"/"+r.Identity] = r.Value
	}
	if got["A/ok"] != "v1" || got["B/ok"] != "v0" {
		t.Errorf("ok 单位基线 = %+v，期望 A=v1 B=v0（推进最终值）", got)
	}
	if _, ok := got["A/cfl"]; ok {
		t.Error("冲突单位任何端都不应推进")
	}
	if _, ok := got["B/prot"]; ok {
		t.Error("protected 端不应推进")
	}
	if got["A/prot"] != "v1" {
		t.Errorf("prot 单位 A 端应推进: %+v", got)
	}
	// 缺席 → BaselineAbsent 哨兵（已知缺席，非无行）。
	units2 := map[unitKey]*unitRow{
		{"ruleset_setting", "gone", ""}: {cur: map[string]unitVal{}},
	}
	decs2 := map[unitKey]*unitDecision{
		{"ruleset_setting", "gone", ""}: {writable: map[string]bool{}, protected: map[string]bool{}, divergent: map[string]bool{}},
	}
	rows2 := baselineRows(units2, decs2, nil, func(string) map[string]bool { return fresh }, false, 7)
	if len(rows2) != 2 || rows2[0].Value != hub.BaselineAbsent {
		t.Fatalf("缺席端基线行 = %+v，期望 BaselineAbsent", rows2)
	}
}

// --- 谱面集版本等价（stable-legacy §4.1 对策的判定层落地）---

// seedEquivalentSets 向 hub 灌入：lazer 来源 A（难度 MD5 m1,m2）、C（m9）；
// stable 来源 B（难度 MD5 m1,m2——与 A 同内容、集哈希不同）。返回 A/B/C
// 三个哈希。
func seedEquivalentSets(t *testing.T, h *hub.Store) (a, b, c string) {
	t.Helper()
	ctx := context.Background()
	t0 := time.UnixMilli(1770000000000)
	mk := func(hash string, md5s ...string) hub.BeatmapSet {
		bs := hub.BeatmapSet{ID: "id-" + hash, Hash: hash, OnlineID: 42, Artist: "ar", Title: "ti", AuthorUsername: "au"}
		for i, m := range md5s {
			bs.Beatmaps = append(bs.Beatmaps, hub.Beatmap{ID: fmt.Sprintf("bm-%s-%d", hash, i), Hash: "sh-" + m, MD5Hash: m, OnlineID: 100 + i})
		}
		return bs
	}
	a, b, c = "hashA", "hashB", "hashC"
	if _, err := h.ApplySnapshot(ctx, hub.Snapshot{ForkID: "lazer", CollectedAt: t0,
		BeatmapSets: []hub.BeatmapSet{mk(a, "m1", "m2"), mk(c, "m9")}}); err != nil {
		t.Fatalf("收集 lazer: %v", err)
	}
	if _, err := h.ApplySnapshot(ctx, hub.Snapshot{ForkID: "stable", CollectedAt: t0.Add(time.Hour),
		BeatmapSets: []hub.BeatmapSet{mk(b, "m2", "m1")}}); err != nil {
		t.Fatalf("收集 stable: %v", err)
	}
	return a, b, c
}

// TestLoadSetEquivalencePrefersRealmOrigin：难度 MD5 集合全同的 A/B 归一
// 类，代表取非 legacy 来源的 A（stable 后到也不抢）；无等价的 C 自身。
func TestLoadSetEquivalencePrefersRealmOrigin(t *testing.T) {
	_, h := decideFixtureWithHub(t)
	a, b, c := seedEquivalentSets(t, h)
	origin, rep, err := loadSetEquivalence(context.Background(), h.DB())
	if err != nil {
		t.Fatal(err)
	}
	if origin[a] != "lazer" || origin[b] != "stable" {
		t.Errorf("origin = %v", origin)
	}
	if rep[a] != a || rep[b] != a || rep[c] != c {
		t.Errorf("rep = %v，期望 A→A、B→A、C→C", rep)
	}
}

// TestBuildUnitsCollapsesEquivalentSetHashes：stable 的 B 与 lazer 的 A 同
// 版本 → 两端 fp 同为 [A]，不再是两个取值。
func TestBuildUnitsCollapsesEquivalentSetHashes(t *testing.T) {
	in, h := decideFixtureWithHub(t)
	a, b, _ := seedEquivalentSets(t, h)
	if in.canon.setOrigin, in.canon.setRep, _ = loadSetEquivalence(context.Background(), h.DB()); in.canon.setRep == nil {
		t.Fatal("setRep 未填充")
	}
	in.hashIdent[a] = "online:42"
	in.hashIdent[b] = "online:42"
	in.sources = []string{"lazer", "stable"}
	in.targets = []string{"lazer", "stable"}
	in.kinds[hub.KindBeatmapSet] = true
	in.presence["lazer"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {a: `{}`}}
	in.presence["stable"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {b: `{}`}}
	units, _ := buildUnits(in)
	uk := unitKey{string(hub.KindBeatmapSet), "online:42", ""}
	row := units[uk]
	if row == nil {
		t.Fatal("单位未建立")
	}
	if fp := row.cur["lazer"].fp; fp != encodeSetFP([]string{a}) {
		t.Errorf("lazer fp = %s", fp)
	}
	if fp := row.cur["stable"].fp; fp != encodeSetFP([]string{a}) {
		t.Errorf("stable fp = %s，期望折叠为代表 %s", fp, a)
	}
}

// TestAssembleEquivalentStableCopyDoesNotReplaceLazer（现场回归：LZSync 把
// lazer 的集投进 stable Songs/ → 重收集算出不同集哈希 → 下一轮被判
// 「stable 自行改动」→ 791 个 version-replace 回灌 lazer）。等价折叠后：
// lazer/delta 零计划项，缺席的 ez2lazer 拿代表 A 的 create。
func TestAssembleEquivalentStableCopyDoesNotReplaceLazer(t *testing.T) {
	in, h := decideFixtureWithHub(t)
	a, b, _ := seedEquivalentSets(t, h)
	in.canon.setOrigin, in.canon.setRep, _ = loadSetEquivalence(context.Background(), h.DB())
	in.hashIdent[a] = "online:42"
	in.hashIdent[b] = "online:42"
	in.canon.sets[a] = true
	in.canon.sets[b] = true
	in.kinds[hub.KindBeatmapSet] = true
	in.sources = []string{"delta", "ez2lazer", "lazer", "stable"}
	in.targets = []string{"delta", "ez2lazer", "lazer", "stable"}
	in.live = map[string]bool{"delta": true, "ez2lazer": true, "lazer": true, "stable": true}
	in.evidence["online:42"] = true
	bs := map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {}}
	in.presence["lazer"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {a: `{}`}}
	in.presence["delta"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {a: `{}`}}
	in.presence["stable"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {b: `{}`}}
	in.presence["ez2lazer"] = bs
	uk := unitKey{string(hub.KindBeatmapSet), "online:42", ""}
	in.baseline[uk] = map[string]string{
		"lazer": encodeSetFP([]string{a}), "delta": encodeSetFP([]string{a}),
		"ez2lazer": hub.BaselineAbsent, "stable": hub.BaselineAbsent,
	}
	units, _ := buildUnits(in)
	out := assemblePlans(in, units, decideAllWithFallback(in, units))
	for _, f := range []string{"lazer", "delta", "stable"} {
		if len(out.plans[f]) != 0 {
			t.Errorf("%s 不应有计划项（等价副本不是新版本）: %+v", f, out.plans[f])
		}
	}
	items := out.plans["ez2lazer"]
	if len(items) != 1 || items[0].Action != deploy.ActionCreate || items[0].ContentKey != a {
		t.Fatalf("ez2lazer 计划 = %+v，期望 create 代表 %s", items, a)
	}
	if out.pending.Conflicts != 0 {
		t.Errorf("不应计冲突: %+v", out.pending)
	}
}

// --- legacy 来源载荷不进 realm 端（全局交集预检）---

// TestAssembleLegacyOriginSetIsUnsupported：决定值哈希来自 legacy 端（无
// 难度 Guid/星数/日期）→ 整个单位不向任何目标导出，计不支持（§0-B3）。
// 现场对应：stable 客户端自动更新了谱面 → 判为 stable 变更 → 要用 stable
// 载荷 version-replace lazer。
func TestAssembleLegacyOriginSetIsUnsupported(t *testing.T) {
	in := decideFixture(t)
	in.kinds[hub.KindBeatmapSet] = true
	in.sources = []string{"lazer", "stable"}
	in.targets = []string{"ez2lazer", "lazer", "stable"}
	in.live = map[string]bool{"ez2lazer": true, "lazer": true, "stable": true}
	in.evidence["online:7"] = true
	in.canon.sets["legacyH"] = true
	in.canon.setOrigin["legacyH"] = "stable"
	uk := unitKey{string(hub.KindBeatmapSet), "online:7", ""}
	units := map[unitKey]*unitRow{uk: {
		cur: map[string]unitVal{
			"lazer":  {fp: `["lazerH"]`},
			"stable": {fp: `["legacyH"]`},
		},
		base: map[string]string{
			"lazer": `["lazerH"]`, "ez2lazer": hub.BaselineAbsent, "stable": hub.BaselineAbsent,
		},
	}}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	for _, f := range []string{"ez2lazer", "lazer"} {
		if len(out.plans[f]) != 0 {
			t.Errorf("%s 不应有计划项: %+v", f, out.plans[f])
		}
	}
	if out.pending.Unsupported != 1 {
		t.Errorf("Unsupported = %d，期望 1", out.pending.Unsupported)
	}
}

// TestAssembleLegacySkinIsUnsupported：皮肤载荷缺 Guid（legacy 目录投影）
// → 不出计划、计不支持；带 Guid 的同批皮肤照常 create。
func TestAssembleLegacySkinIsUnsupported(t *testing.T) {
	in := decideFixture(t)
	in.kinds[hub.KindSkin] = true
	in.sources = []string{"stable"}
	in.targets = []string{"ez2lazer", "stable"}
	in.live = map[string]bool{"ez2lazer": true, "stable": true}
	in.canon.skins["legacySkin"] = `{"Hash":"legacySkin","Name":"junk.osk_FILES"}`
	in.canon.skins["goodSkin"] = `{"ID":"11111111-2222-3333-4444-555555555555","Hash":"goodSkin","Name":"good"}`
	units := map[unitKey]*unitRow{
		{string(hub.KindSkin), "legacySkin", ""}: {cur: map[string]unitVal{"stable": {fp: "held"}}},
		{string(hub.KindSkin), "goodSkin", ""}:   {cur: map[string]unitVal{"stable": {fp: "held"}}},
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	var got []string
	for _, it := range out.plans["ez2lazer"] {
		got = append(got, it.ContentKey)
	}
	if len(got) != 1 || got[0] != "goodSkin" {
		t.Fatalf("ez2lazer 皮肤计划 = %v，期望仅 goodSkin", got)
	}
	if out.pending.Unsupported != 1 {
		t.Errorf("Unsupported = %d，期望 1", out.pending.Unsupported)
	}
}

// TestAssembleUnpickableConflictIsUnsupported：全局交集不接受的冲突单位
// 无处可拍板，冲突页也不列——计不支持、不计待处理，待处理数才对得上清单
// （ui-spec §3.5），且每个单位只计一次。现场对应：lazer 与 g0v0 的全局键位
// 动作 12 同号异名，两端各执一词。可拍板 = 某端的取值能推向全部目标端，
// 且至少一个目标端需要写。
func TestAssembleUnpickableConflictIsUnsupported(t *testing.T) {
	kb := func(ruleset *string, action int, combo string) unitVal {
		name := "null"
		if ruleset != nil {
			name = `"` + *ruleset + `"`
		}
		return unitVal{fp: `["` + combo + `"]`,
			payload: `{"ID":"g","RulesetName":` + name + `,"Variant":null,"ActionInt":` +
				strconv.Itoa(action) + `,"KeyCombination":"` + combo + `"}`}
	}
	bms := "bms"
	lz, gz := kb(nil, 12, "19"), kb(nil, 12, "99")
	for _, tc := range []struct {
		name                   string
		ruleset                *string
		sources, targets       []string
		cur                    map[string]unitVal
		base                   map[string]string
		conflicts, unsupported int
	}{
		{name: "两端都是目标：互相推不过去", sources: []string{"lazer", "g0v0"}, targets: []string{"lazer", "g0v0"},
			cur: map[string]unitVal{"lazer": lz, "g0v0": gz}, unsupported: 1},
		{name: "g0v0 仅作来源：lazer 的取值推得动", sources: []string{"lazer", "g0v0"}, targets: []string{"lazer", "delta"},
			cur: map[string]unitVal{"lazer": lz, "g0v0": gz}, conflicts: 1},
		{name: "决定值唯一、目标端已持异值：只计一次", sources: []string{"lazer"}, targets: []string{"g0v0", "delta"},
			cur: map[string]unitVal{"lazer": lz, "g0v0": gz, "delta": lz}, unsupported: 1},
		{name: "来源端改动、目标端自行改动：只计一次", sources: []string{"lazer"}, targets: []string{"g0v0", "delta"},
			cur:  map[string]unitVal{"lazer": lz, "g0v0": gz},
			base: map[string]string{"lazer": `["X"]`, "g0v0": `["19"]`}, unsupported: 1},
		{name: "只有 g0v0 一个目标端：拍板是空操作", sources: []string{"lazer", "g0v0"}, targets: []string{"g0v0"},
			cur: map[string]unitVal{"lazer": lz, "g0v0": gz}, unsupported: 1},
		{name: "规则集在目标端不可解析", ruleset: &bms, sources: []string{"lazer", "ez2lazer"},
			targets:     []string{"lazer", "ez2lazer"},
			cur:         map[string]unitVal{"lazer": kb(&bms, 3, "A"), "ez2lazer": kb(&bms, 3, "B")},
			unsupported: 1},
	} {
		in := decideFixture(t)
		in.kinds[hub.KindKeyBinding] = true
		in.sources, in.targets = tc.sources, tc.targets
		in.live = map[string]bool{}
		for _, f := range append(append([]string{}, tc.sources...), tc.targets...) {
			in.live[f] = true
		}
		action := 12
		if tc.ruleset != nil {
			action = 3
		}
		uk := unitKey{string(hub.KindKeyBinding), hub.KeyBindingIdentityKey(tc.ruleset, nil, action), ""}
		units := map[unitKey]*unitRow{uk: {cur: tc.cur, base: tc.base}}
		// 持有端的遍历顺序每次不同：重复跑，断言不依赖先试算哪一端。
		for i := 0; i < 32; i++ {
			out := assemblePlans(in, units, decideAll(units, in.sources, tc.targets))
			if out.pending.Conflicts != tc.conflicts || out.pending.Unsupported != tc.unsupported {
				t.Fatalf("%s：待处理 = 冲突 %d / 不支持 %d，期望 %d / %d", tc.name,
					out.pending.Conflicts, out.pending.Unsupported, tc.conflicts, tc.unsupported)
			}
			for _, plan := range out.plans {
				if len(plan) != 0 {
					t.Fatalf("%s：不应有计划项: %+v", tc.name, plan)
				}
			}
		}
	}
}

// --- 配对否决（ui-spec §3.5「不是同一谱面」）---

// TestRejectedPairingSplitsUnits：弱键身份被否决后，两个版本各成独立单位，
// 缺席端各自补缺（而不是在同一单位里判成冲突 / 疑似版本更新）。
func TestRejectedPairingSplitsUnits(t *testing.T) {
	in, h := decideFixtureWithHub(t)
	ctx := context.Background()
	at := time.UnixMilli(1770000000000)
	weak := func(hash string) hub.BeatmapSet {
		return hub.BeatmapSet{ID: "id-" + hash, Hash: hash, Artist: "ar", Title: "T", AuthorUsername: "au",
			Beatmaps: []hub.Beatmap{{ID: "bm-" + hash, Hash: "bh-" + hash, MD5Hash: "m-" + hash}}}
	}
	w1, w2 := weak("w1"), weak("w2")
	if _, err := h.ApplySnapshot(ctx, hub.Snapshot{ForkID: "lazer", CollectedAt: at, BeatmapSets: []hub.BeatmapSet{w1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ApplySnapshot(ctx, hub.Snapshot{ForkID: "delta", CollectedAt: at, BeatmapSets: []hub.BeatmapSet{w2}}); err != nil {
		t.Fatal(err)
	}
	ik, err := h.IdentityOf(ctx, "w1")
	if err != nil || ik == "" {
		t.Fatalf("IdentityOf: %q %v", ik, err)
	}
	in.hashIdent["w1"], in.hashIdent["w2"] = ik, ik
	in.canon.sets["w1"], in.canon.sets["w2"] = true, true
	in.canon.setOrigin["w1"], in.canon.setOrigin["w2"] = "lazer", "delta"
	in.kinds[hub.KindBeatmapSet] = true
	in.sources = []string{"delta", "ez2lazer", "lazer"}
	in.targets = []string{"delta", "ez2lazer", "lazer"}
	in.live = map[string]bool{"delta": true, "ez2lazer": true, "lazer": true}
	in.presence["lazer"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {"w1": `{}`}}
	in.presence["delta"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {"w2": `{}`}}
	in.presence["ez2lazer"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {}}

	// 否决前：同单位、两个取值、无同步史 → 冲突，ez2lazer 零计划。
	units, _ := buildUnits(in)
	out := assemblePlans(in, units, decideAllWithFallback(in, units))
	if out.pending.Conflicts != 1 || len(out.plans["ez2lazer"]) != 0 {
		t.Fatalf("否决前：Conflicts=%d ez 计划=%+v（期望 1 / 空）", out.pending.Conflicts, out.plans["ez2lazer"])
	}

	// 否决后：拆成两个单位，各自唯一持有者 → ez2lazer 两条 create。
	if err := h.RejectIdentity(ctx, ik); err != nil {
		t.Fatal(err)
	}
	in.rejected, _ = h.RejectedIdentities(ctx)
	units, ix := buildUnits(in)
	if len(ix[string(hub.KindBeatmapSet)+"\x00w1"]) != 1 || len(ix[string(hub.KindBeatmapSet)+"\x00w2"]) != 1 {
		t.Fatalf("否决后各版本应各成一个单位: ix=%v", ix)
	}
	out = assemblePlans(in, units, decideAllWithFallback(in, units))
	if out.pending.Conflicts != 0 {
		t.Errorf("否决后不应有冲突: %+v", out.pending)
	}
	got := map[string]bool{}
	for _, it := range out.plans["ez2lazer"] {
		got[it.ContentKey] = true
	}
	if !got["w1"] || !got["w2"] || len(out.plans["ez2lazer"]) != 2 {
		t.Fatalf("否决后 ez2lazer 计划 = %+v，期望 w1 与 w2 各一条 create", out.plans["ez2lazer"])
	}
}

// jsonUnmarshal 小封装（测试面少一次 import 噪音）。
func jsonUnmarshal(s string, v any) error {
	return json.Unmarshal([]byte(s), v)
}

func TestAssembleScoreWithoutDifficultyIsSkipped(t *testing.T) {
	// 成绩的谱面锚点在目标端不存在（§5.2-3，S7）：不计入写入，以写入器
	// 同款原因判 skip；本轮给该端新增的谱面集带来的难度可供挂接。
	in := decideFixture(t)
	in.kinds[hub.KindScore] = true
	in.kinds[hub.KindBeatmapSet] = true
	in.evidence["online:7"] = true // 强键身份：证据已确认，补缺不受门控（B5）
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "delta"}
	in.live = map[string]bool{"lazer": true, "delta": true}
	score := func(bh, rh string) string {
		return fmt.Sprintf(`{"BeatmapHash":%q,"Hash":%q,"RulesetShortName":"osu"}`, bh, rh)
	}
	in.canon.scores = map[string]string{
		"d2|r2": score("d2", "r2"), // 锚在本端已有的难度上
		"d9|r9": score("d9", "r9"), // 孤儿成绩：任何集都没有这个难度
		"d3|r3": score("d3", "r3"), // 锚在本轮新增谱面集的难度上
		"|r0":   score("", "r0"),   // 没有谱面锚点
	}
	in.canon.setVisHashes = map[string]string{"s1": "d1", "s2": "d2", "s3": "d3"}
	in.setVis = map[string]map[string]string{
		"lazer": {"s1": "d1", "s3": "d3"},
		"delta": {"s2": "d2"},
	}
	in.presence = map[string]map[hub.EntityKind]map[string]string{
		"lazer": {hub.KindBeatmapSet: {"s1": "", "s3": ""}},
		"delta": {hub.KindBeatmapSet: {"s2": ""}},
	}
	in.canon.sets["s3"] = true

	units := map[unitKey]*unitRow{
		{string(hub.KindBeatmapSet), "online:7", ""}: {
			cur: map[string]unitVal{"lazer": {fp: `["s3"]`}},
		},
	}
	for _, id := range []string{"d2|r2", "d9|r9", "d3|r3", "|r0"} {
		units[unitKey{string(hub.KindScore), id, ""}] = &unitRow{
			cur: map[string]unitVal{"lazer": {fp: "held"}},
		}
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	got := map[string]deploy.PlanItem{}
	for _, it := range out.plans["delta"] {
		got[string(it.Kind)+"\x00"+it.ContentKey] = it
	}
	if len(out.plans["delta"]) != 5 {
		t.Fatalf("delta 计划 = %+v，期望 1 个谱面集 + 4 个成绩", out.plans["delta"])
	}
	if it := got["beatmap_set\x00s3"]; it.Action != deploy.ActionCreate {
		t.Errorf("谱面集 s3 = %s，期望 create", it.Action)
	}
	if it := got["score\x00d2|r2"]; it.Action != deploy.ActionCreate {
		t.Errorf("锚在已有难度上的成绩 = %s（%s），期望 create", it.Action, it.SkipReason)
	}
	if it := got["score\x00d3|r3"]; it.Action != deploy.ActionCreate {
		t.Errorf("锚在本轮新增难度上的成绩 = %s（%s），期望 create", it.Action, it.SkipReason)
	}
	if it := got["score\x00d9|r9"]; it.Action != deploy.ActionSkip || it.SkipReason != deploy.ScoreMissingBeatmapReason("d9") {
		t.Errorf("孤儿成绩 = %s（%q），期望 skip + S7 原因", it.Action, it.SkipReason)
	}
	if it := got["score\x00|r0"]; it.Action != deploy.ActionSkip || it.SkipReason != deploy.ScoreEmptyBeatmapReason {
		t.Errorf("无锚点成绩 = %s（%q），期望 skip", it.Action, it.SkipReason)
	}
}

func TestAssembleSkinSameNameIsSkipped(t *testing.T) {
	// 目标端已有同名不同内容键的皮肤：写入器为防重复恒跳过，预演同判。
	// realm 端比皮肤名，legacy 端比皮肤目录名。
	in := decideFixture(t)
	in.kinds[hub.KindSkin] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "delta", "stable", "g0v0"}
	in.live = map[string]bool{"lazer": true, "delta": true, "stable": true, "g0v0": true}
	skin := func(hash, name string) string {
		return fmt.Sprintf(`{"ID":"%s-1111-2222-3333-444444444444","Hash":%q,"Name":%q,"Creator":"c"}`, hash, hash, name)
	}
	in.canon.skins = map[string]string{
		"sknew":  skin("sknew", "# Kemono Lazer"),
		"skfree": skin("skfree", "Fresh Skin"),
	}
	in.skinNames = map[string]map[string]string{
		"lazer":  {"sknew": "# Kemono Lazer", "skfree": "Fresh Skin"},
		"delta":  {"skold": "# Kemono Lazer"},          // 同名不同哈希
		"stable": {"# Kemono Lazer": "# Kemono Lazer"}, // 目录名同名
	}
	units := map[unitKey]*unitRow{}
	for _, hash := range []string{"sknew", "skfree"} {
		units[unitKey{string(hub.KindSkin), hash, ""}] = &unitRow{
			cur: map[string]unitVal{"lazer": {fp: "held"}},
		}
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	for fork, want := range map[string]struct {
		skipReason string
		creates    int
	}{
		"delta":  {skipReason: deploy.SkinSameNameReason("# Kemono Lazer"), creates: 1},
		"stable": {skipReason: deploy.LegacySkinSameNameReason, creates: 1},
		"g0v0":   {creates: 2},
	} {
		var creates int
		var skipped string
		for _, it := range out.plans[fork] {
			switch {
			case it.Action == deploy.ActionCreate:
				creates++
			case it.ContentKey == "sknew" && it.SkipReason == want.skipReason:
				skipped = it.SkipReason
			}
		}
		if creates != want.creates || (want.skipReason != "" && skipped == "") {
			t.Errorf("%s 计划 = %+v，期望 %d 个 create 与跳过原因 %q", fork, out.plans[fork], want.creates, want.skipReason)
		}
	}
}

func TestAssembleLegacyForkGetsNoPlanWithoutCarrier(t *testing.T) {
	// legacy 端没有成绩/键位/Mod 预设的投放载体：单位上恒缺席也不出项
	//（否则每轮被 gap 补齐出计划、执行期再整批跳过，永不收敛）。有载体的
	// realm 端照常补缺。
	in := decideFixture(t)
	in.kinds[hub.KindScore] = true
	in.kinds[hub.KindKeyBinding] = true
	in.kinds[hub.KindModPreset] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "stable", "g0v0"}
	in.live = map[string]bool{"lazer": true, "stable": true, "g0v0": true}
	in.canon.scores = map[string]string{
		"d1|r1": `{"BeatmapHash":"d1","Hash":"r1","RulesetShortName":"osu"}`,
	}
	rn := "osu"
	variant := 0
	kbPayload := `{"ID":"g","RulesetName":"osu","Variant":0,"ActionInt":0,"KeyCombination":"A"}`
	mpPayload := `{"ID":"m","RulesetShortName":"osu","Name":"P","Description":"d","ModsJson":""}`
	units := map[unitKey]*unitRow{
		{string(hub.KindScore), "d1|r1", ""}: {cur: map[string]unitVal{"lazer": {fp: "held"}}},
		{string(hub.KindKeyBinding), hub.KeyBindingIdentityKey(&rn, &variant, 0), ""}: {
			cur: map[string]unitVal{"lazer": {fp: `["A"]`, payload: kbPayload}},
		},
		{string(hub.KindModPreset), `["osu","P"]`, ""}: {
			cur: map[string]unitVal{"lazer": {fp: "d\x00", payload: mpPayload}},
		},
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	if n := len(out.plans["stable"]); n != 0 {
		t.Fatalf("stable 计划 = %+v，期望 0 项（无载体）", out.plans["stable"])
	}
	if n := len(out.plans["g0v0"]); n != 3 {
		t.Fatalf("g0v0 计划 = %+v，期望成绩/键位/Mod 预设各 1 项", out.plans["g0v0"])
	}
}

func TestAssembleLegacyForkVersionReplaceIsSkipped(t *testing.T) {
	// legacy 端的投放只做补缺：持不同版本时写入器恒跳过，预演同判。
	in := decideFixture(t)
	in.kinds[hub.KindBeatmapSet] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "stable", "g0v0"}
	in.live = map[string]bool{"lazer": true, "stable": true, "g0v0": true}
	in.evidence["online:42"] = true
	in.canon.sets["h2"] = true

	uk := unitKey{string(hub.KindBeatmapSet), "online:42", ""}
	units := map[unitKey]*unitRow{
		uk: {
			cur:  map[string]unitVal{"lazer": {fp: `["h2"]`}, "stable": {fp: `["h1"]`}, "g0v0": {fp: `["h1"]`}},
			base: map[string]string{"lazer": `["h1"]`, "stable": `["h1"]`, "g0v0": `["h1"]`},
		},
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	st := out.plans["stable"]
	if len(st) != 1 || st[0].Action != deploy.ActionSkip || st[0].SkipReason != deploy.LegacyVersionReplaceReason ||
		st[0].ContentKey != "h2" || st[0].OldContentKey != "h1" {
		t.Fatalf("stable 计划 = %+v，期望 version-replace 判 skip", st)
	}
	if g := out.plans["g0v0"]; len(g) != 1 || g[0].Action != deploy.ActionVersionReplace {
		t.Fatalf("g0v0 计划 = %+v，期望 realm 端照常 version-replace", g)
	}
}

// 写后重读（§0.4 步骤 7）：目标端刚同步进来的值必须成为它的基线。沿用
// 预演时的写前快照（缺席），下一轮这份值会被当成目标端的自行改动——
// 来源端随后一改，就成了假冲突。
func TestReloadUnitValuesAdvancesBaselineToWrittenValue(t *testing.T) {
	_, h := decideFixtureWithHub(t)
	ctx := context.Background()
	deps := &Deps{Hub: h}
	sources := []string{"delta", "lazer"}
	collect := func(fork string, members ...string) {
		t.Helper()
		if _, err := h.ApplySnapshot(ctx, hub.Snapshot{ForkID: fork, Collections: []hub.Collection{
			{Name: "夹", BeatmapMD5Hashes: members},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	freshAll := func(string) map[string]bool { return map[string]bool{"lazer": true, "delta": true} }
	decide := func() (map[unitKey]*unitDecision, map[unitKey]*unitRow, *decideInput) {
		t.Helper()
		in, err := loadDecideInput(ctx, deps, sources, sources,
			map[string]bool{"lazer": true, "delta": true}, map[hub.EntityKind]bool{hub.KindCollection: true}, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		units, _ := buildUnits(in)
		return decideAllWithFallback(in, units), units, in
	}
	valueOf := func(rows []hub.BaselineRow, fork, member string) string {
		t.Helper()
		for _, r := range rows {
			if r.ForkID == fork && r.Identity == "夹" && r.Member == member {
				return r.Value
			}
		}
		return "<无基线行>"
	}

	// 第一轮：lazer 持「夹」(m1)，delta 缺席；投放后 delta 的写后快照持同一份。
	collect("lazer", "m1")
	decs, units, in := decide()
	collect("delta", "m1")
	stale := baselineRows(units, decs, nil, freshAll, false, 1)
	if err := reloadUnitValues(ctx, deps, in, units, []string{"delta"}, nil); err != nil {
		t.Fatal(err)
	}
	written := baselineRows(units, decs, nil, freshAll, false, 1)
	for _, member := range []string{"", "m1"} {
		want := "held"
		if member != "" {
			want = "1"
		}
		if got := valueOf(written, "delta", member); got != want {
			t.Errorf("重读后 delta 基线(夹,%q) = %q，期望 %q", member, got, want)
		}
		if got := valueOf(stale, "delta", member); got != hub.BaselineAbsent {
			t.Errorf("不重读时 delta 基线(夹,%q) = %q，期望停留为写前的缺席", member, got)
		}
	}

	// 第二轮：lazer 从收藏里移除 m1。成员增删是取值变化（B6）：基线取
	// 写后值 → delta 未改动、lazer 的删除是唯一变更 → decided（fp="0"），
	// delta 可写删除、lazer 自行改动受保护；基线停在写前的缺席 → delta
	// 新增与 lazer 删除两边皆变 → 冲突（旧口径「删除不传播」已废止）。
	m1 := unitKey{string(hub.KindCollection), "夹", "m1"}
	for _, tc := range []struct {
		name          string
		base          []hub.BaselineRow
		wantDecided   bool
		wantConflict  bool
		wantProtected bool
	}{
		{"写后基线", written, true, false, true},
		{"写前基线", stale, false, true, false},
	} {
		if err := h.AdvanceBaselines(ctx, tc.base); err != nil {
			t.Fatal(err)
		}
		collect("lazer", "m2")
		next, _, _ := decide()
		d := next[m1]
		if d == nil || d.decided != tc.wantDecided || d.conflict != tc.wantConflict || d.protected["lazer"] != tc.wantProtected {
			t.Errorf("%s：成员 m1 判定 = %+v，期望 decided=%v conflict=%v、lazer 受保护=%v",
				tc.name, d, tc.wantDecided, tc.wantConflict, tc.wantProtected)
		}
	}
}

func TestAssembleForcedRestoreSkippedKeepsPlanValid(t *testing.T) {
	// 拍板轮：tombstone 命中的恢复项若又被预检判 skip（缺难度），不得
	// 携带 Restore 标记——NewPlan 的「Restore ⇒ create」校验会把整端
	// 计划拒掉（该端一个都写不了）。
	in := decideFixture(t)
	in.kinds[hub.KindScore] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "delta"}
	in.live = map[string]bool{"lazer": true, "delta": true}
	in.canon.scores = map[string]string{
		"d9|r9": `{"BeatmapHash":"d9","Hash":"r9","RulesetShortName":"osu"}`,
	}
	in.tombs["delta"] = map[hub.EntityKind]map[string]int64{
		hub.KindScore: {"d9|r9": 123},
	}
	uk := unitKey{string(hub.KindScore), "d9|r9", ""}
	units := map[unitKey]*unitRow{
		uk: {cur: map[string]unitVal{"lazer": {fp: "held"}}},
	}
	// 拍板判定：writable 全开（与 resolveSel 的手工构造同款）。
	forced := map[unitKey]*unitDecision{
		uk: {
			decided: true, fp: "held", winner: "lazer", forced: true,
			writable:  map[string]bool{"lazer": true, "delta": true},
			protected: map[string]bool{},
			divergent: map[string]bool{},
		},
	}
	out := assemblePlans(in, units, forced)
	if len(out.plans["delta"]) != 1 {
		t.Fatalf("delta 计划 = %+v，期望 1 项跳过", out.plans["delta"])
	}
	it := out.plans["delta"][0]
	if it.Action != deploy.ActionSkip || it.Restore {
		t.Fatalf("恢复项判 skip 后 = %+v，期望 skip 且不携 Restore 标记", it)
	}
	if it.SkipReason != deploy.ScoreMissingBeatmapReason("d9") {
		t.Errorf("跳过原因 = %q，期望缺难度原因", it.SkipReason)
	}
	if _, err := deploy.NewPlan("delta", out.plans["delta"]); err != nil {
		t.Fatalf("NewPlan 校验不应拒绝整端计划: %v", err)
	}
	// 被判 skip 的端收回可写标记：跳过的项没落地，基线不得记决定值——
	// 否则下一轮该项静默消失（既无计划也无待处理），难度补齐后不重试。
	if forced[uk].writable["delta"] {
		t.Error("delta 被判 skip 后 writable 应为 false")
	}
	rows := baselineRows(units, forced, forced,
		func(string) map[string]bool { return map[string]bool{"lazer": true, "delta": true} }, true, 1)
	for _, r := range rows {
		if r.ForkID == "delta" && r.Value != hub.BaselineAbsent {
			t.Errorf("delta 基线 = %q，期望缺席（写后实际值），不得记决定值 held", r.Value)
		}
	}
}

// TestBaselineForcedRequiresLandedValue 拍板可写端只有实际值确已是决定值
// 时基线才记决定值。没有计划项的出口不经过计划级收回：这里取「目标端
// 持多版本且不含胜者版本」——装配记 protected 后直接 continue，writable
// 仍为真；基线若强记决定值，目标端实际仍是旧多版本，下一轮该单位既无
// 计划也不进待处理（五审实测静默消失）。对照：实际值已是决定值的端照常
// 记决定值。
func TestBaselineForcedRequiresLandedValue(t *testing.T) {
	in := decideFixture(t)
	in.kinds[hub.KindBeatmapSet] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "delta"}
	in.live = map[string]bool{"lazer": true, "delta": true}

	const want = "w-winner"
	fpWant := encodeSetFP([]string{want})
	fpDelta := encodeSetFP([]string{"a-old", "b-old"})
	uk, row := unit(string(hub.KindBeatmapSet), "set:"+want, "",
		map[string]unitVal{"lazer": {fp: fpWant}, "delta": {fp: fpDelta}},
		map[string]string{"lazer": fpWant, "delta": fpWant})
	units := map[unitKey]*unitRow{uk: row}
	decs := map[unitKey]*unitDecision{uk: {
		decided: true, fp: fpWant, winner: "lazer", forced: true,
		writable:  map[string]bool{"lazer": true, "delta": true},
		protected: map[string]bool{}, divergent: map[string]bool{},
	}}
	out := assemblePlans(in, units, decs)
	if len(out.plans["delta"]) != 0 {
		t.Fatalf("delta 计划 = %+v，期望无项（持多版本且不含胜者版本）", out.plans["delta"])
	}
	if !decs[uk].writable["delta"] {
		t.Fatal("前提不成立：本用例要的是没有计划级收回的出口，delta writable 应仍为 true")
	}
	// 写后取值面：delta 没被写入，仍是旧多版本。
	got := map[string]string{}
	for _, r := range baselineRows(units, decs, decs,
		func(string) map[string]bool { return map[string]bool{"lazer": true, "delta": true} }, true, 1) {
		got[r.ForkID] = r.Value
	}
	if got["delta"] != fpDelta {
		t.Errorf("delta 基线 = %q，期望实际值 %q（决定值未落地）", got["delta"], fpDelta)
	}
	if got["lazer"] != fpWant {
		t.Errorf("lazer 基线 = %q，期望决定值 %q（实际值已是决定值）", got["lazer"], fpWant)
	}

	// 缺席等价：收藏成员的 "0" 与 BaselineAbsent 同义——归一后实际值与
	// 决定值相等的，照常记决定值，不会被对账误收。
	muk, mrow := unit(string(hub.KindCollection), "coll", "m1",
		map[string]unitVal{"delta": {fp: "0"}}, nil)
	mdecs := map[unitKey]*unitDecision{muk: {
		decided: true, fp: hub.BaselineAbsent, winner: "lazer", forced: true,
		writable: map[string]bool{"delta": true},
	}}
	rows := baselineRows(map[unitKey]*unitRow{muk: mrow}, mdecs, mdecs,
		func(string) map[string]bool { return map[string]bool{"delta": true} }, true, 1)
	if len(rows) != 1 || rows[0].Value != hub.BaselineAbsent {
		t.Errorf("收藏成员基线 = %+v，期望 1 行、值为决定值 BaselineAbsent", rows)
	}
}

func TestAssembleForcedNoCarrierEmitsSkip(t *testing.T) {
	// 拍板轮对无载体的端强制推送：不能静默消失——回一条跳过项，
	// 原因在报告里可见（§1.5-4）。
	in := decideFixture(t)
	in.kinds[hub.KindScore] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "stable", "g0v0"}
	in.live = map[string]bool{"lazer": true, "stable": true, "g0v0": true}
	in.canon.scores = map[string]string{
		"d9|r9": `{"BeatmapHash":"d9","Hash":"r9","RulesetShortName":"osu"}`,
	}
	uk := unitKey{string(hub.KindScore), "d9|r9", ""}
	units := map[unitKey]*unitRow{
		uk: {cur: map[string]unitVal{"lazer": {fp: "held"}}},
	}
	forced := map[unitKey]*unitDecision{
		uk: {
			decided: true, fp: "held", winner: "lazer", forced: true,
			writable:  map[string]bool{"lazer": true, "stable": true, "g0v0": true},
			protected: map[string]bool{},
			divergent: map[string]bool{},
		},
	}
	out := assemblePlans(in, units, forced)
	if len(out.plans["stable"]) != 1 {
		t.Fatalf("stable 计划 = %+v，期望 1 项跳过（无载体）", out.plans["stable"])
	}
	it := out.plans["stable"][0]
	if it.Action != deploy.ActionSkip || it.SkipReason != deploy.NoCarrierReason("stable", "score") {
		t.Errorf("stable 项 = %+v，期望 skip + 无载体原因", it)
	}
	// 对照：有载体的端不受跳过项影响（g0v0 照常走挂接判定路径）。
	if len(out.plans["g0v0"]) != 1 {
		t.Errorf("g0v0 计划 = %+v，期望 1 项", out.plans["g0v0"])
	}
}

func TestAssembleScoreAnchoredOnHiddenDifficultyIsSkipped(t *testing.T) {
	// Hidden 是端本地字段（B7）：目标端持有该难度但被隐藏——写入器的
	// 难度索引剔除 Hidden=true，预演同口径判 skip。同一难度在 canonical
	// 载荷里非隐藏不构成赦免（按目标端自己的清单算）。
	in := decideFixture(t)
	in.kinds[hub.KindScore] = true
	in.kinds[hub.KindBeatmapSet] = true
	in.sources = []string{"lazer"}
	in.targets = []string{"lazer", "delta"}
	in.live = map[string]bool{"lazer": true, "delta": true}
	in.canon.scores = map[string]string{
		"d2|r2": `{"BeatmapHash":"d2","Hash":"r2","RulesetShortName":"osu"}`,
		"d5|r5": `{"BeatmapHash":"d5","Hash":"r5","RulesetShortName":"osu"}`,
	}
	// canonical 里 s2 的全部难度都可见；但 delta 端把 d2 藏了。
	in.canon.setVisHashes = map[string]string{"s2": "d2,d5"}
	in.setVis = map[string]map[string]string{
		"lazer": {"s2": "d2,d5"},
		"delta": {"s2": "d5"}, // d2 在 delta 端 Hidden=true，不进可见清单
	}
	in.presence = map[string]map[hub.EntityKind]map[string]string{
		"lazer": {hub.KindBeatmapSet: {"s2": ""}},
		"delta": {hub.KindBeatmapSet: {"s2": ""}},
	}
	units := map[unitKey]*unitRow{}
	for _, id := range []string{"d2|r2", "d5|r5"} {
		units[unitKey{string(hub.KindScore), id, ""}] = &unitRow{
			cur: map[string]unitVal{"lazer": {fp: "held"}},
		}
	}
	out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
	got := map[string]deploy.PlanItem{}
	for _, it := range out.plans["delta"] {
		got[it.ContentKey] = it
	}
	if it := got["d2|r2"]; it.Action != deploy.ActionSkip || it.SkipReason != deploy.ScoreMissingBeatmapReason("d2") {
		t.Errorf("锚在目标端被隐藏难度上的成绩 = %s（%q），期望 skip", it.Action, it.SkipReason)
	}
	if it := got["d5|r5"]; it.Action != deploy.ActionCreate {
		t.Errorf("锚在可见难度上的成绩 = %s（%q），期望 create", it.Action, it.SkipReason)
	}
}

// TestAssembleWeakKeyGapFillNeedsConfirm B5（§0.3 谱面集补充）：弱键疑似
// 配对用户确认前，缺席目标的自动补缺同样受门控——列入待处理，不 create
//（否则与持有另一版本的端造出同谱面双版本）。确认（evidence 置位）后
// 补缺照常；否决分裂单位（"set:<hash>"）是用户处置后的独立补缺，不受门控。
func TestAssembleWeakKeyGapFillNeedsConfirm(t *testing.T) {
	assembled := func(evidence bool) (*decideOutcome, []deploy.PlanItem) {
		in := decideFixture(t)
		in.kinds[hub.KindBeatmapSet] = true
		if evidence {
			in.evidence["meta:x"] = true
		}
		in.sources = []string{"lazer"}
		in.targets = []string{"lazer", "delta"}
		in.live = map[string]bool{"lazer": true, "delta": true}
		in.canon.sets["w1"] = true
		units := map[unitKey]*unitRow{
			{string(hub.KindBeatmapSet), "meta:x", ""}: {
				cur: map[string]unitVal{"lazer": {fp: `["w1"]`}},
			},
		}
		out := assemblePlans(in, units, decideAll(units, in.sources, in.targets))
		return out, out.plans["delta"]
	}
	out, items := assembled(false)
	for _, it := range items {
		if it.Kind == hub.KindBeatmapSet {
			t.Fatalf("弱键未确认不应给 delta 出谱面集计划项: %+v", it)
		}
	}
	if out.pending.NeedsConfirm == 0 {
		t.Errorf("弱键未确认补缺应计待确认，pending=%+v", out.pending)
	}
	_, items = assembled(true)
	found := false
	for _, it := range items {
		if it.Kind == hub.KindBeatmapSet && it.Action == deploy.ActionCreate {
			found = true
		}
	}
	if !found {
		t.Errorf("evidence 确认后应给 delta 出 create，items=%+v", items)
	}
}
