package deploy

// §5.4 目标端兼容过滤的成绩面（表前两行的成绩规则）：mods acronym
// 白名单（宁拒勿杀）与 StatisticsJson/MaximumStatisticsJson 的目标端
// HitResult 键白名单（过滤后写，解析失败整条跳过，D7）。判定/转换是
// 纯函数——预演（对账/计划面复用）与执行期现场复核（§3.3）共用同一
// 实现，两处判定天然一致。规则数据全部来自 ForkProfile（§4.3：内核
// 不知道任何具体 fork）。

import (
	"encoding/json"
	"fmt"
	"strings"

	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// ExternalSetHash 同 externalSetHash，供判定面在装配前预演（hub 已收的
// 外部托管集行永不投放）。
func ExternalSetHash(hash string) bool { return externalSetHash(hash) }

// ExternalSetReason 外部托管集的跳过原因（writer 现场复核与预演共用）。
func ExternalSetReason(hash string) string {
	return fmt.Sprintf("谱面集 %s 是外部托管集（Hash 为路径编码而非内容哈希，files/ 无字节），不投放（D5）", hashPrefix(hash))
}

// externalSetHash 判定内容键是否外部托管集的路径编码 Hash（任一注册
// fork 的 ExtSetHashPrefix 前缀命中，§4.3 数据化）。预演（BuildPlan）
// 与执行期（beatmapSetWriter.exec 防线）共用，两处一致（§3.3）。
func externalSetHash(hash string) bool {
	for _, p := range forks.All() {
		if p.ExtSetHashPrefix != "" && strings.HasPrefix(hash, p.ExtSetHashPrefix) {
			return true
		}
	}
	return false
}

// apiMod 是 ModsJson（APIMod[] JSON，lazer-baseline §2.7）的最小解码面：
// 白名单只消费 acronym（Ordinal 区分大小写，fork-comparison D7）。
type apiMod struct {
	Acronym string `json:"acronym"`
}

// ---- 键位动作号两端同值同名判定（D20，§5.4） ----

// keyBindingActionAllowed D20：键位行投放前核对 ActionInt 在源端与目标端
// 是不是同一个动作——两端枚举在该值上的成员名相同才放行。成员总数相同
// 不代表编号对应（g0v0 的 GlobalAction 自值 13 起整体比官方大 1；delta 是
// 官方的前缀子集，尾部新增全缺，fork-comparison D20）。
// 枚举成员名表落 ForkProfile.KeyBindingAction（四端 2026-12-11 逐成员核对，
// 见该字段注释）；任一端未取样或 fork 未注册 → 放行（不可判定）。
// ActionInt 为负恒拒（枚举值域非负，负值是坏数据）。
func keyBindingActionAllowed(originFork, targetFork string, kb hub.KeyBinding) (bool, string) {
	if kb.ActionInt < 0 {
		return false, fmt.Sprintf("键位 ActionInt=%d 为负（枚举值域非负，坏数据）", kb.ActionInt)
	}
	src, srcOK := forks.Profile(originFork)
	dst, dstOK := forks.Profile(targetFork)
	if !srcOK || !dstOK {
		return true, ""
	}
	srcName, srcSampled := src.KeyBindingActionName(kb.RulesetName, kb.ActionInt)
	dstName, dstSampled := dst.KeyBindingActionName(kb.RulesetName, kb.ActionInt)
	switch {
	case srcSampled && srcName == "":
		return false, fmt.Sprintf("键位 ActionInt=%d 超出源端 %s 枚举域（D20 越域跳过）",
			kb.ActionInt, originFork)
	case dstSampled && dstName == "":
		return false, fmt.Sprintf("键位 ActionInt=%d 超出目标端 %s 枚举域（D20 越域跳过）",
			kb.ActionInt, targetFork)
	case srcSampled && dstSampled && srcName != dstName:
		return false, fmt.Sprintf("键位 ActionInt=%d 在 %s 是 %s、在 %s 是 %s，不是同一动作（D20 编号错位跳过）",
			kb.ActionInt, originFork, srcName, targetFork, dstName)
	}
	return true, ""
}

// adaptModPresetModsForTarget D7：ModPreset 的 ModsJson（APIMod[] JSON）
// 过目标端 mod 白名录，名录外（或解析失败）整条拒绝——白名单制宁拒勿杀
// （§5.4 任意端行，与成绩 mods 同一规则面）。targetFork 未注册时保守拒绝。
// 空串（无 mod 的预设）放行。
func adaptModPresetModsForTarget(mp hub.ModPreset, targetFork string) (rejectReason string) {
	p, ok := forks.Profile(targetFork)
	if !ok {
		return fmt.Sprintf("目标 fork %q 未注册，无法判定模组预设兼容性（跳过）", targetFork)
	}
	if mp.ModsJson == "" {
		return ""
	}
	allowed := make(map[string]bool, len(p.ModAcronyms))
	for _, a := range p.ModAcronyms {
		allowed[a] = true
	}
	var mods []apiMod
	if err := json.Unmarshal([]byte(mp.ModsJson), &mods); err != nil {
		return fmt.Sprintf("模组预设 %q 的 ModsJson 无法解析（整条跳过，D7）: %v", mp.Name, err)
	}
	for _, m := range mods {
		if !allowed[m.Acronym] {
			return fmt.Sprintf("模组预设 %q 含目标端不认识的 mod %q（白名单制宁拒勿杀，整条跳过，D7）",
				mp.Name, m.Acronym)
		}
	}
	return ""
}

// skipReasonStatsKeyDropped 是键级过滤（整条仍落地）的计数原因——被
// 过滤的每个未知 HitResult 键计 1 次（§1.5-4 不静默吞）。
const skipReasonStatsKeyDropped = "成绩 Statistics 含目标端不认识的 HitResult 键（过滤后写入，D7）"

// ---- 预演与执行期共用的跳过原因 ----
//
// 一轮同步的预演（appsvc 装配）把执行期必然跳过的项直接以 ActionSkip 进
// 计划，预览的「跳过」才与结果报告对得上。文案只在这里构造，两处逐字一致。

// ScoreEmptyBeatmapReason 成绩没有谱面锚点（§5.2-2）。
const ScoreEmptyBeatmapReason = "成绩 BeatmapHash 为空（无谱面锚点，不落地悬空行）"

// ScoreMissingBeatmapReason 成绩的谱面锚点在目标端不存在（§5.2-3，S7）。
func ScoreMissingBeatmapReason(beatmapHash string) string {
	return fmt.Sprintf("目标库缺少对应谱面 Hash %s（成绩跳过，S7 不落地悬空行）", hashPrefix(beatmapHash))
}

// SkinSameNameReason 目标端已有同名不同内容键的皮肤（跨端 Name 弱键防线，
// writer_skin 的 sameNameDifferentHash）。
func SkinSameNameReason(name string) string {
	return fmt.Sprintf("目标已有同名皮肤 %q（不同内容键，疑跨端同皮肤变体），跳过防重复；确需导入请改名", name)
}

// LegacySkinSameNameReason legacy 端已有同名皮肤目录。
const LegacySkinSameNameReason = "目标端已有同名皮肤目录（Name 弱键配对，不覆盖）"

// LegacyVersionReplaceReason legacy 端不做谱面集版本替换。
const LegacyVersionReplaceReason = "目标端已持有该谱面的不同版本（替换走确认流程，不自动写入）"

// LegacyRulesetSettingKeyReason stable 端不支持该规则集设置键（cfg 无可
// 无损映射项）。legacy 投放与勾选预演复核共用，两处逐字一致。
const LegacyRulesetSettingKeyReason = "stable 端不支持该规则集设置键"

// SetLegacyGradeReason 谱面集载荷难度缺 Guid（legacy 端投影）的跳过原因
// （beatmapSetWriter.exec 的载荷级兜底与勾选预演复核共用）。
func SetLegacyGradeReason(hash string) string {
	return fmt.Sprintf("谱面集 %s 载荷难度缺 Guid（legacy 端投影），realm 端不投放", hashPrefix(hash))
}

// NoCarrierReason 目标端没有该板块的投放载体（ForkProfile.NoDeploy）。
func NoCarrierReason(targetFork, kind string) string {
	return fmt.Sprintf("%s 端不支持%s，没有投放载体", targetFork, kindNameForReason(kind))
}

// kindNameForReason 实体类的中文板块名（跳过原因给人看；术语表
// GLOSSARY.md 固定名词）。未知类原样回退。
func kindNameForReason(kind string) string {
	switch hub.EntityKind(kind) {
	case hub.KindBeatmapSet:
		return "谱面集"
	case hub.KindScore:
		return "成绩"
	case hub.KindSkin:
		return "皮肤"
	case hub.KindCollection:
		return "收藏夹"
	case hub.KindKeyBinding:
		return "键位"
	case hub.KindRulesetSetting:
		return "规则集设置"
	case hub.KindModPreset:
		return "模组预设"
	}
	return kind
}

// LegacySkinDirName legacy 端皮肤目录名（皮肤名的文件系统安全形态）。
func LegacySkinDirName(name string) string { return sanitizeDirComponent(name) }

// adaptScoreForTarget 按目标 fork 的 Profile 白名单适配成绩 JSON：
// 返回的 hub.Score 已把 Statistics/MaximumStatistics 替换为键过滤后的
// 重序列化结果（键排序、确定性输出，与写面对偶）；rejectReason 非空
// = 整条拒绝（跳过计数的人话原因）。targetFork 未注册时保守拒绝。
func adaptScoreForTarget(sc hub.Score, targetFork string) (adapted hub.Score, droppedKeys int, rejectReason string) {
	p, ok := forks.Profile(targetFork)
	if !ok {
		return sc, 0, fmt.Sprintf("目标 fork %q 未注册，无法判定成绩兼容性（跳过）", targetFork)
	}
	// D8 市场行（§5.4 任意端行）：成绩指向的规则集是市场行（OnlineID ≥
	// 目标端市场下界且下界 >0）——宿主服务器产物，不向任何端导出。判定
	// 用的下界是目标端 Profile 的（市场面只存在于 g0v0）；推向非市场端时
	// 由 RulesetIntersectionReject 的规则集名解析拦截兜底。
	if p.MarketRulesetMinOnlineID > 0 && sc.RulesetOnlineID >= p.MarketRulesetMinOnlineID {
		return sc, 0, fmt.Sprintf("成绩 %s 指向规则集市场行（OnlineID %d ≥ %d，D8 不导出）",
			hashPrefix(sc.Hash), sc.RulesetOnlineID, p.MarketRulesetMinOnlineID)
	}
	// R7 判定档（§5.4 非 Ez 端行）：判定语义列非 0 的成绩在无判定列的目标
	// 端重算会错——拒绝。目标端有判定列（Ez 系，ScoreJudgeColumns 非空）
	// 放行，列值随行带走（writer_score 白名单含此两列）。
	if (sc.JudgeMode != 0 || sc.HealthMode != 0) && len(p.ScoreJudgeColumns) == 0 {
		return sc, 0, fmt.Sprintf("成绩 %s 是判定档成绩（JudgeMode=%d/HealthMode=%d，目标端无判定语义，R7 不导出）",
			hashPrefix(sc.Hash), sc.JudgeMode, sc.HealthMode)
	}
	allowedMods := make(map[string]bool, len(p.ModAcronyms))
	for _, a := range p.ModAcronyms {
		allowedMods[a] = true
	}
	if sc.ModsJson != "" {
		var mods []apiMod
		if err := json.Unmarshal([]byte(sc.ModsJson), &mods); err != nil {
			return sc, 0, fmt.Sprintf("成绩 %s 的 ModsJson 无法解析（整条跳过，D7）: %v",
				hashPrefix(sc.Hash), err)
		}
		for _, m := range mods {
			if !allowedMods[m.Acronym] {
				return sc, 0, fmt.Sprintf("成绩 %s 含目标端不认识的 mod %q（白名单制宁拒勿杀，整条跳过，D7）",
					hashPrefix(sc.Hash), m.Acronym)
			}
		}
	}
	allowedKeys := make(map[string]bool, len(p.StatisticsKeys))
	for _, k := range p.StatisticsKeys {
		allowedKeys[k] = true
	}
	out := sc
	filter := func(field, in string) (string, int, string) {
		if in == "" {
			return "", 0, ""
		}
		var stats map[string]int
		if err := json.Unmarshal([]byte(in), &stats); err != nil {
			return "", 0, fmt.Sprintf("成绩 %s 的 %s 无法解析（整条跳过，D7）: %v",
				hashPrefix(sc.Hash), field, err)
		}
		kept := make(map[string]int, len(stats))
		dropped := 0
		for k, v := range stats {
			if allowedKeys[k] {
				kept[k] = v
			} else {
				dropped++
			}
		}
		if dropped == 0 {
			return in, 0, "" // 全键已知：原文原样（过滤是恒等变换，不重排）
		}
		// 有键被滤：重序列化过滤后的键集（map 按键排序，输出确定性——
		// 重续判定 matchesCanonical 比较稳定）。
		b, err := json.Marshal(kept)
		if err != nil {
			return "", 0, fmt.Sprintf("成绩 %s 的 %s 重序列化失败（整条跳过）: %v",
				hashPrefix(sc.Hash), field, err)
		}
		return string(b), dropped, ""
	}
	stats, dropped, reject := filter("StatisticsJson", sc.StatisticsJson)
	if reject != "" {
		return sc, 0, reject
	}
	out.StatisticsJson = stats
	maxStats, droppedMax, reject := filter("MaximumStatisticsJson", sc.MaximumStatisticsJson)
	if reject != "" {
		return sc, 0, reject
	}
	out.MaximumStatisticsJson = maxStats
	return out, dropped + droppedMax, ""
}

// ---- 全局交集（§0-B3/G6） ----
//
// 一轮同步的写入面必须满足**全部**目标端（含运行中被跳过的端）的静态
// 兼容性：任一端拒绝，所有端都不写。以下三个 peer 版判定与单端版同构：
// 目标端自身先判（其拒绝保持原有原因文本，不加前缀）；其余 peer 逐端
// 判定，拒绝时原因加 IntersectionRejectPrefix 前缀并点名拒绝端。

// adaptScoreForIntersection 成绩的交集适配：先按目标端适配，再逐 peer
// 适配（键过滤在已过滤形态上累积 = 各端白名单的键级交集，所有目标写同一
// 形态）；任一端拒绝（mod 名录外 / JSON 解析失败）→ 整条跳过。
func adaptScoreForIntersection(sc hub.Score, targetFork string, peers []string) (adapted hub.Score, droppedKeys int, rejectReason string) {
	out, dropped, reject := adaptScoreForTarget(sc, targetFork)
	if reject != "" {
		return sc, 0, reject
	}
	total := dropped
	for _, f := range peers {
		if f == targetFork {
			continue
		}
		a, d, r := adaptScoreForTarget(out, f)
		if r != "" {
			return sc, 0, IntersectionRejectPrefix + f + " 不支持 — " + r
		}
		out = a
		total += d
	}
	return out, total, ""
}

// adaptModPresetForIntersection 模组预设的交集判定：任一端 mod 名录外 →
// 整条拒绝（peer 拒绝加前缀）。
func adaptModPresetForIntersection(mp hub.ModPreset, targetFork string, peers []string) (rejectReason string) {
	if r := adaptModPresetModsForTarget(mp, targetFork); r != "" {
		return r
	}
	for _, f := range peers {
		if f == targetFork {
			continue
		}
		if r := adaptModPresetModsForTarget(mp, f); r != "" {
			return IntersectionRejectPrefix + f + " 不支持 — " + r
		}
	}
	return ""
}

// keyBindingActionAllowedIntersection 键位的交集判定：源端×目标端之外，再
// 逐 peer 检查（D20 同值同名判定的交集面）；任一端不接受 → 跳过（peer
// 拒绝加前缀）。
func keyBindingActionAllowedIntersection(originFork, targetFork string, peers []string, kb hub.KeyBinding) (bool, string) {
	if ok, reject := keyBindingActionAllowed(originFork, targetFork, kb); !ok {
		return false, reject
	}
	for _, f := range peers {
		if f == targetFork {
			continue
		}
		if ok, reject := keyBindingActionAllowed(originFork, f, kb); !ok {
			return false, IntersectionRejectPrefix + f + " 不支持 — " + reject
		}
	}
	return true, ""
}

// ---- 裁决期交集预检（§0-B3/G7：appsvc 三方判定在计划装配前按单位过滤） ----
//
// 以下导出判定与执行期交集函数同构，但无「目标端自身」语境（判定层在
// 单位级一次判全部 peers——任一 peer 拒绝即该单位不进任何端的计划，
// 原因统一带 IntersectionRejectPrefix 以便计入 Pending.Unsupported）。

// ScoreIntersectionReject 成绩对全部目标端的兼容性预检：规则集可解析性
//（G11 后专有规则集成绩也进 hub，靠此拦截出口）+ 逐 peer 跑
// adaptScoreForTarget 的拒绝面（mod 名录外 / StatisticsJson 解析失败），
// 首个拒绝返回带前缀原因；全过返回空串。
func ScoreIntersectionReject(sc hub.Score, peers []string) string {
	if r := RulesetIntersectionReject(sc.RulesetShortName, peers); r != "" {
		return r
	}
	for _, f := range peers {
		if _, _, r := adaptScoreForTarget(sc, f); r != "" {
			return IntersectionRejectPrefix + f + " 不支持 — " + r
		}
	}
	return ""
}

// SkinIntersectionReject 皮肤对全部目标端的兼容性预检（§0.2-B1 收全的
// 出口对偶）：Protected 内置皮肤、命中任一已注册 fork 专有指纹的皮肤、
// 以及缺 Guid 的载荷（legacy 端目录投影——realm Skin 行以 Guid 为主键，
// 空主键第二行即撞）永不导出。peers 形参为同构签名留位——规则本身与端
// 无关。
func SkinIntersectionReject(sk hub.Skin, peers []string) string {
	if sk.ID == "" {
		return fmt.Sprintf("皮肤 %q 载荷缺 Guid（legacy 端目录投影），realm 端不投放", sk.Name)
	}
	if sk.Protected {
		return fmt.Sprintf("皮肤 %q 是 Protected 内置皮肤（固定 Guid 四端自备，不投放）", sk.Name)
	}
	for _, p := range forks.All() {
		for _, f := range p.OwnSkins {
			if f.Guid != "" && sk.ID == f.Guid {
				return fmt.Sprintf("皮肤 %q 命中 fork %s 专有指纹（Guid 等值），属宿主自备物不投放", sk.Name, p.ID)
			}
			if f.Name != "" && f.Creator != "" && f.Name == sk.Name && f.Creator == sk.Creator {
				return fmt.Sprintf("皮肤 %q 命中 fork %s 专有指纹（Name+Creator），属宿主自备物不投放", sk.Name, p.ID)
			}
		}
	}
	return ""
}

// SetLegacyOriginReject 谱面集载荷来源为 legacy（文件系统）端时的全局
// 交集拒绝（§0-B3「任一端拒绝即不向任何端导出」）：legacy 收集器从
// osu!.db / Songs 解析的载荷没有难度 Guid、星数、日期（投放后客户端尚未
// 导入时连 BeatmapID 都是 0），写进 realm 端要么撞空 Guid 主键整批回滚
// （真机 Ez2Lazer 现场：第 4 批起每轮中止，皮肤等后续板块永远 NotRun），
// 要么落下客户端会去"修正"的空壳行。非 legacy / 未登记来源放行。
func SetLegacyOriginReject(originFork string) string {
	if p, ok := forks.Profile(originFork); ok && p.Storage == forks.StorageLegacy {
		return fmt.Sprintf("谱面集载荷来自 legacy 端 %s（无难度 Guid/星数/日期），realm 端不投放；请在 realm 端导入后再同步", originFork)
	}
	return ""
}

// SetLegacyGradePayload 载荷级同款判定（写入器兜底，不依赖 hub 的
// origin_fork）：任一难度缺 Guid 即视为 legacy 级载荷。
func SetLegacyGradePayload(bs hub.BeatmapSet) bool {
	for i := range bs.Beatmaps {
		if bs.Beatmaps[i].ID == "" {
			return true
		}
	}
	return false
}

// ModPresetIntersectionReject 模组预设对全部目标端的兼容性预检
// （adaptModPresetModsForTarget 的 peer 版）。
func ModPresetIntersectionReject(mp hub.ModPreset, peers []string) string {
	for _, f := range peers {
		if r := adaptModPresetModsForTarget(mp, f); r != "" {
			return IntersectionRejectPrefix + f + " 不支持 — " + r
		}
	}
	return ""
}

// KeyBindingIntersectionReject 键位对全部目标端的动作号预检（D20：每个
// 目标端上都必须与来源端是同一个动作）：originFork 是裁决决定值的来源端；
// ActionInt 为负恒拒（坏数据不加前缀）。
func KeyBindingIntersectionReject(originFork string, peers []string, kb hub.KeyBinding) string {
	if kb.ActionInt < 0 {
		return fmt.Sprintf("键位 ActionInt=%d 为负（枚举值域非负，坏数据）", kb.ActionInt)
	}
	for _, f := range peers {
		if ok, r := keyBindingActionAllowed(originFork, f, kb); !ok {
			return IntersectionRejectPrefix + f + " 不支持 — " + r
		}
	}
	return ""
}

// RulesetIntersectionReject 规则集名对全部目标端的可解析性预检（§0-B3
// 全局交集在「规则集行」上的静态近似）：短名须在每端 official ∪
// OwnRulesets 内，或该端有市场规则集面（MarketRulesetMinOnlineID>0，
// 动态名录静态不可枚举——放行，真缺时执行期失败如实上报）；任一端
// 不可解析 → 带前缀原因。
func RulesetIntersectionReject(rulesetName string, peers []string) string {
	if _, ok := officialRulesets[rulesetName]; ok {
		return "" // 官方四集全部端可解析
	}
	for _, f := range peers {
		p, ok := forks.Profile(f)
		if !ok {
			return IntersectionRejectPrefix + f + " 不支持 — 该 fork 未注册，规则集可解析性不可判定"
		}
		if p.MarketRulesetMinOnlineID > 0 {
			continue // 市场规则集名录动态——静态放行，执行期兜底
		}
		own := false
		for _, r := range p.OwnRulesets {
			if r == rulesetName {
				own = true
				break
			}
		}
		if !own {
			return IntersectionRejectPrefix + f + " 不支持 — 规则集 " + rulesetName + " 在该端不可解析"
		}
	}
	return ""
}
