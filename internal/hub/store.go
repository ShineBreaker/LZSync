package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	_ "modernc.org/sqlite" // 纯 Go SQLite 驱动（无 CGO，CGO_ENABLED=0 必须可跑）
)

// Store 是 hub.db 的访问面（单写者 = LZSync 自身，WAL 模式即可，§3.4）。
type Store struct {
	db *sql.DB
}

// Open 打开（不存在则创建）path 处的 hub.db，启用 WAL 并迁移到最新
// schema（版本化迁移自管）。path 支持 ":memory:" 与临时文件路径（hub 侧
// 测试无 realm 依赖、可高速并行，§8.2-5）。
//
// 连接池钉为单连接：":memory:" 库每连接独立（多连接会看到不同库），且
// hub 是本地单写者库，单连接同时杜绝自并发 SQLITE_BUSY。
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("hub: 打开 %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	// 内存库不支持 WAL（PRAGMA 返回 "memory"），文件库落到 WAL；两者都不报错。
	var mode string
	if err := db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&mode); err != nil {
		db.Close()
		return nil, fmt.Errorf("hub: 设置 journal_mode: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout=5000`); err != nil {
		db.Close()
		return nil, fmt.Errorf("hub: 设置 busy_timeout: %w", err)
	}
	_, _ = db.Exec(`PRAGMA cache_size=-32768`)
	_, _ = db.Exec(`PRAGMA temp_store=MEMORY`)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// migrate 在单事务内执行版本化迁移（§3.4：hub 是 LZSync 自有格式，与游戏
// 库 schema 无关）：先落 v1 基础表（ddl 全 IF NOT EXISTS，新库需要、旧库
// 无害），再沿 migrations 链逐级升到 SchemaVersion。链上 DDL 全幂等，
// 重开/中断重跑安全。
func (s *Store) migrate() error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("hub: 开迁移事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交成功后回滚是 no-op
	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("hub: 建 schema v1 表: %w", err)
	}
	var v string
	err = tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows): // 新库：v1 基础表已建，从初始版本起走链
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO meta(key,value) VALUES('schema_version','1')`); err != nil {
			return fmt.Errorf("hub: 写 schema 版本: %w", err)
		}
		v = "1"
	case err != nil:
		return fmt.Errorf("hub: 读 schema 版本: %w", err)
	}
	cur, convErr := strconv.Atoi(v)
	if convErr != nil {
		return fmt.Errorf("hub: schema 版本值 %q 非法: %w", v, convErr)
	}
	if cur < 1 || cur > SchemaVersion {
		return fmt.Errorf("hub: 库 schema 版本 %d 超出本程序支持范围 [1,%d]，请升级 LZSync", cur, SchemaVersion)
	}
	for cur < SchemaVersion {
		if _, err := tx.ExecContext(ctx, migrations[cur-1]); err != nil {
			return fmt.Errorf("hub: 迁移 v%d→v%d: %w", cur, cur+1, err)
		}
		cur++
		if _, err := tx.ExecContext(ctx,
			`UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(cur)); err != nil {
			return fmt.Errorf("hub: 写 schema 版本 %d: %w", cur, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("hub: 提交迁移: %w", err)
	}
	return nil
}

// Close 关闭底层连接池。
func (s *Store) Close() error {
	return s.db.Close()
}

// DB 暴露底层 *sql.DB，仅供 diff 层的只读对账查询（§3.2「对比 = hub 内
// SQL 查询」）；一切写入必须走本包领域方法以维持事务纪律。
func (s *Store) DB() *sql.DB {
	return s.db
}

// Epoch 返回库数据变更代号（供上层只读缓存做 O(1) 失效判定）：
//   - total_changes() 捕获本连接上一切写入（含经 DB() 的直写）；
//   - PRAGMA data_version 捕获其他连接/外部进程的提交。
func (s *Store) Epoch(ctx context.Context) (string, error) {
	var changes, dataVer int64
	if err := s.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&changes); err != nil {
		return "", fmt.Errorf("hub: 读 total_changes: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&dataVer); err != nil {
		return "", fmt.Errorf("hub: 读 data_version: %w", err)
	}
	return strconv.FormatInt(changes, 10) + ":" + strconv.FormatInt(dataVer, 10), nil
}

// SchemaVersion 返回库内 meta 表记录的当前 schema 版本。
func (s *Store) SchemaVersion() (int, error) {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil {
		return 0, fmt.Errorf("hub: 读 schema 版本: %w", err)
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("hub: schema 版本值 %q 非法: %w", v, err)
	}
	return n, nil
}

// Origin 声明实体行 canonical 值的来源（§4.4）。
type Origin struct {
	GUID string // 首次收集该实体时的源 fork Guid（投放新建行时沿用，§4.2）
	Fork string // 首见该实体的来源 fork（§0-B2 首见即定）；仅作审计/兜底，S8 判据取决定值来源端（§0.5 G9）
}

// LoadCollection 按内容键读取收藏夹 canonical 值及其来源声明。
// 不存在返回 (零值, Origin{}, false, nil)。
func (s *Store) LoadCollection(ctx context.Context, contentKey string) (Collection, Origin, bool, error) {
	var (
		payload    string
		originGUID string
		originFork string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT payload, origin_guid, origin_fork FROM collection WHERE content_key=?`,
		contentKey).Scan(&payload, &originGUID, &originFork)
	if errors.Is(err, sql.ErrNoRows) {
		return Collection{}, Origin{}, false, nil
	}
	if err != nil {
		return Collection{}, Origin{}, false, fmt.Errorf("hub: 读收藏 %q: %w", contentKey, err)
	}
	var c Collection
	if err := json.Unmarshal([]byte(payload), &c); err != nil {
		return Collection{}, Origin{}, false, fmt.Errorf("hub: 解码收藏 %q payload: %w", contentKey, err)
	}
	return c, Origin{GUID: originGUID, Fork: originFork}, true, nil
}

// LoadSkin 按内容键读取皮肤 canonical 值及其来源声明（v2）。
// 不存在返回 (零值, Origin{}, false, nil)。
func (s *Store) LoadSkin(ctx context.Context, contentHash string) (Skin, Origin, bool, error) {
	var (
		payload    string
		originGUID string
		originFork string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT payload, origin_guid, origin_fork FROM skin WHERE content_hash=?`,
		contentHash).Scan(&payload, &originGUID, &originFork)
	if errors.Is(err, sql.ErrNoRows) {
		return Skin{}, Origin{}, false, nil
	}
	if err != nil {
		return Skin{}, Origin{}, false, fmt.Errorf("hub: 读皮肤 %q: %w", contentHash, err)
	}
	var sk Skin
	if err := json.Unmarshal([]byte(payload), &sk); err != nil {
		return Skin{}, Origin{}, false, fmt.Errorf("hub: 解码皮肤 %q payload: %w", contentHash, err)
	}
	return sk, Origin{GUID: originGUID, Fork: originFork}, true, nil
}

// LoadBeatmapSet 按内容键读取谱面集 canonical 值及其来源声明。链上任意
// 版本都可被读取——§0.3 基线判定决定投放的版本不必是链尾（HB1 的「当前
// 版本」仅约束收集侧建链，不约束投放面取哪个版本）。
// 不存在返回 (零值, Origin{}, false, nil)。
func (s *Store) LoadBeatmapSet(ctx context.Context, contentHash string) (BeatmapSet, Origin, bool, error) {
	var (
		payload    string
		originGUID string
		originFork string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT payload, origin_guid, origin_fork FROM beatmap_set WHERE content_hash=?`,
		contentHash).Scan(&payload, &originGUID, &originFork)
	if errors.Is(err, sql.ErrNoRows) {
		return BeatmapSet{}, Origin{}, false, nil
	}
	if err != nil {
		return BeatmapSet{}, Origin{}, false, fmt.Errorf("hub: 读谱面集 %q: %w", contentHash, err)
	}
	var bs BeatmapSet
	if err := json.Unmarshal([]byte(payload), &bs); err != nil {
		return BeatmapSet{}, Origin{}, false, fmt.Errorf("hub: 解码谱面集 %q payload: %w", contentHash, err)
	}
	return bs, Origin{GUID: originGUID, Fork: originFork}, true, nil
}

// LoadScore 按组合内容键 (BeatmapHash, Hash) 读取成绩 canonical 值及其
// 来源声明（v2）。
func (s *Store) LoadScore(ctx context.Context, beatmapHash, hash string) (Score, Origin, bool, error) {
	var (
		payload    string
		originGUID string
		originFork string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT payload, origin_guid, origin_fork FROM score WHERE beatmap_hash=? AND content_hash=?`,
		beatmapHash, hash).Scan(&payload, &originGUID, &originFork)
	if errors.Is(err, sql.ErrNoRows) {
		return Score{}, Origin{}, false, nil
	}
	if err != nil {
		return Score{}, Origin{}, false,
			fmt.Errorf("hub: 读成绩 %q: %w", ScoreContentKey(beatmapHash, hash), err)
	}
	var sc Score
	if err := json.Unmarshal([]byte(payload), &sc); err != nil {
		return Score{}, Origin{}, false,
			fmt.Errorf("hub: 解码成绩 %q payload: %w", ScoreContentKey(beatmapHash, hash), err)
	}
	return sc, Origin{GUID: originGUID, Fork: originFork}, true, nil
}

// LoadKeyBinding 按内容键编码（KeyBindingContentKey）读取键位 canonical
// 值及其来源声明（v3）。不存在返回 (零值, Origin{}, false, nil)。
func (s *Store) LoadKeyBinding(ctx context.Context, contentKey string) (KeyBinding, Origin, bool, error) {
	rulesetName, variant, actionInt, keyCombination, err := decodeKeyBindingContentKey(contentKey)
	if err != nil {
		return KeyBinding{}, Origin{}, false, err
	}
	var (
		payload    string
		originGUID string
		originFork string
	)
	name, variantCol := keyBindingKeyCols(rulesetName, variant)
	qErr := s.db.QueryRowContext(ctx,
		`SELECT payload, origin_guid, origin_fork FROM key_binding WHERE ruleset_name=? AND variant=? AND action_int=? AND key_combination=?`,
		name, variantCol, actionInt, keyCombination).Scan(&payload, &originGUID, &originFork)
	if errors.Is(qErr, sql.ErrNoRows) {
		return KeyBinding{}, Origin{}, false, nil
	}
	if qErr != nil {
		return KeyBinding{}, Origin{}, false, fmt.Errorf("hub: 读键位 %q: %w", contentKey, qErr)
	}
	var kb KeyBinding
	if err := json.Unmarshal([]byte(payload), &kb); err != nil {
		return KeyBinding{}, Origin{}, false, fmt.Errorf("hub: 解码键位 %q payload: %w", contentKey, err)
	}
	return kb, Origin{GUID: originGUID, Fork: originFork}, true, nil
}

// LoadRulesetSetting 按内容键编码（RulesetSettingContentKey）读取规则集
// 设置 canonical 值及其来源声明（v3）。RulesetSetting 无 Guid 列，Origin
// 的 GUID 恒为空串。
func (s *Store) LoadRulesetSetting(ctx context.Context, contentKey string) (RulesetSetting, Origin, bool, error) {
	var parts [3]json.RawMessage
	if err := json.Unmarshal([]byte(contentKey), &parts); err != nil {
		return RulesetSetting{}, Origin{}, false,
			fmt.Errorf("hub: 非法的规则集设置内容键 %q: %w", contentKey, err)
	}
	var (
		rulesetName string
		variant     int
		key         string
	)
	if err := decode3(parts, &rulesetName, &variant, &key, contentKey); err != nil {
		return RulesetSetting{}, Origin{}, false, err
	}
	var (
		payload    string
		originFork string
	)
	qErr := s.db.QueryRowContext(ctx,
		`SELECT payload, origin_fork FROM ruleset_setting WHERE ruleset_name=? AND variant=? AND key=?`,
		rulesetName, variant, key).Scan(&payload, &originFork)
	if errors.Is(qErr, sql.ErrNoRows) {
		return RulesetSetting{}, Origin{}, false, nil
	}
	if qErr != nil {
		return RulesetSetting{}, Origin{}, false, fmt.Errorf("hub: 读规则集设置 %q: %w", contentKey, qErr)
	}
	var rs RulesetSetting
	if err := json.Unmarshal([]byte(payload), &rs); err != nil {
		return RulesetSetting{}, Origin{}, false, fmt.Errorf("hub: 解码规则集设置 %q payload: %w", contentKey, err)
	}
	return rs, Origin{Fork: originFork}, true, nil
}

// LoadModPreset 按业务键编码（ModPresetContentKey）读取模组预设 canonical
// 值及其来源声明（v3）。
func (s *Store) LoadModPreset(ctx context.Context, contentKey string) (ModPreset, Origin, bool, error) {
	var parts [2]json.RawMessage
	if err := json.Unmarshal([]byte(contentKey), &parts); err != nil {
		return ModPreset{}, Origin{}, false,
			fmt.Errorf("hub: 非法的模组预设内容键 %q: %w", contentKey, err)
	}
	var rulesetShortName, name string
	if err := decode2(parts, &rulesetShortName, &name, contentKey); err != nil {
		return ModPreset{}, Origin{}, false, err
	}
	var (
		payload    string
		originGUID string
		originFork string
	)
	qErr := s.db.QueryRowContext(ctx,
		`SELECT payload, origin_guid, origin_fork FROM mod_preset WHERE ruleset_short_name=? AND name=?`,
		rulesetShortName, name).Scan(&payload, &originGUID, &originFork)
	if errors.Is(qErr, sql.ErrNoRows) {
		return ModPreset{}, Origin{}, false, nil
	}
	if qErr != nil {
		return ModPreset{}, Origin{}, false, fmt.Errorf("hub: 读模组预设 %q: %w", contentKey, qErr)
	}
	var mp ModPreset
	if err := json.Unmarshal([]byte(payload), &mp); err != nil {
		return ModPreset{}, Origin{}, false, fmt.Errorf("hub: 解码模组预设 %q payload: %w", contentKey, err)
	}
	return mp, Origin{GUID: originGUID, Fork: originFork}, true, nil
}

// decode3/decode2 是内容键 JSON 段的解码 helper（Load 按单列键取行的
// 拆键侧；段数不匹配的键直接报错）。
func decode3(parts [3]json.RawMessage, a *string, b *int, c *string, key string) error {
	if err := json.Unmarshal(parts[0], a); err != nil {
		return fmt.Errorf("hub: 内容键 %q 第 1 段非法: %w", key, err)
	}
	if err := json.Unmarshal(parts[1], b); err != nil {
		return fmt.Errorf("hub: 内容键 %q 第 2 段非法: %w", key, err)
	}
	if err := json.Unmarshal(parts[2], c); err != nil {
		return fmt.Errorf("hub: 内容键 %q 第 3 段非法: %w", key, err)
	}
	return nil
}

func decode2(parts [2]json.RawMessage, a, b *string, key string) error {
	if err := json.Unmarshal(parts[0], a); err != nil {
		return fmt.Errorf("hub: 内容键 %q 第 1 段非法: %w", key, err)
	}
	if err := json.Unmarshal(parts[1], b); err != nil {
		return fmt.Errorf("hub: 内容键 %q 第 2 段非法: %w", key, err)
	}
	return nil
}

// BeatmapSetEntry 是当前版本谱面集查询结果行。
type BeatmapSetEntry struct {
	Set    BeatmapSet
	Origin Origin
}

// CurrentBeatmapSets 返回全部当前版本谱面集（superseded_by IS NULL——
// 版本链尾即「最新」，HB1；历史版本不进入任何投放面）。
func (s *Store) CurrentBeatmapSets(ctx context.Context) ([]BeatmapSetEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT content_hash, payload, origin_guid, origin_fork
FROM beatmap_set WHERE superseded_by IS NULL ORDER BY content_hash`)
	if err != nil {
		return nil, fmt.Errorf("hub: 查当前版本谱面集: %w", err)
	}
	defer rows.Close()
	var out []BeatmapSetEntry
	for rows.Next() {
		var (
			hash       string
			payload    string
			originGUID string
			originFork string
		)
		if err := rows.Scan(&hash, &payload, &originGUID, &originFork); err != nil {
			return nil, fmt.Errorf("hub: 读当前版本谱面集行: %w", err)
		}
		var bs BeatmapSet
		if err := json.Unmarshal([]byte(payload), &bs); err != nil {
			return nil, fmt.Errorf("hub: 解码谱面集 %q payload: %w", hash, err)
		}
		out = append(out, BeatmapSetEntry{Set: bs, Origin: Origin{GUID: originGUID, Fork: originFork}})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hub: 遍历当前版本谱面集: %w", err)
	}
	return out, nil
}

// ForkPresenceEntry 单行 presence 投影（数据浏览 x/y 聚合的数据源）。
type ForkPresenceEntry struct {
	ForkID     string
	Kind       EntityKind
	ContentKey string
	CollectedAt int64 // Unix 毫秒
}

// PresencePayloads 返回某 (kind, contentKey) 在各端的 presence 投影载荷
//（fork → local_values JSON）。供 deploy 的 B7 同域本地字段取数（§0.2
// B7：新建行取同 ServerRealm 来源端的值）——只查单键，不全量拉 kind。
func (s *Store) PresencePayloads(ctx context.Context, kind EntityKind, contentKey string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT fork_id, local_values FROM presence WHERE kind=? AND content_key=? ORDER BY fork_id`, kind, contentKey)
	if err != nil {
		return nil, fmt.Errorf("hub: 查 presence(%s,%s): %w", kind, contentKey, err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var f, lv string
		if err := rows.Scan(&f, &lv); err != nil {
			return nil, fmt.Errorf("hub: 读 presence payload: %w", err)
		}
		out[f] = lv
	}
	return out, rows.Err()
}

// ForkPresence 返回某 kind 全部 fork×content_key 的 presence 行。
// 用于数据浏览页 x/y 聚合（「几端持有此项」），不写。
func (s *Store) ForkPresence(ctx context.Context, kind EntityKind) ([]ForkPresenceEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT fork_id, content_key, collected_at FROM presence WHERE kind=? ORDER BY content_key, fork_id`,
		kind)
	if err != nil {
		return nil, fmt.Errorf("hub: 查 %s presence: %w", kind, err)
	}
	defer rows.Close()
	out := []ForkPresenceEntry{}
	for rows.Next() {
		var e ForkPresenceEntry
		e.Kind = kind
		if err := rows.Scan(&e.ForkID, &e.ContentKey, &e.CollectedAt); err != nil {
			return nil, fmt.Errorf("hub: 读 presence 行: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("hub: 遍历 presence: %w", err)
	}
	return out, nil
}
