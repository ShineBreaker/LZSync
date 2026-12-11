package appsvc

// §0.3 基线三方判定引擎（G7/G8 主体）：
//
// 输入面 = 各端 presence 投影（当前值 v(f,I) 的来源，含未参与本轮收集
// 端的最后已知值）+ baseline 表（b(f,I)，上轮同步结束时的取值指纹）+
// game.ini 快照仓（逐键）+ beatmap_identity 证据强度 + 各端 tombstone。
//
// 判定模型（逐同步身份，design.md §0.3）：
//  1. 有任一端持基线 → 候选 = 变更来源 Δ = {v(f) : f∈Source 且 f 有基线
//     且 v(f)≠b(f) 且 v(f) 非缺席}；无基线 → 候选 = 全部来源端持有值。
//  2. 候选多值 → 冲突（各端不动）；唯一 → 决定值 v*。
//  3. 目标端写入前提：v(t)=b(t)（未自行改动）；目标端自行改动（含删除）
//     且 ≠v* → 保护跳过并计冲突；无基线的不同取值同样计冲突——新端的
//     异值不得压过既有取值。
//  4. 缺席不是变更来源（B6）：删除不传播、也不复活；目标端在决定值上的
//     tombstone 命中 → 恢复组（需用户显式处置）。
//
// 判定粒度按 §0.3 表：收藏夹逐成员（member=md5，值 "1"/"0"）、键位按
// 三段身份（值 = 该动作组合集）、game.ini 逐白名单键、其余按内容键/
// 谱面身份键整体。
//
// 引擎纯函数化：buildUnits 提取取值面 → decideAll 逐单位判定 →
// assemblePlans 装配逐端计划；产物 outcome 同时是基线推进面
// （advanceBaselines 在一轮结束后按最终快照重算取值再写基线）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"lzsync/internal/deploy"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
	"lzsync/internal/inisettings"
)

// unitKey 判定单位 = (kind, identity, member)；member 仅收藏逐成员
// 判定使用（其他 kind 恒 ""）。kind 对 game.ini 是伪 kind
// hub.BaselineKindGameIni。
type unitKey struct {
	kind     string
	identity string
	member   string
}

// unitVal 一端一单位的当前值：fp = 同步值指纹（BaselineAbsent = 已知
// 缺席）；payload = 该端该单位的投影载荷（local_values JSON / ini 键值
// 原文），决定值写入面消费。
type unitVal struct {
	fp      string
	payload string
	source  string
}

// unitRow 一个判定单位的全部输入：各端当前值 + 各端基线值（仅有行的端）。
type unitRow struct {
	cur  map[string]unitVal // fork → 当前值（无条目 = 无 presence/快照行 = 缺席）
	base map[string]string  // fork → 基线值（无条目 = 无同步史）
}

// unitDecision 判定结果。
type unitDecision struct {
	decided    bool            // 唯一候选 → 有决定值
	fp         string          // 决定值指纹
	winner     string          // 决定值来源端（fp 的首个候选来源）
	conflict   bool            // 候选多值 → 全局冲突（任何端不动）
	writable   map[string]bool // 目标端可写 v*（未改动/缺席/已收敛）
	protected  map[string]bool // 目标端自行改动且 ≠v* → 保护跳过
	divergent  map[string]bool // 无基线不同取值（新端异值）→ 冲突
	forced     bool            // 用户拍板构造（勾选处置以某端为准）：弱键/tombstone 门降级为 NeedsConfirm/Restore 项而非搁置
	provenance string          // change = 来源端变化，gap = 目标端缺席补齐
	payload    string          // canonical fallback 的决定值载荷
	source     string          // canonical fallback 的来源端
}

// decideOutcome 引擎产物。
type decideOutcome struct {
	plans   map[string][]deploy.PlanItem          // 目标端 → 计划项
	ini     map[string]map[string]deploy.IniValue // 目标端 → ini 键 → 决定值
	pending PendingSummary                        // 待处理计数（全局去重）
	units   map[unitKey]*unitRow                  // 评估过的全部单位（基线推进面）
	decs    map[unitKey]*unitDecision             // 单位 → 判定
	in      *decideInput                          // 引擎输入面（勾选处置的胜者装配复用）
}

// decideInput 引擎输入（run.go 装载）。
type decideInput struct {
	hub       *hub.Store
	presence  map[string]map[hub.EntityKind]map[string]string // fork → kind → 内容键 → local_values（大实体类按需懒读）
	baseline  map[unitKey]map[string]string                   // 单位 → fork → 基线值
	ini       map[string]map[string]string                    // fork → 键 → 值（仅有快照端）
	skinNames map[string]map[string]string                    // fork → 皮肤内容键 → Name（presence 投影；Name 弱键防线的预演面）
	setVis    map[string]map[string]string                    // fork → 集内容键 → 该端非隐藏难度哈希逗号列表（presence_set_meta.vis_hash_list；Hidden 是端本地字段）
	sources   []string                                        // 全部 Source 端（含本轮跳过——最后已知值）
	targets   []string                                        // 全部 Target 端（含本轮跳过）
	live      map[string]bool                                 // 本轮未跳过的目标端（出计划者）
	kinds     map[hub.EntityKind]bool                         // 开启板块实体类
	gameIni   bool                                            // ini 板块开关
	tombs     map[string]map[hub.EntityKind]map[string]int64  // 目标端 → kind → 键 → deletedAt
	evidence  map[string]bool                                 // beatmap identity_key → 强键已确认可用
	hashIdent map[string]string                               // 内容哈希 → 注册身份键（identity_version 表锚）
	rejected  map[string]bool                                 // 已否决的弱键身份键（ui-spec §3.5「不是同一谱面」）：其下各版本拆成独立单位
	canon     *canonicalIndex                                 // canonical 载荷索引（create 的载荷来源）
	sum       *summarizer
}

// canonicalIndex canonical 载荷索引（判定单位 → 写面载荷/身份键）。
// 决定值必须落库可查：谱面集 create 按内容键、收藏 create 以 canonical
// 行为底（成员集替换为决定集）、成绩载荷供名录交集预检。
type canonicalIndex struct {
	collections     map[string]string // name → canonical payload JSON
	sets            map[string]bool   // 内容键 → canonical 行存在
	setOrigin       map[string]string // 内容键 → origin_fork（legacy 来源载荷不进 realm 端，P0-2）
	setRep          map[string]string // 内容键 → 等价类代表哈希（难度 MD5 集合全同的各哈希中优先非 legacy 来源者；无等价即自身）
	setVisHashes    map[string]string // 内容键 → 集内非隐藏难度哈希逗号列表（vis_hash_list；成绩挂接预演与写入器索引同口径）
	skins           map[string]string // 内容键 → canonical payload JSON（G11：交集预检要 Protected/指纹段）
	scores          map[string]string // 组合内容键 → canonical payload JSON
	kbs             map[string]bool   // 四段内容键 → canonical 行存在
	settings        map[string]bool
	presets         map[string]bool
	units           map[unitKey][]unitVal // canonical 判定单位候选
	beatmapVersions map[string][]string   // identity → hub 已知全部版本哈希
}

// presenceLocal 取指定端与键的 presence.local_values：已装入内存直接返回，
// 大实体类（beatmap_set/skin/score）冷路径跳过 180+ MB 全量读取，极罕见的
// 兜底/拍板场景走单行主键查询按需懒读。
func (in *decideInput) presenceLocal(fork string, kind hub.EntityKind, key string) string {
	if m, ok := in.presence[fork]; ok {
		if lv := m[kind][key]; lv != "" {
			return lv
		}
	}
	if in.hub == nil {
		return ""
	}
	var lv string
	_ = in.hub.DB().QueryRow(
		`SELECT local_values FROM presence WHERE fork_id=? AND kind=? AND content_key=?`,
		fork, string(kind), key).Scan(&lv)
	return lv
}

// setGuidOf 从谱面集载荷 JSON 取 Guid；缺键/坏 JSON 返回空。只解 ID 一个
// 字段，不构造整份谱面集 DTO。
func setGuidOf(payload string) string {
	var head struct{ ID string }
	if json.Unmarshal([]byte(payload), &head) != nil {
		return ""
	}
	return head.ID
}

// canonicalSetGuid canonical 谱面集载荷的 Guid：写入器判「同 Guid 就地
// 刷新」比对的 bs.ID 同源（谱面集投放恒按内容键读 canonical 行）。只有
// 版本替换项用得到，按需单行读取，SQL 侧只取这一个字段；读不到返回空。
func (in *decideInput) canonicalSetGuid(key string) string {
	if in.hub == nil {
		return ""
	}
	var id string
	_ = in.hub.DB().QueryRow(
		`SELECT COALESCE(json_extract(payload, '$.ID'), '') FROM beatmap_set WHERE content_hash=?`,
		key).Scan(&id)
	return id
}

// versionReplacesInPlace 版本替换项在写入器现场是否走「同 Guid 就地
// 刷新」分支（writer_set.execVersionReplace：新行不在场、旧集行的 Guid
// 等于决定值集的 Guid）。判不准——目标端无旧集 presence、任一侧缺 Guid、
// 读不到——一律按否：索引维持写前口径，不同 Guid 分支本就不删难度行。
func (in *decideInput) versionReplacesInPlace(target string, it deploy.PlanItem) bool {
	if it.OldContentKey == "" {
		return false
	}
	return deploy.SameSetGuid(
		setGuidOf(in.presenceLocal(target, hub.KindBeatmapSet, it.OldContentKey)),
		in.canonicalSetGuid(it.ContentKey))
}

// absentEq 各类「缺席等价值」判定：实体类 = BaselineAbsent；收藏成员
// = BaselineAbsent 或 "0"（持有收藏但缺成员——新成员补缺不是冲突）。
func absentEq(kind string, v string) bool {
	if v == hub.BaselineAbsent {
		return true
	}
	return kind == string(hub.KindCollection) && v == "0"
}

// unitValueEq 判定单位取值相等：缺席等价归一（absentEq 的对称版——收藏
// 成员的 "0" 与 BaselineAbsent 同义）之后比较。
func unitValueEq(kind, a, b string) bool {
	return a == b || (absentEq(kind, a) && absentEq(kind, b))
}

// decideUnit 单单位三方判定（§0.3）。sources/targets 按 ForkID 排序传入
// （胜者端取候选中序最前者——同值多端时确定性）。
func decideUnit(key unitKey, row *unitRow, sources, targets []string) *unitDecision {
	return decideUnitWithFallback(key, row, sources, targets, nil)
}

// decideUnitWithFallback 在没有来源端发生变化时，为缺席目标端启用 gap
// 补齐候选。fallback 是 hub canonical 对该判定单位的候选集合，来源端当前
// 值优先于它。gap 候选只允许写入缺席目标，已有不同取值视为已接受或受保护
// 差异，避免补齐过程覆盖用户现有数据。
func decideUnitWithFallback(key unitKey, row *unitRow, sources, targets []string, fallback []unitVal) *unitDecision {
	return decideUnitWithTombs(key, row, sources, targets, fallback, nil, nil)
}

func decideUnitWithTombs(key unitKey, row *unitRow, sources, targets []string, fallback []unitVal,
	tombs map[string]map[hub.EntityKind]map[string]int64, beatmapVersions map[string][]string) *unitDecision {
	d := &unitDecision{
		writable:  map[string]bool{},
		protected: map[string]bool{},
		divergent: map[string]bool{},
	}
	cur := func(f string) string {
		if v, ok := row.cur[f]; ok {
			return v.fp
		}
		return hub.BaselineAbsent
	}
	// 缺席等价归一：收藏成员的基线 "0"（持夹缺成员）与无行（缺席）是同一
	// 语义态——按 absentEq 折叠后再比，否则「收藏在而成员缺席」被误判成
	// 端自行改动。
	eq := func(a, b string) bool {
		return a == b || (absentEq(key.kind, a) && absentEq(key.kind, b))
	}
	// 设置类（game_ini / ruleset_setting）若某端此前基线仅为 BaselineAbsent
	//（例如首次接入 Ez2game.ini / game.dev.ini / stable cfg），其首次带值
	// 出现且与既有端的非缺席基线不同，属 §0.3 规则 5「新端带着自有设置出现」：
	// 绝不把新端旧配置当成「最新改动」静默覆盖既有端，而是交冲突收件箱拍板。
	isSettingKind := key.kind == hub.BaselineKindGameIni || key.kind == string(hub.KindRulesetSetting)
	// 收藏成员单位（B6）：成员从持有变缺席是取值变化（成员增删走 B4），
	// 不是整条删除——缺席值可入候选；整值单位缺席仍是删除走 tombstone。
	isMember := key.kind == string(hub.KindCollection) && key.member != ""
	hasOtherNonAbsentBase := func(self, val string) bool {
		for other, ob := range row.base {
			if other != self && !absentEq(key.kind, ob) && ob != val {
				return true
			}
		}
		return false
	}

	// 候选集：fp → 首个持有来源端。来源端当前值即使没有变化，也只在
	// 存在目标缺席时作为 gap 候选，不能改变已有目标的接受差异。
	cands := map[string]string{}
	newlyDivergentSetting := false
	if len(row.base) > 0 {
		for _, f := range sources { // 变更来源 Δ
			b, hasB := row.base[f]
			v := cur(f)
			if hasB && !eq(v, b) && (!absentEq(key.kind, v) || isMember) {
				if isSettingKind && absentEq(key.kind, b) && hasOtherNonAbsentBase(f, v) {
					newlyDivergentSetting = true
					continue
				}
				// 成员缺席归一为 "0"（"0" 与 BaselineAbsent 等价，
				// 多端同删须合并为一候选）。
				cv := v
				if isMember && absentEq(key.kind, v) {
					cv = "0"
				}
				if _, ok := cands[cv]; !ok {
					cands[cv] = f
				}
			}
		}
	} else {
		for _, f := range sources { // 无同步史：全部来源持有值为候选
			v := cur(f)
			if !absentEq(key.kind, v) {
				if _, ok := cands[v]; !ok {
					cands[v] = f
				}
			}
		}
	}
	if newlyDivergentSetting && len(cands) == 0 {
		d.conflict = true
		return d
	}
	changedCandidates := false
	if len(row.base) > 0 {
		for _, f := range sources {
			b, hasB := row.base[f]
			v := cur(f)
			if hasB && !eq(v, b) && (!absentEq(key.kind, v) || isMember) {
				if isSettingKind && absentEq(key.kind, b) && hasOtherNonAbsentBase(f, v) {
					continue
				}
				changedCandidates = true
			}
		}
	}
	if len(cands) == 0 {
		gap := false
		for _, t := range targets {
			base, hasBase := row.base[t]
			if absentEq(key.kind, cur(t)) && (!hasBase || absentEq(key.kind, base) || tombstoneForUnit(tombs, t, key, row, beatmapVersions)) {
				gap = true
				break
			}
		}
		if gap {
			for _, f := range sources {
				v := cur(f)
				if absentEq(key.kind, v) {
					continue
				}
				if _, ok := cands[v]; !ok {
					cands[v] = f
				}
			}
			if len(cands) == 0 {
				for _, v := range fallback {
					if absentEq(key.kind, v.fp) {
						continue
					}
					if _, ok := cands[v.fp]; !ok {
						cands[v.fp] = ""
					}
				}
			}
			if len(cands) == 1 {
				d.provenance = "gap"
			}
		}
	}
	switch len(cands) {
	case 0:
		return d // 无候选 → 保留差异（各端不动）
	case 1:
		if d.provenance == "" {
			d.provenance = "change"
			if !changedCandidates {
				d.provenance = "gap"
			}
		}
		for fp, w := range cands {
			d.decided, d.fp, d.winner = true, fp, w
		}
		if d.provenance == "gap" {
			for _, v := range fallback {
				if v.fp == d.fp {
					d.payload = v.payload
					d.source = v.source
					break
				}
			}
		}
	default:
		d.conflict = true
		return d
	}
	// 参与端评估（规则 3/4/5——规则 5「无基线的不同取值」覆盖全部参与端，
	// 源端的新异值同样计冲突；writable 只被目标端消费，源端多标记无害）。
	seen := map[string]bool{}
	for _, t := range append(append([]string{}, targets...), sources...) {
		if seen[t] {
			continue
		}
		seen[t] = true
		b, hasB := row.base[t]
		v := cur(t)
		if d.provenance == "gap" {
			switch {
			case v == d.fp:
				// 已持有决定值，已收敛。
			case absentEq(key.kind, v) && (!hasB || absentEq(key.kind, b)):
				d.writable[t] = true
			case absentEq(key.kind, v) && hasB:
				if tombstoneForUnit(tombs, t, key, row, beatmapVersions) {
					d.writable[t] = true
				} else {
					d.protected[t] = true
				}
			case hasB && eq(v, b) && !absentEq(key.kind, b):
				// 基线与当前都为非缺席值，属于用户已接受的差异。
				d.protected[t] = true
			case !hasB:
				d.divergent[t] = true
			default:
				d.protected[t] = true
			}
			continue
		}
		switch {
		case hasB && eq(v, b): // 未改动（缺席等价归一后同值）
			if v != d.fp {
				d.writable[t] = true
			}
		case hasB: // 自行改动（含删除：v 为缺席值仍与基线不同）
			if v == d.fp {
				// 已收敛到决定值——无写无冲突
			} else if absentEq(key.kind, v) && tombstoneForUnit(tombs, t, key, row, beatmapVersions) {
				// tombstone 命中仍交给装配层计入恢复组，不能被保护分支静默吞掉。
				d.writable[t] = true
			} else {
				d.protected[t] = true
			}
		case absentEq(key.kind, v): // 无基线且缺席 → 可补缺
			d.writable[t] = true
		case v == d.fp: // 无基线但值恰是决定值 → 已一致
		default: // 无基线的不同取值 → 冲突（规则 5）
			d.divergent[t] = true
		}
	}
	return d
}

// buildUnits 提取判定面：presence/ini → 单位取值表。只纳入开启板块与
// Source||Target 端的行；其余端 presence 行不参与判定（B9）。
// 第二返回是「内容键 → 判定单位」索引（kind\x00ck → 单位列表）：数据
// 浏览页把对账行态叠加到三方判定结果时用（G12）——谱面集单位按身份键、
// 键位按三段身份、收藏按哨兵+逐成员，行级内容键不直接等于单位身份。
func buildUnits(in *decideInput) (map[unitKey]*unitRow, map[string][]unitKey) {
	units := map[unitKey]*unitRow{}
	ckIx := map[string][]unitKey{}
	buildUnitsInto(in, units, ckIx, nil)
	return units, ckIx
}

// buildUnitsInto 把 in 的取值面提进既有 units。only 非空 = 只重提这些端
// （写后重读，reloadUnitValues）：基线与 canonical 两段并入只建行，行已
// 存在，直接跳过。
func buildUnitsInto(in *decideInput, units map[unitKey]*unitRow, ckIx map[string][]unitKey, only map[string]bool) {
	ix := func(kind hub.EntityKind, ck string, uk unitKey) {
		if ckIx == nil {
			return // 只重提部分端：索引早已建好
		}
		k := string(kind) + "\x00" + ck
		ckIx[k] = append(ckIx[k], uk)
	}
	rowOf := func(k unitKey) *unitRow {
		r, ok := units[k]
		if !ok {
			r = &unitRow{cur: map[string]unitVal{}, base: map[string]string{}}
			units[k] = r
		}
		return r
	}
	participating := map[string]bool{}
	for _, f := range in.sources {
		participating[f] = true
	}
	for _, f := range in.targets {
		participating[f] = true
	}

	for _, fork := range sortedKeys(in.presence) {
		if !participating[fork] || (only != nil && !only[fork]) {
			continue
		}
		for kind, rows := range in.presence[fork] {
			if !in.kinds[kind] {
				continue
			}
			switch kind {
			case hub.KindCollection:
				for ck, lv := range rows {
					var c hub.Collection
					if json.Unmarshal([]byte(lv), &c) != nil {
						continue // 单行坏载荷不挡路（投影层已计跳过）
					}
					name := c.Name
					if name == "" {
						name = ck
					}
					// 身份级哨兵单位（每条收藏行都产）：持有态判定与
					// 「目标端是否持有该收藏」的事实面——空收藏靠它才能
					// 进判定；有成员的收藏也靠它区分「未持有」与「空集」。
					sentinel := unitKey{string(kind), name, ""}
					r := rowOf(sentinel)
					r.cur[fork] = unitVal{fp: "held", payload: lv}
					ix(kind, ck, sentinel)
					for _, m := range c.BeatmapMD5Hashes {
						mu := unitKey{string(kind), name, m}
						rm := rowOf(mu)
						rm.cur[fork] = unitVal{fp: "1", payload: lv}
						ix(kind, ck, mu)
					}
				}
			case hub.KindBeatmapSet:
				for ck := range rows {
					// 身份锚 = hub 注册表（identity_version），载荷现算只做
					// 兜底：已注册键直接零反序列化命中，避免每轮解码 175+ MB JSON。
					ik := in.hashIdent[ck]
					if ik == "" {
						if lv := in.presenceLocal(fork, kind, ck); lv != "" {
							var bs hub.BeatmapSet
							if json.Unmarshal([]byte(lv), &bs) != nil {
								continue
							}
							ik, _ = hub.BeatmapSetIdentityKey(&bs)
						} else {
							continue
						}
					}
					ik = in.unitIdentityOf(ck, ik)
					uk := unitKey{string(kind), ik, ""}
					r := rowOf(uk)
					hashes := decodeSetFP(r.cur[fork].fp)
					// 判定值用等价类代表哈希组 fp（难度 MD5 集合全同的各哈希同一
					// 版本）；同端同时持有等价两哈希时折叠为一个。
					hashes = append(hashes, in.canon.setRepOf(ck))
					sort.Strings(hashes)
					r.cur[fork] = unitVal{fp: encodeSetFP(slices.Compact(hashes))}
					ix(kind, ck, uk)
				}
			case hub.KindRulesetSetting:
				for ck, lv := range rows {
					var rs hub.RulesetSetting
					if json.Unmarshal([]byte(lv), &rs) != nil {
						continue
					}
					uk := unitKey{string(kind), ck, ""}
					r := rowOf(uk)
					r.cur[fork] = unitVal{fp: rs.Value, payload: lv}
					ix(kind, ck, uk)
				}
			case hub.KindModPreset:
				for ck, lv := range rows {
					var mp hub.ModPreset
					if json.Unmarshal([]byte(lv), &mp) != nil {
						continue
					}
					uk := unitKey{string(kind), ck, ""}
					r := rowOf(uk)
					r.cur[fork] = unitVal{fp: mp.Description + "\x00" + mp.ModsJson, payload: lv}
					ix(kind, ck, uk)
				}
			case hub.KindKeyBinding:
				for ck, lv := range rows {
					var kb hub.KeyBinding
					if json.Unmarshal([]byte(lv), &kb) != nil {
						continue
					}
					ik := hub.KeyBindingIdentityKey(kb.RulesetName, kb.Variant, kb.ActionInt)
					uk := unitKey{string(kind), ik, ""}
					ix(kind, ck, uk)
					r := rowOf(uk)
					combos := decodeSetFP(r.cur[fork].fp)
					found := false
					for _, c := range combos {
						if c == kb.KeyCombination {
							found = true
							break
						}
					}
					if !found {
						combos = append(combos, kb.KeyCombination)
						sort.Strings(combos)
					}
					// payload 保留首行：裁决载荷以它为模板改组合+新 Guid。
					lv0 := r.cur[fork].payload
					if lv0 == "" {
						lv0 = lv
					}
					r.cur[fork] = unitVal{fp: encodeSetFP(combos), payload: lv0}
				}
			case hub.KindSkin, hub.KindScore:
				for ck := range rows {
					uk := unitKey{string(kind), ck, ""}
					r := rowOf(uk)
					r.cur[fork] = unitVal{fp: "held"}
					ix(kind, ck, uk)
				}
			}
		}
	}

	// game.ini 逐键（仅开启板块 + 有快照端）。
	if in.gameIni {
		for _, fork := range sortedKeys(in.ini) {
			if !participating[fork] || (only != nil && !only[fork]) {
				continue
			}
			for k, v := range in.ini[fork] {
				r := rowOf(unitKey{hub.BaselineKindGameIni, k, ""})
				r.cur[fork] = unitVal{fp: v, payload: v}
			}
		}
	}
	if only != nil {
		return
	}

	// 基线并入：身份从全部端消失后仍有基线行 → 单位照常评估（决定缺席）。
	for uk, forks_ := range in.baseline {
		if uk.kind == hub.BaselineKindGameIni && !in.gameIni {
			continue
		}
		if uk.kind != hub.BaselineKindGameIni && !in.kinds[hub.EntityKind(uk.kind)] {
			continue
		}
		r := rowOf(uk)
		for f, v := range forks_ {
			if participating[f] {
				r.base[f] = v
			}
		}
	}
	// canonical 是 hub 的单一真相源。即使本轮所有 Source 都缺席，只要
	// canonical 有该身份，也要把单位纳入判定，供目标端 gap 补齐。
	for uk := range in.canon.units {
		if uk.kind == hub.BaselineKindGameIni {
			continue
		}
		if !in.kinds[hub.EntityKind(uk.kind)] {
			continue
		}
		rowOf(uk)
	}
}

// decideAll 逐单位判定。
func decideAll(units map[unitKey]*unitRow, sources, targets []string) map[unitKey]*unitDecision {
	out := map[unitKey]*unitDecision{}
	for uk, row := range units {
		out[uk] = decideUnit(uk, row, sources, targets)
	}
	return out
}

func decideAllWithFallback(in *decideInput, units map[unitKey]*unitRow) map[unitKey]*unitDecision {
	out := map[unitKey]*unitDecision{}
	for uk, row := range units {
		out[uk] = decideUnitWithTombs(uk, row, in.sources, in.targets, in.canon.units[uk], in.tombs, in.canon.beatmapVersions)
	}
	return out
}

// encodeSetFP/decodeSetFP 集合值指纹编码（键位组合集/谱面版本集/收藏
// 成员集：JSON 数组，元素排序后在调用侧完成）。
func encodeSetFP(set []string) string {
	b, _ := json.Marshal(set)
	return string(b)
}

func decodeSetFP(fp string) []string {
	if fp == "" || fp == hub.BaselineAbsent {
		return nil
	}
	var out []string
	if json.Unmarshal([]byte(fp), &out) != nil {
		return nil
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func decisionPayload(row *unitRow, dec *unitDecision) string {
	if dec.winner != "" {
		return row.cur[dec.winner].payload
	}
	return dec.payload
}

func decisionSource(dec *unitDecision) string {
	if dec.winner != "" {
		return dec.winner
	}
	return dec.source
}

func tombstoneForUnit(tombs map[string]map[hub.EntityKind]map[string]int64, fork string, key unitKey,
	row *unitRow, beatmapVersions map[string][]string) bool {
	if tombs == nil {
		return false
	}
	m := tombs[fork][hub.EntityKind(key.kind)]
	if len(m) == 0 {
		return false
	}
	if key.kind == string(hub.KindBeatmapSet) {
		return identityTombstoned(tombs[fork], hub.KindBeatmapSet, row, key.identity, beatmapVersions)
	}
	if key.kind == string(hub.KindKeyBinding) {
		for contentKey := range m {
			rulesetName, variant, actionInt, _, err := hub.DecodeKeyBindingContentKey(contentKey)
			if err == nil && hub.KeyBindingIdentityKey(rulesetName, variant, actionInt) == key.identity {
				return true
			}
		}
		return false
	}
	if key.kind == string(hub.KindCollection) && key.member != "" {
		return false
	}
	_, ok := m[key.identity]
	return ok
}

// ---- 装配：判定 → 逐端计划项 / ini 决定值 / 待处理计数 ----

// assemblePlans 遍历判定结果，为每个 live 目标端产出计划项。写入形态：
//   - collection：逐成员判定合并出目标端应有成员集 → 整集 create/update
//     一项（PayloadJSON 携带决定成员集；LastModified 不写——B7）；
//   - beatmap_set：决定值必须是单版本集（多版本候选不可投放 → 冲突）；
//     目标端持不同版本 → version-replace（弱键未确认 → NeedsConfirm 不
//     入计划）；目标端缺席 → create（tombstone 命中 → Restore 不入计划）；
//   - ruleset_setting/mod_preset：PayloadJSON = 胜者端投影载荷（create
//     与 update 同形）；规则集/Mod 名录全局交集预检不过 → Unsupported；
//   - key_binding：决定组合集对目标做差集——缺的逐组合 create（载荷
//     模板取胜者端行、换 Guid）、多的逐组合 delete；
//   - skin/score：内容键即值，只补缺（score 先过名录全局交集预检）；
//   - game_ini：逐键决定值入 ini 决定图（目标端可写才进）。
//
// 全部路径：decided=false（无候选）与 conflict/protected/divergent 一律
// 不出计划项——判不准不动，保留差异。
func assemblePlans(in *decideInput, units map[unitKey]*unitRow,
	decs map[unitKey]*unitDecision) *decideOutcome {
	out := &decideOutcome{
		plans:   map[string][]deploy.PlanItem{},
		ini:     map[string]map[string]deploy.IniValue{},
		units:   units,
		decs:    decs,
		pending: PendingSummary{ByKind: map[string]int{}},
	}
	emitted := map[string]map[string]bool{} // target → kind\x00key 去重（谱面集同 hash 可挂多身份键）
	addItem := func(target string, it deploy.PlanItem) {
		k := string(it.Kind) + "\x00" + it.ContentKey
		m, ok := emitted[target]
		if !ok {
			m = map[string]bool{}
			emitted[target] = m
		}
		if m[k] {
			return
		}
		m[k] = true
		out.plans[target] = append(out.plans[target], it)
	}
	// 端没有该板块的投放载体（legacy 端的成绩/键位/Mod 预设）：不出项。
	// 这些端在该单位上恒缺席，不裁掉就每轮被 gap 补齐出计划项、执行期再
	// 整批跳过（与 game.ini / 规则集设置对 legacy 端逐键裁剪同一先例）。
	noCarrier := func(fork, kind string) bool {
		p, ok := forks.Profile(fork)
		return ok && !p.DeploysKind(kind)
	}
	// 拍板轮是用户显式处置：裁掉也要回一条跳过，不静默吞（§1.5-4）。
	skipNoCarrier := func(target string, uk unitKey, dec *unitDecision) {
		if dec.forced && in.live[target] {
			addItem(target, deploy.PlanItem{
				Kind: hub.EntityKind(uk.kind), ContentKey: uk.identity,
				Action: deploy.ActionSkip, SkipReason: deploy.NoCarrierReason(target, uk.kind),
				Summary: in.sum.summary(hub.EntityKind(uk.kind), uk.identity),
			})
		}
	}
	// 收藏按 (目标端, 身份) 聚合哨兵+成员级判定 → 单条集级计划项。
	// 成员级「应有集」= 每个成员单位独立的判定落点：已判定且本端可写 →
	// 决定值；其余（冲突/保护/无候选）→ 保留目标端当前成员态（B12）。
	// 哨兵单位判定「持有」本身：决定 held 且目标端未持有 → 建收藏
	// （成员集 = 各成员判定落点）。
	type colAcc struct {
		final   map[string]bool // 应有成员集
		heldNow bool            // 目标端当前持有该收藏（哨兵或成员行）
		changed bool
	}
	colAccs := map[string]map[string]*colAcc{} // target → identity → acc
	accOf := func(t, identity string) *colAcc {
		m, ok := colAccs[t]
		if !ok {
			m = map[string]*colAcc{}
			colAccs[t] = m
		}
		a, ok := m[identity]
		if !ok {
			a = &colAcc{final: map[string]bool{}}
			m[identity] = a
		}
		return a
	}
	for uk, row := range units {
		if uk.kind != string(hub.KindCollection) {
			continue
		}
		dec := decs[uk]
		for _, t := range in.targets {
			a := accOf(t, uk.identity)
			if uk.member == "" {
				// 哨兵：持有态。决定 held 且本端未持有 → 变化（建收藏）。
				_, held := row.cur[t]
				a.heldNow = a.heldNow || held
				if dec.decided && dec.writable[t] && dec.fp == "held" && !held {
					a.changed = true
				}
				continue
			}
			curHas := false
			if v, ok := row.cur[t]; ok && v.fp == "1" {
				curHas = true
				a.heldNow = true
			}
			want := curHas // 默认保留目标端现状
			// 决定值统一口径（B6）：成员增删同为取值变化——决定「有」入集、
			// 决定缺席移除，正常轮与拍板轮同径（删除传播，整夹删除仍走
			// tombstone，成员级 tombstoneForUnit 恒 false）。
			if dec.decided && dec.writable[t] {
				want = dec.fp == "1"
			}
			a.final[uk.member] = want
			if want != curHas {
				a.changed = true
			}
		}
	}

	// 成绩的谱面挂接预演（§5.2-3，S7）：目标端本轮投放后须有该难度的
	// 非隐藏行。索引构造与勾选预演复核、升级通道同源（scoreAnchorIndex：
	// 写后状态），按目标端惰性构建。
	diffIndex := map[string]map[string]bool{}
	haveDifficulty := func(t, hash string) bool {
		m, ok := diffIndex[t]
		if !ok {
			m = scoreAnchorIndex(in, t, out.plans[t])
			diffIndex[t] = m
		}
		return m[hash]
	}
	// 皮肤的 Name 弱键预演：目标端已有同名不同内容键的皮肤时，写入器
	// 为防重复恒跳过（实现与勾选预演复核共用，见 preflight.go）。
	skinNameTaken := func(t string, sk hub.Skin) (string, bool) {
		return skinNameTakenIn(in, t, sk)
	}
	// 内容键即值的两类（皮肤/成绩）：先跑名录/指纹全局交集预检（单位级
	// 一次判定全 peers——G11 收全的出口闸：Protected/专有皮肤与专有规则
	// 集成绩在 hub 留存但永不导出），再逐目标端出补缺项。
	emitByContent := func(uk unitKey, dec *unitDecision) {
		row := units[uk]
		var sk hub.Skin
		var sc hub.Score
		if uk.kind == string(hub.KindSkin) {
			payload, ok := in.canon.skins[uk.identity]
			if !ok {
				return
			}
			if err := json.Unmarshal([]byte(payload), &sk); err != nil {
				out.pending.Unsupported++
				return
			}
			if r := deploy.SkinIntersectionReject(sk, in.targets); r != "" {
				out.pending.Unsupported++
				return
			}
		} else {
			payload, ok := in.canon.scores[uk.identity]
			if !ok {
				return
			}
			if err := json.Unmarshal([]byte(payload), &sc); err != nil {
				out.pending.Unsupported++
				return
			}
			if r := deploy.ScoreIntersectionReject(sc, in.targets); r != "" {
				out.pending.Unsupported++
				return
			}
		}
		for _, t := range in.targets {
			if !dec.writable[t] {
				continue
			}
			if noCarrier(t, uk.kind) {
				skipNoCarrier(t, uk, dec)
				continue
			}
			if _, held := row.cur[t]; held {
				// 内容键即值：正常轮持有 = 一致。拍板轮（forced）按
				// 字段级覆盖——目标端字段可能与胜者端不同（Date/
				// TotalScore 等），写入器按胜者端投影载荷就地更新。
				if dec.forced && t != dec.winner && in.live[t] {
					payload := in.presenceLocal(dec.winner, hub.EntityKind(uk.kind), uk.identity)
					if payload == "" {
						continue
					}
					// 目标端当前值已在写面上等于决定值时，写入器只会按
					// 重续判定跳过——预演同判，不出空转项。
					if forcedUpdateIsNoop(in, t, dec.winner, hub.EntityKind(uk.kind), uk.identity, payload) {
						continue
					}
					addItem(t, deploy.PlanItem{
						Kind: hub.EntityKind(uk.kind), ContentKey: uk.identity,
						Action: deploy.ActionUpdate, PayloadJSON: payload,
						SourceFork: decisionSource(dec),
						Summary:    in.sum.summary(hub.EntityKind(uk.kind), uk.identity),
					})
				}
				continue
			}
			dead := tombstoneHit(in.tombs[t], hub.EntityKind(uk.kind), uk.identity)
			if dead && !dec.forced {
				out.pending.Restore++
				continue
			}
			if !in.live[t] {
				continue
			}
			skipReason := ""
			switch {
			case uk.kind == string(hub.KindSkin):
				skipReason, _ = skinNameTaken(t, sk)
			case sc.BeatmapHash == "":
				skipReason = deploy.ScoreEmptyBeatmapReason
			case !haveDifficulty(t, sc.BeatmapHash):
				skipReason = deploy.ScoreMissingBeatmapReason(sc.BeatmapHash)
			}
			// 判 skip 的项不是恢复项（NewPlan：Restore ⇒ create）：它不落地，
			// 也不清除 tombstone。
			if skipReason != "" {
				dead = false
			}
			item := deploy.PlanItem{
				Kind: hub.EntityKind(uk.kind), ContentKey: uk.identity,
				Action: deploy.ActionCreate, SourceFork: decisionSource(dec),
				Restore: dead,
				Summary: in.sum.summary(hub.EntityKind(uk.kind), uk.identity),
			}
			if skipReason != "" {
				item.Action, item.SkipReason = deploy.ActionSkip, skipReason
			}
			addItem(t, item)
		}
	}
	var scoreUnits []unitKey

	for uk, dec := range decs {
		row := units[uk]
		if dec.conflict || len(dec.protected) > 0 || len(dec.divergent) > 0 {
			if row != nil && conflictUnsupported(uk, row, in) {
				// 全局交集不接受的冲突单位无处可拍板，冲突页也不列：计不
				// 支持、不计待处理，待处理数才对得上清单（ui-spec §3.5）。
				// 它下面的分类分支同样会拒，这里计过就不再装配，免得计两次。
				out.pending.Unsupported++
				continue
			}
			out.pending.Conflicts++
			out.pending.ByKind[uk.kind]++
		}
		if !dec.decided {
			continue // 无候选 → 保留差异
		}
		switch uk.kind {
		case string(hub.KindCollection):
			continue // 成员级判定已在上方聚合
		case string(hub.KindBeatmapSet):
			hashes := decodeSetFP(dec.fp)
			if len(hashes) != 1 {
				// 多版本持有端当候选 → 无法决定单版本投放 → 冲突。
				out.pending.Conflicts++
				out.pending.ByKind[uk.kind]++
				dec.conflict = true
				continue
			}
			want := hashes[0]
			// 全局交集预检（§0-B3）：legacy 来源载荷对 realm 端不可接受 →
			// 整个单位不向任何目标导出（含同为缺席的 realm 目标），计不支持。
			if r := deploy.SetLegacyOriginReject(in.canon.setOrigin[want]); r != "" {
				out.pending.Unsupported++
				continue
			}
			// hub 已收的外部托管集行（D5）：写入器现场防线恒跳过，预演同判。
			if deploy.ExternalSetHash(want) {
				out.pending.Unsupported++
				continue
			}
			for _, t := range in.targets {
				if !dec.writable[t] {
					continue
				}
				cur := decodeSetFP(row.cur[t].fp)
				if len(cur) == 1 && cur[0] == want {
					continue
				}
				if len(cur) > 1 {
					if dec.forced && slices.Contains(cur, want) {
						// 拍板胜者版本已在该端持有（同端还留有历史副本）：不覆写该端，
						// 也不把该端标成冲突，基线按实际多版本值推进避免下轮复发。
						dec.writable[t] = false
						continue
					}
					// 目标端自身持多版本 → 判不准，保护计冲突。
					out.pending.Conflicts++
					out.pending.ByKind[uk.kind]++
					dec.protected[t] = true
					continue
				}
				if len(cur) == 0 {
					// 补缺：身份级 tombstone（任一版本被删过）→ 恢复组；
					// 拍板项（forced）显式恢复——Restore 置位交投放清标记。
					if tombstoneHit(in.tombs[t], hub.KindBeatmapSet, want) ||
						identityTombstoned(in.tombs[t], hub.KindBeatmapSet, row, uk.identity, in.canon.beatmapVersions) {
						if !dec.forced {
							out.pending.Restore++
							continue
						}
						if !in.live[t] {
							continue
						}
						if !in.canon.sets[want] {
							continue // canonical 无该版本行（不该发生，宁缺）
						}
						addItem(t, deploy.PlanItem{
							Kind: hub.KindBeatmapSet, ContentKey: want,
							Action: deploy.ActionCreate, SourceFork: decisionSource(dec),
							Restore: true,
							Summary: in.sum.summary(hub.KindBeatmapSet, want),
						})
						continue
					}
					// 弱键疑似配对未确认 → 补缺同样受门控（§0.3 谱面集补充：
					// 不补缺、不替换，列入待处理），与版本替换分支同口径。
					// 被否决的分裂单位（"set:<hash>"）是用户处置后的独立
					// 补缺，不受门控（unitIdentityOf）。
					if !in.evidence[uk.identity] && !strings.HasPrefix(uk.identity, "set:") && !dec.forced {
						out.pending.NeedsConfirm++
						continue
					}
					if !in.live[t] {
						continue
					}
					if !in.canon.sets[want] {
						continue // canonical 无该版本行（不该发生，宁缺）
					}
					addItem(t, deploy.PlanItem{
						Kind: hub.KindBeatmapSet, ContentKey: want,
						Action: deploy.ActionCreate, SourceFork: decisionSource(dec),
						Summary: in.sum.summary(hub.KindBeatmapSet, want),
					})
					continue
				}
				// 版本替换：弱键身份未确认 → 需确认（§5.4 三选一前置）；
				// 拍板项勾选即确认——NeedsConfirm 置位留痕照常入计划。
				if !in.evidence[uk.identity] && !dec.forced {
					out.pending.NeedsConfirm++
					continue
				}
				if !in.live[t] {
					continue
				}
				if !in.canon.sets[want] {
					continue
				}
				item := deploy.PlanItem{
					Kind: hub.KindBeatmapSet, ContentKey: want,
					OldContentKey: cur[0], Action: deploy.ActionVersionReplace,
					SourceFork:   decisionSource(dec),
					NeedsConfirm: !in.evidence[uk.identity],
					Summary:      in.sum.summary(hub.KindBeatmapSet, want),
				}
				// legacy 端的投放只做补缺、不做版本替换：写入器现场复核恒跳过
				//（拍板项同样如此），预演同判。
				if tp, ok := forks.Profile(t); ok && tp.Storage == forks.StorageLegacy {
					item.Action, item.SkipReason = deploy.ActionSkip, deploy.LegacyVersionReplaceReason
				}
				addItem(t, item)
			}
		case string(hub.KindRulesetSetting):
			// 规则集可解析性全局交集（任一目标端不收 → 所有端不写）。
			payload := decisionPayload(row, dec)
			var rs hub.RulesetSetting
			if err := json.Unmarshal([]byte(payload), &rs); err != nil {
				out.pending.Unsupported++
				continue
			}
			if r := deploy.RulesetIntersectionReject(rs.RulesetName, in.targets); r != "" {
				out.pending.Unsupported++
				continue
			}
			for _, t := range in.targets {
				if !dec.writable[t] || !in.live[t] {
					continue
				}
				if tp, ok := forks.Profile(t); ok && tp.Storage == forks.StorageLegacy {
					if !inisettings.LegacyRulesetSettingSupported(rs.RulesetName, rs.Variant, rs.Key) {
						continue
					}
				}
				// 拍板：值已等于决定值的端（胜者自身/已收敛）不出空转项。
				if dec.forced {
					if v, ok := row.cur[t]; ok && v.fp == dec.fp {
						continue
					}
				}
				if _, held := row.cur[t]; held {
					addItem(t, deploy.PlanItem{
						Kind: hub.KindRulesetSetting, ContentKey: uk.identity,
						Action: deploy.ActionUpdate, PayloadJSON: payload,
						SourceFork: decisionSource(dec),
						Summary:    in.sum.summary(hub.KindRulesetSetting, uk.identity),
					})
				} else {
					if tombstoneHit(in.tombs[t], hub.KindRulesetSetting, uk.identity) && !dec.forced {
						out.pending.Restore++
						continue
					}
					addItem(t, deploy.PlanItem{
						Kind: hub.KindRulesetSetting, ContentKey: uk.identity,
						Action: deploy.ActionCreate, PayloadJSON: payload,
						SourceFork: decisionSource(dec),
						Restore:    tombstoneHit(in.tombs[t], hub.KindRulesetSetting, uk.identity),
						Summary:    in.sum.summary(hub.KindRulesetSetting, uk.identity),
					})
				}
			}
		case string(hub.KindModPreset):
			payload := decisionPayload(row, dec)
			var mp hub.ModPreset
			if err := json.Unmarshal([]byte(payload), &mp); err != nil {
				out.pending.Unsupported++
				continue
			}
			if r := deploy.ModPresetIntersectionReject(mp, in.targets); r != "" {
				out.pending.Unsupported++
				continue
			}
			if r := deploy.RulesetIntersectionReject(mp.RulesetShortName, in.targets); r != "" {
				out.pending.Unsupported++
				continue
			}
			for _, t := range in.targets {
				if !dec.writable[t] || !in.live[t] {
					continue
				}
				if noCarrier(t, uk.kind) {
					skipNoCarrier(t, uk, dec)
					continue
				}
				if dec.forced {
					if v, ok := row.cur[t]; ok && v.fp == dec.fp {
						continue
					}
				}
				if _, held := row.cur[t]; held {
					addItem(t, deploy.PlanItem{
						Kind: hub.KindModPreset, ContentKey: uk.identity,
						Action: deploy.ActionUpdate, PayloadJSON: payload,
						SourceFork: decisionSource(dec),
						Summary:    in.sum.summary(hub.KindModPreset, uk.identity),
					})
				} else {
					if tombstoneHit(in.tombs[t], hub.KindModPreset, uk.identity) && !dec.forced {
						out.pending.Restore++
						continue
					}
					addItem(t, deploy.PlanItem{
						Kind: hub.KindModPreset, ContentKey: uk.identity,
						Action: deploy.ActionCreate, PayloadJSON: payload,
						SourceFork: decisionSource(dec),
						Restore:    tombstoneHit(in.tombs[t], hub.KindModPreset, uk.identity),
						Summary:    in.sum.summary(hub.KindModPreset, uk.identity),
					})
				}
			}
		case string(hub.KindKeyBinding):
			payload := decisionPayload(row, dec)
			if decisionSource(dec) == "" {
				out.pending.Unsupported++
				continue
			}
			wantCombos := decodeSetFP(dec.fp)
			var tmpl hub.KeyBinding
			if err := json.Unmarshal([]byte(payload), &tmpl); err != nil {
				out.pending.Unsupported++
				continue
			}
			if keyBindingReject(decisionSource(dec), in.targets, tmpl) != "" {
				out.pending.Unsupported++
				continue
			}
			for _, t := range in.targets {
				if !dec.writable[t] || !in.live[t] {
					continue
				}
				if noCarrier(t, uk.kind) {
					skipNoCarrier(t, uk, dec)
					continue
				}
				have := map[string]bool{}
				for _, c := range decodeSetFP(row.cur[t].fp) {
					have[c] = true
				}
				for _, c := range wantCombos {
					if have[c] {
						continue
					}
					kb := tmpl
					kb.ID = deploy.NewGuidHex()
					kb.KeyCombination = c
					ck := hub.KeyBindingContentKey(kb.RulesetName, kb.Variant, kb.ActionInt, c)
					dead := tombstoneHit(in.tombs[t], hub.KindKeyBinding, ck)
					if dead && !dec.forced {
						out.pending.Restore++
						continue
					}
					payload, _ := json.Marshal(kb)
					addItem(t, deploy.PlanItem{
						Kind:       hub.KindKeyBinding,
						ContentKey: ck,
						Action:     deploy.ActionCreate, PayloadJSON: string(payload),
						SourceFork: decisionSource(dec),
						Restore:    dead,
						Summary:    in.sum.summary(hub.KindKeyBinding, uk.identity),
					})
				}
				for c := range have {
					inWant := false
					for _, wc := range wantCombos {
						if wc == c {
							inWant = true
							break
						}
					}
					if inWant {
						continue
					}
					ck := hub.KeyBindingContentKey(tmpl.RulesetName, tmpl.Variant, tmpl.ActionInt, c)
					if tombstoneHit(in.tombs[t], hub.KindKeyBinding, ck) {
						out.pending.Restore++
						continue // 键位行删除不复活——tombstone 命中需用户处置
					}
					addItem(t, deploy.PlanItem{
						Kind: hub.KindKeyBinding, ContentKey: ck,
						Action:     deploy.ActionDelete,
						SourceFork: decisionSource(dec),
						Summary:    in.sum.summary(hub.KindKeyBinding, uk.identity) + "（移除多余键位）",
					})
				}
			}
		case string(hub.KindSkin), string(hub.KindScore):
			if uk.kind == string(hub.KindScore) {
				scoreUnits = append(scoreUnits, uk) // 谱面集项装配完再判挂接依赖
				continue
			}
			emitByContent(uk, dec)
		case hub.BaselineKindGameIni:
			for _, t := range in.targets {
				if !dec.writable[t] || !in.live[t] {
					continue
				}
				// stable（StorageLegacy）仅支持可无损映射到 osu!.<user>.cfg 的
				// 键值子集，避免在预览/执行中出现必然跳过的幽灵计划项，且不影响
				// 四个 lazer 系端之间的全部 116 键同步。
				if tp, ok := forks.Profile(t); ok && tp.Storage == forks.StorageLegacy {
					if !inisettings.LegacyIniSupportsValue(uk.identity, dec.fp) {
						continue
					}
				}
				// 拍板：胜者自身或已等于决定值的端不出冗余写入项。
				if dec.forced {
					if v, ok := row.cur[t]; ok && v.fp == dec.fp {
						continue
					}
				}
				m, ok := out.ini[t]
				if !ok {
					m = map[string]deploy.IniValue{}
					out.ini[t] = m
				}
				m[uk.identity] = deploy.IniValue{Value: dec.fp, SourceFork: decisionSource(dec)}
			}
		}
	}

	// 成绩在谱面集项装配完之后判挂接依赖：本轮新增的难度也要能挂上。
	for _, uk := range scoreUnits {
		emitByContent(uk, decs[uk])
	}

	// 收藏聚合项落计划：持有态或应有成员集与现状不同才出项。forced 取
	// 哨兵判定（拍板轮对该身份的全部单位都置位）。
	colForced := map[string]bool{}
	for uk, dec := range decs {
		if uk.kind == string(hub.KindCollection) && uk.member == "" && dec != nil && dec.forced {
			colForced[uk.identity] = true
		}
	}
	for t, perIdentity := range colAccs {
		if !in.live[t] {
			continue
		}
		for identity, a := range perIdentity {
			if !a.changed {
				continue
			}
			final := sortedSet(a.final)
			payload, ok := collectionPayload(in.canon, identity, final)
			if !ok {
				continue // canonical 无收藏行 → 无法造载荷（宁缺）
			}
			action := deploy.ActionUpdate
			dead := false
			if !a.heldNow {
				action = deploy.ActionCreate
				dead = tombstoneHit(in.tombs[t], hub.KindCollection, identity)
				if dead && !colForced[identity] {
					out.pending.Restore++
					continue
				}
			}
			addItem(t, deploy.PlanItem{
				Kind: hub.KindCollection, ContentKey: identity,
				Action: action, PayloadJSON: payload,
				Restore: dead,
				Summary: in.sum.summary(hub.KindCollection, identity),
			})
		}
	}
	// 拍板判定中被判 skip 的端收回可写标记（勾选轮预演复核后还有一遍
	// 终态收回，见 run.go——两处同一语义共用 retractForcedWritable）。
	for t, items := range out.plans {
		retractForcedWritable(in, decs, t, items)
	}
	return out
}

// tombstoneHit 目标端 (kind,key) tombstone 命中判定。
func tombstoneHit(tombs map[hub.EntityKind]map[string]int64, kind hub.EntityKind, key string) bool {
	if tombs == nil {
		return false
	}
	_, ok := tombs[kind][key]
	return ok
}

// identityTombstoned 谱面身份任一已知版本的 tombstone 命中（目标端删过
// 该谱面的任意版本 → 写新版本同样是「复活已删内容」，归恢复组）。
func identityTombstoned(tombs map[hub.EntityKind]map[string]int64, kind hub.EntityKind, row *unitRow, identity string, versions map[string][]string) bool {
	if tombs == nil {
		return false
	}
	m, ok := tombs[kind]
	if !ok {
		return false
	}
	for _, uv := range row.cur {
		for _, h := range decodeSetFP(uv.fp) {
			if _, dead := m[h]; dead {
				return true
			}
		}
	}
	for _, h := range versions[identity] {
		if _, dead := m[h]; dead {
			return true
		}
	}
	return false
}

// collectionPayload 决定成员集的收藏载荷（canonical 行为底——ID 与
// LastModified 沿用首见值，新行建立可写；成员集替换为决定集）。
func collectionPayload(canon *canonicalIndex, name string, members []string) (string, bool) {
	base, ok := canon.collections[name]
	if !ok {
		return "", false
	}
	var c hub.Collection
	if err := json.Unmarshal([]byte(base), &c); err != nil {
		return "", false
	}
	c.BeatmapMD5Hashes = members
	b, err := json.Marshal(c)
	if err != nil {
		return "", false
	}
	return string(b), true
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ---- 输入装载与基线推进 ----

// iniSnapshotOf 读某端 game.ini 快照，只留同步面内的键：非共有 / 红灯
// （旧快照可能残留）/ 用户关闭（§6.4）的键不建单位，自然不出决定值。无
// 快照返回 false。
func iniSnapshotOf(deps *Deps, fid string) (map[string]string, bool, error) {
	vals, _, ok, err := deps.GameIni.Load(fid)
	if err != nil {
		return nil, false, fmt.Errorf("读 %s 的 ini 快照: %w", fid, err)
	}
	if !ok {
		return nil, false, nil
	}
	filtered := make(map[string]string, len(vals))
	for k, v := range vals {
		if !inisettings.IsShared(k) || inisettings.IsUserDisabled(k) {
			continue
		}
		if p, ok := forks.Profile(fid); ok && inisettings.IsRedLight(p, k) {
			continue
		}
		filtered[k] = v
	}
	return filtered, true, nil
}

// reloadUnitValues 写后重读（§0.4 步骤 7）：对刚写入并重读成功的端，用
// hub 的最新快照重算其在各判定单位上的取值。基线记的是「本轮结束时的
// 最终值」——沿用预演时的写前快照，下一轮会把刚同步进来的值当成该端
// 自行改动（来源端随后一改就出假冲突）。presence 与 game.ini 是两张
// 快照，分别按各自重读成功的端刷新。
func reloadUnitValues(ctx context.Context, deps *Deps, in *decideInput, units map[unitKey]*unitRow,
	presence, ini []string) error {
	only := map[string]bool{}
	for _, row := range units {
		for _, f := range presence {
			delete(row.cur, f)
			only[f] = true
		}
		for _, f := range ini {
			delete(row.cur, f)
		}
	}
	db := deps.Hub.DB()
	for _, f := range presence {
		m := map[hub.EntityKind]map[string]string{}
		// 大实体类只取键（走覆盖索引，不读载荷；同 loadDecideInput）。
		rows, err := db.QueryContext(ctx, `
SELECT kind, content_key FROM presence
WHERE fork_id=? AND kind IN ('beatmap_set','skin','score')`, f)
		if err != nil {
			return fmt.Errorf("重读 %s 的 presence 键: %w", f, err)
		}
		for rows.Next() {
			var kind, ck string
			if err := rows.Scan(&kind, &ck); err != nil {
				rows.Close()
				return fmt.Errorf("扫 %s 的 presence 键: %w", f, err)
			}
			k := hub.EntityKind(kind)
			if m[k] == nil {
				m[k] = map[string]string{}
			}
			m[k][ck] = ""
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("遍历 %s 的 presence 键: %w", f, err)
		}
		rows.Close()
		rows, err = db.QueryContext(ctx, `
SELECT kind, content_key, local_values FROM presence
WHERE fork_id=? AND kind NOT IN ('beatmap_set','skin','score')`, f)
		if err != nil {
			return fmt.Errorf("重读 %s 的 presence: %w", f, err)
		}
		for rows.Next() {
			var kind, ck, lv string
			if err := rows.Scan(&kind, &ck, &lv); err != nil {
				rows.Close()
				return fmt.Errorf("扫 %s 的 presence 行: %w", f, err)
			}
			k := hub.EntityKind(kind)
			if m[k] == nil {
				m[k] = map[string]string{}
			}
			m[k][ck] = lv
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return fmt.Errorf("遍历 %s 的 presence: %w", f, err)
		}
		rows.Close()
		in.presence[f] = m
	}
	for _, f := range ini {
		if !in.gameIni {
			continue
		}
		vals, _, err := iniSnapshotOf(deps, f)
		if err != nil {
			return err
		}
		in.ini[f] = vals
		only[f] = true
	}
	buildUnitsInto(in, units, nil, only)
	return nil
}

// loadDecideInput 装配判定输入面（一轮同步一次）。
//   - presence：全行读入后按 Source||Target 端过滤（参与端外的不入判定）；
//   - baseline：baseline 表全行（同样按单位 kind 面与参与端过滤）；
//   - ini：逐端读快照仓——仅本轮成功跑过收集的端参与（跳过端的 ini
//     状态陈旧，不作 v(f) 输入；但它们的 fork 角色仍在 targets/sources）；
//   - tombs：逐目标端 tombstone；
//   - evidence：beatmap_identity 的强键/已确认面；
//   - canon：canonical 载荷索引（create/交集预检的载荷来源）。
func loadDecideInput(ctx context.Context, deps *Deps, sources, targets []string,
	live map[string]bool, kinds map[hub.EntityKind]bool, wantGameIni bool,
	freshIni map[string]bool) (*decideInput, error) {
	in := &decideInput{
		hub:       deps.Hub,
		presence:  map[string]map[hub.EntityKind]map[string]string{},
		baseline:  map[unitKey]map[string]string{},
		ini:       map[string]map[string]string{},
		skinNames: map[string]map[string]string{},
		setVis:    map[string]map[string]string{},
		sources:   append([]string(nil), sources...),
		targets:   append([]string(nil), targets...),
		live:      live,
		kinds:     kinds,
		gameIni:   wantGameIni,
		tombs:     map[string]map[hub.EntityKind]map[string]int64{},
		evidence:  map[string]bool{},
		hashIdent: map[string]string{},
		rejected:  map[string]bool{},
		canon: &canonicalIndex{
			collections:     map[string]string{},
			sets:            map[string]bool{},
			setOrigin:       map[string]string{},
			setRep:          map[string]string{},
			setVisHashes:    map[string]string{},
			skins:           map[string]string{},
			scores:          map[string]string{},
			kbs:             map[string]bool{},
			settings:        map[string]bool{},
			presets:         map[string]bool{},
			units:           map[unitKey][]unitVal{},
			beatmapVersions: map[string][]string{},
		},
		sum: newSummarizer(deps.Hub),
	}
	sort.Strings(in.sources)
	sort.Strings(in.targets)

	// presence 全量（只读；参与端过滤在 buildUnits）。
	// 拆成两次查询走覆盖索引：大实体类（beatmap_set/skin/score，表页 180+ MB）
	// 走 idx_presence_cover 纯索引扫描零表页读取；小实体类仅 0.4 MB，读 local_values。
	keyRows, err := deps.Hub.DB().QueryContext(ctx, `
SELECT fork_id, kind, content_key
FROM presence WHERE kind IN ('beatmap_set','skin','score')`)
	if err != nil {
		return nil, fmt.Errorf("读大实体 presence 键: %w", err)
	}
	for keyRows.Next() {
		var fid, kind, ck string
		if err := keyRows.Scan(&fid, &kind, &ck); err != nil {
			keyRows.Close()
			return nil, fmt.Errorf("扫大实体 presence 键: %w", err)
		}
		k := hub.EntityKind(kind)
		m, ok := in.presence[fid]
		if !ok {
			m = map[hub.EntityKind]map[string]string{}
			in.presence[fid] = m
		}
		if m[k] == nil {
			m[k] = map[string]string{}
		}
		m[k][ck] = ""
	}
	if err := keyRows.Err(); err != nil {
		keyRows.Close()
		return nil, fmt.Errorf("遍历大实体 presence 键: %w", err)
	}
	keyRows.Close()

	rows, err := deps.Hub.DB().QueryContext(ctx, `
SELECT fork_id, kind, content_key, local_values
FROM presence WHERE kind NOT IN ('beatmap_set','skin','score')`)
	if err != nil {
		return nil, fmt.Errorf("读 presence: %w", err)
	}
	for rows.Next() {
		var fid, kind, ck, lv string
		if err := rows.Scan(&fid, &kind, &ck, &lv); err != nil {
			rows.Close()
			return nil, fmt.Errorf("扫 presence 行: %w", err)
		}
		k := hub.EntityKind(kind)
		m, ok := in.presence[fid]
		if !ok {
			m = map[hub.EntityKind]map[string]string{}
			in.presence[fid] = m
		}
		if m[k] == nil {
			m[k] = map[string]string{}
		}
		m[k][ck] = lv
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("遍历 presence: %w", err)
	}
	rows.Close()

	// baseline 全量。
	base, err := deps.Hub.Baselines(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range base {
		uk := unitKey{r.Kind, r.Identity, r.Member}
		m, ok := in.baseline[uk]
		if !ok {
			m = map[string]string{}
			in.baseline[uk] = m
		}
		m[r.ForkID] = r.Value
	}

	// ini 快照（仅本轮收集过的端——freshIni 由调用方按收集结果给出）。
	if wantGameIni && deps.GameIni != nil {
		for _, fid := range sortedKeys(freshIni) {
			if !freshIni[fid] {
				continue
			}
			vals, ok, err := iniSnapshotOf(deps, fid)
			if err != nil {
				return nil, err
			}
			if ok {
				in.ini[fid] = vals
			}
		}
	}

	// tombstone 逐目标端。
	for _, t := range in.targets {
		tm, err := deps.Hub.Tombstones(ctx, t)
		if err != nil {
			return nil, fmt.Errorf("读 %s tombstone: %w", t, err)
		}
		in.tombs[t] = tm
	}

	// 谱面身份锚：内容哈希 → 注册身份键（identity_version）。异域副本
	// 会让同一哈希同时挂强键（online:）与弱键（meta:）——锚必须优先
	// 强键：选弱键会让该端后续新版本注册到 online: 后单位分裂（同一
	// 物理集进两个单位 → 双向 create 重灌）。ORDER BY 强键优先 + 序
	// 最小，哈希首个命中行即锚（确定性）。
	// 已否决的弱键配对：各版本互不相干——单位身份退化为单版本
	//（unitIdentityOf），不再共用一个判定单位。
	if in.rejected, err = deps.Hub.RejectedIdentities(ctx); err != nil {
		return nil, err
	}
	idAnchor, err := deps.Hub.DB().QueryContext(ctx, `
SELECT content_hash, identity_key FROM identity_version
ORDER BY CASE WHEN identity_key LIKE 'online:%' THEN 0 ELSE 1 END, identity_key`)
	if err != nil {
		return nil, fmt.Errorf("读身份锚: %w", err)
	}
	for idAnchor.Next() {
		var h, ik string
		if err := idAnchor.Scan(&h, &ik); err != nil {
			idAnchor.Close()
			return nil, fmt.Errorf("扫身份锚: %w", err)
		}
		if _, ok := in.hashIdent[h]; !ok {
			in.hashIdent[h] = ik
		}
		uik := in.unitIdentityOf(h, ik)
		in.canon.beatmapVersions[uik] = append(in.canon.beatmapVersions[uik], h)
	}
	if err := idAnchor.Err(); err != nil {
		idAnchor.Close()
		return nil, fmt.Errorf("遍历身份锚: %w", err)
	}
	idAnchor.Close()

	// beatmap 身份证据：强键或用户已确认 → 自动路径可用；弱键未确认 →
	// 需确认（§5.4 三选一前置，版本替换不自动）。
	idRows, err := deps.Hub.DB().QueryContext(ctx,
		`SELECT identity_key, evidence, user_confirmed FROM beatmap_identity`)
	if err != nil {
		return nil, fmt.Errorf("读 beatmap_identity: %w", err)
	}
	for idRows.Next() {
		var ik, ev string
		var confirmed int
		if err := idRows.Scan(&ik, &ev, &confirmed); err != nil {
			idRows.Close()
			return nil, fmt.Errorf("扫 beatmap_identity: %w", err)
		}
		in.evidence[ik] = ev == string(hub.EvidenceStrong) || confirmed != 0
	}
	if err := idRows.Err(); err != nil {
		idRows.Close()
		return nil, fmt.Errorf("遍历 beatmap_identity: %w", err)
	}
	idRows.Close()

	// 谱面集版本等价（stable-legacy §4.1：lazer 集哈希是导入时缓存、谱面
	// 在线更新后不重算——同内容的 stable 目录复算出不同哈希）。难度 MD5
	// 集合全同的各集哈希视为同一版本，选代表哈希组判定值 fp；否则 stable
	// 端的等价副本会被当成「新版本」回灌 realm 端。同时取各哈希的
	// origin_fork：legacy 来源的载荷（无 Guid/星数/日期）不进 realm 端。
	if in.canon.setOrigin, in.canon.setRep, err = loadSetEquivalence(ctx, deps.Hub.DB()); err != nil {
		return nil, err
	}

	// canonical 索引。
	load := func(q string, fn func(key, payload, origin string)) error {
		rs, err := deps.Hub.DB().QueryContext(ctx, q)
		if err != nil {
			return err
		}
		defer rs.Close()
		for rs.Next() {
			var k, p, origin string
			if err := rs.Scan(&k, &p, &origin); err != nil {
				return err
			}
			fn(k, p, origin)
		}
		return rs.Err()
	}
	if err := load(`SELECT content_key, payload, origin_fork FROM collection`, func(k, p, _ string) {
		in.canon.collections[k] = p
		var c hub.Collection
		if json.Unmarshal([]byte(p), &c) == nil {
			uk := unitKey{string(hub.KindCollection), c.Name, ""}
			in.canon.units[uk] = append(in.canon.units[uk], unitVal{fp: "held", payload: p})
			for _, member := range c.BeatmapMD5Hashes {
				memberKey := unitKey{string(hub.KindCollection), c.Name, member}
				in.canon.units[memberKey] = append(in.canon.units[memberKey], unitVal{fp: "1", payload: p})
			}
		}
	}); err != nil {
		return nil, fmt.Errorf("读 canonical 收藏: %w", err)
	}
	// setOrigin covers historical versions as well as current ones.
	for k := range in.canon.setOrigin {
		in.canon.sets[k] = true
	}
	bsRows, err := deps.Hub.DB().QueryContext(ctx,
		`SELECT content_hash, origin_fork FROM beatmap_set WHERE superseded_by IS NULL`)
	if err != nil {
		return nil, fmt.Errorf("读 canonical 谱面集: %w", err)
	}
	// hub 连接池钉为单连接：游标未关时不能再查，否则自死锁。未注册身份键
	// 的集先记下，关游标后再按载荷现算。
	type currentSet struct{ hash, origin, identity string }
	var current []currentSet
	for bsRows.Next() {
		var c currentSet
		if err := bsRows.Scan(&c.hash, &c.origin); err != nil {
			bsRows.Close()
			return nil, fmt.Errorf("扫 canonical 谱面集: %w", err)
		}
		c.identity = in.hashIdent[c.hash]
		current = append(current, c)
	}
	if err := bsRows.Err(); err != nil {
		bsRows.Close()
		return nil, fmt.Errorf("遍历 canonical 谱面集: %w", err)
	}
	bsRows.Close()
	for _, c := range current {
		k, origin := c.hash, c.origin
		ik := c.identity
		if ik == "" {
			var p string
			if deps.Hub.DB().QueryRowContext(ctx, `SELECT payload FROM beatmap_set WHERE content_hash=?`, k).Scan(&p) == nil {
				var bs hub.BeatmapSet
				if json.Unmarshal([]byte(p), &bs) == nil {
					ik, _ = hub.BeatmapSetIdentityKey(&bs)
				}
			}
		}
		ik = in.unitIdentityOf(k, ik)
		if ik != "" {
			uk := unitKey{string(hub.KindBeatmapSet), ik, ""}
			// 等价类只登记代表哈希的候选（非代表哈希与之同版本，不重复入列）。
			if in.canon.setRep[k] == k {
				in.canon.units[uk] = append(in.canon.units[uk], unitVal{fp: encodeSetFP([]string{k}), source: origin})
			}
			in.canon.beatmapVersions[ik] = append(in.canon.beatmapVersions[ik], k)
		}
	}
	if err := load(`SELECT content_hash, payload, origin_fork FROM skin`, func(k, p, _ string) {
		in.canon.skins[k] = p
		uk := unitKey{string(hub.KindSkin), k, ""}
		in.canon.units[uk] = append(in.canon.units[uk], unitVal{fp: "held", payload: p})
	}); err != nil {
		return nil, fmt.Errorf("读 canonical 皮肤: %w", err)
	}
	if err := load(`SELECT beatmap_hash || '|' || content_hash, payload, origin_fork FROM score`, func(k, p, origin string) {
		in.canon.scores[k] = p
		uk := unitKey{string(hub.KindScore), k, ""}
		in.canon.units[uk] = append(in.canon.units[uk], unitVal{fp: "held", payload: p, source: origin})
	}); err != nil {
		return nil, fmt.Errorf("读 canonical 成绩: %w", err)
	}
	rows, err = deps.Hub.DB().QueryContext(ctx,
		`SELECT ruleset_name, variant, action_int, key_combination, payload, origin_fork FROM key_binding`)
	if err != nil {
		return nil, fmt.Errorf("读 canonical 键位: %w", err)
	}
	for rows.Next() {
		var ruleset, combo, payload, source string
		var variant, action int
		if err := rows.Scan(&ruleset, &variant, &action, &combo, &payload, &source); err != nil {
			rows.Close()
			return nil, fmt.Errorf("扫 canonical 键位: %w", err)
		}
		var rn *string
		if ruleset != "" {
			rn = &ruleset
		}
		var v *int
		if variant >= 0 {
			v = &variant
		}
		ik := hub.KeyBindingIdentityKey(rn, v, action)
		uk := unitKey{string(hub.KindKeyBinding), ik, ""}
		cur := unitVal{payload: payload, source: source}
		var kb hub.KeyBinding
		if json.Unmarshal([]byte(payload), &kb) == nil {
			cur.fp = encodeSetFP([]string{kb.KeyCombination})
		} else {
			cur.fp = encodeSetFP([]string{combo})
		}
		combos := []string{}
		if len(in.canon.units[uk]) > 0 {
			combos = decodeSetFP(in.canon.units[uk][0].fp)
		}
		combos = append(combos, decodeSetFP(cur.fp)...)
		sort.Strings(combos)
		payload0 := cur.payload
		source0 := cur.source
		if len(in.canon.units[uk]) > 0 && in.canon.units[uk][0].payload != "" {
			payload0 = in.canon.units[uk][0].payload
			source0 = in.canon.units[uk][0].source
			if source0 != "" && source != "" && source0 != source {
				source0 = ""
			}
		}
		in.canon.units[uk] = []unitVal{{fp: encodeSetFP(combos), payload: payload0, source: source0}}
		in.canon.kbs[hub.KeyBindingContentKey(rn, v, action, combo)] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("遍历 canonical 键位: %w", err)
	}
	rows.Close()
	// 设置类 canonical 载荷用于来源端全缺席时的 gap 补齐。
	rows, err = deps.Hub.DB().QueryContext(ctx, `SELECT ruleset_name, variant, key, payload FROM ruleset_setting`)
	if err != nil {
		return nil, fmt.Errorf("读 canonical 规则集设置: %w", err)
	}
	for rows.Next() {
		var name, key, payload string
		var variant int
		if err := rows.Scan(&name, &variant, &key, &payload); err != nil {
			rows.Close()
			return nil, fmt.Errorf("扫 canonical 规则集设置: %w", err)
		}
		ck := hub.RulesetSettingContentKey(name, variant, key)
		uk := unitKey{string(hub.KindRulesetSetting), ck, ""}
		in.canon.settings[ck] = true
		in.canon.units[uk] = append(in.canon.units[uk], unitVal{fp: func() string {
			var rs hub.RulesetSetting
			if json.Unmarshal([]byte(payload), &rs) == nil {
				return rs.Value
			}
			return ""
		}(), payload: payload})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("遍历 canonical 规则集设置: %w", err)
	}
	rows.Close()
	rows, err = deps.Hub.DB().QueryContext(ctx, `SELECT ruleset_short_name, name, payload FROM mod_preset`)
	if err != nil {
		return nil, fmt.Errorf("读 canonical 模组预设: %w", err)
	}
	for rows.Next() {
		var name, ruleset, payload string
		if err := rows.Scan(&ruleset, &name, &payload); err != nil {
			rows.Close()
			return nil, fmt.Errorf("扫 canonical 模组预设: %w", err)
		}
		ck := hub.ModPresetContentKey(ruleset, name)
		uk := unitKey{string(hub.KindModPreset), ck, ""}
		in.canon.presets[ck] = true
		var mp hub.ModPreset
		fp := ""
		if json.Unmarshal([]byte(payload), &mp) == nil {
			fp = mp.Description + "\x00" + mp.ModsJson
		}
		in.canon.units[uk] = append(in.canon.units[uk], unitVal{fp: fp, payload: payload})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("遍历 canonical 模组预设: %w", err)
	}
	rows.Close()

	// 预演对偶面：与写入器现场复核同口径的数据，装配时据此把执行期必然
	// 跳过的项直接判 skip。集内非隐藏难度哈希（成绩挂接，§5.2-3）只在
	// 成绩板块开启时读；各端皮肤的 Name（Name 弱键防线）只在皮肤板块开启
	// 时读。
	if kinds[hub.KindScore] {
		if err := load(`SELECT content_hash, '', vis_hash_list FROM beatmap_set_meta`, func(k, _, vis string) {
			in.canon.setVisHashes[k] = vis
		}); err != nil {
			return nil, fmt.Errorf("读谱面集难度哈希列表: %w", err)
		}
		// 按端非隐藏难度清单（Hidden 是端本地字段，B7）：成绩挂接预演与
		// 写入器索引同口径——目标端已有的集按该端自己的可见难度算。
		rows, err := deps.Hub.DB().QueryContext(ctx,
			`SELECT fork_id, content_key, vis_hash_list FROM presence_set_meta`)
		if err != nil {
			return nil, fmt.Errorf("读各端可见难度清单: %w", err)
		}
		for rows.Next() {
			var fid, ck, vis string
			if err := rows.Scan(&fid, &ck, &vis); err != nil {
				rows.Close()
				return nil, fmt.Errorf("扫各端可见难度清单: %w", err)
			}
			if in.setVis[fid] == nil {
				in.setVis[fid] = map[string]string{}
			}
			in.setVis[fid][ck] = vis
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("遍历各端可见难度清单: %w", err)
		}
		rows.Close()
	}
	if kinds[hub.KindSkin] {
		rows, err := deps.Hub.DB().QueryContext(ctx,
			`SELECT fork_id, content_key, COALESCE(json_extract(local_values, '$.Name'), '') FROM presence WHERE kind='skin' AND json_valid(local_values)`)
		if err != nil {
			return nil, fmt.Errorf("读各端皮肤名: %w", err)
		}
		for rows.Next() {
			var fid, ck, name string
			if err := rows.Scan(&fid, &ck, &name); err != nil {
				rows.Close()
				return nil, fmt.Errorf("扫各端皮肤名: %w", err)
			}
			if in.skinNames[fid] == nil {
				in.skinNames[fid] = map[string]string{}
			}
			in.skinNames[fid][ck] = name
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("遍历各端皮肤名: %w", err)
		}
		rows.Close()
	}
	return in, nil
}

// loadSetEquivalence 谱面集版本等价面（stable-legacy §4.1 对策的判定层
// 落地）：为每个集哈希算「难度 MD5 集合」签名（排序后拼接），签名相同的
// 哈希归一个等价类并选代表哈希。签名取自 beatmap_set.payload 的 Beatmaps
// ——不能取 beatmap 表：难度行按内容哈希 insert-if-absent，同 .osu 的
// stable 副本在 beatmap 表零行（真机 797 个 stable 来源集即如此）。
// 代表选取：非 legacy 来源优先（realm 来源载荷带 Guid/星数/日期，legacy
// 载荷没有）→ first_seen 最早 → 字典序最小（确定性）。没有带 MD5 难度的
// 哈希不参与等价，代表即自身。返回 (哈希 → origin_fork, 哈希 → 代表哈希)。
func loadSetEquivalence(ctx context.Context, db *sql.DB) (map[string]string, map[string]string, error) {
	origin := map[string]string{}
	firstSeen := map[string]int64{}
	md5s := map[string][]string{}
	rows, err := db.QueryContext(ctx, `
SELECT s.content_hash, s.origin_fork, s.first_seen, COALESCE(m.md5_list, '')
  FROM beatmap_set s
  LEFT JOIN beatmap_set_meta m ON m.content_hash = s.content_hash`)
	if err != nil {
		return nil, nil, fmt.Errorf("读谱面集难度签名: %w", err)
	}
	for rows.Next() {
		var h, of string
		var fs int64
		var list sql.NullString
		if err := rows.Scan(&h, &of, &fs, &list); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("扫谱面集难度签名: %w", err)
		}
		origin[h] = of
		firstSeen[h] = fs
		if !list.Valid || list.String == "" {
			continue
		}
		for _, m := range strings.Split(list.String, ",") {
			if m = strings.TrimSpace(m); m != "" {
				md5s[h] = append(md5s[h], m)
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, fmt.Errorf("遍历谱面集难度签名: %w", err)
	}
	rows.Close()

	// 签名分组选代表。
	bySig := map[string][]string{}
	for h, list := range md5s {
		if len(list) == 0 {
			continue
		}
		sort.Strings(list)
		bySig[strings.Join(list, "\x00")] = append(bySig[strings.Join(list, "\x00")], h)
	}
	rep := map[string]string{}
	for h := range origin {
		rep[h] = h // 默认自身（无等价 / 无签名）
	}
	for _, members := range bySig {
		best := members[0]
		for _, h := range members[1:] {
			if setRepBetter(h, best, origin, firstSeen) {
				best = h
			}
		}
		for _, h := range members {
			rep[h] = best
		}
	}
	return origin, rep, nil
}

// setRepBetter 判定哈希 a 是否比 b 更适合作等价类代表：非 legacy 来源
// 优先 → first_seen 最早 → 字典序最小。
func setRepBetter(a, b string, origin map[string]string, firstSeen map[string]int64) bool {
	legacy := func(h string) bool {
		if p, ok := forks.Profile(origin[h]); ok {
			return p.Storage == forks.StorageLegacy
		}
		return false
	}
	if la, lb := legacy(a), legacy(b); la != lb {
		return lb // b 是 legacy 而 a 不是 → a 更好
	}
	if firstSeen[a] != firstSeen[b] {
		return firstSeen[a] < firstSeen[b]
	}
	return a < b
}

// unitIdentityOf 谱面集内容哈希的判定单位身份：默认为注册身份键；若该
// 身份键已被用户否决（「不是同一谱面」），退化为单版本单位 "set:<hash>"
// ——各版本从此互不相干地补缺，永不产出该身份下的版本更新/冲突。
func (in *decideInput) unitIdentityOf(contentHash, identityKey string) string {
	if identityKey == "" {
		return ""
	}
	if in.rejected[identityKey] {
		return "set:" + contentHash
	}
	return identityKey
}

// setRepOf 取集哈希的等价类代表（未登记即自身）。
func (c *canonicalIndex) setRepOf(h string) string {
	if r, ok := c.setRep[h]; ok && r != "" {
		return r
	}
	return h
}

// runDecisions 引擎入口：装载 → 提值 → 判定 → 装配。包级函数以便
// Compare 面（冲突枚举）复用——只依赖 Deps。
func runDecisions(ctx context.Context, deps *Deps, sources, targets []string,
	live map[string]bool, kinds map[hub.EntityKind]bool, wantGameIni bool,
	freshIni map[string]bool) (*decideOutcome, error) {
	in, err := loadDecideInput(ctx, deps, sources, targets, live, kinds, wantGameIni, freshIni)
	if err != nil {
		return nil, err
	}
	units, _ := buildUnits(in)
	decs := decideAllWithFallback(in, units)
	out := assemblePlans(in, units, decs)
	out.in = in
	return out, nil
}

// baselineRows 一轮结束后应推进的基线行（§0.3）：对评估过的每个单位、
// 每个本轮有新鲜快照的端，写 b(f,单位) := 该端最终值。冻结规则：
//   - 全局冲突单位（候选多值）任何端都不推进；
//   - 端级 protected/divergent 只冻结该端该行；
//   - 无新鲜快照的端（跳过/收集失败/投放或重收集失败）整体不推进。
//
// freshFor 按 kind 给新鲜端集（game_ini 用 ini 快照面）。resolveOnly =
// 勾选处置轮（用户拍板即解析，解冻——只看端的新鲜度）。forced = 拍板轮
// 的胜者判定：可写端基线记决定值，但仅当该端实际值确已是决定值（写后
// 重读的快照；没写入的端是未变的写前值）。装配期已对计划内的 skip 项
// 收回可写标记（retractForcedWritable）；没有计划项的出口（全局交集不
// 支持、目标端持多版本、stable 键不可映射）、部分落地、执行期现场改判
// 同样不能把没落地的决定值记成基线——否则单位下一轮既无计划也不进
// 待处理（静默消失），或在该端冒出假冲突。
func baselineRows(units map[unitKey]*unitRow, decs map[unitKey]*unitDecision,
	forced map[unitKey]*unitDecision,
	freshFor func(kind string) map[string]bool, resolveOnly bool, at int64) []hub.BaselineRow {
	var out []hub.BaselineRow
	for uk, row := range units {
		dec := decs[uk]
		if !resolveOnly && dec != nil && dec.conflict {
			continue // 全局冲突单位基线不动
		}
		fresh := freshFor(uk.kind)
		for _, f := range sortedKeys(fresh) {
			if !fresh[f] {
				continue
			}
			if !resolveOnly && dec != nil && (dec.protected[f] || dec.divergent[f]) {
				continue // 该端此单位基线不动（冲突冻结/异值保留）
			}
			v := hub.BaselineAbsent
			if uv, ok := row.cur[f]; ok {
				v = uv.fp
			}
			if fd := forced[uk]; fd != nil && fd.decided && fd.writable[f] && unitValueEq(uk.kind, v, fd.fp) {
				v = fd.fp // 拍板且已落地：基线记决定值
			}
			out = append(out, hub.BaselineRow{
				ForkID: f, Kind: uk.kind, Identity: uk.identity,
				Member: uk.member, Value: v, SyncedAt: at,
			})
		}
	}
	return out
}

// selUnits 勾选处置覆盖的判定单位（PrepareSelected：用户显式处置的单位
// 在一轮结束推进基线——「选定变体推向全部目标端后推进」语义）。
//   - collection：勾选集名 → 该身份全部成员单位 + 身份哨兵；
//   - beatmap_set：勾选内容键 → 该版本在 identity_version 中的全部身份键；
//   - key_binding：四段内容键 → 三段身份；
//   - 其余：内容键即身份。
func (s *realSync) selUnits(ctx context.Context, sel []Selection,
	units map[unitKey]*unitRow) (map[unitKey]bool, error) {
	out := map[unitKey]bool{}
	for _, sl := range sel {
		uks, err := s.unitsForSelection(ctx, sl, units)
		if err != nil {
			return nil, err
		}
		for uk := range uks {
			out[uk] = true
		}
	}
	return out, nil
}

// unitsForSelection 单条勾选 → 覆盖的判定单位（处置装配与基线推进共用）。
// collection 勾名 = 哨兵+全成员单位；beatmap_set 勾内容键 = 注册的全部
// 身份键；key_binding 四段键 → 三段身份；其余键即身份。
func (s *realSync) unitsForSelection(ctx context.Context, sl Selection,
	units map[unitKey]*unitRow) (map[unitKey]bool, error) {
	out := map[unitKey]bool{}
	switch sl.Kind {
	case hub.KindCollection:
		for uk := range units {
			if uk.kind == string(hub.KindCollection) && uk.identity == sl.ContentKey {
				out[uk] = true
			}
		}
	case hub.KindBeatmapSet:
		// 先取已否决集再开游标：hub 连接池钉为单连接，游标未关时再查会
		// 互相等连接而死锁。
		rejected, err := s.deps.Hub.RejectedIdentities(ctx)
		if err != nil {
			return nil, err
		}
		rows, err := s.deps.Hub.DB().QueryContext(ctx,
			`SELECT DISTINCT identity_key FROM identity_version WHERE content_hash=?`, sl.ContentKey)
		if err != nil {
			return nil, fmt.Errorf("读谱面集 %s 的身份键: %w", sl.ContentKey, err)
		}
		for rows.Next() {
			var ik string
			if err := rows.Scan(&ik); err != nil {
				rows.Close()
				return nil, fmt.Errorf("扫身份键: %w", err)
			}
			// 已否决的弱键配对：单位身份与判定面一致退化为单版本。
			if rejected[ik] {
				ik = "set:" + sl.ContentKey
			}
			out[unitKey{string(hub.KindBeatmapSet), ik, ""}] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("遍历身份键: %w", err)
		}
		rows.Close()
	case hub.KindKeyBinding:
		rn, v, ai, _, err := hub.DecodeKeyBindingContentKey(sl.ContentKey)
		if err != nil {
			return nil, fmt.Errorf("键位内容键解码 %q: %w", sl.ContentKey, err)
		}
		out[unitKey{string(hub.KindKeyBinding), hub.KeyBindingIdentityKey(rn, v, ai), ""}] = true
	default:
		out[unitKey{string(sl.Kind), sl.ContentKey, ""}] = true
	}
	return out, nil
}

// refreshIniSnapshot ini 写入后重读目标端快照（基线推进的「最终值」输入；
// 也保持快照仓与落盘值一致）。
func (s *realSync) refreshIniSnapshot(ref forks.LibraryRef) error {
	prof, ok := forks.Profile(ref.ForkID)
	if !ok {
		return fmt.Errorf("fork %q 未注册（ini 快照刷新跳过）", ref.ForkID)
	}
	vals, exists, err := inisettings.CollectFile(
		filepath.Join(ref.DataDir, inisettings.GameIniName), prof)
	if err != nil {
		return err
	}
	if !exists {
		return nil // 文件仍不存在（不该发生——SyncFile 刚写过）
	}
	return s.deps.GameIni.Save(ref.ForkID, vals, time.Now())
}
