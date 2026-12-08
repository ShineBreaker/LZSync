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
