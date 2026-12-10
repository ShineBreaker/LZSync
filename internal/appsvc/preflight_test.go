package appsvc

// 勾选轮预演复核（preflightPlanItems）单测：写入器现场复核规则的预演
// 对偶——载荷口径（canonical vs 决定值 PayloadJSON）、动作分流前防线对
// update 一视同仁、legacy 端专属防线、stable 键级裁剪。夹具走内存
// decideInput + 直接灌 canonical 行（与 decide_test 同风格）。

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"lzsync/internal/deploy"
	"lzsync/internal/hub"
)

// preflightFixture 一份最小可用的判定输入面：lazer/delta/stable 三端
// 全员 live，vis 清单按集键直给。
func preflightFixture(t *testing.T) (*decideInput, *hub.Store) {
	t.Helper()
	in, h := decideFixtureWithHub(t)
	in.targets = []string{"lazer", "delta", "stable"}
	in.live = map[string]bool{"lazer": true, "delta": true, "stable": true}
	in.setVis = map[string]map[string]string{}
	in.canon.setVisHashes = map[string]string{}
	in.skinNames = map[string]map[string]string{}
	in.presence = map[string]map[hub.EntityKind]map[string]string{}
	return in, h
}

func insertModPresetRow(t *testing.T, h *hub.Store, ruleset, name, payload string) {
	t.Helper()
	if _, err := h.DB().Exec(
		`INSERT INTO mod_preset(ruleset_short_name, name, payload, origin_guid, origin_fork, first_seen, updated_at)
		 VALUES (?,?,?,?,?,0,0)`, ruleset, name, payload, "g", "lazer"); err != nil {
		t.Fatalf("灌 mod_preset: %v", err)
	}
}

func insertScoreRow(t *testing.T, h *hub.Store, beatmapHash, hash, payload string) {
	t.Helper()
	if _, err := h.DB().Exec(
		`INSERT INTO score(beatmap_hash, content_hash, payload, origin_guid, origin_fork, first_seen, updated_at)
		 VALUES (?,?,?,?,?,0,0)`, beatmapHash, hash, payload, "g", "lazer"); err != nil {
		t.Fatalf("灌 score: %v", err)
	}
}

func insertBeatmapSetRow(t *testing.T, h *hub.Store, hash, payload, originFork string) {
	t.Helper()
	if _, err := h.DB().Exec(
		`INSERT INTO beatmap_set(content_hash, payload, origin_guid, origin_fork, first_seen, updated_at)
		 VALUES (?,?,?,?,0,0)`, hash, payload, "g", originFork); err != nil {
		t.Fatalf("灌 beatmap_set: %v", err)
	}
}

func modPresetKey(ruleset, name string) string { return hub.ModPresetContentKey(ruleset, name) }

// TestPreflightForcedModPresetUsesDecisionPayload 拍板项的模组预设复核必须
// 用决定值载荷（PayloadJSON）而非 canonical：写入器执行时就是按
// PayloadJSON 写入的，canonical 含未知 mod 不构成拒绝——旧实现恒取
// canonical 会把用户拍板后执行期本来能落地的项误判 skip（预演≠执行反向）。
func TestPreflightForcedModPresetUsesDecisionPayload(t *testing.T) {
	in, h := preflightFixture(t)
	key := modPresetKey("osu", "preset-a")
	// canonical 行带目标端不认识的 mod（执行时根本不会被读到）。
	insertModPresetRow(t, h, "osu", "preset-a",
		`{"RulesetShortName":"osu","Name":"preset-a","ModsJson":"[{\"acronym\":\"ZZ_UNKNOWN\"}]"}`)
	clean := `{"RulesetShortName":"osu","Name":"preset-a","ModsJson":"[{\"acronym\":\"HD\"}]"}`
	items := []deploy.PlanItem{
		{Kind: hub.KindModPreset, ContentKey: key, Action: deploy.ActionUpdate, PayloadJSON: clean},
	}
	out := preflightPlanItems(context.Background(), in, "delta", items)
	if out[0].Action == deploy.ActionSkip {
		t.Fatalf("决定值载荷干净的拍板项被误判 skip（复核错用了 canonical 载荷）: %q", out[0].SkipReason)
	}
	// 对偶：无 PayloadJSON 的无 Winner 项按 canonical 判——未知 mod 恒拒。
	items = []deploy.PlanItem{{Kind: hub.KindModPreset, ContentKey: key, Action: deploy.ActionCreate}}
	out = preflightPlanItems(context.Background(), in, "delta", items)
	if out[0].Action != deploy.ActionSkip {
		t.Fatalf("canonical 含未知 mod 的无 Winner 项应判 skip，实际 %s", out[0].Action)
	}
}

// TestPreflightScoreUpdateAnchorChecked 写入器的成绩锚点防线在身份匹配与
// 动作分流之前：update 项同样会因缺难度被现场跳过——预演必须同判，
// 否则「预演 update 1 / 执行跳过 1」。
func TestPreflightScoreUpdateAnchorChecked(t *testing.T) {
	in, h := preflightFixture(t)
	insertScoreRow(t, h, "d-gone", "r1",
		`{"BeatmapHash":"d-gone","Hash":"r1","RulesetShortName":"osu"}`)
	key := hub.ScoreContentKey("d-gone", "r1")
	items := []deploy.PlanItem{{Kind: hub.KindScore, ContentKey: key, Action: deploy.ActionUpdate}}
	out := preflightPlanItems(context.Background(), in, "delta", items)
	if out[0].Action != deploy.ActionSkip || out[0].SkipReason != deploy.ScoreMissingBeatmapReason("d-gone") {
		t.Fatalf("锚缺失的 update 成绩 = %s（%q），期望 skip + S7 原因", out[0].Action, out[0].SkipReason)
	}
	// 对偶：同批有谱面集项补上该难度（非 skip）→ update 不被降级。
	setHash := "set-for-d-gone"
	in.canon.setVisHashes[setHash] = "d-gone"
	items = []deploy.PlanItem{
		{Kind: hub.KindScore, ContentKey: key, Action: deploy.ActionUpdate},
		{Kind: hub.KindBeatmapSet, ContentKey: setHash, Action: deploy.ActionCreate},
	}
	insertBeatmapSetRow(t, h, setHash,
		`{"Hash":"`+setHash+`","Beatmaps":[{"ID":"aaaaaaaa-0000-0000-0000-000000000001","Hash":"d-gone","RulesetShortName":"osu"}]}`, "lazer")
	out = preflightPlanItems(context.Background(), in, "delta", items)
	if out[0].Action == deploy.ActionSkip {
		t.Fatalf("同批集补锚后 update 成绩不应 skip: %q", out[0].SkipReason)
	}
}

// TestPreflightLegacyRulesetSettingKeyTrimmed stable 端只接受可无损映射到
// cfg 的规则集设置键（legacy 投放逐键裁剪恒跳过）——预演同判，且与 legacy
// 投放共用同一文案。create/update 同判（写入面无动作分流）。
func TestPreflightLegacyRulesetSettingKeyTrimmed(t *testing.T) {
	in, _ := preflightFixture(t)
	mk := func(ruleset string, variant int, key string) deploy.PlanItem {
		ck := hub.RulesetSettingContentKey(ruleset, variant, key)
		payload := fmt.Sprintf(`{"RulesetName":%q,"Variant":%d,"Key":%q,"Value":"1"}`, ruleset, variant, key)
		return deploy.PlanItem{Kind: hub.KindRulesetSetting, ContentKey: ck, Action: deploy.ActionUpdate, PayloadJSON: payload}
	}
	// lazer 的 mania ScrollSpeed 可无损映射到 stable cfg 的 ManiaSpeed
	//（inisettings 白名单）；lazer 专有键不可映射。
	okItem := mk("mania", 0, "ScrollSpeed")
	badItem := mk("mania", 0, "JudgementPosition")
	out := preflightPlanItems(context.Background(), in, "stable", []deploy.PlanItem{okItem, badItem})
	if out[0].Action == deploy.ActionSkip {
		t.Fatalf("ScrollSpeed 在 stable 可映射，不应 skip: %q", out[0].SkipReason)
	}
	if out[1].Action != deploy.ActionSkip || out[1].SkipReason != deploy.LegacyRulesetSettingKeyReason {
		t.Fatalf("不可映射键 = %s（%q），期望 skip + %q", out[1].Action, out[1].SkipReason, deploy.LegacyRulesetSettingKeyReason)
	}
}

// TestPreflightLegacyGradeSetRejected realm 目标的谱面集复核：legacy 来源
// 即 origin_fork 是文件系统端，或载荷级缺难度 Guid——两者都在写入器动作
// 分流前恒跳过，create 与 version-replace 同判。
func TestPreflightLegacyGradeSetRejected(t *testing.T) {
	in, h := preflightFixture(t)
	// origin = stable：交集来源级拒绝（不依赖载荷内容）。
	insertBeatmapSetRow(t, h, "set-legacy-origin",
		`{"Hash":"set-legacy-origin","Beatmaps":[{"ID":"aaaaaaaa-0000-0000-0000-000000000002","Hash":"d1","RulesetShortName":"osu"}]}`, "stable")
	in.canon.setOrigin["set-legacy-origin"] = "stable"
	// origin = lazer 但载荷缺 Guid：写入器载荷级兜底。
	insertBeatmapSetRow(t, h, "set-no-guid",
		`{"Hash":"set-no-guid","Beatmaps":[{"ID":"","Hash":"d2","RulesetShortName":"osu"}]}`, "lazer")
	in.canon.setOrigin["set-no-guid"] = "lazer"
	for _, action := range []deploy.Action{deploy.ActionCreate, deploy.ActionVersionReplace} {
		items := []deploy.PlanItem{
			{Kind: hub.KindBeatmapSet, ContentKey: "set-legacy-origin", Action: action},
			{Kind: hub.KindBeatmapSet, ContentKey: "set-no-guid", Action: action},
		}
		out := preflightPlanItems(context.Background(), in, "delta", items)
		if out[0].Action != deploy.ActionSkip {
			t.Errorf("%s legacy 来源集未判 skip", action)
		}
		if out[1].Action != deploy.ActionSkip || out[1].SkipReason != deploy.SetLegacyGradeReason("set-no-guid") {
			t.Errorf("%s 缺 Guid 载荷集 = %s（%q），期望 skip + 载荷级原因", action, out[1].Action, out[1].SkipReason)
		}
		// 对偶：stable 目标不受这两条约束（legacy 投放无 Guid/来源级
		// 语义）——create 两项都放行；version-replace 两项都恒跳过。
		items = []deploy.PlanItem{
			{Kind: hub.KindBeatmapSet, ContentKey: "set-legacy-origin", Action: action},
			{Kind: hub.KindBeatmapSet, ContentKey: "set-no-guid", Action: action},
		}
		out = preflightPlanItems(context.Background(), in, "stable", items)
		for i := range out {
			if action == deploy.ActionCreate {
				if out[i].Action != deploy.ActionCreate {
					t.Errorf("stable 目标 create 的集 %d 被误杀: %s（%q）", i, out[i].Action, out[i].SkipReason)
				}
			} else if out[i].Action != deploy.ActionSkip || out[i].SkipReason != deploy.LegacyVersionReplaceReason {
				t.Errorf("stable 目标 version-replace 的集 %d = %s（%q），期望 skip + %q",
					i, out[i].Action, out[i].SkipReason, deploy.LegacyVersionReplaceReason)
			}
		}
	}
}

// TestPreflightLegacySkinBypassesGuidIntersection stable 端皮肤写入只看目录
// 名冲突，没有 Guid/Protected/专有指纹拦截（目录投影无 Guid 是天然而非
// 缺陷）——realm 用的 SkinIntersectionReject 不得误杀 legacy 目标项。
func TestPreflightLegacySkinBypassesGuidIntersection(t *testing.T) {
	in, h := preflightFixture(t)
	// legacy 投影皮肤：无 Guid。
	if _, err := h.DB().Exec(
		`INSERT INTO skin(content_hash, payload, origin_guid, origin_fork, first_seen, updated_at)
		 VALUES ('sk1','{"ID":"","Hash":"sk1","Name":"My Skin","Creator":"c"}','','stable',0,0)`); err != nil {
		t.Fatalf("灌 skin: %v", err)
	}
	items := []deploy.PlanItem{{Kind: hub.KindSkin, ContentKey: "sk1", Action: deploy.ActionCreate}}
	out := preflightPlanItems(context.Background(), in, "stable", items)
	if out[0].Action == deploy.ActionSkip {
		t.Fatalf("stable 目标缺 Guid 皮肤被误杀（写入面无此防线）: %q", out[0].SkipReason)
	}
	// 同名目录在场 → 目录名防线（连 create 也拦）。
	in.skinNames["stable"] = map[string]string{"sk-other": "My Skin"}
	items = []deploy.PlanItem{{Kind: hub.KindSkin, ContentKey: "sk1", Action: deploy.ActionCreate}}
	out = preflightPlanItems(context.Background(), in, "stable", items)
	if out[0].Action != deploy.ActionSkip || out[0].SkipReason != deploy.LegacySkinSameNameReason {
		t.Fatalf("stable 同名目录皮肤 = %s（%q），期望 skip + 目录防线", out[0].Action, out[0].SkipReason)
	}
	// 对偶：realm 目标缺 Guid 恒拒（交集预检）。
	delete(in.skinNames, "stable")
	items = []deploy.PlanItem{{Kind: hub.KindSkin, ContentKey: "sk1", Action: deploy.ActionCreate}}
	out = preflightPlanItems(context.Background(), in, "delta", items)
	if out[0].Action != deploy.ActionSkip {
		t.Fatalf("realm 目标缺 Guid 皮肤应判 skip，实际 %s", out[0].Action)
	}
}

// TestPreflightMixedBatchSetDowngradeUpdatesScoreIndex 同批谱面集被预演
// 自身降级（如外部托管集）后，不能再给成绩当锚——两遍扫描的存在意义。
func TestPreflightMixedBatchSetDowngradeUpdatesScoreIndex(t *testing.T) {
	in, h := preflightFixture(t)
	// 谱面集载荷缺 Guid → 降级 skip；其难度 d1 不得再作锚。
	insertBeatmapSetRow(t, h, "set-dead",
		`{"Hash":"set-dead","Beatmaps":[{"ID":"","Hash":"d1","RulesetShortName":"osu"}]}`, "lazer")
	in.canon.setOrigin["set-dead"] = "lazer"
	in.canon.setVisHashes["set-dead"] = "d1"
	insertScoreRow(t, h, "d1", "r1", `{"BeatmapHash":"d1","Hash":"r1","RulesetShortName":"osu"}`)
	// 集项在成绩项**之后**（索引若按首遇快照构建会带上它——两遍扫描正是
	// 为了堵这个洞）。
	items := []deploy.PlanItem{
		{Kind: hub.KindScore, ContentKey: hub.ScoreContentKey("d1", "r1"), Action: deploy.ActionCreate},
		{Kind: hub.KindBeatmapSet, ContentKey: "set-dead", Action: deploy.ActionCreate},
	}
	out := preflightPlanItems(context.Background(), in, "delta", items)
	if out[1].Action != deploy.ActionSkip {
		t.Fatalf("缺 Guid 集未降级: %s", out[1].Action)
	}
	if out[0].Action != deploy.ActionSkip {
		t.Fatalf("锚在被降级集上的成绩应一并判 skip（同批锚不可用），实际 %s", out[0].Action)
	}
}

// TestRetractForcedWritableCoversPreflightSkips 预演复核把拍板项降级为
// skip 后，writable 收回使基线不记决定值（否则该项下一轮静默消失）。
func TestRetractForcedWritableCoversPreflightSkips(t *testing.T) {
	in := decideFixture(t)
	decs := map[unitKey]*unitDecision{
		{string(hub.KindScore), "d1|r1", ""}: {
			forced: true, writable: map[string]bool{"delta": true},
		},
	}
	items := []deploy.PlanItem{
		{Kind: hub.KindScore, ContentKey: "d1|r1", Action: deploy.ActionSkip, SkipReason: "x"},
		{Kind: hub.KindScore, ContentKey: "d1|r1", Action: deploy.ActionCreate}, // 同键非 skip 不影响（去重后不应同存，防御）
	}
	retractForcedWritable(in, decs, "delta", items)
	if decs[unitKey{string(hub.KindScore), "d1|r1", ""}].writable["delta"] {
		t.Fatalf("skip 项的 forced writable 未收回")
	}
	// 对偶：非 forced 判定不动。
	decs2 := map[unitKey]*unitDecision{
		{string(hub.KindScore), "d2|r2", ""}: {writable: map[string]bool{"delta": true}},
	}
	retractForcedWritable(in, decs2, "delta", []deploy.PlanItem{
		{Kind: hub.KindScore, ContentKey: "d2|r2", Action: deploy.ActionSkip},
	})
	if !decs2[unitKey{string(hub.KindScore), "d2|r2", ""}].writable["delta"] {
		t.Fatalf("非 forced 判定被误收回")
	}
}

// TestUpgradeAnchoredScoreItemsMixedBatch 混合批次升级：装配期把 Winner
// 成绩误判缺锚（同批无 Winner 谱面集看不见），终态批次里该集非 skip
// 且带锚 → 升回 create。锚仍缺/原因是别的 → 不动。
func TestUpgradeAnchoredScoreItemsMixedBatch(t *testing.T) {
	in := decideFixture(t)
	in.setVis = map[string]map[string]string{}
	in.canon.setVisHashes = map[string]string{"set-new": "d-anchor"}
	in.tombs["delta"] = map[hub.EntityKind]map[string]int64{}
	key := hub.ScoreContentKey("d-anchor", "r1")
	items := []deploy.PlanItem{
		{Kind: hub.KindScore, ContentKey: key, Action: deploy.ActionSkip,
			SkipReason: deploy.ScoreMissingBeatmapReason("d-anchor")},
		{Kind: hub.KindBeatmapSet, ContentKey: "set-new", Action: deploy.ActionCreate},
	}
	upgradeAnchoredScoreItems(in, "delta", items)
	if items[0].Action != deploy.ActionCreate || items[0].SkipReason != "" {
		t.Fatalf("混合批次缺锚成绩未升回 create: %s（%q）", items[0].Action, items[0].SkipReason)
	}
	// 对偶一：谱面集项自身是 skip（锚不可用）→ 不升级。
	items[1].Action, items[1].SkipReason = deploy.ActionSkip, "x"
	items[0].Action, items[0].SkipReason = deploy.ActionSkip, deploy.ScoreMissingBeatmapReason("d-anchor")
	upgradeAnchoredScoreItems(in, "delta", items)
	if items[0].Action != deploy.ActionSkip {
		t.Fatalf("锚集 skip 的成绩被误升回 create")
	}
	// 对偶二：跳过原因是交集拒绝 → 与批次无关，不升级。
	items[1].Action, items[1].SkipReason = deploy.ActionCreate, ""
	items[0].SkipReason = deploy.IntersectionRejectPrefix + "x"
	upgradeAnchoredScoreItems(in, "delta", items)
	if items[0].Action != deploy.ActionSkip {
		t.Fatalf("交集拒绝的成绩被误升回 create")
	}
}

// TestPreflightScoreUsesDecisionPayload 拍板项的成绩复核按决定值载荷
// （PayloadJSON，写入器同序）而非 canonical：canonical 干净、决定值含目标
// 端不认识的 mod 时，执行期写入器会按交集跳过，预演同判。
func TestPreflightScoreUsesDecisionPayload(t *testing.T) {
	in, h := preflightFixture(t)
	key := hub.ScoreContentKey("d-mod", "r-mod")
	score := func(mods string) string {
		return fmt.Sprintf(`{"BeatmapHash":"d-mod","Hash":"r-mod","RulesetShortName":"osu","ModsJson":%q}`, mods)
	}
	insertScoreRow(t, h, "d-mod", "r-mod", score(`[{"acronym":"HD"}]`))
	in.canon.setVisHashes["set-mod"] = "d-mod"
	in.presence["delta"] = map[hub.EntityKind]map[string]string{hub.KindBeatmapSet: {"set-mod": ""}}
	in.setVis["delta"] = map[string]string{"set-mod": "d-mod"}
	items := []deploy.PlanItem{{Kind: hub.KindScore, ContentKey: key, Action: deploy.ActionUpdate}}
	if out := preflightPlanItems(context.Background(), in, "delta", items); out[0].Action == deploy.ActionSkip {
		t.Fatalf("canonical 干净的无载荷项不应 skip: %q", out[0].SkipReason)
	}
	items = []deploy.PlanItem{{Kind: hub.KindScore, ContentKey: key, Action: deploy.ActionUpdate,
		PayloadJSON: score(`[{"acronym":"ZZ_UNKNOWN"}]`)}}
	out := preflightPlanItems(context.Background(), in, "delta", items)
	if out[0].Action != deploy.ActionSkip || !strings.HasPrefix(out[0].SkipReason, deploy.IntersectionRejectPrefix) {
		t.Fatalf("决定值载荷含未知 mod 的拍板项 = %s（%q），期望交集拒绝 skip", out[0].Action, out[0].SkipReason)
	}
}

// TestPreflightSkinUsesDecisionPayload 皮肤版：决定值载荷是 Protected 内置
// 皮肤时，写入器按指纹防线跳过，预演同判；canonical 非 Protected。
func TestPreflightSkinUsesDecisionPayload(t *testing.T) {
	in, h := preflightFixture(t)
	skin := func(protected bool) string {
		return fmt.Sprintf(`{"ID":"sk-dec-1111-2222-3333-444444444444","Hash":"sk-dec","Name":"Decision Skin","Creator":"c","Protected":%t}`, protected)
	}
	if _, err := h.DB().Exec(
		`INSERT INTO skin(content_hash, payload, origin_guid, origin_fork, first_seen, updated_at)
		 VALUES ('sk-dec',?, 'g', 'lazer', 0, 0)`, skin(false)); err != nil {
		t.Fatalf("灌 skin: %v", err)
	}
	items := []deploy.PlanItem{{Kind: hub.KindSkin, ContentKey: "sk-dec", Action: deploy.ActionUpdate}}
	if out := preflightPlanItems(context.Background(), in, "delta", items); out[0].Action == deploy.ActionSkip {
		t.Fatalf("canonical 非 Protected 的无载荷项不应 skip: %q", out[0].SkipReason)
	}
	items = []deploy.PlanItem{{Kind: hub.KindSkin, ContentKey: "sk-dec", Action: deploy.ActionUpdate,
		PayloadJSON: skin(true)}}
	out := preflightPlanItems(context.Background(), in, "delta", items)
	if out[0].Action != deploy.ActionSkip || !strings.Contains(out[0].SkipReason, "Protected") {
		t.Fatalf("决定值载荷为 Protected 的拍板项 = %s（%q），期望 skip", out[0].Action, out[0].SkipReason)
	}
}

// TestPreflightBatchSameNameSkin 同批两条同名不同内容键的皮肤：写入器按
// 内容键升序执行，第二条新建时被同名防线拦下——预演同判（先到先得）。
func TestPreflightBatchSameNameSkin(t *testing.T) {
	in, h := preflightFixture(t)
	skin := func(hash string) string {
		return fmt.Sprintf(`{"ID":"%s-1111-2222-3333-444444444444","Hash":%q,"Name":"Twin Skin","Creator":"c"}`, hash, hash)
	}
	for _, hash := range []string{"sk-twin-a", "sk-twin-b"} {
		if _, err := h.DB().Exec(
			`INSERT INTO skin(content_hash, payload, origin_guid, origin_fork, first_seen, updated_at)
			 VALUES (?, ?, 'g', 'lazer', 0, 0)`, hash, skin(hash)); err != nil {
			t.Fatalf("灌 skin %s: %v", hash, err)
		}
	}
	// 逆序给出（b 在前）：占名仍按内容键升序，a 先得。
	items := []deploy.PlanItem{
		{Kind: hub.KindSkin, ContentKey: "sk-twin-b", Action: deploy.ActionCreate},
		{Kind: hub.KindSkin, ContentKey: "sk-twin-a", Action: deploy.ActionCreate},
	}
	out := preflightPlanItems(context.Background(), in, "delta", items)
	if out[1].Action != deploy.ActionCreate {
		t.Fatalf("内容键小的 sk-twin-a 应放行: %s（%q）", out[1].Action, out[1].SkipReason)
	}
	if out[0].Action != deploy.ActionSkip || out[0].SkipReason != deploy.SkinSameNameReason("Twin Skin") {
		t.Fatalf("同批后到的 sk-twin-b = %s（%q），期望同名防线 skip", out[0].Action, out[0].SkipReason)
	}
}

// TestForcedUpdateIsNoop 拍板项就地更新的空转判定：目标端当前投影在写面
// 上等于决定值载荷即空转（写入器只会按重续判定跳过）。PP 是端本地字段
// 不在写面内；交集适配后的形态才是比较对象。
func TestForcedUpdateIsNoop(t *testing.T) {
	in, h := preflightFixture(t)
	const key = "d-noop|r-noop"
	score := func(total int64, pp, stats string) string {
		return fmt.Sprintf(`{"BeatmapHash":"d-noop","Hash":"r-noop","RulesetShortName":"osu","TotalScore":%d,"PP":%s,"StatisticsJson":%q}`,
			total, pp, stats)
	}
	seed := func(fork string, pp string) {
		t.Helper()
		if _, err := h.DB().Exec(
			`INSERT INTO presence(fork_id, kind, content_key, local_values, collected_at) VALUES (?, 'score', ?, ?, 1)`,
			fork, key, score(100, pp, "{}")); err != nil {
			t.Fatalf("灌 presence: %v", err)
		}
	}
	seed("delta", "1")
	seed("lazer", "2")
	// 两端只有 PP 不同（端本地字段）：空转。
	if !forcedUpdateIsNoop(in, "delta", "lazer", hub.KindScore, key, score(100, "9.5", "{}")) {
		t.Error("仅 PP 不同应判空转")
	}
	// 写面字段不同：不是空转。
	if forcedUpdateIsNoop(in, "delta", "lazer", hub.KindScore, key, score(200, "1", "{}")) {
		t.Error("TotalScore 不同不应判空转")
	}
	// 目标投影缺失（缺席）：不是空转（走补缺路径）。
	if forcedUpdateIsNoop(in, "g0v0", "lazer", hub.KindScore, key, score(100, "1", "{}")) {
		t.Error("目标无投影不应判空转")
	}
	// 决定值的 Statistics 含目标端不认识的键：执行期先适配再比较，目标行
	// 里存的就是适配后的形态——判空转。
	if !forcedUpdateIsNoop(in, "delta", "lazer", hub.KindScore, key, score(100, "1", `{"zz_unknown":1}`)) {
		t.Error("交集适配后与目标一致应判空转")
	}
	// 皮肤：Name/Creator 等写面相同即空转。
	skin := func(name string) string {
		return fmt.Sprintf(`{"ID":"sk-noop-1111-2222-3333-444444444444","Hash":"sk-noop","Name":%q,"Creator":"c"}`, name)
	}
	for fork, name := range map[string]string{"delta": "Same", "lazer": "Same"} {
		if _, err := h.DB().Exec(
			`INSERT INTO presence(fork_id, kind, content_key, local_values, collected_at) VALUES (?, 'skin', 'sk-noop', ?, 1)`,
			fork, skin(name)); err != nil {
			t.Fatalf("灌 skin presence: %v", err)
		}
	}
	if !forcedUpdateIsNoop(in, "delta", "lazer", hub.KindSkin, "sk-noop", skin("Same")) {
		t.Error("皮肤写面相同应判空转")
	}
	if forcedUpdateIsNoop(in, "delta", "lazer", hub.KindSkin, "sk-noop", skin("Renamed")) {
		t.Error("皮肤 Name 不同不应判空转")
	}
}

// TestScoreAnchorIndexWrittenState 挂接索引按写后状态逐来源汇总（六审
// 实测的两处边界）：就地刷新的旧集不再贡献锚点，但同一难度哈希若仍由
// 别的集持有则照常贡献——扣减按来源集进行，不做哈希级覆盖；update 只写
// 标量、恢复项现场可能只剩软删行，都不并入 canonical 可见清单，免得把
// 目标端本地隐藏的难度当成锚。夹具：目标端 delta 持 set-a（h1,h2）与
// set-b（h2，与 set-a 共享）；set-a 的 canonical 可见清单多出一个 delta
// 本地隐藏的 hx。
func TestScoreAnchorIndexWrittenState(t *testing.T) {
	const (
		guidShared = "79111111-2222-4333-8444-555555555558"
		guidOther  = "79222222-3333-4333-8444-555555555558"
	)
	setItem := func(action deploy.Action, key, old string, restore bool) deploy.PlanItem {
		return deploy.PlanItem{Kind: hub.KindBeatmapSet, ContentKey: key, OldContentKey: old,
			Action: action, Restore: restore}
	}
	for _, tc := range []struct {
		name    string
		newGuid string // canonical 新版本 set-a2 的 Guid：与目标端旧集相同 → 写入器就地刷新
		items   []deploy.PlanItem
		want    string // 写后可见难度（升序逗号列表）
	}{
		{
			name:    "就地刷新：旧集难度不再贡献，别的集共享的难度照常",
			newGuid: guidShared,
			items:   []deploy.PlanItem{setItem(deploy.ActionVersionReplace, "set-a2", "set-a", false)},
			want:    "h2,h3",
		},
		{
			name:    "不同 Guid：软删旧集，难度行保留",
			newGuid: guidOther,
			items:   []deploy.PlanItem{setItem(deploy.ActionVersionReplace, "set-a2", "set-a", false)},
			want:    "h1,h2,h3",
		},
		{
			name:    "update 只写标量：不并入 canonical（本地隐藏的 hx 不当锚）",
			newGuid: guidShared,
			items:   []deploy.PlanItem{setItem(deploy.ActionUpdate, "set-a", "", false)},
			want:    "h1,h2",
		},
		{
			name:    "恢复项：现场可见难度无从预演，按缺席",
			newGuid: guidShared,
			items:   []deploy.PlanItem{setItem(deploy.ActionCreate, "set-r", "", true)},
			want:    "h1,h2",
		},
		{
			name:    "新建：按 canonical 可见清单",
			newGuid: guidShared,
			items:   []deploy.PlanItem{setItem(deploy.ActionCreate, "set-n", "", false)},
			want:    "h1,h2,hn",
		},
		{
			name:    "skip 项不落地：不贡献",
			newGuid: guidShared,
			items:   []deploy.PlanItem{setItem(deploy.ActionSkip, "set-n", "", false)},
			want:    "h1,h2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, h := preflightFixture(t)
			insertBeatmapSetRow(t, h, "set-a2", fmt.Sprintf(`{"ID":%q,"Hash":"set-a2"}`, tc.newGuid), "lazer")
			in.presence["delta"] = map[hub.EntityKind]map[string]string{
				hub.KindBeatmapSet: {
					"set-a": fmt.Sprintf(`{"ID":%q,"Hash":"set-a"}`, guidShared),
					"set-b": `{"ID":"79333333-4444-4333-8333-333333333333","Hash":"set-b"}`,
				},
			}
			in.setVis["delta"] = map[string]string{"set-a": "h1,h2", "set-b": "h2"}
			in.canon.setVisHashes["set-a"] = "h1,h2,hx"
			in.canon.setVisHashes["set-a2"] = "h3"
			in.canon.setVisHashes["set-r"] = "hr"
			in.canon.setVisHashes["set-n"] = "hn"

			// 只数值为 true 的键：被移出的哈希在旧实现里是「键在、值为
			// false」，按键集合比对会把它们误算成仍在场。
			var visible []string
			for h, ok := range scoreAnchorIndex(in, "delta", tc.items) {
				if ok {
					visible = append(visible, h)
				}
			}
			sort.Strings(visible)
			if got := strings.Join(visible, ","); got != tc.want {
				t.Errorf("写后可见难度 = %q，期望 %q", got, tc.want)
			}
		})
	}
}
