package deploy

// 写面比较（预演-执行对偶的比较面）：写入器对「已存在同键行」做就地更新
// 前先比重续判定——目标行与传入载荷在**写入器会写的列**上相等即跳过。
// 这里把那张比较面抽成不依赖 realm 对象的纯函数，供预演在发出拍板项前
// 判断「这条就地更新是不是空转」：目标端当前投影（presence）已在写面
// 上等于决定值载荷时，写入器只会按重续判定跳过，预演就不该把它计入
// 「将写入」。
//
// 对偶关系是硬约束：scoreWriter.matchesCanonical / skinWriter.matchesCanonical
// 比哪些列，这里就必须比哪些列（不写的列不比——ID/Hash 键面、Files、
// 异域更新的 S8 三列、端本地的 PP）。BeatmapHash 列不在比较面：写入器
// 比的是 BeatmapInfo 关系目标，仅当投影不带关系信息时才退回用该列近似。
// TestScoreWriteFaceMatchesWriterResumeCheck 用真实 realm 行机械核对。

import (
	"slices"

	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// SkinWriteFaceEqual 两份皮肤载荷在写入器的写面上是否相等（Name /
// Creator / InstantiationInfo / Protected / DeletePending）。
func SkinWriteFaceEqual(a, b hub.Skin) bool {
	return a.Name == b.Name && a.Creator == b.Creator &&
		a.InstantiationInfo == b.InstantiationInfo &&
		a.Protected == b.Protected && a.DeletePending == b.DeletePending
}

// ScoreWriteFaceEqual 两份成绩载荷在写入器就地更新的写面上是否相等。
// a 是目标端的当前投影，b 是将要写入的载荷。sameRealm = 来源端与目标端
// 同一账号域（S8）：同域时 OnlineID 三列在写面内，异域更新不触碰它们、
// 也不比。
func ScoreWriteFaceEqual(a, b hub.Score, sameRealm bool) bool {
	if a.ClientVersion != b.ClientVersion {
		return false
	}
	if a.TotalScore != b.TotalScore || a.TotalScoreWithoutMods != b.TotalScoreWithoutMods ||
		a.TotalScoreVersion != b.TotalScoreVersion || a.MaxCombo != b.MaxCombo ||
		a.RankInt != b.RankInt || a.Combo != b.Combo {
		return false
	}
	if !optInt64Equal(a.LegacyTotalScore, b.LegacyTotalScore) {
		return false
	}
	// PP 是端本地字段（B7，LocalFields 登记）：就地更新不覆写，也不参与
	// 重续判定。条件与写入器 matchesCanonical 逐字对偶——PP 当前恒为本地
	// 字段，这一支实际不比较。
	if !forks.IsLocalField("Score", "PP") && !optFloat64Equal(a.PP, b.PP) {
		return false
	}
	if a.DeletePending != b.DeletePending ||
		a.BackgroundReprocessingFailed != b.BackgroundReprocessingFailed ||
		a.IsLegacyScore != b.IsLegacyScore {
		return false
	}
	if a.Accuracy != b.Accuracy || !a.Date.UTC().Equal(b.Date.UTC()) {
		return false
	}
	if sameRealm && (a.OnlineID != b.OnlineID || a.LegacyOnlineID != b.LegacyOnlineID) {
		return false
	}
	if a.ModsJson != b.ModsJson || a.StatisticsJson != b.StatisticsJson ||
		a.MaximumStatisticsJson != b.MaximumStatisticsJson {
		return false
	}
	if !slices.Equal(a.Pauses, b.Pauses) {
		return false
	}
	// 结构挂接对偶：BeatmapInfo 关系指向的难度 Hash、Ruleset 的 ShortName。
	if !beatmapLinkEqual(a, b) || a.RulesetShortName != b.RulesetShortName {
		return false
	}
	if a.User.Username != b.User.Username || a.User.CountryString != b.User.CountryString {
		return false
	}
	return !sameRealm || a.User.OnlineID == b.User.OnlineID
}

// beatmapLinkEqual 目标端成绩行的谱面挂接是否已是写入后的形态。写入器的
// 重续判定（writer_score.matchesCanonical）比的是 BeatmapInfo 关系指向的
// 难度——关系为空必不一致，就地更新会补链；只比 BeatmapHash 列的话，
// 断链的行会被预演判成空转，补不上。目标投影带关系信息（BeatmapInfoHash
// 非 nil）时按关系目标比；不带（成绩类没有 BeatmapInfo 列的 fork，现有
// 四端该列齐备）无从判断，退回比 BeatmapHash 列。
func beatmapLinkEqual(target, payload hub.Score) bool {
	if target.BeatmapInfoHash == nil {
		return target.BeatmapHash == payload.BeatmapHash
	}
	return *target.BeatmapInfoHash == payload.BeatmapHash
}

func optInt64Equal(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func optFloat64Equal(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// AdaptScoreForIntersection 成绩的交集适配（预演侧取「写入器实际比较与
// 写入的载荷形态」用：执行期写入器先按全部目标端白名单过滤 Statistics
// 再做重续判定，目标行里存的就是适配后的形态）。
func AdaptScoreForIntersection(sc hub.Score, targetFork string, peers []string) (hub.Score, string) {
	adapted, _, reject := adaptScoreForIntersection(sc, targetFork, peers)
	return adapted, reject
}

// SameRealm 两端是否同一账号域（S8：OnlineID 三列是否随行携带）。
func SameRealm(originFork, targetFork string) bool { return s8SameRealm(originFork, targetFork) }
