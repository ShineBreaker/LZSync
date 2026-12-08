package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ReconcileCategory 是 hub→fork 对账分类（§4.2 四分类在投放预演方向的
// 落位）。target-only 属 fork↔fork 对比（diff 层两份 presence 差集），
// 不在此列：hub 真相包含曾收集的全部内容键（hub 不删实体，§4.4）。
type ReconcileCategory string

const (
	ReconcileCreate        ReconcileCategory = "create"         // 源独有：hub 当前版本、目标 presence 缺该键
	ReconcileConflict      ReconcileCategory = "conflict"       // 内容键相等、非键字段不同（§4.2）
	ReconcileVersionUpdate ReconcileCategory = "version-update" // 内容键不等、谱面身份键相等（HB1 链或弱键疑似）
)

// ConflictField 冲突字段级对比（canonical vs 目标 fork presence）。
// 冲突字段只取内容键之外的字段——内容键匹配时必相等，比它是死代码（§4.2）。
type ConflictField struct {
	Field     string
	HubValue  string
	ForkValue string
}

// ReconcileItem 单条对账结果行（hub 内纯 SQL 查询产物，diff 层据此组装
// Entry 与人类可读 Summary，§3.2 对账）。
type ReconcileItem struct {
	Kind           EntityKind
	ContentKey     string // 目标侧键（VersionUpdate 时 = 目标 presence 中的旧版本键）
	Summary        string // 行摘要：hub 公共对账面不填（appsvc summarizer 生成），设置类过渡直查面自带键级摘要时填
	Category       ReconcileCategory
	ConflictFields []ConflictField // Conflict 时填充
	IdentityKey    string          // VersionUpdate 时填充（online:/meta: 前缀）
	Evidence       string          // VersionUpdate 时填充（EvidenceStrong/EvidenceWeak）
	CurrentKey     string          // VersionUpdate 时：hub 当前版本内容键（投放侧的链尾）
	Restorable     bool            // Create ∧ 命中目标 tombstone：「恢复（已删除）」组——默认不进计划、需用户显式勾选（§6.2）
	DeletedAt      int64           // Restorable 时的删除时间（Unix 毫秒）
}

// ReconcileAgainst 计算 hub 真相 → 单 fork 的对账差异（§4.4 对账语义，
// 只读）：当前版本集合（superseded_by IS NULL，HB1——历史版本永不进入
// 差集）vs 目标 presence；create 项再减去 tombstone 命中（归入恢复组，
// 默认排除出计划，§5.4 删除不复活）。
func (s *Store) ReconcileAgainst(ctx context.Context, forkID string, kinds []EntityKind) ([]ReconcileItem, error) {
	if forkID == "" {
		return nil, fmt.Errorf("hub: 对账缺少 fork_id")
	}
	var out []ReconcileItem
	for _, kind := range kinds {
		var items []ReconcileItem
		var err error
		switch kind {
		case KindCollection:
			items, err = s.reconcileCollections(ctx, forkID)
		case KindBeatmapSet:
			items, err = s.reconcileBeatmapSets(ctx, forkID)
		case KindSkin, KindScore, KindKeyBinding, KindRulesetSetting, KindModPreset:
			items, err = s.reconcileSimple(ctx, forkID, kind, simpleKindSpecs[kind])
		default:
			return nil, fmt.Errorf("hub: 对账不支持实体类型 %q（难度随父集整集管理，§4.2；其余类型未声明）", kind)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].ContentKey < out[j].ContentKey
	})
	return out, nil
}

// Tombstones 返回目标 fork 各类型的全部 tombstone（恢复组的完整数据面，
// diff 层 TombstoneHits 的数据源；含已不在 hub 当前版本集合中的键）。
func (s *Store) Presence(ctx context.Context, forkID string, kinds []EntityKind) (map[EntityKind]map[string]string, error) {
	if forkID == "" {
		return nil, fmt.Errorf("hub: presence 缺少 fork_id")
	}
	out := make(map[EntityKind]map[string]string, len(kinds))
	for _, kind := range kinds {
		values, err := s.presenceOf(ctx, forkID, kind)
		if err != nil {
			return nil, err
		}
		out[kind] = values
	}
	return out, nil
}

// ClearTombstones removes a batch of restored tombstones atomically.
func (s *Store) ClearTombstones(ctx context.Context, forkID string, keys map[EntityKind][]string) error {
	if forkID == "" {
		return fmt.Errorf("hub: 清 tombstone 缺少 fork_id")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("hub: 开 tombstone 事务: %w", err)
	}
	defer tx.Rollback()
	for kind, values := range keys {
		for _, key := range values {
			if _, err := tx.ExecContext(ctx, "DELETE FROM tombstone WHERE fork_id=? AND kind=? AND content_key=?", forkID, kind, key); err != nil {
				return fmt.Errorf("hub: 清 tombstone %s: %w", key, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("hub: 提交 tombstone 事务: %w", err)
	}
	return nil
}

func (s *Store) Tombstones(ctx context.Context, forkID string) (map[EntityKind]map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT kind, content_key, deleted_at FROM tombstone WHERE fork_id=? ORDER BY kind, content_key`, forkID)
	if err != nil {
		return nil, fmt.Errorf("hub: 读 tombstone: %w", err)
	}
	defer rows.Close()
	out := map[EntityKind]map[string]int64{}
	for rows.Next() {
		var (
			kind      EntityKind
			key       string
			deletedAt int64
		)
		if err := rows.Scan(&kind, &key, &deletedAt); err != nil {
			return nil, fmt.Errorf("hub: 读 tombstone 行: %w", err)
		}
		if out[kind] == nil {
			out[kind] = map[string]int64{}
		}
		out[kind][key] = deletedAt
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hub: 遍历 tombstone: %w", err)
	}
	return out, nil
}

// presenceOf 读目标 fork 某类型的 presence（内容键 → fork 侧投影 JSON）。
func (s *Store) presenceOf(ctx context.Context, forkID string, kind EntityKind) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT content_key, local_values FROM presence WHERE fork_id=? AND kind=?`, forkID, kind)
	if err != nil {
		return nil, fmt.Errorf("hub: 读 presence(%s): %w", kind, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, fmt.Errorf("hub: 读 presence(%s) 行: %w", kind, err)
		}
		out[k] = v
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hub: 遍历 presence(%s): %w", kind, err)
	}
	return out, nil
}

func (s *Store) reconcileCollections(ctx context.Context, forkID string) ([]ReconcileItem, error) {
	// canonical 值（收藏夹无版本链，全部行即当前版本集合）。
	hubRows, err := s.db.QueryContext(ctx,
		`SELECT content_key, payload FROM collection ORDER BY content_key`)
	if err != nil {
		return nil, fmt.Errorf("hub: 读收藏 canonical: %w", err)
	}
	type pair struct {
		key     string
		payload string
	}
	var canon []pair
	for hubRows.Next() {
		var k, v string
		if err := hubRows.Scan(&k, &v); err != nil {
			hubRows.Close()
			return nil, fmt.Errorf("hub: 读收藏 canonical 行: %w", err)
		}
		canon = append(canon, pair{k, v})
	}
	if err := hubRows.Err(); err != nil {
		hubRows.Close()
		return nil, fmt.Errorf("hub: 遍历收藏 canonical: %w", err)
	}
	hubRows.Close()

	pres, err := s.presenceOf(ctx, forkID, KindCollection)
	if err != nil {
		return nil, err
	}
	tombs, err := s.Tombstones(ctx, forkID)
	if err != nil {
		return nil, err
	}
	tombKeys := tombs[KindCollection]

	var out []ReconcileItem
	for _, c := range canon {
		local, inPres := pres[c.key]
		if !inPres {
			it := ReconcileItem{Kind: KindCollection, ContentKey: c.key, Category: ReconcileCreate}
			if at, dead := tombKeys[c.key]; dead {
				it.Restorable, it.DeletedAt = true, at
			}
			out = append(out, it)
			continue
		}
		if c.payload == local {
			continue
		}
		var hubC, forkC Collection
		if err := decodeBoth(c.payload, local, &hubC, &forkC); err != nil {
			return nil, fmt.Errorf("hub: 收藏 %q: %w", c.key, err)
		}
		if cf := collectionConflicts(hubC, forkC); len(cf) > 0 {
			out = append(out, ReconcileItem{
				Kind: KindCollection, ContentKey: c.key,
				Category: ReconcileConflict, ConflictFields: cf,
			})
		}
		// 字段一致：无动作，不产出。
	}
	return out, nil
}

type beatmapSetCompareMeta struct {
	title         string
	dateSubmitted string
	dateRanked    string
}

func (s *Store) reconcileBeatmapSets(ctx context.Context, forkID string) ([]ReconcileItem, error) {
	// hub 当前版本集合 = 版本链尾（HB1）。直读触发器维护的 beatmap_set_meta 标量列，
	// 完全不触碰 47+ MB 的 beatmap_set.payload。
	hubRows, err := s.db.QueryContext(ctx, `
SELECT s.content_hash,
       COALESCE(m.title, ''),
       COALESCE(m.date_submitted, ''),
       COALESCE(m.date_ranked, '')
FROM beatmap_set s
LEFT JOIN beatmap_set_meta m ON m.content_hash = s.content_hash
WHERE s.superseded_by IS NULL ORDER BY s.content_hash`)
	if err != nil {
		return nil, fmt.Errorf("hub: 读谱面集 canonical: %w", err)
	}
	current := map[string]beatmapSetCompareMeta{}
	var currentKeys []string
	for hubRows.Next() {
		var k, title, submitted, ranked string
		if err := hubRows.Scan(&k, &title, &submitted, &ranked); err != nil {
			hubRows.Close()
			return nil, fmt.Errorf("hub: 读谱面集 canonical 行: %w", err)
		}
		current[k] = beatmapSetCompareMeta{title: title, dateSubmitted: submitted, dateRanked: ranked}
		currentKeys = append(currentKeys, k)
	}
	if err := hubRows.Err(); err != nil {
		hubRows.Close()
		return nil, fmt.Errorf("hub: 遍历谱面集 canonical: %w", err)
	}
	hubRows.Close()

	// 一次性预加载全部非空 superseded_by 边，内存解析链尾（消除每行 N+1 SQL 查询）。
	supRows, err := s.db.QueryContext(ctx,
		`SELECT content_hash, superseded_by FROM beatmap_set WHERE superseded_by IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("hub: 读版本链: %w", err)
	}
	superseded := map[string]string{}
	for supRows.Next() {
		var h, next string
		if err := supRows.Scan(&h, &next); err != nil {
			supRows.Close()
			return nil, fmt.Errorf("hub: 扫版本链: %w", err)
		}
		superseded[h] = next
	}
	if err := supRows.Err(); err != nil {
		supRows.Close()
		return nil, fmt.Errorf("hub: 遍历版本链: %w", err)
	}
	supRows.Close()
	chainTail := func(k string) string {
		cur := k
		seen := map[string]bool{cur: true}
		for {
			next, ok := superseded[cur]
			if !ok || next == "" || seen[next] {
				return cur
			}
			seen[next] = true
			cur = next
		}
	}

	presRows, err := s.db.QueryContext(ctx, `
SELECT content_key, title, date_submitted, date_ranked
FROM presence_set_meta WHERE fork_id=?`, forkID)
	if err != nil {
		return nil, fmt.Errorf("hub: 读 %s/%s presence: %w", forkID, KindBeatmapSet, err)
	}
	pres := map[string]beatmapSetCompareMeta{}
	for presRows.Next() {
		var k, title, submitted, ranked string
		if err := presRows.Scan(&k, &title, &submitted, &ranked); err != nil {
			presRows.Close()
			return nil, fmt.Errorf("hub: 读 %s/%s presence 行: %w", forkID, KindBeatmapSet, err)
		}
		pres[k] = beatmapSetCompareMeta{title: title, dateSubmitted: submitted, dateRanked: ranked}
	}
	if err := presRows.Err(); err != nil {
		presRows.Close()
		return nil, fmt.Errorf("hub: 遍历 %s/%s presence: %w", forkID, KindBeatmapSet, err)
	}
	presRows.Close()

	tombs, err := s.Tombstones(ctx, forkID)
	if err != nil {
		return nil, err
	}
	tombKeys := tombs[KindBeatmapSet]

	// 身份索引：内容哈希 → 身份键 + 证据强度。异域副本会让同一哈希同时
	// 挂强键（online:）与弱键（meta:）——与判定层同序「强键优先 + 序
	// 最小」取首个命中，保证 pairing/锚定跨端一致（§0.3 身份锚）。
	idRows, err := s.db.QueryContext(ctx, `
SELECT iv.content_hash, iv.identity_key, bi.evidence, bi.user_confirmed
FROM identity_version iv JOIN beatmap_identity bi ON bi.identity_key = iv.identity_key
ORDER BY CASE WHEN iv.identity_key LIKE 'online:%' THEN 0 ELSE 1 END, iv.identity_key`)
	if err != nil {
		return nil, fmt.Errorf("hub: 读身份索引: %w", err)
	}
	type ident struct {
		key      string
		evidence string
	}
	hashIdent := map[string]ident{}
	for idRows.Next() {
		var h, k, ev string
		var confirmed int
		if err := idRows.Scan(&h, &k, &ev, &confirmed); err != nil {
			idRows.Close()
			return nil, fmt.Errorf("hub: 读身份索引行: %w", err)
		}
		if confirmed == 1 {
			ev = EvidenceStrong // 用户已确认的弱键配对与强键等价（与 appsvc/decide.go 同口径）
		}
		if _, ok := hashIdent[h]; !ok {
			hashIdent[h] = ident{k, ev}
		}
	}
	if err := idRows.Err(); err != nil {
		idRows.Close()
		return nil, fmt.Errorf("hub: 遍历身份索引: %w", err)
	}
	idRows.Close()

	// 按身份键倒排当前版本，消除弱键配对的 O(N²) 扫描。
	currentByIdent := map[string][]string{}
	for _, h := range currentKeys {
		if hi, ok := hashIdent[h]; ok {
			currentByIdent[hi.key] = append(currentByIdent[hi.key], h)
		}
	}

	// 已否决的弱键配对：各版本互不相干，不再产出「疑似版本更新」
	//（ui-spec §3.5「不是同一谱面」）。
	rejected, err := s.RejectedIdentities(ctx)
	if err != nil {
		return nil, err
	}

	paired := map[string]bool{} // 已被 version-update 消费的 hub 当前版本键
	var out []ReconcileItem

	// 目标 presence 键（确定性顺序）。
	presKeys := make([]string, 0, len(pres))
	for k := range pres {
		presKeys = append(presKeys, k)
	}
	sort.Strings(presKeys)

	for _, k := range presKeys {
		matched := false
		tail := chainTail(k)
		if tail != k {
			// 目标持有历史版本：hub 当前 = 链尾（强键语义的版本更新）。
			it := ReconcileItem{
				Kind: KindBeatmapSet, ContentKey: k, Category: ReconcileVersionUpdate,
				CurrentKey: tail, Evidence: EvidenceStrong,
			}
			if id, ok := hashIdent[tail]; ok {
				it.IdentityKey, it.Evidence = id.key, id.evidence
			}
			out = append(out, it)
			paired[tail] = true
			matched = true
		} else if id, ok := hashIdent[k]; ok && id.evidence == EvidenceWeak && !rejected[id.key] {
			// 弱键疑似配对：hub 有同身份键的另一链尾且目标没有它 → 归入
			// 版本更新（需用户确认组，默认不勾选，§4.2/§6.2）。
			for _, h := range currentByIdent[id.key] {
				if h == k || paired[h] {
					continue
				}
				if _, inPres := pres[h]; inPres {
					continue
				}
				out = append(out, ReconcileItem{
					Kind: KindBeatmapSet, ContentKey: k, Category: ReconcileVersionUpdate,
					CurrentKey: h, IdentityKey: id.key, Evidence: EvidenceWeak,
				})
				paired[h] = true
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		// 目标持有的是链尾：一致或冲突（内容键相等、非键字段不同）。
		if hubMeta, ok := current[k]; ok {
			if cf := beatmapSetMetaConflicts(hubMeta, pres[k]); len(cf) > 0 {
				out = append(out, ReconcileItem{
					Kind: KindBeatmapSet, ContentKey: k,
					Category: ReconcileConflict, ConflictFields: cf,
				})
			}
		}
		// presence 键不在实体表：理论不可能（presence 由收集写入、hub 不删
		// 实体）；防御性跳过，不产出任何动作。
	}

	// 源独有：hub 当前版本 − 目标 presence − 已配对；命中 tombstone 的归
	// 恢复组（默认排除，§5.4 删除不复活）。
	for _, h := range currentKeys {
		if _, inPres := pres[h]; inPres || paired[h] {
			continue
		}
		it := ReconcileItem{Kind: KindBeatmapSet, ContentKey: h, Category: ReconcileCreate}
		if at, dead := tombKeys[h]; dead {
			it.Restorable, it.DeletedAt = true, at
		}
		out = append(out, it)
	}
	return out, nil
}

func beatmapSetMetaConflicts(hubMeta, forkMeta beatmapSetCompareMeta) []ConflictField {
	var out []ConflictField
	if hubMeta.title != forkMeta.title {
		out = append(out, ConflictField{Field: "Title", HubValue: hubMeta.title, ForkValue: forkMeta.title})
	}
	cmpTime := func(field, a, b string) {
		if a == b {
			return
		}
		na, nb := normalizeMetaTime(a), normalizeMetaTime(b)
		if na != nb {
			out = append(out, ConflictField{Field: field, HubValue: na, ForkValue: nb})
		}
	}
	cmpTime("DateSubmitted", hubMeta.dateSubmitted, forkMeta.dateSubmitted)
	cmpTime("DateRanked", hubMeta.dateRanked, forkMeta.dateRanked)
	return out
}

func normalizeMetaTime(raw string) string {
	if raw == "" {
		return "<null>"
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return raw
}

// decodeBoth 解码 canonical payload 与 presence local_values（同构 DTO JSON）。
func decodeBoth(canonJSON, localJSON string, canon, fork any) error {
	if err := json.Unmarshal([]byte(canonJSON), canon); err != nil {
		return fmt.Errorf("解码 canonical: %w", err)
	}
	if err := json.Unmarshal([]byte(localJSON), fork); err != nil {
		return fmt.Errorf("解码 presence: %w", err)
	}
	return nil
}

// md5Fingerprint 收藏夹排序指纹（冲突判据，§4.2 第一层）。
func md5Fingerprint(hashes []string) string {
	sorted := append([]string(nil), hashes...)
	sort.Strings(sorted)
	return strings.Join(sorted, ",")
}

// collectionConflicts 收藏夹冲突字段（§4.2：BeatmapMD5Hashes 排序指纹作
// 冲突判据；内容键 Name 本身不比）。
func collectionConflicts(hubC, forkC Collection) []ConflictField {
	hf, ff := md5Fingerprint(hubC.BeatmapMD5Hashes), md5Fingerprint(forkC.BeatmapMD5Hashes)
	if hf == ff {
		return nil
	}
	return []ConflictField{{Field: "BeatmapMD5Hashes", HubValue: hf, ForkValue: ff}}
}

// beatmapSetConflicts 谱面集冲突字段（内容键 Hash 本身不比）。
// §0.3-G10/B7：DateAdded/StatusInt/Protected 是端本地字段，OnlineID 是
// S8 服务器域作用域值——天然按端发散，不参与冲突判定（参与即永久冲突）。
// 比对面 = 就地更新实际会写的列：Title（内容元数据）+ DateSubmitted/
// DateRanked（上游谱面状态，可同步面）。
func beatmapSetConflicts(hubSet, forkSet BeatmapSet) []ConflictField {
	var out []ConflictField
	add := func(field string, a, b string) {
		if a != b {
			out = append(out, ConflictField{Field: field, HubValue: a, ForkValue: b})
		}
	}
	ts := func(p *time.Time) string {
		if p == nil {
			return "<null>"
		}
		return p.UTC().Format(time.RFC3339Nano)
	}
	add("Title", hubSet.Title, forkSet.Title)
	add("DateSubmitted", ts(hubSet.DateSubmitted), ts(forkSet.DateSubmitted))
	add("DateRanked", ts(hubSet.DateRanked), ts(forkSet.DateRanked))
	return out
}

// canonicalRow 无版本链实体的 canonical 行最小形态：编码内容键 + payload。
type canonicalRow struct{ key, payload string }

// simpleKind 无版本链实体（skin/score/key_binding/ruleset_setting/mod_preset）
// 的对账规格（§4.2 第一层）：canonical 全部行 vs 目标 presence 差集 →
// create（tombstone 命中归恢复组）；命中 presence 则比冲突字段（内容键段
// 本身不比），有差异 → conflict。summary 为 nil 时 ReconcileItem.Summary
// 留空，交上层 summarizer 按需补摘要。
type simpleKind struct {
	// rows 读全部 canonical 行（已编码内容键）；score 的键由两列拼出，
	// 其余三类/skin 由 keyOf 从 payload 解码。
	rows     func(ctx context.Context, s *Store) ([]canonicalRow, error)
	summary  func(payload string) string
	conflict func(canonJSON, forkJSON string) ([]ConflictField, error)
}

// simpleKindSpecs 五类无版本链实体的对账规格（键编码见 apply.go）。
var simpleKindSpecs = map[EntityKind]simpleKind{
	KindSkin: {
		rows: func(ctx context.Context, s *Store) ([]canonicalRow, error) {
			return s.loadCanonical(ctx, `SELECT content_hash, payload FROM skin ORDER BY content_hash`)
		},
		summary: func(p string) string {
			var sk Skin
			if json.Unmarshal([]byte(p), &sk) != nil {
				return ""
			}
			return SkinSummary(sk)
		},
		conflict: func(c, f string) ([]ConflictField, error) {
			var hubSk, forkSk Skin
			if err := decodeBoth(c, f, &hubSk, &forkSk); err != nil {
				return nil, err
			}
			var out []ConflictField
			if hubSk.Name != forkSk.Name {
				out = append(out, ConflictField{Field: "Name", HubValue: hubSk.Name, ForkValue: forkSk.Name})
			}
			if hubSk.Creator != forkSk.Creator {
				out = append(out, ConflictField{Field: "Creator", HubValue: hubSk.Creator, ForkValue: forkSk.Creator})
			}
			return out, nil
		},
	},
	KindScore: {
		rows: func(ctx context.Context, s *Store) ([]canonicalRow, error) {
			rows, err := s.db.QueryContext(ctx,
				`SELECT beatmap_hash, content_hash, payload FROM score ORDER BY beatmap_hash, content_hash`)
			if err != nil {
				return nil, fmt.Errorf("hub: 读成绩 canonical: %w", err)
			}
			defer rows.Close()
			var out []canonicalRow
			for rows.Next() {
				var bh, ch, p string
				if err := rows.Scan(&bh, &ch, &p); err != nil {
					return nil, fmt.Errorf("hub: 读成绩 canonical 行: %w", err)
				}
				out = append(out, canonicalRow{ScoreContentKey(bh, ch), p})
			}
			return out, rows.Err()
		},
		// 摘要交上层 summarizer（规则集 · 分数 · 日期走整体索引）。
		conflict: func(c, f string) ([]ConflictField, error) {
			var hubSc, forkSc Score
			if err := decodeBoth(c, f, &hubSc, &forkSc); err != nil {
				return nil, err
			}
			var out []ConflictField
			add := func(field string, a, b any) {
				ha, fa := fmt.Sprint(a), fmt.Sprint(b)
				if ha != fa {
					out = append(out, ConflictField{Field: field, HubValue: ha, ForkValue: fa})
				}
			}
			add("Date", hubSc.Date.Format("2006-01-02 15:04:05"), forkSc.Date.Format("2006-01-02 15:04:05"))
			add("TotalScore", hubSc.TotalScore, forkSc.TotalScore)
			add("RankInt", hubSc.RankInt, forkSc.RankInt)
			return out, nil
		},
	},
	KindKeyBinding: {
		rows: func(ctx context.Context, s *Store) ([]canonicalRow, error) {
			return s.loadCanonicalDecoded(ctx, `SELECT payload FROM key_binding`, func(p string) (string, error) {
				var kb KeyBinding
				if err := json.Unmarshal([]byte(p), &kb); err != nil {
					return "", err
				}
				return KeyBindingContentKey(kb.RulesetName, kb.Variant, kb.ActionInt, kb.KeyCombination), nil
			})
		},
		summary: func(p string) string {
			var kb KeyBinding
			if json.Unmarshal([]byte(p), &kb) != nil {
				return ""
			}
			return keyBindingSummary(kb)
		},
		// KeyCombination 入内容键后同键必等值，此比对退化为防御（键位行
		// 的全部非 Guid 列都在身份里，update 语义已空）。
		conflict: func(c, f string) ([]ConflictField, error) {
			var x, y KeyBinding
			if err := decodeBoth(c, f, &x, &y); err != nil {
				return nil, err
			}
			if x.KeyCombination != y.KeyCombination {
				return []ConflictField{{Field: "KeyCombination", HubValue: x.KeyCombination, ForkValue: y.KeyCombination}}, nil
			}
			return nil, nil
		},
	},
	KindRulesetSetting: {
		rows: func(ctx context.Context, s *Store) ([]canonicalRow, error) {
			return s.loadCanonicalDecoded(ctx, `SELECT payload FROM ruleset_setting`, func(p string) (string, error) {
				var rs RulesetSetting
				if err := json.Unmarshal([]byte(p), &rs); err != nil {
					return "", err
				}
				return RulesetSettingContentKey(rs.RulesetName, rs.Variant, rs.Key), nil
			})
		},
		summary: func(p string) string {
			var rs RulesetSetting
			if json.Unmarshal([]byte(p), &rs) != nil {
				return ""
			}
			return "规则集设置 " + rs.RulesetName + " · " + rs.Key + " = " + rs.Value
		},
		conflict: func(c, f string) ([]ConflictField, error) {
			var x, y RulesetSetting
			if err := decodeBoth(c, f, &x, &y); err != nil {
				return nil, err
			}
			if x.Value != y.Value {
				return []ConflictField{{Field: "Value", HubValue: x.Value, ForkValue: y.Value}}, nil
			}
			return nil, nil
		},
	},
	KindModPreset: {
		rows: func(ctx context.Context, s *Store) ([]canonicalRow, error) {
			return s.loadCanonicalDecoded(ctx, `SELECT payload FROM mod_preset`, func(p string) (string, error) {
				var mp ModPreset
				if err := json.Unmarshal([]byte(p), &mp); err != nil {
					return "", err
				}
				return ModPresetContentKey(mp.RulesetShortName, mp.Name), nil
			})
		},
		summary: func(p string) string {
			var mp ModPreset
			if json.Unmarshal([]byte(p), &mp) != nil {
				return ""
			}
			return "模组预设 " + strconv.Quote(mp.Name) + "（" + mp.RulesetShortName + "）"
		},
		conflict: func(c, f string) ([]ConflictField, error) {
			var x, y ModPreset
			if err := decodeBoth(c, f, &x, &y); err != nil {
				return nil, err
			}
			var out []ConflictField
			if x.Description != y.Description {
				out = append(out, ConflictField{Field: "Description", HubValue: x.Description, ForkValue: y.Description})
			}
			if x.ModsJson != y.ModsJson {
				out = append(out, ConflictField{Field: "ModsJson", HubValue: x.ModsJson, ForkValue: y.ModsJson})
			}
			return out, nil
		},
	},
}

// loadCanonical 读「(内容键列, payload 列)」两列查询的全部 canonical 行。
func (s *Store) loadCanonical(ctx context.Context, query string) ([]canonicalRow, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("hub: 读 canonical: %w", err)
	}
	defer rows.Close()
	var out []canonicalRow
	for rows.Next() {
		var k, p string
		if err := rows.Scan(&k, &p); err != nil {
			return nil, fmt.Errorf("hub: 读 canonical 行: %w", err)
		}
		out = append(out, canonicalRow{k, p})
	}
	return out, rows.Err()
}

// loadCanonicalDecoded 读「(payload 列)」单列查询的全部 canonical 行，
// 内容键由 keyOf 从 payload 解码。
func (s *Store) loadCanonicalDecoded(ctx context.Context, query string, keyOf func(payload string) (string, error)) ([]canonicalRow, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("hub: 读 canonical: %w", err)
	}
	defer rows.Close()
	var out []canonicalRow
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("hub: 读 canonical 行: %w", err)
		}
		k, err := keyOf(p)
		if err != nil {
			return nil, fmt.Errorf("hub: 解码 canonical payload: %w", err)
		}
		out = append(out, canonicalRow{k, p})
	}
	return out, rows.Err()
}

// reconcileSimple 无版本链实体的对账主体（规格见 simpleKind）：canonical
// 全部行 vs 目标 presence 差集 → create（tombstone 命中归恢复组，默认排除
// 出计划，§5.4 删除不复活）；命中 presence 则比冲突字段，一致则无动作。
func (s *Store) reconcileSimple(ctx context.Context, forkID string, kind EntityKind, spec simpleKind) ([]ReconcileItem, error) {
	rows, err := spec.rows(ctx, s)
	if err != nil {
		return nil, err
	}
	pres, err := s.presenceOf(ctx, forkID, kind)
	if err != nil {
		return nil, err
	}
	tombs, err := s.Tombstones(ctx, forkID)
	if err != nil {
		return nil, err
	}
	tombKeys := tombs[kind]
	var out []ReconcileItem
	for _, c := range rows {
		local, inPres := pres[c.key]
		if !inPres {
			it := ReconcileItem{Kind: kind, ContentKey: c.key, Category: ReconcileCreate}
			if spec.summary != nil {
				it.Summary = spec.summary(c.payload)
			}
			if at, dead := tombKeys[c.key]; dead {
				it.Restorable, it.DeletedAt = true, at
			}
			out = append(out, it)
			continue
		}
		if c.payload == local {
			continue
		}
		cf, err := spec.conflict(c.payload, local)
		if err != nil {
			return nil, fmt.Errorf("hub: %s %q: %w", kind, c.key, err)
		}
		if len(cf) > 0 {
			it := ReconcileItem{Kind: kind, ContentKey: c.key, Category: ReconcileConflict, ConflictFields: cf}
			if spec.summary != nil {
				it.Summary = spec.summary(c.payload)
			}
			out = append(out, it)
		}
	}
	return out, nil
}

// SkinSummary 皮肤摘要（与 appsvc 资料库页 summarizer 同形：名字用直角
// 引号、作者用圆括号，预演行与资料库行一致）。
func SkinSummary(sk Skin) string {
	s := "皮肤「" + sk.Name + "」"
	if sk.Creator != "" {
		s += "（" + sk.Creator + "）"
	}
	return s
}

// keyBindingSummary 键位摘要（预览页人类可读锚点）。
func keyBindingSummary(kb KeyBinding) string {
	scope := "全局"
	if kb.RulesetName != nil && *kb.RulesetName != "" {
		scope = *kb.RulesetName
		if kb.Variant != nil {
			scope += fmt.Sprintf(" %dK", *kb.Variant)
		}
	}
	return "键位 " + scope + " 动作 " + strconv.Itoa(kb.ActionInt) + " = " + kb.KeyCombination
}
