package hub

// SchemaVersion 当前 hub.db schema 版本（版本化迁移自管，§3.4；hub 是
// LZSync 自有格式，与游戏库 schema 完全无关，S3 不受影响）。
const SchemaVersion = 9

// ddl 是 schema v1 全部建表语句（§4.4 表族）。时间戳一律 Unix 毫秒。
// 契约要点：
//   - HB1 版本链：beatmap_set.superseded_by，NULL = 当前版本（链尾），
//     「最新」只认链尾；历史版本行永久保留、永不进入投放计划。
//   - HB2 presence/tombstone：presence 按 fork 整段重写（快照语义，天然
//     幂等）；重写前与上次快照差集生成 tombstone，同键重现即清除。
//   - origin_fork/origin_guid：首见即定（§0-B2，insert-if-absent；HB3 的
//     整行覆盖与随行更新已废止——后到端取值留在 presence.local_values）；
//     派生 origin_realm（= ForkProfile.ServerRealm）供 S8 判定（B2 后它
//     只代表首见来源；S8 判据已改为决定值来源端的 presence——§0.5 G9）。
//   - 仓清单 file：store/ 是否持有该哈希，收集/投放后更新。
//
// 实体行的规范字段载荷存 payload 列（中立 DTO JSON）；M2 若需字段级 SQL
// 再以 v2 迁移展开为列，v1 不预建。M2 实体（skin/score/…）表族同样由
// 后续迁移追加。
const ddl = `
CREATE TABLE IF NOT EXISTS meta(
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS collection(
  content_key TEXT PRIMARY KEY,
  payload     TEXT NOT NULL,
  origin_guid TEXT NOT NULL,
  origin_fork TEXT NOT NULL,
  first_seen  INTEGER NOT NULL,
  updated_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS beatmap_set(
  content_hash TEXT PRIMARY KEY,
  payload      TEXT NOT NULL,
  origin_guid  TEXT NOT NULL,
  origin_fork  TEXT NOT NULL,
  superseded_by TEXT,
  first_seen   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS beatmap(
  content_hash TEXT PRIMARY KEY,
  set_hash     TEXT NOT NULL,
  payload      TEXT NOT NULL,
  first_seen   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS presence(
  fork_id      TEXT NOT NULL,
  kind         TEXT NOT NULL,
  content_key  TEXT NOT NULL,
  local_values TEXT NOT NULL,
  collected_at INTEGER NOT NULL,
  PRIMARY KEY(fork_id, kind, content_key)
);

CREATE TABLE IF NOT EXISTS tombstone(
  fork_id     TEXT NOT NULL,
  kind        TEXT NOT NULL,
  content_key TEXT NOT NULL,
  deleted_at  INTEGER NOT NULL,
  PRIMARY KEY(fork_id, kind, content_key)
);

CREATE TABLE IF NOT EXISTS file(
  hash       TEXT PRIMARY KEY,
  size       INTEGER NOT NULL,
  first_seen INTEGER NOT NULL,
  in_store   INTEGER NOT NULL DEFAULT 0
);

-- 谱面身份键配对缓存（§4.2 第二层 / §4.4 对账缓存）：
-- identity_key 形如 "online:<id>"（强键，同服务器）或
-- "meta:<artist>|<title>|<author>"（弱键，需用户确认）。
CREATE TABLE IF NOT EXISTS beatmap_identity(
  identity_key   TEXT PRIMARY KEY,
  evidence       TEXT NOT NULL,
  user_confirmed INTEGER NOT NULL DEFAULT 0,
  first_seen     INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS identity_version(
  identity_key TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  PRIMARY KEY(identity_key, content_hash)
);

CREATE TABLE IF NOT EXISTS collect_log(
  id              INTEGER PRIMARY KEY AUTOINCREMENT,
  fork_id         TEXT NOT NULL,
  finished_at     INTEGER NOT NULL,
  entity_counts   TEXT NOT NULL,
  skip_reasons    TEXT NOT NULL,
  tombstone_added INTEGER NOT NULL
);
`

// ddlV2 是 schema v2 增量（M2 实体扩面）：新表 skin 与 score。只做加法，
// v1 语句一字不改——已落盘的 v1 库是合法中间态，由迁移链补齐到 v2。
// 全部 IF NOT EXISTS，中断重跑幂等。实体 Files 沿用 v1 形态内联进 payload
// JSON（不做 skin_file 关联表：与 beatmap_set 的 Files 载荷形态一致）。
// presence/tombstone 天然按 kind 泛化，无需新表——skin 按内容键 Hash、
// score 按组合内容键（ScoreContentKey 编码）各占一席。
const ddlV2 = `
CREATE TABLE IF NOT EXISTS skin(
  content_hash TEXT PRIMARY KEY,
  payload      TEXT NOT NULL,
  origin_guid  TEXT NOT NULL,
  origin_fork  TEXT NOT NULL,
  first_seen   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL
);

-- score 内容键 = (BeatmapHash, Hash) 组合键列（§4.2 第一层），不做单列
-- 拼接主键。
CREATE TABLE IF NOT EXISTS score(
  beatmap_hash TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  payload      TEXT NOT NULL,
  origin_guid  TEXT NOT NULL,
  origin_fork  TEXT NOT NULL,
  first_seen   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  PRIMARY KEY(beatmap_hash, content_hash)
);
`

// ddlV3 是 schema v3 增量（M3 设置类实体，design.md §5.1-M3）：key_binding
// / ruleset_setting / mod_preset 三表，组合内容键做复合主键（§4.2 第一层，
// score 两列复合主键的同款延续；不做单列拼接主键）。只做加法，v1/v2
// 语句一字不改。全部 IF NOT EXISTS，中断重跑幂等。presence/tombstone 仍
// 天然按 kind 泛化——内容键经包内编码函数（KeyBindingContentKey 等）单列
// 化，NULL 语义段（全局键位/无变体）在编码里保真，不进表列。
//
// 归一化哨兵：key_binding 的 RulesetName（realm 侧 string?，null = 全局
// 键位）落库为 ”；Variant（int?，null = 无变体）落库为 -1（真实域是
// mania 键数等非负值，-1 不碰撞）。KeyCombination 入主键是 2026-10-25
// 真实库实测修订（v3 随 M3 发布前修订，无旧库在野）：lazer 一个 action
// 允许多行多键，三段主键会把副键位行当重复吞掉（真库探针：495 行塌缩
// 311 三段键、183 组同键不同键组合）。ruleset_setting 的 realm 侧 Variant
// 是非空 int，无需哨兵；RulesetSetting 无 Guid 列（realm 侧无主键表，
// lazer-baseline §2.13），origin_guid 列不设。mod_preset 无内容哈希列，
// 取业务键 (RulesetShortName, Name)（§4.2）。
const ddlV3 = `
CREATE TABLE IF NOT EXISTS key_binding(
  ruleset_name TEXT NOT NULL,
  variant      INTEGER NOT NULL,
  action_int   INTEGER NOT NULL,
  key_combination TEXT NOT NULL DEFAULT '',
  payload      TEXT NOT NULL,
  origin_guid  TEXT NOT NULL,
  origin_fork  TEXT NOT NULL,
  first_seen   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  PRIMARY KEY(ruleset_name, variant, action_int, key_combination)
);

CREATE TABLE IF NOT EXISTS ruleset_setting(
  ruleset_name TEXT NOT NULL,
  variant      INTEGER NOT NULL,
  key          TEXT NOT NULL,
  payload      TEXT NOT NULL,
  origin_fork  TEXT NOT NULL,
  first_seen   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  PRIMARY KEY(ruleset_name, variant, key)
);

CREATE TABLE IF NOT EXISTS mod_preset(
  ruleset_short_name TEXT NOT NULL,
  name               TEXT NOT NULL,
  payload            TEXT NOT NULL,
  origin_guid        TEXT NOT NULL,
  origin_fork        TEXT NOT NULL,
  first_seen         INTEGER NOT NULL,
  updated_at         INTEGER NOT NULL,
  PRIMARY KEY(ruleset_short_name, name)
);
`

// ddlV4 是 schema v4 增量（§0.3 基线三方判定的持久面）：baseline 表记
// 录「端 f 上同步身份 I 在上一轮同步结束时的取值指纹」b(f,I)。只做加法。
//
// 判定单位 = (fork_id, kind, identity, member)：
//   - member 仅收藏夹逐成员判定使用（成员 = BeatmapMD5Hashes 单元素）；
//     其他 kind 恒 ''；
//   - kind 除实体类外含伪 kind "game_ini"（白名单键逐键判定，§0.3 表）；
//   - value = 同步值指纹（谱面集 = 持有版本内容哈希、设置 = Value、键位 =
//     该 action 的 KeyCombination 集合 JSON、收藏成员 = "0"/"1"、ini = 键
//     值原文）；BaselineAbsent 哨兵 = 已知缺席（与「无行 = 无同步史」区分）。
//   - 冲突单位的基线不推进（appsvc 决定哪些单位不进 AdvanceBaselines），
//     行只增不删——历史基线是审计面，身份永远消失时行自然无人再读。
const ddlV4 = `
CREATE TABLE IF NOT EXISTS baseline(
  fork_id   TEXT NOT NULL,
  kind      TEXT NOT NULL,
  identity  TEXT NOT NULL,
  member    TEXT NOT NULL DEFAULT '',
  value     TEXT NOT NULL,
  synced_at INTEGER NOT NULL,
  PRIMARY KEY(fork_id, kind, identity, member)
);
`

// migrations 是版本化迁移链：migrations[i] 把库从 schema 版本 i+1 升到
// i+2（migrations[0] = v1→v2）。新增版本 = 追加一段 DDL 并抬高
// SchemaVersion；禁止改写既有条目（旧库可能已按其落盘）。
// ddlV5 是 schema v5 增量（配对否决，ui-spec §3.5「不是同一谱面」卡）：
// beatmap_identity 加 rejected 列——用户否决弱键配对后，该身份键下的各
// 版本视为互不相干的谱面（各自独立补缺），永不再提「疑似版本更新」。
// SQLite 的 ALTER TABLE ADD COLUMN 在迁移事务内恰好执行一次（链按版本
// 步进，中断整体回滚），无需 IF NOT EXISTS。
const ddlV5 = `
ALTER TABLE beatmap_identity ADD COLUMN rejected INTEGER NOT NULL DEFAULT 0;
`

// ddlV6 是 schema v6 增量（只读查询索引加速）：补齐按 kind/fork 扫描 presence、
// 按 content_hash 查 identity_version、按 set_hash 查 beatmap 与非空版本链索引。
// 全部 IF NOT EXISTS，幂等无副作用。
const ddlV6 = `
CREATE INDEX IF NOT EXISTS idx_presence_kind_fork ON presence(kind, fork_id);
CREATE INDEX IF NOT EXISTS idx_identity_version_hash ON identity_version(content_hash);
CREATE INDEX IF NOT EXISTS idx_beatmap_set_superseded ON beatmap_set(superseded_by) WHERE superseded_by IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_beatmap_set_hash ON beatmap(set_hash);
`

// ddlV7 是 schema v7 增量（只读视图 100x 加速）：
//   - idx_presence_cover 覆盖索引让大实体类（beatmap_set/skin/score）的 presence
//     键扫描完全不碰 180+ MB 表页；idx_baseline_kind_id 加速单键冲突详情查询；
//   - beatmap_set_meta / presence_set_meta 由 SQLite 触发器自动同步维护，把
//     摘要/对账/等价类查询从每次扫描解析 235 MB JSON 降为 <2 MB 纯标量读取。
const ddlV7 = `
CREATE INDEX IF NOT EXISTS idx_presence_cover ON presence(kind, fork_id, content_key);
CREATE INDEX IF NOT EXISTS idx_baseline_kind_id ON baseline(kind, identity);

CREATE TABLE IF NOT EXISTS beatmap_set_meta(
  content_hash   TEXT PRIMARY KEY,
  artist         TEXT NOT NULL DEFAULT '',
  title          TEXT NOT NULL DEFAULT '',
  author         TEXT NOT NULL DEFAULT '',
  date_submitted TEXT NOT NULL DEFAULT '',
  date_ranked    TEXT NOT NULL DEFAULT '',
  md5_list       TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS presence_set_meta(
  fork_id        TEXT NOT NULL,
  content_key    TEXT NOT NULL,
  title          TEXT NOT NULL DEFAULT '',
  date_submitted TEXT NOT NULL DEFAULT '',
  date_ranked    TEXT NOT NULL DEFAULT '',
  PRIMARY KEY(fork_id, content_key)
);

INSERT OR REPLACE INTO beatmap_set_meta(content_hash, artist, title, author, date_submitted, date_ranked, md5_list)
SELECT s.content_hash,
       COALESCE(json_extract(s.payload, '$.Artist'), ''),
       COALESCE(json_extract(s.payload, '$.Title'), ''),
       COALESCE(json_extract(s.payload, '$.AuthorUsername'), ''),
       COALESCE(json_extract(s.payload, '$.DateSubmitted'), ''),
       COALESCE(json_extract(s.payload, '$.DateRanked'), ''),
       COALESCE((SELECT group_concat(json_extract(b.value, '$.MD5Hash'), ',')
                   FROM json_each(json_extract(s.payload, '$.Beatmaps')) b), '')
FROM beatmap_set s;

INSERT OR REPLACE INTO presence_set_meta(fork_id, content_key, title, date_submitted, date_ranked)
SELECT fork_id, content_key,
       COALESCE(json_extract(local_values, '$.Title'), ''),
       COALESCE(json_extract(local_values, '$.DateSubmitted'), ''),
       COALESCE(json_extract(local_values, '$.DateRanked'), '')
FROM presence WHERE kind = 'beatmap_set';

CREATE TRIGGER IF NOT EXISTS trg_beatmap_set_meta_ai AFTER INSERT ON beatmap_set BEGIN
  INSERT OR REPLACE INTO beatmap_set_meta(content_hash, artist, title, author, date_submitted, date_ranked, md5_list)
  VALUES (
    NEW.content_hash,
    COALESCE(json_extract(NEW.payload, '$.Artist'), ''),
    COALESCE(json_extract(NEW.payload, '$.Title'), ''),
    COALESCE(json_extract(NEW.payload, '$.AuthorUsername'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateRanked'), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.MD5Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), '')
  );
END;

CREATE TRIGGER IF NOT EXISTS trg_beatmap_set_meta_au AFTER UPDATE OF payload ON beatmap_set BEGIN
  INSERT OR REPLACE INTO beatmap_set_meta(content_hash, artist, title, author, date_submitted, date_ranked, md5_list)
  VALUES (
    NEW.content_hash,
    COALESCE(json_extract(NEW.payload, '$.Artist'), ''),
    COALESCE(json_extract(NEW.payload, '$.Title'), ''),
    COALESCE(json_extract(NEW.payload, '$.AuthorUsername'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateRanked'), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.MD5Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), '')
  );
END;

CREATE TRIGGER IF NOT EXISTS trg_beatmap_set_meta_ad AFTER DELETE ON beatmap_set BEGIN
  DELETE FROM beatmap_set_meta WHERE content_hash = OLD.content_hash;
END;

CREATE TRIGGER IF NOT EXISTS trg_presence_set_meta_ai AFTER INSERT ON presence WHEN NEW.kind = 'beatmap_set' BEGIN
  INSERT OR REPLACE INTO presence_set_meta(fork_id, content_key, title, date_submitted, date_ranked)
  VALUES (
    NEW.fork_id, NEW.content_key,
    COALESCE(json_extract(NEW.local_values, '$.Title'), ''),
    COALESCE(json_extract(NEW.local_values, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.local_values, '$.DateRanked'), '')
  );
END;

CREATE TRIGGER IF NOT EXISTS trg_presence_set_meta_au AFTER UPDATE OF local_values ON presence WHEN NEW.kind = 'beatmap_set' BEGIN
  INSERT OR REPLACE INTO presence_set_meta(fork_id, content_key, title, date_submitted, date_ranked)
  VALUES (
    NEW.fork_id, NEW.content_key,
    COALESCE(json_extract(NEW.local_values, '$.Title'), ''),
    COALESCE(json_extract(NEW.local_values, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.local_values, '$.DateRanked'), '')
  );
END;

CREATE TRIGGER IF NOT EXISTS trg_presence_set_meta_ad AFTER DELETE ON presence WHEN OLD.kind = 'beatmap_set' BEGIN
  DELETE FROM presence_set_meta WHERE fork_id = OLD.fork_id AND content_key = OLD.content_key;
END;
`

// ddlV8 是 schema v8 增量：beatmap_set_meta 加 hash_list（集内全部难度的
// 内容哈希，逗号分隔，与 md5_list 同构）。一轮同步的预演据此判定成绩能否
// 挂到目标端（§5.2-3 S7：目标缺谱面即跳过）——beatmap 表的 set_hash 是
// 首见归属，反查不出「谱面更新后难度未变」的新版本集，只能读集载荷。
// 触发器重建为八列版：v7 的 INSERT OR REPLACE 只列七列，会把新列重置为
// 默认值，故 DROP 旧触发器后以同名重建（迁移事务内恰好执行一次）。
const ddlV8 = `
ALTER TABLE beatmap_set_meta ADD COLUMN hash_list TEXT NOT NULL DEFAULT '';

UPDATE beatmap_set_meta SET hash_list = COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
              FROM json_each(json_extract((SELECT s.payload FROM beatmap_set s
                WHERE s.content_hash = beatmap_set_meta.content_hash), '$.Beatmaps')) b), '');

DROP TRIGGER IF EXISTS trg_beatmap_set_meta_ai;
DROP TRIGGER IF EXISTS trg_beatmap_set_meta_au;

CREATE TRIGGER trg_beatmap_set_meta_ai AFTER INSERT ON beatmap_set BEGIN
  INSERT OR REPLACE INTO beatmap_set_meta(content_hash, artist, title, author, date_submitted, date_ranked, md5_list, hash_list)
  VALUES (
    NEW.content_hash,
    COALESCE(json_extract(NEW.payload, '$.Artist'), ''),
    COALESCE(json_extract(NEW.payload, '$.Title'), ''),
    COALESCE(json_extract(NEW.payload, '$.AuthorUsername'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateRanked'), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.MD5Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), '')
  );
END;

CREATE TRIGGER trg_beatmap_set_meta_au AFTER UPDATE OF payload ON beatmap_set BEGIN
  INSERT OR REPLACE INTO beatmap_set_meta(content_hash, artist, title, author, date_submitted, date_ranked, md5_list, hash_list)
  VALUES (
    NEW.content_hash,
    COALESCE(json_extract(NEW.payload, '$.Artist'), ''),
    COALESCE(json_extract(NEW.payload, '$.Title'), ''),
    COALESCE(json_extract(NEW.payload, '$.AuthorUsername'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateRanked'), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.MD5Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), '')
  );
END;
`

// ddlV9 是 schema v9 增量：meta 表加「非隐藏难度清单」列 vis_hash_list。
// 成绩的谱面挂接判定以写入器的难度索引为准：writer_score.ensureBeatmapIndex
// 只收非隐藏难度。Hidden 是端本地字段（B7），预演必须用各端自己的非隐藏
// 难度清单，否则隐藏难度上锚着的成绩预演 create、执行期恒 skip，永不
// 收敛。canonical 侧同列：本轮投放的集按 canonical 载荷写 Hidden，预演
// 对偶同口径；行缺 Hidden 键时按非隐藏计（与写入器缺列降级一致）。
// presence 侧不设「全部难度」列：全部口径没有消费端（YAGNI）。
const ddlV9 = `
ALTER TABLE beatmap_set_meta ADD COLUMN vis_hash_list TEXT NOT NULL DEFAULT '';
ALTER TABLE presence_set_meta ADD COLUMN vis_hash_list TEXT NOT NULL DEFAULT '';

UPDATE beatmap_set_meta SET vis_hash_list = COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
              FROM json_each(json_extract((SELECT s.payload FROM beatmap_set s
                WHERE s.content_hash = beatmap_set_meta.content_hash), '$.Beatmaps')) b
              WHERE COALESCE(json_extract(b.value, '$.Hidden'), 0) = 0), '');

UPDATE presence_set_meta SET
  vis_hash_list = COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
              FROM json_each(json_extract((SELECT p.local_values FROM presence p
                WHERE p.fork_id = presence_set_meta.fork_id AND p.content_key = presence_set_meta.content_key
                  AND p.kind = 'beatmap_set'), '$.Beatmaps')) b
              WHERE COALESCE(json_extract(b.value, '$.Hidden'), 0) = 0), '');

DROP TRIGGER IF EXISTS trg_beatmap_set_meta_ai;
DROP TRIGGER IF EXISTS trg_beatmap_set_meta_au;
DROP TRIGGER IF EXISTS trg_presence_set_meta_ai;
DROP TRIGGER IF EXISTS trg_presence_set_meta_au;

CREATE TRIGGER trg_beatmap_set_meta_ai AFTER INSERT ON beatmap_set BEGIN
  INSERT OR REPLACE INTO beatmap_set_meta(content_hash, artist, title, author, date_submitted, date_ranked, md5_list, hash_list, vis_hash_list)
  VALUES (
    NEW.content_hash,
    COALESCE(json_extract(NEW.payload, '$.Artist'), ''),
    COALESCE(json_extract(NEW.payload, '$.Title'), ''),
    COALESCE(json_extract(NEW.payload, '$.AuthorUsername'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateRanked'), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.MD5Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b
                WHERE COALESCE(json_extract(b.value, '$.Hidden'), 0) = 0), '')
  );
END;

CREATE TRIGGER trg_beatmap_set_meta_au AFTER UPDATE OF payload ON beatmap_set BEGIN
  INSERT OR REPLACE INTO beatmap_set_meta(content_hash, artist, title, author, date_submitted, date_ranked, md5_list, hash_list, vis_hash_list)
  VALUES (
    NEW.content_hash,
    COALESCE(json_extract(NEW.payload, '$.Artist'), ''),
    COALESCE(json_extract(NEW.payload, '$.Title'), ''),
    COALESCE(json_extract(NEW.payload, '$.AuthorUsername'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.payload, '$.DateRanked'), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.MD5Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
                FROM json_each(json_extract(NEW.payload, '$.Beatmaps')) b
                WHERE COALESCE(json_extract(b.value, '$.Hidden'), 0) = 0), '')
  );
END;

CREATE TRIGGER trg_presence_set_meta_ai AFTER INSERT ON presence WHEN NEW.kind = 'beatmap_set' BEGIN
  INSERT OR REPLACE INTO presence_set_meta(fork_id, content_key, title, date_submitted, date_ranked, vis_hash_list)
  VALUES (
    NEW.fork_id, NEW.content_key,
    COALESCE(json_extract(NEW.local_values, '$.Title'), ''),
    COALESCE(json_extract(NEW.local_values, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.local_values, '$.DateRanked'), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
                FROM json_each(json_extract(NEW.local_values, '$.Beatmaps')) b
                WHERE COALESCE(json_extract(b.value, '$.Hidden'), 0) = 0), '')
  );
END;

CREATE TRIGGER trg_presence_set_meta_au AFTER UPDATE OF local_values ON presence WHEN NEW.kind = 'beatmap_set' BEGIN
  INSERT OR REPLACE INTO presence_set_meta(fork_id, content_key, title, date_submitted, date_ranked, vis_hash_list)
  VALUES (
    NEW.fork_id, NEW.content_key,
    COALESCE(json_extract(NEW.local_values, '$.Title'), ''),
    COALESCE(json_extract(NEW.local_values, '$.DateSubmitted'), ''),
    COALESCE(json_extract(NEW.local_values, '$.DateRanked'), ''),
    COALESCE((SELECT group_concat(json_extract(b.value, '$.Hash'), ',')
                FROM json_each(json_extract(NEW.local_values, '$.Beatmaps')) b
                WHERE COALESCE(json_extract(b.value, '$.Hidden'), 0) = 0), '')
  );
END;
`

var migrations = []string{ddlV2, ddlV3, ddlV4, ddlV5, ddlV6, ddlV7, ddlV8, ddlV9}
