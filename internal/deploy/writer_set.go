package deploy

// 谱面集写入器（M2 主投放载体，design.md §5.1-M2 / §5.3 / §4.2 写入纪律）。
// 单批事务内的写入序列（§5.3：realm 行与文件链接同批，CopyMissing 已先行）：
//   RealmFile 行（Find(File, hash) ?? Create，跨谱面共享 blob 行不重复建）
//   → Set.Files 列表（RealmNamedFileUsage：File 链接 + Filename）
//   → 逐难度（BeatmapInfo 行 + 独立 BeatmapMetadata 行 + embedded
//     BeatmapDifficulty / BeatmapUserSettings + RealmUser + Ruleset 链接）
//   → Set 本行白名单标量列。
// 写入集 = 官方基线白名单 ∩ 目标库实际列（S1，缺列计数不静默吞）；
// 结构列（列表 / embedded / 链接）缺失视为整类不可用——结构残缺的行是
// 坏数据，宁可不写。
//
// 就地更新（同 Hash 内容键命中，§4.2）：只更新集行标量白名单列，保目标
// Guid 与目标端本地引用；同 Hash 必同难度内容集合（集 Hash = 集内全部
// .osu 拼接），不替换 Beatmaps / Files 列表——难度行的新建/复用对偶只出
// 现在版本更新的整集替换（§5.4）。
//
// 版本替换（version-replace，§5.4 三步，单批事务内）：① 以 origin_guid
// 新建新版本整套（复用 createSet）；② 目标旧版本集写 DeletePending=true
//（S4 软删）；③ 解绑旧难度上的本地成绩（Score.BeatmapInfo 关系置 null、
// BeatmapHash 字符串列保留）。
//
// S8 分两套命名空间（idScope）：
//   - account：Score / RealmUser 的 OnlineID，按 ServerRealm。g0v0 与官方
//     不同域，新行置 -1，更新不触碰。
//   - beatmap：BeatmapSet / Beatmap 的 OnlineID，按 BeatmapServerRealm。
//     g0v0 与官方同属 ppy（服务端镜像官方谱面 id）。来源 id > 0 才写；
//     来源尚未解析时不把目标已有 id 清成 -1。客户端排行榜和成绩提交都
//     要求难度 OnlineID > 0。

import (
	"fmt"
	"time"

	"lzsync/internal/forks"
	"lzsync/internal/hub"
	"lzsync/internal/realmc"
)

// 官方四规则集固定行（lazer-baseline §2.9——官方基线知识，非 fork 差异，
// 不属 ForkProfile 面）：目标缺行且属此四集时新建（Available=true），
// §5.1-M2 的难度规则集解析规则。
var officialRulesets = map[string]struct {
	onlineID          int64
	name              string
	instantiationInfo string
}{
	"osu":    {0, "osu!", "osu.Game.Rulesets.Osu.OsuRuleset, osu.Game.Rulesets.Osu"},
	"taiko":  {1, "osu!taiko", "osu.Game.Rulesets.Taiko.TaikoRuleset, osu.Game.Rulesets.Taiko"},
	"fruits": {2, "osu!catch", "osu.Game.Rulesets.Catch.CatchRuleset, osu.Game.Rulesets.Catch"},
	"mania":  {3, "osu!mania", "osu.Game.Rulesets.Mania.ManiaRuleset, osu.Game.Rulesets.Mania"},
}

// 各类标量白名单（official v51/v52 基线；磁盘列名 = MapTo 名，StatusInt
// 落盘为 "Status"，RankInt 落盘为 "Rank" 等）。ID/Hash 是主键与内容键面，
// 不参与缺列降级计数。
var (
	setScalarCols = []string{
		"ID", "OnlineID", "DateAdded", "DateSubmitted", "DateRanked",
		"Status", "DeletePending", "Hash", "Protected",
	}
	bmScalarCols = []string{
		"ID", "DifficultyName", "Status", "OnlineID", "Length", "BPM", "Hash",
		"StarRating", "MD5Hash", "OnlineMD5Hash", "LastLocalUpdate",
		"LastOnlineUpdate", "Hidden", "EndTimeObjectCount", "TotalObjectCount",
		"LastPlayed", "BeatDivisor", "EditorTimestamp",
	}
	mdScalarCols = []string{
		"Title", "TitleUnicode", "Artist", "ArtistUnicode", "Author", "Source",
		"Tags", "UserTags", "PreviewTime", "AudioFile", "BackgroundFile",
	}
	rulesetColsWanted = []string{"ShortName", "OnlineID", "Name", "InstantiationInfo", "Available"}
)

// beatmapSetWriter 缓存一次写事务内的目标库结构寻址与白名单交集。
type beatmapSetWriter struct {
	r *realmc.Realm
	// class key（embedded 类经列表/单值挂接，但其列仍按 class 寻址）。
	setCK, bmCK, mdCK, fileCK, rulesetCK           uint32
	usageCK, userCK, diffCK, usCK                  uint32
	setCols, bmCols, mdCols, fileCols, rulesetCols map[string]int64
	usageCols, userCols, diffCols, usCols          map[string]int64
	allowed                                        map[string]map[string]bool // 写入列交集面（nil = 不限制；embedded 本地列不受约束）
	embeddedDefaults                               []embeddedDefaultWriter
	setPK, bmPK, filePK                            bool
	absent                                         bool
	absentWhy                                      string
	// diffSkips 批内难度级跳过计数（fork 专有规则集不可解析等）——集本身
	// 仍落地，计数由 Runner 在批末聚合（与整项 skip 分开的通道）。
	diffSkips map[string]int
}

type embeddedDefaultWriter struct {
	property int64
	class    uint32
	columns  map[string]int64
	values   map[string]float64
}

func prepareBeatmapSetWriter(r *realmc.Realm, forkID string, allowed map[string]map[string]bool) (*beatmapSetWriter, error) {
	w := &beatmapSetWriter{r: r, diffSkips: map[string]int{}, allowed: allowed}
	w.setCols, w.bmCols, w.mdCols = map[string]int64{}, map[string]int64{}, map[string]int64{}
	w.fileCols, w.rulesetCols = map[string]int64{}, map[string]int64{}
	w.usageCols, w.userCols, w.diffCols, w.usCols =
		map[string]int64{}, map[string]int64{}, map[string]int64{}, map[string]int64{}

	absent := func(why string) (*beatmapSetWriter, error) {
		w.absent, w.absentWhy = true, why
		return w, nil
	}

	for _, c := range []struct {
		name string
		key  *uint32
		cols map[string]int64
		want []string
	}{
		// 标量白名单 + 结构列一并寻址（结构列进必备检查；缺列计数只覆盖
		// 标量白名单，见 missingColumns）。
		{"BeatmapSet", &w.setCK, w.setCols, append(append([]string(nil), setScalarCols...), "Beatmaps", "Files")},
		{"Beatmap", &w.bmCK, w.bmCols, append(append([]string(nil), bmScalarCols...),
			"Ruleset", "Difficulty", "Metadata", "UserSettings", "BeatmapSet")},
		{"BeatmapMetadata", &w.mdCK, w.mdCols, mdScalarCols}, // Author/UserTags 已在白名单
		{"File", &w.fileCK, w.fileCols, []string{"Hash"}},
		{"Ruleset", &w.rulesetCK, w.rulesetCols, rulesetColsWanted},
		{"RealmNamedFileUsage", &w.usageCK, w.usageCols, []string{"File", "Filename"}},
		{"RealmUser", &w.userCK, w.userCols, []string{"OnlineID", "Username", "CountryString"}},
		{"BeatmapDifficulty", &w.diffCK, w.diffCols, []string{
			"DrainRate", "CircleSize", "OverallDifficulty", "ApproachRate",
			"SliderMultiplier", "SliderTickRate"}},
		{"BeatmapUserSettings", &w.usCK, w.usCols, []string{"Offset"}},
	} {
		ck, err := r.FindClass(c.name)
		if err != nil {
			switch c.name {
			case "BeatmapSet":
				return absent("目标库没有 BeatmapSet 表（版本过旧或非 lazer 系库）")
			case "Beatmap", "BeatmapMetadata", "File":
				return absent(fmt.Sprintf("目标库没有 %s 表，无法写谱面集全链", c.name))
			default:
				return absent(fmt.Sprintf("目标库没有 %s 类（embedded 结构缺类）", c.name))
			}
		}
		*c.key = ck
		for _, name := range c.want {
			if allowed != nil && !allowed[c.name][name] {
				continue
			}
			if key, err := r.FindProperty(ck, name); err == nil {
				c.cols[name] = key
			}
		}
	}
	if profile, ok := forks.Profile(forkID); ok {
		for _, spec := range profile.EmbeddedDefaults {
			if spec.ParentClass != "Beatmap" {
				continue
			}
			// 父列直接按 class key 寻址：白名单只管同步列，fork 本地
			// embedded 列不在其中。
			prop, err := r.FindProperty(w.bmCK, spec.Property)
			if err != nil {
				continue
			}
			class, err := r.FindClass(spec.Class)
			if err != nil {
				continue
			}
			columns := make(map[string]int64, len(spec.Float64))
			for name := range spec.Float64 {
				key, err := r.FindProperty(class, name)
				if err != nil {
					columns = nil
					break
				}
				columns[name] = key
			}
			if columns != nil && len(columns) == len(spec.Float64) {
				w.embeddedDefaults = append(w.embeddedDefaults, embeddedDefaultWriter{
					property: prop, class: class, columns: columns, values: spec.Float64,
				})
			}
		}
	}

	// 身份匹配列必备：BeatmapSet.Hash（内容键，§4.2 第一层）。
	if _, ok := w.setCols["Hash"]; !ok {
		return absent("目标库 BeatmapSet 缺 Hash 列，无法做身份匹配")
	}
	// 结构列必备（缺失 = 无法挂接全链，宁可不写；标量缺列走降级计数）。
	for _, c := range []struct {
		cls  string
		cols map[string]int64
		want []string
	}{
		{"BeatmapSet", w.setCols, []string{"Beatmaps", "Files"}},
		{"Beatmap", w.bmCols, []string{"Ruleset", "Difficulty", "Metadata", "UserSettings", "BeatmapSet"}},
		{"BeatmapMetadata", w.mdCols, []string{"Author", "UserTags"}},
		{"RealmNamedFileUsage", w.usageCols, []string{"File", "Filename"}},
		{"File", w.fileCols, []string{"Hash"}},
		{"Ruleset", w.rulesetCols, []string{"ShortName"}},
	} {
		for _, name := range c.want {
			if _, ok := c.cols[name]; !ok {
				return absent(fmt.Sprintf("目标库 %s 缺结构列 %s，无法写谱面集全链", c.cls, name))
			}
		}
	}

	w.setPK = classPrimaryKeyIs(r, w.setCK, "ID")
	w.bmPK = classPrimaryKeyIs(r, w.bmCK, "ID")
	w.filePK = classPrimaryKeyIs(r, w.fileCK, "Hash")
	return w, nil
}

// idScope 是一次投放的 S8 判定。beatmap 管谱面 id，account 管作者/用户 id。
type idScope struct {
	beatmap bool
	account bool
}

// exec 执行单个谱面集计划项（§3.3 执行期现场复核 + 写入）。oldKey 是
// version-replace 项的目标旧版本集内容键（其他动作空串）。scope 是 S8
// 两套命名空间的判定结果。restore 标记恢复项（用户显式勾选「恢复
// （已删除）」）：现场同键行已软删时唯有恢复项才允许写回
// DeletePending=false（HB2 删除不复活）。
func (w *beatmapSetWriter) exec(bs hub.BeatmapSet, oldKey string, scope idScope, action Action, restore bool) (applied, skipStat, string, error) {
	// §5.4-D5 投放防线：外部托管集 Hash（路径编码而非内容哈希，files/
	// 无字节）不投放。收集侧已滤（§4.1），此处拦 M2 旧数据/手工构造的
	// hub 已收行——判定走全注册表 ExtSetHashPrefix（§4.3 数据化，
	// forkOwnSkinHit 的同款泛化）。
	if externalSetHash(bs.Hash) {
		return applied{}, skipStat{
			reason: ExternalSetReason(bs.Hash),
			count:  1,
		}, "", nil
	}
	// 载荷级兜底（判定面 SetLegacyOriginReject 的对偶）：legacy 端投影的
	// 难度行没有 Guid，按 Guid 主键新建第二行即撞主键整批回滚。按跳过
	// 计数而非上抛，不让一条坏载荷拖垮同批其余项。
	if SetLegacyGradePayload(bs) {
		return applied{}, skipStat{
			reason: SetLegacyGradeReason(bs.Hash),
			count:  1,
		}, "", nil
	}
	if action == ActionVersionReplace {
		return w.execVersionReplace(bs, oldKey, scope)
	}
	if w.absent {
		return applied{}, skipStat{reason: w.absentWhy, count: 1}, "", nil
	}
	// 现场身份匹配：内容键 = Hash（§4.2 第一层）。
	existing, err := w.r.FindFirstByString(w.setCK, w.setCols["Hash"], bs.Hash)
	if err != nil {
		return applied{}, skipStat{}, "", fmt.Errorf("deploy: 现场匹配谱面集 %s: %w", bs.Hash, err)
	}
	repoint := ""
	switch {
	case existing != nil && action == ActionCreate:
		// 目标已出现同键行：新建 → 就地更新（§3.3 改判例）。
		action = ActionUpdate
		repoint = "目标已出现同键行：新建 → 就地更新"
	case existing == nil && action == ActionUpdate:
		action = ActionCreate
		repoint = "目标缺同键行：就地更新 → 新建"
	}

	if existing != nil {
		defer w.r.ReleaseObject(existing)
		// HB2 删除不复活（执行面闭环）：计划构建后、执行前用户可能在游戏内
		// 删除该谱面——现场行已 DeletePending=true 而 tombstone 尚未产生
		//（收集才产 tombstone，计划侧锚拦不住该窗口）。就地更新会把
		// DeletePending 写回 canonical false 静默复活删除，故现场软删行除
		// 非恢复项（复活是用户显式意图）一律跳过并计数。
		if dpKey, ok := w.setCols["DeletePending"]; ok {
			dp, err := w.r.GetBool(existing, dpKey)
			if err != nil {
				return applied{}, skipStat{}, "", fmt.Errorf("deploy: 读现场集 %s DeletePending: %w", bs.Hash, err)
			}
			if dp && !restore {
				return applied{}, skipStat{
					reason: "目标已软删（计划后删除），跳过防复活（§5.4 删除不复活）",
					count:  1,
				}, repoint, nil
			}
		}
		// 重续安全：已一致 → 跳过。判定面 = 写面的对偶（写面不写的字段
		// 不比：难度 / Files 列表在同 Hash 语义下内容等价，§4.2）。
		same, err := w.matchesCanonical(existing, bs, scope)
		if err != nil {
			return applied{}, skipStat{}, "", err
		}
		if same {
			return applied{}, skipStat{reason: "目标已是 canonical 值（重续判定：已存在 → 跳过）", count: 1}, repoint, nil
		}
		if err := w.writeSetScalars(existing, bs, false, scope); err != nil {
			return applied{}, skipStat{}, "", err
		}
		return applied{action: action}, skipStat{}, repoint, nil
	}

	obj, err := w.createSet(bs, scope)
	if err != nil {
		return applied{}, skipStat{}, "", err
	}
	w.r.ReleaseObject(obj)
	return applied{action: ActionCreate}, skipStat{}, repoint, nil
}

// execVersionReplace 版本更新的整集原子替换（§5.4 三步，单批事务内）：
// ① 写入新版本整套（以 origin_guid 新建 Set+难度+Metadata+Files+RealmFile）；
// ② 目标旧版本集写 DeletePending=true（S4 软删——不是删除，是「同一谱面
// 换新版本」原子动作的一半，物理清理由目标客户端兑现）；③ 解绑旧难度上
// 的本地成绩。旧集由对账定位的旧键（OldContentKey）在现场重寻址——预览
// 与执行之间目标库可能漂移（§3.3），按现场「新行在否 × 旧行在否 × 旧行
// 软删否」组合复核改判：
//
//	新不在+旧不在  → 改判 create（旧版本已被清理，无旧可替换）
//	新不在+旧在    → 完整三步（正常路径）
//	新在+旧已软删/消失 → 跳过（重续判定：三步要么整批做过要么没做过，S1）
//	新在+旧未软删  → 跳过重建只补②③（新行已由第三方/前次批落位）
//
// 重续时不比对新行标量（本地行为字段如 LastPlayed 默认保留目标值，D22；
// 整集身份以内容键幂等锚定）。
func (w *beatmapSetWriter) execVersionReplace(bs hub.BeatmapSet, oldKey string, scope idScope) (applied, skipStat, string, error) {
	if w.absent {
		return applied{}, skipStat{reason: w.absentWhy, count: 1}, "", nil
	}
	// DeletePending 与难度 Hash 是本动作的锚定列（软删面 + 成绩解绑面），
	// 缺列则整集替换无法执行，计数跳过（缺列不静默吞，§1.5-4）。
	dpKey, ok := w.setCols["DeletePending"]
	if !ok {
		return applied{}, skipStat{reason: "目标库 BeatmapSet 缺 DeletePending 列，无法软删旧版本（版本替换跳过）", count: 1}, "", nil
	}
	if _, ok := w.bmCols["Hash"]; !ok {
		return applied{}, skipStat{reason: "目标库 Beatmap 缺 Hash 列，无法锚定旧难度成绩解绑（版本替换跳过）", count: 1}, "", nil
	}
	newRow, err := w.r.FindFirstByString(w.setCK, w.setCols["Hash"], bs.Hash)
	if err != nil {
		return applied{}, skipStat{}, "", fmt.Errorf("deploy: 现场匹配谱面集 %s: %w", bs.Hash, err)
	}
	oldRow, err := w.r.FindFirstByString(w.setCK, w.setCols["Hash"], oldKey)
	if err != nil {
		if newRow != nil {
			w.r.ReleaseObject(newRow)
		}
		return applied{}, skipStat{}, "", fmt.Errorf("deploy: 现场匹配旧版本谱面集 %s: %w", oldKey, err)
	}
	var kept keptOnlineIdentity
	if oldRow != nil {
		kept, err = w.readKeptOnlineIdentity(oldRow)
		if err != nil {
			if newRow != nil {
				w.r.ReleaseObject(newRow)
			}
			w.r.ReleaseObject(oldRow)
			return applied{}, skipStat{}, "", err
		}
	}

	switch {
	case newRow != nil && oldRow == nil:
		// 旧版本已被目标端清理/手删而新版本已在：动作已兑现，无处软删。
		w.r.ReleaseObject(newRow)
		return applied{}, skipStat{reason: "目标已是新版本且旧版本已不在现场（重续判定：已存在 → 跳过）", count: 1}, "", nil
	case newRow != nil:
		defer w.r.ReleaseObject(oldRow)
		defer w.r.ReleaseObject(newRow)
		dp, err := w.r.GetBool(oldRow, dpKey)
		if err != nil {
			return applied{}, skipStat{}, "", err
		}
		if dp {
			return applied{}, skipStat{reason: "目标已是新版本且旧版本已软删（重续判定：已存在 → 跳过）", count: 1}, "", nil
		}
		// 新行已在（第三方落位或前次批提交），跳过重建只补排行榜身份与②③。
		if err := w.restoreLeaderboardIdentity(newRow, kept); err != nil {
			return applied{}, skipStat{}, "", err
		}
		if err := w.softDeleteAndUnlink(oldRow, dpKey); err != nil {
			return applied{}, skipStat{}, "", err
		}
		return applied{action: ActionVersionReplace}, skipStat{},
			"目标已出现新版本行：跳过重建，仅补软删与解绑", nil
	case oldRow == nil:
		// 新旧都不在现场：降级为普通新建（改判入报告）。
		obj, err := w.createSet(bs, scope)
		if err != nil {
			return applied{}, skipStat{}, "", err
		}
		w.r.ReleaseObject(obj)
		return applied{action: ActionCreate}, skipStat{},
			"目标旧版本与新版本均不在现场：版本替换 → 新建", nil
	}

	defer w.r.ReleaseObject(oldRow)
	// 同 Guid 版本就地刷新：同一谱面集在各端共享 BeatmapSet Guid，版本更新后
	// 内容键变了但 Guid 不变——新建会撞主键（errno 1013）整批回滚。目标端那
	// 一行本身就是「新版本」对象，故就地换内容（Hash/标量/Files/难度全换）。
	if same, gerr := w.sameGuidSet(oldRow, bs); gerr == nil && same {
		note, serr := w.replaceContentInPlace(oldRow, bs, scope)
		if serr != nil {
			return applied{}, skipStat{}, "", serr
		}
		return applied{action: ActionVersionReplace}, skipStat{}, note, nil
	}
	// ① 新版本整套（§5.4：以 origin_guid 新建全链，未变难度的 blob 由
	// 链接先行保证幂等，§5.3）。
	obj, err := w.createSet(bs, scope)
	if err != nil {
		return applied{}, skipStat{}, "", err
	}
	// 新行若没带上能开排行榜的谱面 id / 状态，沿用目标旧行已经生效的值。
	// 版本替换会软删旧行；不带回这些列，g0v0 上原本能看的排行榜会消失。
	if err := w.restoreLeaderboardIdentity(obj, kept); err != nil {
		w.r.ReleaseObject(obj)
		return applied{}, skipStat{}, "", err
	}
	w.r.ReleaseObject(obj)
	// ②③ 软删旧集 + 解绑旧难度成绩（§5.4 官方谱面更新语义的保守子集）。
	if err := w.softDeleteAndUnlink(oldRow, dpKey); err != nil {
		return applied{}, skipStat{}, "", err
	}
	return applied{action: ActionVersionReplace}, skipStat{}, "", nil
}

// softDeleteAndUnlink §5.4 三步的后两步：旧集行写 DeletePending=true（S4），
// 再解绑 Score.BeatmapInfo 关系指向旧集难度的本地成绩——关系列置 null、
// BeatmapHash 字符串列保留作历史锚点（官方 UpdateLocalScores 的保守子集；
// 不解绑则客户端兑现软删、清理旧难度行时会撞上悬挂关系）。目标库无 Score
// 表或无 BeatmapInfo 关系列时无成绩面可解绑，自然 no-op。
func (w *beatmapSetWriter) softDeleteAndUnlink(oldRow realmObjectPtr, dpKey int64) error {
	if err := w.r.SetBool(oldRow, dpKey, true); err != nil {
		return fmt.Errorf("deploy: 软删旧版本集: %w", err)
	}
	scoreCK, err := w.r.FindClass("Score")
	if err != nil {
		return nil // 无成绩表 = 无本地成绩可解绑
	}
	bmLink, err := w.r.FindProperty(scoreCK, "BeatmapInfo")
	if err != nil {
		return nil // 无关系列 = 无关系可解绑（BeatmapHash 列本就不动）
	}
	oldHashes, err := w.setBeatmapHashes(oldRow)
	if err != nil {
		return err
	}
	if len(oldHashes) == 0 {
		return nil
	}
	return w.r.ForEach(scoreCK, func(score realmObjectPtr) error {
		bm, err := w.r.GetLinkedObject(score, bmLink)
		if err != nil {
			return err
		}
		if bm == nil {
			return nil // 已解绑（历史成绩常态，lazer-baseline §6.3）
		}
		hash, err := w.r.GetString(bm, w.bmCols["Hash"])
		w.r.ReleaseObject(bm)
		if err != nil {
			return err
		}
		if !oldHashes[hash] {
			return nil
		}
		return w.r.SetNull(score, bmLink)
	})
}

// setBeatmapHashes 读集行 Beatmaps 列表内全部难度的 Hash 集合（解绑锚定面：
// Score.BeatmapInfo 关系目标 ∈ 旧集难度）。
func (w *beatmapSetWriter) setBeatmapHashes(setRow realmObjectPtr) (map[string]bool, error) {
	lst, err := w.r.GetList(setRow, w.setCols["Beatmaps"])
	if err != nil {
		return nil, fmt.Errorf("deploy: 取旧集 Beatmaps 列表: %w", err)
	}
	defer lst.Close()
	out := map[string]bool{}
	n, err := lst.Size()
	if err != nil {
		return nil, err
	}
	for i := uint64(0); i < n; i++ {
		bm, err := lst.GetLinkedObject(i)
		if err != nil {
			return nil, err
		}
		if bm == nil {
			continue
		}
		hash, err := w.r.GetString(bm, w.bmCols["Hash"])
		w.r.ReleaseObject(bm)
		if err != nil {
			return nil, err
		}
		out[hash] = true
	}
	return out, nil
}

// keptOnlineIdentity 是版本替换前目标旧行上「已经能打开排行榜」的在线
// 身份。g0v0 客户端只在难度 OnlineID > 0 且 Status > Pending（0）时请求
// 排行榜；私服还会把官方未上架的图标成 Approved。整集替换若用源端的
// Pending/Graveyard 或 -1 盖掉这些值，排行榜会直接变成 BeatmapUnavailable。
type keptOnlineIdentity struct {
	setOnlineID int64
	hasSetID    bool
	setStatus   int64
	hasSetStat  bool
	diffs       []keptDiffIdentity
}

type keptDiffIdentity struct {
	name     string
	onlineID int64
	hasID    bool
	status   int64
	hasStat  bool
}

// showsLeaderboard 对应 LeaderboardManager 的 Status > Pending 门槛。
func showsLeaderboard(status int64) bool { return status > 0 }

func (w *beatmapSetWriter) readKeptOnlineIdentity(setRow realmObjectPtr) (keptOnlineIdentity, error) {
	var kept keptOnlineIdentity
	if key, ok := w.setCols["OnlineID"]; ok {
		v, err := w.r.GetInt64(setRow, key)
		if err != nil {
			return kept, fmt.Errorf("deploy: 读旧集 OnlineID: %w", err)
		}
		if v > 0 {
			kept.setOnlineID = v
			kept.hasSetID = true
		}
	}
	if key, ok := w.setCols["Status"]; ok {
		v, err := w.r.GetInt64(setRow, key)
		if err != nil {
			return kept, fmt.Errorf("deploy: 读旧集 Status: %w", err)
		}
		if showsLeaderboard(v) {
			kept.setStatus = v
			kept.hasSetStat = true
		}
	}
	lstKey, ok := w.setCols["Beatmaps"]
	if !ok {
		return kept, nil
	}
	statusKey, hasStatus := w.bmCols["Status"]
	nameKey, hasName := w.bmCols["DifficultyName"]
	idKey, hasID := w.bmCols["OnlineID"]
	if !hasStatus && !hasID {
		return kept, nil
	}
	lst, err := w.r.GetList(setRow, lstKey)
	if err != nil {
		return kept, fmt.Errorf("deploy: 取旧集 Beatmaps（排行榜身份）: %w", err)
	}
	defer lst.Close()
	n, err := lst.Size()
	if err != nil {
		return kept, err
	}
	for i := uint64(0); i < n; i++ {
		bm, err := lst.GetLinkedObject(i)
		if err != nil {
			return kept, fmt.Errorf("deploy: 读旧难度（排行榜身份）: %w", err)
		}
		if bm == nil {
			continue
		}
		d := keptDiffIdentity{}
		if hasName {
			d.name, err = w.r.GetString(bm, nameKey)
			if err != nil {
				w.r.ReleaseObject(bm)
				return kept, fmt.Errorf("deploy: 读旧难度名: %w", err)
			}
		}
		if hasID {
			id, err := w.r.GetInt64(bm, idKey)
			if err != nil {
				w.r.ReleaseObject(bm)
				return kept, fmt.Errorf("deploy: 读旧难度 OnlineID: %w", err)
			}
			if id > 0 {
				d.onlineID = id
				d.hasID = true
			}
		}
		if hasStatus {
			st, err := w.r.GetInt64(bm, statusKey)
			if err != nil {
				w.r.ReleaseObject(bm)
				return kept, fmt.Errorf("deploy: 读旧难度 Status: %w", err)
			}
			if showsLeaderboard(st) {
				d.status = st
				d.hasStat = true
			}
		}
		w.r.ReleaseObject(bm)
		if d.hasID || d.hasStat {
			kept.diffs = append(kept.diffs, d)
		}
	}
	return kept, nil
}

// restoreLeaderboardIdentity 把目标旧行上仍有效的谱面 id 和排行榜状态
// 补回新版本。只填新行上缺失的部分：来源已经带了正的 OnlineID，或状态
// 本身就能开排行榜，就保持来源值。
func (w *beatmapSetWriter) restoreLeaderboardIdentity(setRow realmObjectPtr, kept keptOnlineIdentity) error {
	if key, ok := w.setCols["OnlineID"]; ok && kept.hasSetID {
		v, err := w.r.GetInt64(setRow, key)
		if err != nil {
			return fmt.Errorf("deploy: 读新集 OnlineID: %w", err)
		}
		if v <= 0 {
			if err := w.r.SetInt64(setRow, key, kept.setOnlineID); err != nil {
				return fmt.Errorf("deploy: 保留旧集 OnlineID: %w", err)
			}
		}
	}
	if key, ok := w.setCols["Status"]; ok && kept.hasSetStat {
		v, err := w.r.GetInt64(setRow, key)
		if err != nil {
			return fmt.Errorf("deploy: 读新集 Status: %w", err)
		}
		if !showsLeaderboard(v) {
			if err := w.r.SetInt64(setRow, key, kept.setStatus); err != nil {
				return fmt.Errorf("deploy: 保留旧集排行榜状态: %w", err)
			}
		}
	}
	lstKey, ok := w.setCols["Beatmaps"]
	if !ok || len(kept.diffs) == 0 {
		return nil
	}
	statusKey, hasStatus := w.bmCols["Status"]
	nameKey, hasName := w.bmCols["DifficultyName"]
	idKey, hasID := w.bmCols["OnlineID"]
	lst, err := w.r.GetList(setRow, lstKey)
	if err != nil {
		return fmt.Errorf("deploy: 取新集 Beatmaps（排行榜身份）: %w", err)
	}
	defer lst.Close()
	n, err := lst.Size()
	if err != nil {
		return err
	}
	for i := uint64(0); i < n; i++ {
		bm, err := lst.GetLinkedObject(i)
		if err != nil {
			return fmt.Errorf("deploy: 读新难度（排行榜身份）: %w", err)
		}
		if bm == nil {
			continue
		}
		if err := w.restoreDiffIdentity(bm, kept, hasName, nameKey, hasID, idKey, hasStatus, statusKey); err != nil {
			w.r.ReleaseObject(bm)
			return err
		}
		w.r.ReleaseObject(bm)
	}
	return nil
}

func (w *beatmapSetWriter) restoreDiffIdentity(bm realmObjectPtr, kept keptOnlineIdentity, hasName bool, nameKey int64, hasID bool, idKey int64, hasStatus bool, statusKey int64) error {
	var name string
	if hasName {
		var err error
		name, err = w.r.GetString(bm, nameKey)
		if err != nil {
			return fmt.Errorf("deploy: 读新难度名: %w", err)
		}
	}
	var onlineID int64
	if hasID {
		var err error
		onlineID, err = w.r.GetInt64(bm, idKey)
		if err != nil {
			return fmt.Errorf("deploy: 读新难度 OnlineID: %w", err)
		}
		if onlineID <= 0 {
			if id, ok := keptDiffOnlineID(kept, name); ok {
				if err := w.r.SetInt64(bm, idKey, id); err != nil {
					return fmt.Errorf("deploy: 保留旧难度 OnlineID: %w", err)
				}
				onlineID = id
			}
		}
	}
	if !hasStatus {
		return nil
	}
	status, err := w.r.GetInt64(bm, statusKey)
	if err != nil {
		return fmt.Errorf("deploy: 读新难度 Status: %w", err)
	}
	if showsLeaderboard(status) {
		return nil
	}
	if st, ok := keptDiffStatus(kept, name, onlineID); ok {
		if err := w.r.SetInt64(bm, statusKey, st); err != nil {
			return fmt.Errorf("deploy: 保留旧难度排行榜状态: %w", err)
		}
	}
	return nil
}

func keptDiffOnlineID(kept keptOnlineIdentity, name string) (int64, bool) {
	for _, d := range kept.diffs {
		if d.hasID && name != "" && d.name == name {
			return d.onlineID, true
		}
	}
	return 0, false
}

func keptDiffStatus(kept keptOnlineIdentity, name string, onlineID int64) (int64, bool) {
	if onlineID > 0 {
		for _, d := range kept.diffs {
			if d.hasStat && d.hasID && d.onlineID == onlineID {
				return d.status, true
			}
		}
	}
	if name != "" {
		for _, d := range kept.diffs {
			if d.hasStat && d.name == name {
				return d.status, true
			}
		}
	}
	return 0, false
}

// createSet 新建整集全链（集行 → Files usage → 逐难度），返回集行句柄
// （调用方释放）。同 Guid 主键已存在 = 内容键外的罕见冲突，如实上抛
// 整批回滚（§4.2「新建以 origin_guid 为主键」的碰撞语义）。
func (w *beatmapSetWriter) createSet(bs hub.BeatmapSet, scope idScope) (realmObjectPtr, error) {
	var setObj realmObjectPtr
	var err error
	if w.setPK {
		id, err := parseGuid(bs.ID)
		if err != nil {
			return nil, err
		}
		setObj, err = w.r.CreateObjectWithGuidPK(w.setCK, id)
		if err != nil {
			return nil, fmt.Errorf("deploy: 新建谱面集 %s（Guid 主键）: %w", bs.Hash, err)
		}
	} else {
		setObj, err = w.r.CreateObject(w.setCK)
		if err != nil {
			return nil, fmt.Errorf("deploy: 新建谱面集 %s: %w", bs.Hash, err)
		}
	}
	fail := func(err error) (realmObjectPtr, error) {
		w.r.ReleaseObject(setObj)
		return nil, err
	}
	if err := w.writeSetScalars(setObj, bs, true, scope); err != nil {
		return fail(err)
	}

	// Files 列表（RealmNamedFileUsage：File 链接 + Filename，§5.3）。
	if len(bs.Files) > 0 {
		lst, err := w.r.GetList(setObj, w.setCols["Files"])
		if err != nil {
			return fail(fmt.Errorf("deploy: 取谱面集 %s Files 列表: %w", bs.Hash, err))
		}
		defer lst.Close()
		for _, nf := range bs.Files {
			if err := w.appendUsage(lst, nf); err != nil {
				return fail(err)
			}
		}
	}

	// 逐难度（Beatmaps 前向列表；顺序 = canonical 序）。
	if len(bs.Beatmaps) > 0 {
		lst, err := w.r.GetList(setObj, w.setCols["Beatmaps"])
		if err != nil {
			return fail(fmt.Errorf("deploy: 取谱面集 %s Beatmaps 列表: %w", bs.Hash, err))
		}
		defer lst.Close()
		for _, bm := range bs.Beatmaps {
			rsObj, ok, err := w.resolveRuleset(bm.RulesetShortName)
			if err != nil {
				return fail(err)
			}
			if !ok {
				w.diffSkips[fmt.Sprintf("难度 %s 引用规则集 %q 在目标不可解析（fork 专有规则集不凭空插，§5.1）",
					bm.DifficultyName, bm.RulesetShortName)]++
				continue
			}
			bmObj, err := w.createBeatmap(bm, setObj, rsObj, scope)
			w.r.ReleaseObject(rsObj)
			if err != nil {
				return fail(err)
			}
			err = lst.AddLinkedObject(bmObj)
			w.r.ReleaseObject(bmObj)
			if err != nil {
				return fail(fmt.Errorf("deploy: 挂接难度 %s: %w", bm.DifficultyName, err))
			}
		}
	}
	return setObj, nil
}

// writeResolvedOnlineID 写谱面 OnlineID。同命名空间且 id > 0 才落来源值；
// 否则新建写 -1，更新什么都不做（保留目标端已经从服务器拿到的 id）。
func (w *beatmapSetWriter) writeResolvedOnlineID(obj realmObjectPtr, key, id int64, isCreate, sameNamespace bool) error {
	if !sameNamespace || id <= 0 {
		if !isCreate {
			return nil
		}
		id = -1
	}
	return w.r.SetInt64(obj, key, id)
}

// writeSetScalars 写集行白名单标量列。isUpdate 时不动 ID / Hash（保目标
// Guid，§4.2；内容键命中必相等，写它是死代码）。DeletePending 恒写
// canonical 值 false（正常进 hub 的行即如此，§4.1；恢复项靠它撤销软删）。
// B7 端本地字段（forks.LocalFields["BeatmapSet"]：DateAdded/Status/
// Protected）只在新建行落来源端值，就地更新不覆写目标端已有值。
func (w *beatmapSetWriter) writeSetScalars(obj realmObjectPtr, bs hub.BeatmapSet, isCreate bool, scope idScope) error {
	if isCreate {
		// 主键形态的 ID 已由 CreateObjectWithGuidPK 落定（主键列不可再 set）。
		if !w.setPK {
			if key, ok := w.setCols["ID"]; ok {
				id, err := parseGuid(bs.ID)
				if err != nil {
					return err
				}
				if err := w.r.SetGuid(obj, key, id); err != nil {
					return fmt.Errorf("deploy: 写谱面集 %s ID: %w", bs.Hash, err)
				}
			}
		}
		if key, ok := w.setCols["Hash"]; ok {
			if err := w.r.SetString(obj, key, bs.Hash); err != nil {
				return fmt.Errorf("deploy: 写谱面集 Hash: %w", err)
			}
		}
	}
	// 谱面 OnlineID：同谱面域且来源 id > 0 才覆盖。来源还没解析出 id
	//（<=0）时，新建写 -1，更新保留目标已有值——清成 -1 会让 g0v0
	// 的排行榜请求和成绩提交一起停掉。异谱面域新行一律 -1。
	if key, ok := w.setCols["OnlineID"]; ok {
		if err := w.writeResolvedOnlineID(obj, key, bs.OnlineID, isCreate, scope.beatmap); err != nil {
			return fmt.Errorf("deploy: 写谱面集 %s OnlineID: %w", bs.Hash, err)
		}
	}
	if key, ok := w.setCols["DateAdded"]; ok && (isCreate || !forks.IsLocalField("BeatmapSet", "DateAdded")) {
		if err := w.r.SetTimestamp(obj, key, bs.DateAdded); err != nil {
			return fmt.Errorf("deploy: 写谱面集 %s DateAdded: %w", bs.Hash, err)
		}
	}
	// 可空时间列：nil 显式归位（SetNull），非 nil 写值——就地更新语义下
	// 两种状态都是 canonical 覆盖面。
	for _, c := range []struct {
		name string
		val  *time.Time
	}{
		{"DateSubmitted", bs.DateSubmitted},
		{"DateRanked", bs.DateRanked},
	} {
		key, ok := w.setCols[c.name]
		if !ok {
			continue
		}
		var err error
		if c.val == nil {
			err = w.r.SetNull(obj, key)
		} else {
			err = w.r.SetTimestamp(obj, key, *c.val)
		}
		if err != nil {
			return fmt.Errorf("deploy: 写谱面集 %s %s: %w", bs.Hash, c.name, err)
		}
	}
	if key, ok := w.setCols["Status"]; ok && (isCreate || !forks.IsLocalField("BeatmapSet", "Status")) {
		if err := w.r.SetInt64(obj, key, int64(bs.StatusInt)); err != nil {
			return fmt.Errorf("deploy: 写谱面集 %s Status: %w", bs.Hash, err)
		}
	}
	for _, c := range []struct {
		name string
		val  bool
	}{
		{"DeletePending", bs.DeletePending},
		{"Protected", bs.Protected},
	} {
		// 端本地字段就地更新不写（Protected）；DeletePending 非 B7 字段
		//——它是同步语义的一部分（恢复项写回 false）。
		if !isCreate && forks.IsLocalField("BeatmapSet", c.name) {
			continue
		}
		if key, ok := w.setCols[c.name]; ok {
			if err := w.r.SetBool(obj, key, c.val); err != nil {
				return fmt.Errorf("deploy: 写谱面集 %s %s: %w", bs.Hash, c.name, err)
			}
		}
	}
	return nil
}

// matchesCanonical 现场集行是否已与 canonical 写面一致（重续判定输入）。
// 与 writeSetScalars 严格对偶：不写的列（ID/Hash/难度/Files 列表、异域
// 更新的 OnlineID、就地更新的 B7 端本地列）不比。
func (w *beatmapSetWriter) matchesCanonical(obj realmObjectPtr, bs hub.BeatmapSet, scope idScope) (bool, error) {
	// 只比这次确实会写的 OnlineID。来源 id <= 0 时写面不触碰该列，
	// 拿它和现场值比会让每次重续都误判成还要更新。
	if scope.beatmap && bs.OnlineID > 0 {
		if key, ok := w.setCols["OnlineID"]; ok {
			v, err := w.r.GetInt64(obj, key)
			if err != nil || v != bs.OnlineID {
				return false, err
			}
		}
	}
	// DateAdded/Status/Protected 是 B7 端本地字段（就地更新不写）→
	// 不参与一致性判定，否则永远判定不一致、重复写。
	for _, c := range []struct {
		name string
		val  *time.Time
	}{
		{"DateSubmitted", bs.DateSubmitted},
		{"DateRanked", bs.DateRanked},
	} {
		key, ok := w.setCols[c.name]
		if !ok {
			continue
		}
		null, err := w.r.IsNull(obj, key)
		if err != nil {
			return false, err
		}
		if c.val == nil {
			if !null {
				return false, nil
			}
			continue
		}
		if null {
			return false, nil
		}
		ts, err := w.r.GetTimestamp(obj, key)
		if err != nil {
			return false, err
		}
		if !ts.UTC().Equal(*c.val) {
			return false, nil
		}
	}
	for _, c := range []struct {
		name string
		val  bool
	}{
		{"DeletePending", bs.DeletePending},
		{"Protected", bs.Protected},
	} {
		if forks.IsLocalField("BeatmapSet", c.name) {
			continue // 与写面对偶：就地更新不写 → 不比
		}
		if key, ok := w.setCols[c.name]; ok {
			v, err := w.r.GetBool(obj, key)
			if err != nil || v != c.val {
				return false, err
			}
		}
	}
	return true, nil
}

// appendUsage 向 Files 列表追加一条 RealmNamedFileUsage（File 链接 +
// Filename）。File 行由 findOrCreateFileRow 取/建（Find ?? Create）。
func (w *beatmapSetWriter) appendUsage(lst *realmc.List, nf hub.NamedFile) error {
	return appendNamedFileUsage(w.r, lst, w.fileCK, w.filePK, w.fileCols, w.usageCols, nf)
}

// appendNamedFileUsage 向 Files 列表追加一条 RealmNamedFileUsage（File
// 链接 + Filename；谱面集/皮肤/成绩写入器共用，S6：RealmFile 行与模型引用
// 同事务成对写入）。File 行走 §5.3 的 `Find(File, hash) ?? Create`——跨
// 实体共享 blob 行不重复建。
func appendNamedFileUsage(r *realmc.Realm, lst *realmc.List, fileCK uint32, filePK bool,
	fileCols, usageCols map[string]int64, nf hub.NamedFile) error {
	fileRow, err := findOrCreateFileRow(r, fileCK, filePK, fileCols, nf.Hash)
	if err != nil {
		return err
	}
	defer r.ReleaseObject(fileRow)
	usage, err := lst.AddEmbedded()
	if err != nil {
		return fmt.Errorf("deploy: 建 Files usage（%s）: %w", nf.Filename, err)
	}
	defer r.ReleaseObject(usage)
	if err := r.SetString(usage, usageCols["Filename"], nf.Filename); err != nil {
		return fmt.Errorf("deploy: 写 Files usage Filename %q: %w", nf.Filename, err)
	}
	if err := r.SetLinkedObject(usage, usageCols["File"], fileRow); err != nil {
		return fmt.Errorf("deploy: 链 Files usage → RealmFile %s: %w", nf.Hash, err)
	}
	return nil
}

// findOrCreateFileRow 取/建 RealmFile 行（§5.3 `Find(File, hash) ?? Create`）。
// 主键形态走 GetOrCreate；无主键形态（fixture 镜像）查建组合。返回句柄由
// 调用方释放。
func findOrCreateFileRow(r *realmc.Realm, fileCK uint32, filePK bool, fileCols map[string]int64, hash string) (realmObjectPtr, error) {
	if filePK {
		obj, _, err := r.GetOrCreateObjectWithStringPK(fileCK, hash)
		if err != nil {
			return nil, fmt.Errorf("deploy: RealmFile %s GetOrCreate: %w", hash, err)
		}
		return obj, nil
	}
	obj, err := r.FindFirstByString(fileCK, fileCols["Hash"], hash)
	if err != nil {
		return nil, fmt.Errorf("deploy: 查 RealmFile %s: %w", hash, err)
	}
	if obj != nil {
		return obj, nil
	}
	obj, err = r.CreateObject(fileCK)
	if err != nil {
		return nil, fmt.Errorf("deploy: 新建 RealmFile %s: %w", hash, err)
	}
	if err := r.SetString(obj, fileCols["Hash"], hash); err != nil {
		r.ReleaseObject(obj)
		return nil, fmt.Errorf("deploy: 写 RealmFile %s Hash: %w", hash, err)
	}
	return obj, nil
}

// resolveRuleset 目标端规则集解析（§5.1-M2，公共实现见 resolveRulesetObj）。
func (w *beatmapSetWriter) resolveRuleset(shortName string) (realmObjectPtr, bool, error) {
	return resolveRulesetObj(w.r, w.rulesetCK, w.rulesetCols, shortName)
}

// resolveRulesetObj 目标端规则集解析（§5.1-M2；难度与成绩写入器共用，
// §5.2-4 的成绩规则集解析即此语义）：已有同名行复用；缺行且属官方四
// 规则集新建（Available=true）；fork 专有不凭空插（ok=false，调用方跳过
// 该项并计数）。返回行句柄由调用方释放。
func resolveRulesetObj(r *realmc.Realm, rulesetCK uint32, rulesetCols map[string]int64, shortName string) (realmObjectPtr, bool, error) {
	obj, err := r.FindFirstByString(rulesetCK, rulesetCols["ShortName"], shortName)
	if err != nil {
		return nil, false, fmt.Errorf("deploy: 查规则集 %q: %w", shortName, err)
	}
	if obj != nil {
		return obj, true, nil
	}
	def, ok := officialRulesets[shortName]
	if !ok {
		return nil, false, nil
	}
	obj, err = r.CreateObject(rulesetCK)
	if err != nil {
		return nil, false, fmt.Errorf("deploy: 新建官方规则集 %q: %w", shortName, err)
	}
	fail := func(err error) (realmObjectPtr, bool, error) {
		r.ReleaseObject(obj)
		return nil, false, err
	}
	// ShortName 是身份键且属结构列必备（两写入器 prepare 均已必备检查，
	// 恒在 map，同 setCols["Hash"] 直接索引先例）；其余标量列缺列走降级
	//（该列值不写入，missingColumns 预演已计数）——与 Available 同款逐列
	// ok 检查，S1 白名单∩自查不依赖底层 errno 兜底回滚。
	writes := []func() error{
		func() error { return r.SetString(obj, rulesetCols["ShortName"], shortName) },
	}
	if key, ok := rulesetCols["OnlineID"]; ok {
		writes = append(writes, func() error { return r.SetInt64(obj, key, def.onlineID) })
	}
	if key, ok := rulesetCols["Name"]; ok {
		writes = append(writes, func() error { return r.SetString(obj, key, def.name) })
	}
	if key, ok := rulesetCols["InstantiationInfo"]; ok {
		writes = append(writes, func() error { return r.SetString(obj, key, def.instantiationInfo) })
	}
	if key, ok := rulesetCols["Available"]; ok {
		writes = append(writes, func() error { return r.SetBool(obj, key, true) })
	}
	for _, write := range writes {
		if err := write(); err != nil {
			return fail(fmt.Errorf("deploy: 写官方规则集 %q: %w", shortName, err))
		}
	}
	return obj, true, nil
}

// createBeatmap 新建一行难度并挂好全部结构（标量白名单全列 + Ruleset
// 链接 + Difficulty/UserSettings embedded + 独立 Metadata 行 + 父集反向
// 链接），返回行句柄（调用方释放并挂入 Beatmaps 列表）。scope.beatmap
// 管难度 OnlineID，scope.account 管 Metadata.Author 的用户 id。
func (w *beatmapSetWriter) createBeatmap(bm hub.Beatmap, setObj, rsObj realmObjectPtr, scope idScope) (realmObjectPtr, error) {
	var bmObj realmObjectPtr
	var err error
	if w.bmPK {
		id, err := parseGuid(bm.ID)
		if err != nil {
			return nil, err
		}
		bmObj, err = w.r.CreateObjectWithGuidPK(w.bmCK, id)
		if err != nil {
			return nil, fmt.Errorf("deploy: 新建难度 %s（Guid 主键）: %w", bm.DifficultyName, err)
		}
	} else {
		bmObj, err = w.r.CreateObject(w.bmCK)
		if err != nil {
			return nil, fmt.Errorf("deploy: 新建难度 %s: %w", bm.DifficultyName, err)
		}
	}
	fail := func(err error) (realmObjectPtr, error) {
		w.r.ReleaseObject(bmObj)
		return nil, err
	}
	if !w.bmPK {
		if key, ok := w.bmCols["ID"]; ok {
			id, err := parseGuid(bm.ID)
			if err != nil {
				return fail(err)
			}
			if err := w.r.SetGuid(bmObj, key, id); err != nil {
				return fail(fmt.Errorf("deploy: 写难度 %s ID: %w", bm.DifficultyName, err))
			}
		}
	}
	for _, c := range []struct{ name, val string }{
		{"Hash", bm.Hash}, {"MD5Hash", bm.MD5Hash}, {"OnlineMD5Hash", bm.OnlineMD5Hash},
		{"DifficultyName", bm.DifficultyName},
	} {
		if key, ok := w.bmCols[c.name]; ok {
			if err := w.r.SetString(bmObj, key, c.val); err != nil {
				return fail(fmt.Errorf("deploy: 写难度 %s %s: %w", bm.DifficultyName, c.name, err))
			}
		}
	}
	for _, c := range []struct {
		name string
		val  int64
	}{
		{"Status", int64(bm.StatusInt)},
		{"EndTimeObjectCount", int64(bm.EndTimeObjectCount)},
		{"TotalObjectCount", int64(bm.TotalObjectCount)},
		{"BeatDivisor", int64(bm.BeatDivisor)},
	} {
		if key, ok := w.bmCols[c.name]; ok {
			if err := w.r.SetInt64(bmObj, key, c.val); err != nil {
				return fail(fmt.Errorf("deploy: 写难度 %s %s: %w", bm.DifficultyName, c.name, err))
			}
		}
	}
	// 难度 OnlineID 是排行榜和成绩提交的键（GetScoresRequest /
	// CreateSoloScoreRequest 都读它）。与集行同一套谱面域规则。
	if key, ok := w.bmCols["OnlineID"]; ok {
		if err := w.writeResolvedOnlineID(bmObj, key, int64(bm.OnlineID), true, scope.beatmap); err != nil {
			return fail(fmt.Errorf("deploy: 写难度 %s OnlineID: %w", bm.DifficultyName, err))
		}
	}
	for _, c := range []struct {
		name string
		val  float64
	}{
		{"Length", bm.Length}, {"BPM", bm.BPM}, {"StarRating", bm.StarRating},
	} {
		if key, ok := w.bmCols[c.name]; ok {
			if err := w.r.SetFloat64(bmObj, key, c.val); err != nil {
				return fail(fmt.Errorf("deploy: 写难度 %s %s: %w", bm.DifficultyName, c.name, err))
			}
		}
	}
	if key, ok := w.bmCols["Hidden"]; ok {
		if err := w.r.SetBool(bmObj, key, bm.Hidden); err != nil {
			return fail(fmt.Errorf("deploy: 写难度 %s Hidden: %w", bm.DifficultyName, err))
		}
	}
	// 可空时间列：nil 保持新建默认 NULL（不写即归位）。
	for _, c := range []struct {
		name string
		val  *time.Time
	}{
		{"LastLocalUpdate", bm.LastLocalUpdate},
		{"LastOnlineUpdate", bm.LastOnlineUpdate},
		{"LastPlayed", bm.LastPlayed},
	} {
		if key, ok := w.bmCols[c.name]; ok && c.val != nil {
			if err := w.r.SetTimestamp(bmObj, key, *c.val); err != nil {
				return fail(fmt.Errorf("deploy: 写难度 %s %s: %w", bm.DifficultyName, c.name, err))
			}
		}
	}
	if bm.EditorTimestamp != nil {
		if key, ok := w.bmCols["EditorTimestamp"]; ok {
			if err := w.r.SetFloat64(bmObj, key, *bm.EditorTimestamp); err != nil {
				return fail(fmt.Errorf("deploy: 写难度 %s EditorTimestamp: %w", bm.DifficultyName, err))
			}
		}
	}
	if err := w.initializeEmbeddedDefaults(bmObj); err != nil {
		return fail(fmt.Errorf("deploy: 初始化难度 %s 端本地记录: %w", bm.DifficultyName, err))
	}

	if err := w.r.SetLinkedObject(bmObj, w.bmCols["Ruleset"], rsObj); err != nil {
		return fail(fmt.Errorf("deploy: 链难度 %s → Ruleset: %w", bm.DifficultyName, err))
	}

	// Difficulty embedded（六个数值列；embedded 对象结构性建出，列缺失只
	// 降级数值面）。
	if key, ok := w.bmCols["Difficulty"]; ok {
		diff, err := w.r.SetEmbedded(bmObj, key)
		if err != nil {
			return fail(fmt.Errorf("deploy: 建难度 %s Difficulty embedded: %w", bm.DifficultyName, err))
		}
		for _, c := range []struct {
			name string
			val  float32
		}{
			{"DrainRate", bm.Difficulty.DrainRate}, {"CircleSize", bm.Difficulty.CircleSize},
			{"OverallDifficulty", bm.Difficulty.OverallDifficulty},
			{"ApproachRate", bm.Difficulty.ApproachRate},
		} {
			if key, ok := w.diffCols[c.name]; ok {
				if err := w.r.SetFloat32(diff, key, c.val); err != nil {
					w.r.ReleaseObject(diff)
					return fail(fmt.Errorf("deploy: 写难度数值 %s: %w", c.name, err))
				}
			}
		}
		for _, c := range []struct {
			name string
			val  float64
		}{
			{"SliderMultiplier", bm.Difficulty.SliderMultiplier},
			{"SliderTickRate", bm.Difficulty.SliderTickRate},
		} {
			if key, ok := w.diffCols[c.name]; ok {
				if err := w.r.SetFloat64(diff, key, c.val); err != nil {
					w.r.ReleaseObject(diff)
					return fail(fmt.Errorf("deploy: 写难度数值 %s: %w", c.name, err))
				}
			}
		}
		w.r.ReleaseObject(diff)
	}

	// UserSettings embedded（唯一列 Offset 的扁平投影）。
	if key, ok := w.bmCols["UserSettings"]; ok {
		us, err := w.r.SetEmbedded(bmObj, key)
		if err != nil {
			return fail(fmt.Errorf("deploy: 建难度 %s UserSettings embedded: %w", bm.DifficultyName, err))
		}
		if key, ok := w.usCols["Offset"]; ok {
			if err := w.r.SetFloat64(us, key, bm.UserSettingsOffset); err != nil {
				w.r.ReleaseObject(us)
				return fail(fmt.Errorf("deploy: 写难度 %s Offset: %w", bm.DifficultyName, err))
			}
		}
		w.r.ReleaseObject(us)
	}

	// Metadata 独立行（每难度一份，lazer-baseline §2.5/§2.6）。
	mdObj, err := w.createMetadata(bm.Metadata, scope)
	if err != nil {
		return fail(err)
	}
	if err := w.r.SetLinkedObject(bmObj, w.bmCols["Metadata"], mdObj); err != nil {
		w.r.ReleaseObject(mdObj)
		return fail(fmt.Errorf("deploy: 链难度 %s → Metadata: %w", bm.DifficultyName, err))
	}
	w.r.ReleaseObject(mdObj)

	// 父集前向链接（BeatmapInfo.BeatmapSet，lazer-baseline §2.5）。
	if err := w.r.SetLinkedObject(bmObj, w.bmCols["BeatmapSet"], setObj); err != nil {
		return fail(fmt.Errorf("deploy: 链难度 %s → BeatmapSet: %w", bm.DifficultyName, err))
	}
	return bmObj, nil
}

func (w *beatmapSetWriter) initializeEmbeddedDefaults(obj realmObjectPtr) error {
	for _, spec := range w.embeddedDefaults {
		embedded, err := w.r.SetEmbedded(obj, spec.property)
		if err != nil {
			return err
		}
		for name, value := range spec.values {
			if err := w.r.SetFloat64(embedded, spec.columns[name], value); err != nil {
				w.r.ReleaseObject(embedded)
				return fmt.Errorf("写 %s: %w", name, err)
			}
		}
		w.r.ReleaseObject(embedded)
	}
	return nil
}

// forEachBeatmapMissingEmbedded 遍历目标库全部 BeatmapSet → Beatmaps，
// 对每个难度行找出缺失的 embedded 默认记录（按 Profile 声明顺序），交给
// visit 处理；返回访问过的难度行数。len(embeddedDefaults)==0 时直接返回。
func (w *beatmapSetWriter) forEachBeatmapMissingEmbedded(visit func(bm realmObjectPtr, missing []embeddedDefaultWriter) error) (int, error) {
	if len(w.embeddedDefaults) == 0 {
		return 0, nil
	}
	visited := 0
	err := w.r.ForEach(w.setCK, func(setObj realmObjectPtr) error {
		lst, err := w.r.GetList(setObj, w.setCols["Beatmaps"])
		if err != nil {
			return err
		}
		defer lst.Close()
		n, err := lst.Size()
		if err != nil {
			return err
		}
		for i := uint64(0); i < n; i++ {
			bm, err := lst.GetLinkedObject(i)
			if err != nil {
				return err
			}
			if bm == nil {
				continue
			}
			visited++
			var missing []embeddedDefaultWriter
			for _, spec := range w.embeddedDefaults {
				embedded, err := w.r.GetLinkedObject(bm, spec.property)
				if err != nil {
					w.r.ReleaseObject(bm)
					return err
				}
				if embedded == nil {
					missing = append(missing, spec)
				} else {
					w.r.ReleaseObject(embedded)
				}
			}
			if len(missing) > 0 {
				if err := visit(bm, missing); err != nil {
					w.r.ReleaseObject(bm)
					return err
				}
			}
			w.r.ReleaseObject(bm)
		}
		return nil
	})
	return visited, err
}

// countMissingEmbeddedDefaults 统计缺失任一 embedded 默认记录的难度行数
// （只读探测：决定修复是否需要备份与写事务）。
func (w *beatmapSetWriter) countMissingEmbeddedDefaults() (int, error) {
	missing := 0
	_, err := w.forEachBeatmapMissingEmbedded(func(realmObjectPtr, []embeddedDefaultWriter) error {
		missing++
		return nil
	})
	return missing, err
}

// repairMissingEmbeddedDefaults 为缺失的难度行按声明补建 embedded 默认记录
// （客户端默认值，不是工具发明的取值），返回修复的行数。
func (w *beatmapSetWriter) repairMissingEmbeddedDefaults() (int, error) {
	fixed := 0
	_, err := w.forEachBeatmapMissingEmbedded(func(bm realmObjectPtr, missing []embeddedDefaultWriter) error {
		saved := w.embeddedDefaults
		w.embeddedDefaults = missing
		err := w.initializeEmbeddedDefaults(bm)
		w.embeddedDefaults = saved
		if err != nil {
			return err
		}
		fixed++
		return nil
	})
	return fixed, err
}

// createMetadata 新建一行 BeatmapMetadata（C2 白名单全列：标量 + Author
// embedded RealmUser + UserTags 列表），返回行句柄（调用方释放）。
// scope.account 决定 Author.OnlineID：同账号域随行携带、异域置 -1
// （本函数只服务新建链路——就地更新不动难度/Metadata，无「异域更新」态）。
// 谱面 id 与作者用户 id 不是同一个命名空间。
func (w *beatmapSetWriter) createMetadata(md hub.Metadata, scope idScope) (realmObjectPtr, error) {
	mdObj, err := w.r.CreateObject(w.mdCK)
	if err != nil {
		return nil, fmt.Errorf("deploy: 新建 Metadata 行: %w", err)
	}
	fail := func(err error) (realmObjectPtr, error) {
		w.r.ReleaseObject(mdObj)
		return nil, err
	}
	for _, c := range []struct{ name, val string }{
		{"Title", md.Title}, {"TitleUnicode", md.TitleUnicode},
		{"Artist", md.Artist}, {"ArtistUnicode", md.ArtistUnicode},
		{"Source", md.Source}, {"Tags", md.Tags},
		{"AudioFile", md.AudioFile}, {"BackgroundFile", md.BackgroundFile},
	} {
		if key, ok := w.mdCols[c.name]; ok {
			if err := w.r.SetString(mdObj, key, c.val); err != nil {
				return fail(fmt.Errorf("deploy: 写 Metadata %s: %w", c.name, err))
			}
		}
	}
	if key, ok := w.mdCols["PreviewTime"]; ok {
		if err := w.r.SetInt64(mdObj, key, int64(md.PreviewTime)); err != nil {
			return fail(fmt.Errorf("deploy: 写 Metadata PreviewTime: %w", err))
		}
	}
	if key, ok := w.mdCols["Author"]; ok {
		author, err := w.r.SetEmbedded(mdObj, key)
		if err != nil {
			return fail(fmt.Errorf("deploy: 建 Metadata Author embedded: %w", err))
		}
		if key, ok := w.userCols["OnlineID"]; ok {
			// S8（RealmUser.OnlineID）：异域新行置 -1——跨服务器命名空间的
			// 用户 id 不落目标库（对齐集行 OnlineID 与成绩写入器 User.OnlineID
			// 的处理面）。
			want := int64(md.Author.OnlineID)
			if !scope.account {
				want = -1
			}
			if err := w.r.SetInt64(author, key, want); err != nil {
				w.r.ReleaseObject(author)
				return fail(fmt.Errorf("deploy: 写 Author OnlineID: %w", err))
			}
		}
		for _, c := range []struct{ name, val string }{
			{"Username", md.Author.Username}, {"CountryString", md.Author.CountryString},
		} {
			if key, ok := w.userCols[c.name]; ok {
				if err := w.r.SetString(author, key, c.val); err != nil {
					w.r.ReleaseObject(author)
					return fail(fmt.Errorf("deploy: 写 Author %s: %w", c.name, err))
				}
			}
		}
		w.r.ReleaseObject(author)
	}
	if key, ok := w.mdCols["UserTags"]; ok && len(md.UserTags) > 0 {
		lst, err := w.r.GetList(mdObj, key)
		if err != nil {
			return fail(fmt.Errorf("deploy: 取 Metadata UserTags: %w", err))
		}
		for _, tag := range md.UserTags {
			if err := lst.AddString(tag); err != nil {
				lst.Close()
				return fail(fmt.Errorf("deploy: 写 UserTags %q: %w", tag, err))
			}
		}
		lst.Close()
	}
	return mdObj, nil
}

// missingColumns 报告各标量白名单 ∩ 目标实际列的差集（"类.列" 形态，
// 人话原因的列名清单；结构列缺失已走 absent 不在此列）。
func (w *beatmapSetWriter) missingColumns() []string {
	if w.absent {
		return nil
	}
	var out []string
	for _, c := range []struct {
		cls  string
		cols map[string]int64
		want []string
		skip map[string]bool
	}{
		{"BeatmapSet", w.setCols, setScalarCols, map[string]bool{"ID": true, "Hash": true}},
		{"Beatmap", w.bmCols, bmScalarCols, map[string]bool{"ID": true}},
		{"BeatmapMetadata", w.mdCols, mdScalarCols, nil},
		{"Ruleset", w.rulesetCols, rulesetColsWanted, nil},
	} {
		for _, name := range c.want {
			if c.skip[name] {
				continue
			}
			if w.allowed != nil && !w.allowed[c.cls][name] {
				continue
			}
			if _, ok := c.cols[name]; !ok {
				out = append(out, c.cls+"."+name)
			}
		}
	}
	return out
}
