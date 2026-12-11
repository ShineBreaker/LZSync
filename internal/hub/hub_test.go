package hub

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 固定基准时间：避免本地时钟与单调钟差异影响断言。
var t0 = time.UnixMilli(1770000000000)

func openMem(t *testing.T) *Store {
	t.Helper()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatalf("打开内存库: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func applySnap(t *testing.T, s *Store, snap Snapshot) ApplyResult {
	t.Helper()
	res, err := s.ApplySnapshot(context.Background(), snap)
	if err != nil {
		t.Fatalf("ApplySnapshot(fork=%s): %v", snap.ForkID, err)
	}
	return res
}

func TestBulkSnapshotNewVersions(t *testing.T) {
	store := openMem(t)
	var sets []BeatmapSet
	for i := 1; i <= 128; i++ {
		sets = append(sets, mkSet(fmt.Sprint(i), int64(i), "Artist", "Title", "Mapper", "Hard"))
	}
	snap := Snapshot{ForkID: "a", BeatmapSets: sets, CollectedAt: t0}
	applySnap(t, store, snap)
	// Two new versions share the first set's identity. The old version can
	// reappear in the same scan without becoming the tail again.
	old := sets[0]
	snap.BeatmapSets = append([]BeatmapSet{
		mkSet("v2", 1, "Artist", "Title", "Mapper", "Hard"),
		old,
		mkSet("v3", 1, "Artist", "Title", "Mapper", "Hard"),
	}, sets[1:]...)
	result := applySnap(t, store, snap)
	if result.VersionLinksCreated != 2 || result.EntitiesWritten[KindBeatmapSet] != 2 || result.EntitiesWritten[KindBeatmap] != 2 {
		t.Fatalf("unexpected import: %+v", result)
	}
	tail, err := resolveChainTail(context.Background(), store.db, old.Hash)
	if err != nil || tail != "v3" {
		t.Fatalf("tail = %q, err = %v", tail, err)
	}
}

func mkCollection(name, guid string, hashes ...string) Collection {
	return Collection{ID: guid, Name: name, BeatmapMD5Hashes: hashes, LastModified: t0}
}

func mkSet(hash string, online int64, artist, title, author string, diffs ...string) BeatmapSet {
	bs := BeatmapSet{
		ID: "guid-" + hash, Hash: hash, OnlineID: online, StatusInt: 1,
		DateAdded: t0, Artist: artist, Title: title, AuthorUsername: author,
	}
	for i, d := range diffs {
		bs.Beatmaps = append(bs.Beatmaps, Beatmap{
			ID:               "guid-" + hash + "-" + d,
			Hash:             hash + "-d" + string(rune('0'+i)),
			MD5Hash:          "md5-" + hash + "-" + d,
			DifficultyName:   d,
			RulesetShortName: "osu",
		})
	}
	return bs
}

// queryNullString 直查表断言版本链状态（白盒）。
func queryNullString(t *testing.T, s *Store, query string, args ...any) sql.NullString {
	t.Helper()
	var v sql.NullString
	if err := s.DB().QueryRow(query, args...).Scan(&v); err != nil {
		t.Fatalf("查询 %q: %v", query, err)
	}
	return v
}

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatalf("计数 %q: %v", query, err)
	}
	return n
}

// --- 迁移与打开 ---

func TestOpenMigrateMemoryAndFile(t *testing.T) {
	s := openMem(t)
	if v, err := s.SchemaVersion(); err != nil || v != SchemaVersion {
		t.Fatalf("内存库 schema 版本 = (%d,%v)，期望 (%d,nil)", v, err, SchemaVersion)
	}

	path := filepath.Join(t.TempDir(), "hub.db")
	fs, err := Open(path)
	if err != nil {
		t.Fatalf("打开文件库: %v", err)
	}
	applySnap(t, fs, Snapshot{
		ForkID: "A", CollectedAt: t0,
		Collections: []Collection{mkCollection("Fav", "g1", "m1")},
	})
	if err := fs.Close(); err != nil {
		t.Fatalf("关闭: %v", err)
	}

	// 重开：迁移幂等、数据存活。
	fs2, err := Open(path)
	if err != nil {
		t.Fatalf("重开文件库: %v", err)
	}
	defer fs2.Close()
	if v, err := fs2.SchemaVersion(); err != nil || v != SchemaVersion {
		t.Fatalf("重开后 schema 版本 = (%d,%v)", v, err)
	}
	if _, _, ok, err := fs2.LoadCollection(context.Background(), "Fav"); err != nil || !ok {
		t.Fatalf("重开后读收藏 = (%v,%v)", ok, err)
	}
}

// --- 收集 upsert 往返 ---

func TestApplySnapshotRoundtrip(t *testing.T) {
	s := openMem(t)
	snap := Snapshot{
		ForkID: "A", CollectedAt: t0,
		Collections: []Collection{mkCollection("Fav", "g-c1", "m1", "m2")},
		BeatmapSets: []BeatmapSet{mkSet("h1", 1, "AR", "TI", "AU", "Easy", "Hard")},
		Skips:       []SkipStat{{Reason: "投影测试跳过", Count: 2}},
	}
	res := applySnap(t, s, snap)

	if got := res.EntitiesWritten[KindCollection]; got != 1 {
		t.Errorf("EntitiesWritten[collection] = %d，期望 1", got)
	}
	if got := res.EntitiesWritten[KindBeatmapSet]; got != 1 {
		t.Errorf("EntitiesWritten[beatmap_set] = %d，期望 1", got)
	}
	if got := res.EntitiesWritten[KindBeatmap]; got != 2 {
		t.Errorf("EntitiesWritten[beatmap] = %d，期望 2", got)
	}

	c, origin, ok, err := s.LoadCollection(context.Background(), "Fav")
	if err != nil || !ok {
		t.Fatalf("LoadCollection = (%v,%v)", ok, err)
	}
	if c.Name != "Fav" || c.ID != "g-c1" || len(c.BeatmapMD5Hashes) != 2 ||
		!c.LastModified.Equal(t0) || c.BeatmapMD5Hashes[0] != "m1" || c.BeatmapMD5Hashes[1] != "m2" {
		t.Errorf("收藏往返不一致: %+v", c)
	}
	if origin != (Origin{GUID: "g-c1", Fork: "A"}) {
		t.Errorf("收藏 Origin = %+v", origin)
	}

	sets, err := s.CurrentBeatmapSets(context.Background())
	if err != nil {
		t.Fatalf("CurrentBeatmapSets: %v", err)
	}
	if len(sets) != 1 || sets[0].Set.Hash != "h1" || len(sets[0].Set.Beatmaps) != 2 ||
		sets[0].Origin != (Origin{GUID: "guid-h1", Fork: "A"}) {
		t.Errorf("谱面集往返不一致: %+v", sets)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM beatmap WHERE set_hash='h1'`); n != 2 {
		t.Errorf("难度行数 = %d，期望 2", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM presence WHERE fork_id='A'`); n != 2 {
		t.Errorf("presence 行数 = %d，期望 2（收藏+谱面集）", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM collect_log WHERE fork_id='A'`); n != 1 {
		t.Errorf("collect_log 行数 = %d，期望 1", n)
	}
}

// --- §0-B2：canonical 首见即定，后到端取值留在其 presence ---

func TestB2FirstSeenCanonicalStable(t *testing.T) {
	s := openMem(t)
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0,
		Collections: []Collection{mkCollection("Fav", "g-A", "m1")},
		BeatmapSets: []BeatmapSet{mkSet("h1", 7, "AR", "TI", "AU", "Easy")},
	})
	// 同内容键从 fork B 再次收集（B 侧 Guid 与取值均不同）。
	applySnap(t, s, Snapshot{
		ForkID: "B", CollectedAt: t0.Add(time.Hour),
		Collections: []Collection{mkCollection("Fav", "g-B", "m2")},
		BeatmapSets: []BeatmapSet{mkSet("h1", 7, "AR", "TI-B", "AU", "Easy")},
	})

	// canonical 载荷与 origin_guid/origin_fork 首见即定（A 的值不动）。
	c, oc, _, _ := s.LoadCollection(context.Background(), "Fav")
	if oc != (Origin{GUID: "g-A", Fork: "A"}) {
		t.Errorf("收藏 Origin = %+v，期望 {g-A A}（§0-B2 首见即定）", oc)
	}
	if len(c.BeatmapMD5Hashes) != 1 || c.BeatmapMD5Hashes[0] != "m1" {
		t.Errorf("收藏 canonical 载荷 = %+v，期望 A 的 [m1]", c.BeatmapMD5Hashes)
	}
	sets, err := s.CurrentBeatmapSets(context.Background())
	if err != nil || len(sets) != 1 {
		t.Fatalf("CurrentBeatmapSets = (%d,%v)", len(sets), err)
	}
	if sets[0].Origin != (Origin{GUID: "guid-h1", Fork: "A"}) {
		t.Errorf("谱面集 Origin = %+v，期望 {guid-h1 A}", sets[0].Origin)
	}
	if sets[0].Set.Title != "TI" {
		t.Errorf("谱面集 canonical Title = %q，期望 A 的 TI", sets[0].Set.Title)
	}
	// B 的取值留在 B 自己的 presence.local_values。
	var lv string
	if err := s.DB().QueryRow(
		`SELECT local_values FROM presence WHERE fork_id='B' AND kind='collection' AND content_key='Fav'`).Scan(&lv); err != nil {
		t.Fatalf("读 B presence: %v", err)
	}
	if !strings.Contains(lv, "g-B") || !strings.Contains(lv, "m2") {
		t.Errorf("B presence.local_values = %q，期望含 g-B/m2", lv)
	}
	if err := s.DB().QueryRow(
		`SELECT local_values FROM presence WHERE fork_id='B' AND kind='beatmap_set' AND content_key='h1'`).Scan(&lv); err != nil {
		t.Fatalf("读 B presence(beatmap_set): %v", err)
	}
	if !strings.Contains(lv, "TI-B") {
		t.Errorf("B presence.local_values(set) = %q，期望含 TI-B", lv)
	}
}

// --- HB1：版本链（强键自动建链、链尾即当前版本、幂等）---

func TestHB1StrongKeyVersionChain(t *testing.T) {
	s := openMem(t)
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0,
		BeatmapSets: []BeatmapSet{mkSet("hv1", 100, "AR", "TI", "AU", "Easy")},
	})
	res := applySnap(t, s, Snapshot{
		ForkID: "B", CollectedAt: t0.Add(time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv2", 100, "AR", "TI", "AU", "Easy", "Hard")},
	})

	if res.VersionLinksCreated != 1 {
		t.Errorf("VersionLinksCreated = %d，期望 1", res.VersionLinksCreated)
	}
	got := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash='hv1'`)
	if !got.Valid || got.String != "hv2" {
		t.Errorf("hv1.superseded_by = %+v，期望 hv2", got)
	}
	tail := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash='hv2'`)
	if tail.Valid {
		t.Errorf("hv2.superseded_by = %q，期望 NULL（链尾）", tail.String)
	}

	sets, err := s.CurrentBeatmapSets(context.Background())
	if err != nil || len(sets) != 1 || sets[0].Set.Hash != "hv2" {
		t.Fatalf("当前版本集合 = (%d,%v)，期望仅 hv2", len(sets), err)
	}

	// 幂等：重跑 B 快照不再新增链。
	res2 := applySnap(t, s, Snapshot{
		ForkID: "B", CollectedAt: t0.Add(2 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv2", 100, "AR", "TI", "AU", "Easy", "Hard")},
	})
	if res2.VersionLinksCreated != 0 {
		t.Errorf("重跑后 VersionLinksCreated = %d，期望 0", res2.VersionLinksCreated)
	}

	// 三连链：v3 到场 → v2 也被取代。
	applySnap(t, s, Snapshot{
		ForkID: "C", CollectedAt: t0.Add(3 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv3", 100, "AR", "TI", "AU", "Extra")},
	})
	if got := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash='hv2'`); !got.Valid || got.String != "hv3" {
		t.Errorf("hv2.superseded_by = %+v，期望 hv3", got)
	}
	if got := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash='hv1'`); !got.Valid || got.String != "hv2" {
		t.Errorf("hv1.superseded_by = %+v，期望仍 hv2（历史行不动）", got)
	}
}

// TestSetDecisionChainTail B6：判定层每轮推进后链尾拨到决定版本——当前
// 版本由判定给出，不再由收集先后决定（收集序下 hv3 是链尾，判定决定
// hv2 时链尾应回拨 hv2 且其余版本统一链向它）。
func TestSetDecisionChainTail(t *testing.T) {
	s := openMem(t)
	applySnap(t, s, Snapshot{ForkID: "A", CollectedAt: t0,
		BeatmapSets: []BeatmapSet{mkSet("hv1", 100, "AR", "TI", "AU", "Easy")}})
	applySnap(t, s, Snapshot{ForkID: "B", CollectedAt: t0.Add(time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv2", 100, "AR", "TI", "AU", "Easy", "Hard")}})
	applySnap(t, s, Snapshot{ForkID: "C", CollectedAt: t0.Add(2 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv3", 100, "AR", "TI", "AU", "Extra")}})

	if err := s.SetDecisionChainTail(context.Background(), "online:100", "hv2"); err != nil {
		t.Fatalf("SetDecisionChainTail: %v", err)
	}
	if tail := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash='hv2'`); tail.Valid {
		t.Errorf("hv2.superseded_by = %q，期望 NULL（决定链尾）", tail.String)
	}
	for _, h := range []string{"hv1", "hv3"} {
		if got := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash='`+h+`'`); !got.Valid || got.String != "hv2" {
			t.Errorf("%s.superseded_by = %+v，期望 hv2（统一收敛）", h, got)
		}
	}
	sets, err := s.CurrentBeatmapSets(context.Background())
	if err != nil || len(sets) != 1 || sets[0].Set.Hash != "hv2" {
		t.Fatalf("当前版本集合 = (%d,%v)，期望仅 hv2（判定决定）", len(sets), err)
	}
	// 空键/空版本安全返回。
	if err := s.SetDecisionChainTail(context.Background(), "", "hv2"); err != nil {
		t.Errorf("空身份键应安全返回: %v", err)
	}
}

// --- HB1：旧版本回扫不成环（环会让整条链退出当前版本集合）---

func TestHB1RescanOldVersionKeepsChain(t *testing.T) {
	s := openMem(t)
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0,
		BeatmapSets: []BeatmapSet{mkSet("hv1", 100, "AR", "TI", "AU", "Easy")},
	})
	applySnap(t, s, Snapshot{
		ForkID: "B", CollectedAt: t0.Add(time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv2", 100, "AR", "TI", "AU", "Easy", "Hard")},
	})
	// A 端仍持旧版，下一轮收集把 hv1 再送进来。
	res := applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(2 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv1", 100, "AR", "TI", "AU", "Easy")},
	})
	if res.VersionLinksCreated != 0 {
		t.Errorf("旧版回扫 VersionLinksCreated = %d，期望 0", res.VersionLinksCreated)
	}
	if got := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash='hv1'`); !got.Valid || got.String != "hv2" {
		t.Errorf("hv1.superseded_by = %+v，期望 hv2（链向不变）", got)
	}
	if got := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash='hv2'`); got.Valid {
		t.Errorf("hv2.superseded_by = %q，期望 NULL（链尾仍在 hv2，不成环）", got.String)
	}
	sets, err := s.CurrentBeatmapSets(context.Background())
	if err != nil || len(sets) != 1 || sets[0].Set.Hash != "hv2" {
		t.Fatalf("当前版本集合 = (%d,%v)，期望仅 hv2", len(sets), err)
	}
}

// --- HB1：弱键不自动建链（需用户确认），确认后才建 ---

func TestHB1WeakKeyNeedsConfirmation(t *testing.T) {
	s := openMem(t)
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0,
		BeatmapSets: []BeatmapSet{mkSet("hw1", -1, "ar", "ti", "au", "Easy")},
	})
	res := applySnap(t, s, Snapshot{
		ForkID: "B", CollectedAt: t0.Add(time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hw2", -1, "ar", "ti", "au", "Easy")},
	})

	if res.VersionLinksCreated != 0 {
		t.Errorf("弱键 VersionLinksCreated = %d，期望 0（疑似配对不建链）", res.VersionLinksCreated)
	}
	for _, h := range []string{"hw1", "hw2"} {
		if got := queryNullString(t, s, `SELECT superseded_by FROM beatmap_set WHERE content_hash=?`, h); got.Valid {
			t.Errorf("%s.superseded_by = %q，期望 NULL", h, got.String)
		}
	}
	// 身份缓存已记录弱键证据。
	var evidence string
	if err := s.DB().QueryRow(
		`SELECT evidence FROM beatmap_identity WHERE identity_key='meta:ar|ti|au'`).Scan(&evidence); err != nil || evidence != EvidenceWeak {
		t.Fatalf("弱键证据 = (%q,%v)，期望 weak", evidence, err)
	}
	if n := countRows(t, s,
		`SELECT COUNT(*) FROM identity_version WHERE identity_key='meta:ar|ti|au'`); n != 2 {
		t.Errorf("identity_version 行数 = %d，期望 2", n)
	}

	// 用户确认后，下一版本到场即建链（两链尾均指向新版本）。
	if _, err := s.DB().Exec(
		`UPDATE beatmap_identity SET user_confirmed=1 WHERE identity_key='meta:ar|ti|au'`); err != nil {
		t.Fatalf("确认身份键: %v", err)
	}
	res2 := applySnap(t, s, Snapshot{
		ForkID: "C", CollectedAt: t0.Add(2 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hw3", -1, "ar", "ti", "au", "Easy")},
	})
	if res2.VersionLinksCreated != 2 {
		t.Errorf("确认后 VersionLinksCreated = %d，期望 2", res2.VersionLinksCreated)
	}
}

// --- HB2：tombstone 生成 / 清除 / 版本链取代不算删除 ---

func TestHB2TombstoneLifecycle(t *testing.T) {
	s := openMem(t)
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0,
		Collections: []Collection{mkCollection("C1", "g1", "m1"), mkCollection("C2", "g2", "m2")},
	})
	// C2 消失 → tombstone。
	res := applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(time.Hour),
		Collections: []Collection{mkCollection("C1", "g1", "m1")},
	})
	if res.TombstonesAdded != 1 || res.TombstonesCleared != 0 {
		t.Fatalf("差集结果 = (+%d,-%d)，期望 (+1,-0)", res.TombstonesAdded, res.TombstonesCleared)
	}
	if n := countRows(t, s,
		`SELECT COUNT(*) FROM tombstone WHERE fork_id='A' AND kind='collection'`); n != 1 {
		t.Fatalf("tombstone 行数 = %d，期望 1", n)
	}
	var at int64
	if err := s.DB().QueryRow(
		`SELECT deleted_at FROM tombstone WHERE fork_id='A' AND content_key='C2'`).Scan(&at); err != nil || at != t0.Add(time.Hour).UnixMilli() {
		t.Fatalf("deleted_at = (%d,%v)", at, err)
	}

	// C2 重现 → 自动清除。
	res = applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(2 * time.Hour),
		Collections: []Collection{mkCollection("C1", "g1", "m1"), mkCollection("C2", "g2", "m2")},
	})
	if res.TombstonesAdded != 0 || res.TombstonesCleared != 1 {
		t.Fatalf("重现结果 = (+%d,-%d)，期望 (+0,-1)", res.TombstonesAdded, res.TombstonesCleared)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM tombstone WHERE fork_id='A'`); n != 0 {
		t.Fatalf("重现后 tombstone 行数 = %d，期望 0", n)
	}

	// 版本更新取代的消失不算删除：v1 在场 → 只收 v2（同强键）。
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(3 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv1", 100, "AR", "TI", "AU", "Easy")},
	})
	res = applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(4 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hv2", 100, "AR", "TI", "AU", "Easy")},
	})
	if res.TombstonesAdded != 0 {
		t.Errorf("版本取代后 TombstonesAdded = %d，期望 0（被链取代不算删除）", res.TombstonesAdded)
	}
	if n := countRows(t, s,
		`SELECT COUNT(*) FROM tombstone WHERE fork_id='A' AND content_key='hv1'`); n != 0 {
		t.Errorf("hv1 tombstone 行数 = %d，期望 0", n)
	}

	// 对照：无链取代的普通谱面消失 → 生成 tombstone。
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(5 * time.Hour),
		BeatmapSets: []BeatmapSet{
			mkSet("hx1", 900, "AR2", "TI2", "AU2", "Easy"),
			mkSet("hx2", 901, "AR3", "TI3", "AU3", "Easy"),
		},
	})
	res = applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(6 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hx1", 900, "AR2", "TI2", "AU2", "Easy")},
	})
	if res.TombstonesAdded != 1 {
		t.Errorf("普通消失 TombstonesAdded = %d，期望 1", res.TombstonesAdded)
	}
}

// --- 收集事务原子性：中途失败整体不生效 ---

func TestApplySnapshotFailureLeavesNoTrace(t *testing.T) {
	s := openMem(t)
	// 先建立一次成功基线（含可差集的 presence）。
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0,
		Collections: []Collection{mkCollection("C1", "g1", "m1")},
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 预取消：事务首条写入即失败
	_, err := s.ApplySnapshot(ctx, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(time.Hour),
		Collections: []Collection{mkCollection("C2", "g2", "m2")},
	})
	if err == nil {
		t.Fatal("已取消 ctx 下 ApplySnapshot 应失败")
	}
	// 失败的收集不得产生任何痕迹：无新实体、无新 presence、无 tombstone、无审计行。
	if _, _, ok, e := s.LoadCollection(context.Background(), "C2"); e != nil || ok {
		t.Errorf("失败后 C2 实体 = (%v,%v)，期望不存在", ok, e)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM presence WHERE fork_id='A' AND content_key='C2'`); n != 0 {
		t.Errorf("失败后 C2 presence = %d，期望 0", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM tombstone WHERE fork_id='A'`); n != 0 {
		t.Errorf("失败后 tombstone = %d，期望 0（部分失败不生成，HB2 前置条件）", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM collect_log`); n != 1 {
		t.Errorf("collect_log = %d，期望仍为 1（只有基线那次）", n)
	}
}

// --- 对账四分类 + 恢复组 + 历史版本不进差集 ---

func TestReconcileFourCategories(t *testing.T) {
	s := openMem(t)
	ctx := context.Background()

	// fork A：普通集 S1、旧版 V1、收藏 C1/C2。
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0,
		Collections: []Collection{mkCollection("Fav", "g1", "m1", "m2"), mkCollection("Tmp", "g2", "m3")},
		BeatmapSets: []BeatmapSet{
			mkSet("h1", 1, "AR", "T1", "AU", "Easy"),
			mkSet("hv1", 100, "AR2", "T2", "AU2", "Easy"),
		},
	})
	// A 更新：V2 取代 V1；用户删掉收藏 Tmp。
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(time.Hour),
		Collections: []Collection{mkCollection("Fav", "g1", "m1", "m2")},
		BeatmapSets: []BeatmapSet{
			mkSet("h1", 1, "AR", "T1", "AU", "Easy"),
			mkSet("hv2", 100, "AR2", "T2", "AU2", "Easy", "Hard"),
		},
	})

	// hub vs A：Tmp → 恢复组；其余一致不产出（A 自己已升级到 hv2，其
	// presence 无 hv1，无版本更新项——版本更新是「目标仍持旧版」的场景）。
	items, err := s.ReconcileAgainst(ctx, "A", []EntityKind{KindCollection, KindBeatmapSet})
	if err != nil {
		t.Fatalf("ReconcileAgainst(A): %v", err)
	}
	want := map[string]ReconcileItem{}
	for _, it := range items {
		key := string(it.Kind) + "/" + it.ContentKey
		if _, dup := want[key]; dup {
			t.Fatalf("重复结果项 %s", key)
		}
		want[key] = it
	}
	if len(items) != 1 {
		t.Fatalf("结果项数 = %d（%v），期望 1", len(items), items)
	}
	tmp := want["collection/Tmp"]
	if !tmp.Restorable || tmp.DeletedAt != t0.Add(time.Hour).UnixMilli() {
		t.Errorf("Tmp 对账项 = %+v，期望恢复组（默认排除）", tmp)
	}

	// fork B：仍持旧版 hv1、S2、同键不同指纹的 C1、弱键 W1。
	applySnap(t, s, Snapshot{
		ForkID: "B", CollectedAt: t0.Add(2 * time.Hour),
		Collections: []Collection{mkCollection("Fav", "g9", "m1", "m9")},
		BeatmapSets: []BeatmapSet{
			mkSet("hv1", 100, "AR2", "T2", "AU2", "Easy"),
			mkSet("h2", 2, "AR", "T1", "AU", "Normal"),
			mkSet("hw1", -1, "wa", "wt", "wau", "Easy"),
		},
	})
	// fork C：与 W1 同元数据的 W2（弱键疑似配对）。
	applySnap(t, s, Snapshot{
		ForkID: "C", CollectedAt: t0.Add(3 * time.Hour),
		BeatmapSets: []BeatmapSet{mkSet("hw2", -1, "wa", "wt", "wau", "Easy")},
	})
	// fork A 第三次收集：Fav 的 canonical 回到 A 侧值——冲突 = canonical
	// （最近一次收集确立，§4.4）vs 目标 presence，B 侧仍是旧指纹。
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(4 * time.Hour),
		Collections: []Collection{mkCollection("Fav", "g1", "m1", "m2")},
		BeatmapSets: []BeatmapSet{
			mkSet("h1", 1, "AR", "T1", "AU", "Easy"),
			mkSet("hv2", 100, "AR2", "T2", "AU2", "Easy", "Hard"),
		},
	})

	items, err = s.ReconcileAgainst(ctx, "B", []EntityKind{KindCollection, KindBeatmapSet})
	if err != nil {
		t.Fatalf("ReconcileAgainst(B): %v", err)
	}
	gotCats := map[string]ReconcileItem{}
	for _, it := range items {
		gotCats[string(it.Kind)+"/"+it.ContentKey] = it
	}

	// create：h1 与 hv2（链尾）——历史版本 hv1 不得以 create 出现（HB1
	// 投放差集只取链尾），它以版本更新分类呈现。
	if it, ok := gotCats["beatmap_set/h1"]; !ok || it.Category != ReconcileCreate || it.Restorable {
		t.Errorf("h1 项 = (%v,%+v)，期望 create 且非恢复组", ok, it)
	}
	if _, bad := gotCats["beatmap_set/hv2"]; bad {
		t.Errorf("hv2 已由 hv1 的版本更新项承载（CurrentKey=hv2），不得再单独 create")
	}
	// B 仍持旧版 hv1 → 版本更新（强键，hub 当前 = 链尾 hv2）。
	if it, ok := gotCats["beatmap_set/hv1"]; !ok || it.Category != ReconcileVersionUpdate ||
		it.CurrentKey != "hv2" || it.IdentityKey != "online:100" || it.Evidence != EvidenceStrong {
		t.Errorf("hv1 项 = (%v,%+v)，期望强键版本更新", ok, it)
	}
	// 冲突：Fav 同键不同 MD5 指纹。
	cf, ok := gotCats["collection/Fav"]
	if !ok || cf.Category != ReconcileConflict || len(cf.ConflictFields) != 1 ||
		cf.ConflictFields[0].Field != "BeatmapMD5Hashes" {
		t.Fatalf("Fav 项 = (%v,%+v)，期望单字段冲突", ok, cf)
	}
	if cf.ConflictFields[0].HubValue != "m1,m2" || cf.ConflictFields[0].ForkValue != "m1,m9" {
		t.Errorf("冲突字段值 = %+v", cf.ConflictFields[0])
	}
	// 弱键版本更新：目标 W1 ↔ hub W2，需用户确认。
	wk, ok := gotCats["beatmap_set/hw1"]
	if !ok || wk.Category != ReconcileVersionUpdate || wk.CurrentKey != "hw2" ||
		wk.IdentityKey != "meta:wa|wt|wau" || wk.Evidence != EvidenceWeak {
		t.Fatalf("hw1 项 = (%v,%+v)，期望弱键版本更新", ok, wk)
	}
	if _, bad := gotCats["beatmap_set/hw2"]; bad {
		t.Errorf("弱键配对中 hw2 不得再单独列为 create（去重）")
	}
	// Tmp 对 B 是普通 create（tombstone 是 per-fork 的，A 的删除不影响 B）。
	if it, ok := gotCats["collection/Tmp"]; !ok || it.Category != ReconcileCreate || it.Restorable {
		t.Errorf("Tmp→B 项 = (%v,%+v)，期望 create 且非恢复组（per-fork 生效）", ok, it)
	}
	// B 独有的 h2 不产出（hub→fork 方向无 target-only：hub 已含全部收集过的键）。
	if _, bad := gotCats["beatmap_set/h2"]; bad {
		t.Errorf("h2 在 hub→fork 方向不应产出")
	}

	// Tombstones 数据面：恢复组完整清单（diff 层数据源）。
	tombs, err := s.Tombstones(ctx, "A")
	if err != nil {
		t.Fatalf("Tombstones(A): %v", err)
	}
	if len(tombs[KindCollection]) != 1 {
		t.Errorf("A 的收藏 tombstone = %d 项，期望 1（Tmp）", len(tombs[KindCollection]))
	}
	if len(tombs[KindBeatmapSet]) != 0 {
		t.Errorf("A 的谱面集 tombstone = %d 项，期望 0（hv1 被版本链取代不算删除）", len(tombs[KindBeatmapSet]))
	}
}

// --- 幂等重跑：同快照第二次不再产生增量 ---

func TestApplySnapshotIdempotentRerun(t *testing.T) {
	s := openMem(t)
	snap := Snapshot{
		ForkID: "A", CollectedAt: t0,
		Collections: []Collection{mkCollection("C1", "g1", "m1")},
		BeatmapSets: []BeatmapSet{mkSet("h1", 1, "AR", "TI", "AU", "Easy")},
	}
	applySnap(t, s, snap)
	res := applySnap(t, s, snap)

	if res.TombstonesAdded != 0 || res.TombstonesCleared != 0 || res.VersionLinksCreated != 0 {
		t.Errorf("重跑增量 = (+%d,-%d,链%d)，期望全 0",
			res.TombstonesAdded, res.TombstonesCleared, res.VersionLinksCreated)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM collection`); n != 1 {
		t.Errorf("collection 行数 = %d，期望 1", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM presence WHERE fork_id='A'`); n != 2 {
		t.Errorf("presence 行数 = %d，期望 2", n)
	}
}

// --- 快照参数校验 ---

func TestApplySnapshotRejectsEmptyFork(t *testing.T) {
	s := openMem(t)
	if _, err := s.ApplySnapshot(context.Background(), Snapshot{ForkID: "", CollectedAt: t0}); err == nil {
		t.Fatal("空 fork_id 应报错")
	}
}

// --- v2 版本化迁移：v1 旧库补齐、幂等、越界拒绝 ---

// buildV1DB 手工构造一个 v1 时代的库文件（v1 DDL + meta=1 + 一行既有数据），
// 模拟 schema v2 发布前落盘的合法中间态。
func buildV1DB(t *testing.T, path string) {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("开 v1 库: %v", err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("建 v1 表: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO meta(key,value) VALUES('schema_version',?)`, "1"); err != nil {
		t.Fatalf("写 v1 版本号: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO collection(content_key, payload, origin_guid, origin_fork, first_seen, updated_at)
VALUES(?,?,?,?,?,?)`, "Fav", `{"Name":"Fav"}`, "g1", "A", 111, 222); err != nil {
		t.Fatalf("插 v1 收藏行: %v", err)
	}
}

func TestMigrateV1ToV2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	buildV1DB(t, path)

	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开 v1 库触发迁移: %v", err)
	}
	defer s.Close()
	if v, err := s.SchemaVersion(); err != nil || v != SchemaVersion {
		t.Fatalf("迁移后 schema 版本 = (%d,%v)，期望 (%d,nil)", v, err, SchemaVersion)
	}
	// v1 数据存活。
	if _, _, ok, err := s.LoadCollection(context.Background(), "Fav"); err != nil || !ok {
		t.Fatalf("迁移后收藏 = (%v,%v)，期望存在", ok, err)
	}
	// v2 新表就位：skin/score 可写可读（参数绑定直插验证）。
	if _, err := s.DB().Exec(
		`INSERT INTO skin(content_hash,payload,origin_guid,origin_fork,first_seen,updated_at)
VALUES(?,?,?,?,?,?)`, "sk1", "{}", "g", "A", 0, 0); err != nil {
		t.Fatalf("迁移后写 skin: %v", err)
	}
	if _, err := s.DB().Exec(
		`INSERT INTO score(beatmap_hash,content_hash,payload,origin_guid,origin_fork,first_seen,updated_at)
VALUES(?,?,?,?,?,?,?)`, "bh1", "sc1", "{}", "g", "A", 0, 0); err != nil {
		t.Fatalf("迁移后写 score: %v", err)
	}
	if n := countRows(t, s,
		`SELECT COUNT(*) FROM score WHERE beatmap_hash=? AND content_hash=?`, "bh1", "sc1"); n != 1 {
		t.Errorf("score 组合键行数 = %d，期望 1", n)
	}

	// 幂等：重开不再迁移、数据全部存活。
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("重开已迁移库: %v", err)
	}
	defer s2.Close()
	if v, err := s2.SchemaVersion(); err != nil || v != SchemaVersion {
		t.Fatalf("重开后 schema 版本 = (%d,%v)", v, err)
	}
	if n := countRows(t, s2, `SELECT COUNT(*) FROM collection`); n != 1 {
		t.Errorf("重开后 collection 行数 = %d，期望 1", n)
	}
	if n := countRows(t, s2, `SELECT COUNT(*) FROM skin`); n != 1 {
		t.Errorf("重开后 skin 行数 = %d，期望 1", n)
	}
}

func TestMigrateRejectsFutureVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	ctx := context.Background()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("开库: %v", err)
	}
	if _, err := db.ExecContext(ctx, ddl); err != nil {
		t.Fatalf("建 v1 表: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO meta(key,value) VALUES('schema_version',?)`, "99"); err != nil {
		t.Fatalf("写版本号: %v", err)
	}
	db.Close()
	if _, err := Open(path); err == nil {
		t.Fatal("高于本程序支持的 schema 版本应拒绝打开")
	}
}

// --- v2：skin/score upsert 往返、HB3、幂等 ---

func mkSkin(hash, name, creator, guid string, files ...NamedFile) Skin {
	return Skin{
		ID: guid, Hash: hash, Name: name, Creator: creator,
		InstantiationInfo: "osu.Game.Skinning.DefaultLegacySkin, osu.Game",
		Files:             files,
	}
}

func mkScore(bh, hash, guid string) Score {
	legacy := int64(987654)
	pp := 321.5
	return Score{
		ID: guid, BeatmapHash: bh, Hash: hash,
		RulesetShortName: "osu", ClientVersion: "2026.1005.0",
		TotalScore:            1_000_000,
		TotalScoreWithoutMods: 900_000,
		TotalScoreVersion:     30000019,
		LegacyTotalScore:      &legacy,
		MaxCombo:              1234,
		Accuracy:              0.9876,
		Date:                  t0,
		PP:                    &pp,
		OnlineID:              -1,
		LegacyOnlineID:        424242,
		User:                  RealmUser{OnlineID: 1, Username: "player", CountryString: "CN"},
		ModsJson:              `[{"acronym":"HD"}]`,
		StatisticsJson:        `{"300":1}`,
		MaximumStatisticsJson: `{"300":1}`,
		Pauses:                []int32{1000, 5000},
		RankInt:               2,
		Combo:                 700,
		Files:                 []NamedFile{{Hash: "replay-hash", Filename: "replay.osr"}},
	}
}

func TestApplySnapshotSkinScoreRoundtrip(t *testing.T) {
	s := openMem(t)
	snap := Snapshot{
		ForkID: "A", CollectedAt: t0,
		Skins:  []Skin{mkSkin("sk1", "MySkin", "maker", "g-sk1", NamedFile{Hash: "fh1", Filename: "skin.ini"})},
		Scores: []Score{mkScore("bh1", "sc1", "g-sc1")},
	}
	res := applySnap(t, s, snap)
	if got := res.EntitiesWritten[KindSkin]; got != 1 {
		t.Errorf("EntitiesWritten[skin] = %d，期望 1", got)
	}
	if got := res.EntitiesWritten[KindScore]; got != 1 {
		t.Errorf("EntitiesWritten[score] = %d，期望 1", got)
	}

	sk, origin, ok, err := s.LoadSkin(context.Background(), "sk1")
	if err != nil || !ok {
		t.Fatalf("LoadSkin = (%v,%v)", ok, err)
	}
	if sk.ID != "g-sk1" || sk.Hash != "sk1" || sk.Name != "MySkin" || sk.Creator != "maker" ||
		sk.InstantiationInfo != "osu.Game.Skinning.DefaultLegacySkin, osu.Game" ||
		sk.Protected || sk.DeletePending || len(sk.Files) != 1 ||
		sk.Files[0] != (NamedFile{Hash: "fh1", Filename: "skin.ini"}) {
		t.Errorf("皮肤往返不一致: %+v", sk)
	}
	if origin != (Origin{GUID: "g-sk1", Fork: "A"}) {
		t.Errorf("皮肤 Origin = %+v", origin)
	}

	sc, origin, ok, err := s.LoadScore(context.Background(), "bh1", "sc1")
	if err != nil || !ok {
		t.Fatalf("LoadScore = (%v,%v)", ok, err)
	}
	if sc.ID != "g-sc1" || sc.BeatmapHash != "bh1" || sc.Hash != "sc1" ||
		sc.RulesetShortName != "osu" || sc.ClientVersion != "2026.1005.0" ||
		sc.TotalScore != 1_000_000 || sc.TotalScoreWithoutMods != 900_000 ||
		sc.TotalScoreVersion != 30000019 ||
		sc.LegacyTotalScore == nil || *sc.LegacyTotalScore != 987654 ||
		sc.MaxCombo != 1234 || sc.Accuracy != 0.9876 || !sc.Date.Equal(t0) ||
		sc.PP == nil || *sc.PP != 321.5 ||
		sc.OnlineID != -1 || sc.LegacyOnlineID != 424242 ||
		sc.User != (RealmUser{OnlineID: 1, Username: "player", CountryString: "CN"}) ||
		sc.ModsJson != `[{"acronym":"HD"}]` || sc.StatisticsJson != `{"300":1}` ||
		sc.MaximumStatisticsJson != `{"300":1}` ||
		len(sc.Pauses) != 2 || sc.Pauses[0] != 1000 || sc.Pauses[1] != 5000 ||
		sc.RankInt != 2 || sc.Combo != 700 || sc.IsLegacyScore ||
		len(sc.Files) != 1 || sc.Files[0] != (NamedFile{Hash: "replay-hash", Filename: "replay.osr"}) {
		t.Errorf("成绩往返不一致: %+v", sc)
	}
	if origin != (Origin{GUID: "g-sc1", Fork: "A"}) {
		t.Errorf("成绩 Origin = %+v", origin)
	}

	// presence：skin/score 各一行，score 占用组合键编码位。
	if n := countRows(t, s, `SELECT COUNT(*) FROM presence WHERE fork_id=? AND kind=?`, "A", KindSkin); n != 1 {
		t.Errorf("skin presence 行数 = %d，期望 1", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM presence WHERE fork_id=? AND kind=? AND content_key=?`,
		"A", KindScore, ScoreContentKey("bh1", "sc1")); n != 1 {
		t.Errorf("score presence 组合键行数 = %d，期望 1", n)
	}

	// §0-B2：同键从 fork B 再收集（Guid 不同）→ canonical 载荷与
	// origin_guid/origin_fork 首见即定不动；B 的取值留 B 的 presence。
	applySnap(t, s, Snapshot{
		ForkID: "B", CollectedAt: t0.Add(time.Hour),
		Skins:  []Skin{mkSkin("sk1", "MySkin", "maker", "g-skB")},
		Scores: []Score{mkScore("bh1", "sc1", "g-scB")},
	})
	if _, oc, ok, err := s.LoadSkin(context.Background(), "sk1"); err != nil || !ok ||
		oc != (Origin{GUID: "g-sk1", Fork: "A"}) {
		t.Errorf("B2 皮肤 Origin = (%+v,%v)，期望 {g-sk1 A}", oc, err)
	}
	if _, oc, ok, err := s.LoadScore(context.Background(), "bh1", "sc1"); err != nil || !ok ||
		oc != (Origin{GUID: "g-sc1", Fork: "A"}) {
		t.Errorf("B2 成绩 Origin = (%+v,%v)，期望 {g-sc1 A}", oc, err)
	}

	// 幂等重跑：无增量、实体行数不涨。
	res = applySnap(t, s, snap)
	if res.TombstonesAdded != 0 || res.TombstonesCleared != 0 || res.VersionLinksCreated != 0 {
		t.Errorf("重跑增量 = (+%d,-%d,链%d)，期望全 0",
			res.TombstonesAdded, res.TombstonesCleared, res.VersionLinksCreated)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM skin`); n != 1 {
		t.Errorf("skin 行数 = %d，期望 1", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM score`); n != 1 {
		t.Errorf("score 行数 = %d，期望 1", n)
	}
}

// --- v2：skin/score 的 tombstone 生成与清除（HB2 泛化） ---

func TestSkinScoreTombstoneLifecycle(t *testing.T) {
	s := openMem(t)
	skinSnap := Snapshot{
		ForkID: "A", CollectedAt: t0,
		Skins: []Skin{mkSkin("sk1", "MySkin", "maker", "g-sk1")},
	}
	scoreSnap := Snapshot{
		ForkID: "A", CollectedAt: t0,
		Scores: []Score{mkScore("bh1", "sc1", "g-sc1")},
	}
	both := Snapshot{
		ForkID: "A", CollectedAt: t0,
		Skins:  []Skin{mkSkin("sk1", "MySkin", "maker", "g-sk1")},
		Scores: []Score{mkScore("bh1", "sc1", "g-sc1")},
	}
	// 建立：皮肤与成绩同时在场。
	applySnap(t, s, both)

	// 皮肤消失（只带成绩的快照）→ skin tombstone（kind 泛化）。
	res := applySnap(t, s, scoreSnap)
	if res.TombstonesAdded != 1 {
		t.Fatalf("皮肤消失 TombstonesAdded = %d，期望 1", res.TombstonesAdded)
	}
	if n := countRows(t, s,
		`SELECT COUNT(*) FROM tombstone WHERE fork_id=? AND kind=? AND content_key=?`,
		"A", KindSkin, "sk1"); n != 1 {
		t.Fatalf("skin tombstone 行数 = %d，期望 1", n)
	}

	// 成绩消失 → score tombstone（组合键编码）；皮肤重现 → 清除。
	res = applySnap(t, s, skinSnap)
	if res.TombstonesAdded != 1 || res.TombstonesCleared != 1 {
		t.Fatalf("成绩消失结果 = (+%d,-%d)，期望 (+1,-1)", res.TombstonesAdded, res.TombstonesCleared)
	}
	if n := countRows(t, s,
		`SELECT COUNT(*) FROM tombstone WHERE fork_id=? AND kind=? AND content_key=?`,
		"A", KindScore, ScoreContentKey("bh1", "sc1")); n != 1 {
		t.Fatalf("score tombstone 行数 = %d，期望 1", n)
	}

	// 两者同时重现 → 全部清除。
	res = applySnap(t, s, both)
	if res.TombstonesAdded != 0 || res.TombstonesCleared != 1 {
		t.Fatalf("重现结果 = (+%d,-%d)，期望 (+0,-1)", res.TombstonesAdded, res.TombstonesCleared)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM tombstone WHERE fork_id=?`, "A"); n != 0 {
		t.Errorf("重现后 tombstone 行数 = %d，期望 0", n)
	}
	// per-fork：A 的删除不影响 B。
	if n := countRows(t, s, `SELECT COUNT(*) FROM tombstone WHERE fork_id=?`, "B"); n != 0 {
		t.Errorf("B 的 tombstone = %d，期望 0（per-fork 生效）", n)
	}
}

// --- v2：beatmap payload 扩为 C2 白名单全列的往返 ---

func TestBeatmapC2ColumnsRoundtrip(t *testing.T) {
	s := openMem(t)
	submitted := t0.Add(-720 * time.Hour)
	ranked := t0.Add(-700 * time.Hour)
	touched := t0.Add(-24 * time.Hour)
	editorTS := 12345.6
	bs := BeatmapSet{
		ID: "guid-hc2", Hash: "hc2", OnlineID: 55, StatusInt: 4,
		DateAdded: t0, DateSubmitted: &submitted, DateRanked: &ranked,
		Artist: "AR", Title: "TI", AuthorUsername: "AU",
		Files: []NamedFile{{Hash: "fh1", Filename: "audio.mp3"}},
		Beatmaps: []Beatmap{{
			ID: "guid-hc2-d", Hash: "hc2-d", MD5Hash: "md5-c2", OnlineMD5Hash: "omd5-c2",
			DifficultyName: "Insane", RulesetShortName: "osu", StatusInt: 4, OnlineID: 551,
			Length: 123456, BPM: 180.5, StarRating: 5.25,
			LastLocalUpdate: &touched, LastOnlineUpdate: &touched, Hidden: true,
			EndTimeObjectCount: 300, TotalObjectCount: 900, LastPlayed: &touched,
			BeatDivisor: 8, EditorTimestamp: &editorTS,
			Difficulty: Difficulty{
				DrainRate: 6.5, CircleSize: 4, OverallDifficulty: 8,
				ApproachRate: 9.2, SliderMultiplier: 1.6, SliderTickRate: 2,
			},
			Metadata: Metadata{
				Title: "TI", TitleUnicode: "TIU", Artist: "AR", ArtistUnicode: "ARU",
				Author: RealmUser{OnlineID: 77, Username: "AU", CountryString: "JP"},
				Source: "anime", Tags: "a b", UserTags: []string{"tag1"},
				PreviewTime: 12345, AudioFile: "audio.mp3", BackgroundFile: "bg.jpg",
			},
			UserSettingsOffset: -12.5,
		}},
	}
	applySnap(t, s, Snapshot{ForkID: "A", CollectedAt: t0, BeatmapSets: []BeatmapSet{bs}})

	sets, err := s.CurrentBeatmapSets(context.Background())
	if err != nil || len(sets) != 1 {
		t.Fatalf("CurrentBeatmapSets = (%d,%v)，期望 1", len(sets), err)
	}
	got := sets[0].Set
	if got.DateSubmitted == nil || !got.DateSubmitted.Equal(submitted) ||
		got.DateRanked == nil || !got.DateRanked.Equal(ranked) {
		t.Errorf("谱面集可空时间列往返不一致: %+v", got)
	}
	if len(got.Files) != 1 || got.Files[0] != (NamedFile{Hash: "fh1", Filename: "audio.mp3"}) {
		t.Errorf("谱面集 Files 往返不一致: %+v", got.Files)
	}
	if len(got.Beatmaps) != 1 {
		t.Fatalf("难度数 = %d，期望 1", len(got.Beatmaps))
	}
	bm := got.Beatmaps[0]
	if bm.OnlineMD5Hash != "omd5-c2" || bm.StatusInt != 4 || bm.OnlineID != 551 ||
		bm.Length != 123456 || bm.BPM != 180.5 || bm.StarRating != 5.25 || !bm.Hidden ||
		bm.EndTimeObjectCount != 300 || bm.TotalObjectCount != 900 || bm.BeatDivisor != 8 ||
		bm.EditorTimestamp == nil || *bm.EditorTimestamp != 12345.6 ||
		bm.LastLocalUpdate == nil || !bm.LastLocalUpdate.Equal(touched) ||
		bm.LastOnlineUpdate == nil || !bm.LastOnlineUpdate.Equal(touched) ||
		bm.LastPlayed == nil || !bm.LastPlayed.Equal(touched) ||
		bm.UserSettingsOffset != -12.5 {
		t.Errorf("难度标量列往返不一致: %+v", bm)
	}
	if bm.Difficulty != (Difficulty{
		DrainRate: 6.5, CircleSize: 4, OverallDifficulty: 8,
		ApproachRate: 9.2, SliderMultiplier: 1.6, SliderTickRate: 2,
	}) {
		t.Errorf("Difficulty embedded 往返不一致: %+v", bm.Difficulty)
	}
	if bm.Metadata.Title != "TI" || bm.Metadata.TitleUnicode != "TIU" ||
		bm.Metadata.Artist != "AR" || bm.Metadata.ArtistUnicode != "ARU" ||
		bm.Metadata.Author != (RealmUser{OnlineID: 77, Username: "AU", CountryString: "JP"}) ||
		bm.Metadata.Source != "anime" || bm.Metadata.Tags != "a b" ||
		len(bm.Metadata.UserTags) != 1 || bm.Metadata.UserTags[0] != "tag1" ||
		bm.Metadata.PreviewTime != 12345 ||
		bm.Metadata.AudioFile != "audio.mp3" || bm.Metadata.BackgroundFile != "bg.jpg" {
		t.Errorf("Metadata 内联往返不一致: %+v", bm.Metadata)
	}
}

// --- v3：M3 设置类实体（key_binding / ruleset_setting / mod_preset） ---

// mkSettingsSnapshot 三类实体各一行的标准快照（覆盖可空键段与业务键两态）。
func mkSettingsSnapshot(fork string, kbGUID string) Snapshot {
	osuName, maniaName := "osu", "mania"
	mania4 := 4
	mania7 := 7
	return Snapshot{
		ForkID: fork, CollectedAt: t0,
		KeyBindings: []KeyBinding{
			// 全局键位（RulesetName/Variant 均 nil）+ 规则集级 + mania 双变体
			//（同 ActionInt 不同 Variant 是不同内容键）。
			{ID: kbGUID + "-global", RulesetName: nil, Variant: nil, ActionInt: 100, KeyCombination: "Ctrl,Shift+Z"},
			{ID: kbGUID + "-osu", RulesetName: &osuName, Variant: nil, ActionInt: 7, KeyCombination: "Z"},
			{ID: kbGUID + "-mania4", RulesetName: &maniaName, Variant: &mania4, ActionInt: 12, KeyCombination: "F"},
			{ID: kbGUID + "-mania7", RulesetName: &maniaName, Variant: &mania7, ActionInt: 12, KeyCombination: "D,F,J,K"},
		},
		RulesetSettings: []RulesetSetting{
			{RulesetName: "osu", Variant: 0, Key: "hud_position", Value: `"bottomleft"`},
			{RulesetName: "mania", Variant: 4, Key: "speed_change_style", Value: "1"},
		},
		ModPresets: []ModPreset{
			{ID: kbGUID + "-preset", RulesetShortName: "osu", Name: "My Preset|with|pipes",
				Description: "score preset", ModsJson: `[{"acronym":"HD","settings":{}}]`},
		},
	}
}

func TestApplySnapshotSettingsRoundtrip(t *testing.T) {
	s := openMem(t)
	snap := mkSettingsSnapshot("A", "g-v3")
	res := applySnap(t, s, snap)
	for kind, want := range map[EntityKind]int{
		KindKeyBinding: 4, KindRulesetSetting: 2, KindModPreset: 1,
	} {
		if got := res.EntitiesWritten[kind]; got != want {
			t.Errorf("EntitiesWritten[%s] = %d，期望 %d", kind, got, want)
		}
	}

	// 键位：nil 键段（全局/无变体）经编码键与复合主键两路往返保真。
	global, origin, ok, err := s.LoadKeyBinding(context.Background(), KeyBindingContentKey(nil, nil, 100, "Ctrl,Shift+Z"))
	if err != nil || !ok {
		t.Fatalf("LoadKeyBinding(全局) = (%v,%v)", ok, err)
	}
	if global.ID != "g-v3-global" || global.RulesetName != nil || global.Variant != nil ||
		global.ActionInt != 100 || global.KeyCombination != "Ctrl,Shift+Z" {
		t.Errorf("全局键位往返不一致: %+v", global)
	}
	if origin != (Origin{GUID: "g-v3-global", Fork: "A"}) {
		t.Errorf("全局键位 Origin = %+v", origin)
	}
	// 规则集级（RulesetName 非空、Variant nil）与 mania 双变体。
	osuName, maniaName := "osu", "mania"
	mania4 := 4
	kb, _, ok, err := s.LoadKeyBinding(context.Background(), KeyBindingContentKey(&osuName, nil, 7, "Z"))
	if err != nil || !ok || kb.ID != "g-v3-osu" || kb.KeyCombination != "Z" {
		t.Errorf("规则集级键位往返不一致: (%+v,%v)", kb, err)
	}
	kb, _, ok, err = s.LoadKeyBinding(context.Background(), KeyBindingContentKey(&maniaName, &mania4, 12, "F"))
	if err != nil || !ok || kb.ID != "g-v3-mania4" || kb.KeyCombination != "F" {
		t.Errorf("mania 4K 键位往返不一致: (%+v,%v)", kb, err)
	}
	mania7 := 7
	kb, _, ok, err = s.LoadKeyBinding(context.Background(), KeyBindingContentKey(&maniaName, &mania7, 12, "D,F,J,K"))
	if err != nil || !ok || kb.ID != "g-v3-mania7" || kb.KeyCombination != "D,F,J,K" {
		t.Errorf("mania 7K 键位往返不一致: (%+v,%v)", kb, err)
	}

	// 规则集设置：三元组复合主键 + payload 逐字段。
	rs, origin, ok, err := s.LoadRulesetSetting(context.Background(), RulesetSettingContentKey("mania", 4, "speed_change_style"))
	if err != nil || !ok {
		t.Fatalf("LoadRulesetSetting = (%v,%v)", ok, err)
	}
	if rs.RulesetName != "mania" || rs.Variant != 4 || rs.Key != "speed_change_style" || rs.Value != "1" {
		t.Errorf("规则集设置往返不一致: %+v", rs)
	}
	if origin != (Origin{GUID: "", Fork: "A"}) {
		t.Errorf("规则集设置 Origin = %+v（无 Guid 列，GUID 恒空）", origin)
	}

	// 模组预设：业务键（含 "|" 字符的 Name——JSON 编码无歧义性的用例）。
	mp, origin, ok, err := s.LoadModPreset(context.Background(), ModPresetContentKey("osu", "My Preset|with|pipes"))
	if err != nil || !ok {
		t.Fatalf("LoadModPreset = (%v,%v)", ok, err)
	}
	if mp.ID != "g-v3-preset" || mp.RulesetShortName != "osu" || mp.Name != "My Preset|with|pipes" ||
		mp.Description != "score preset" || mp.ModsJson != `[{"acronym":"HD","settings":{}}]` || mp.DeletePending {
		t.Errorf("模组预设往返不一致: %+v", mp)
	}
	if origin != (Origin{GUID: "g-v3-preset", Fork: "A"}) {
		t.Errorf("模组预设 Origin = %+v", origin)
	}

	// presence：三类各按编码键占位。
	for kind, want := range map[EntityKind]int{
		KindKeyBinding: 4, KindRulesetSetting: 2, KindModPreset: 1,
	} {
		if n := countRows(t, s, `SELECT COUNT(*) FROM presence WHERE fork_id=? AND kind=?`, "A", kind); n != want {
			t.Errorf("presence(%s) 行数 = %d，期望 %d", kind, n, want)
		}
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM presence WHERE fork_id=? AND kind=? AND content_key=?`,
		"A", KindModPreset, ModPresetContentKey("osu", "My Preset|with|pipes")); n != 1 {
		t.Errorf("mod_preset presence 编码键行数 = %d，期望 1", n)
	}

	// §0-B2：同键从 fork B 再收集 → canonical 与 origin 首见即定不动；
	// B 的取值留 B 的 presence。
	applySnap(t, s, mkSettingsSnapshot("B", "g-b"))
	if _, oc, ok, err := s.LoadKeyBinding(context.Background(), KeyBindingContentKey(nil, nil, 100, "Ctrl,Shift+Z")); err != nil || !ok ||
		oc != (Origin{GUID: "g-v3-global", Fork: "A"}) {
		t.Errorf("B2 键位 Origin = (%+v,%v)，期望 {g-v3-global A}", oc, err)
	}
	if _, oc, ok, err := s.LoadModPreset(context.Background(), ModPresetContentKey("osu", "My Preset|with|pipes")); err != nil || !ok ||
		oc != (Origin{GUID: "g-v3-preset", Fork: "A"}) {
		t.Errorf("B2 模组预设 Origin = (%+v,%v)，期望 {g-v3-preset A}", oc, err)
	}

	// 幂等重跑：无增量、行数不涨。
	res = applySnap(t, s, snap)
	if res.TombstonesAdded != 0 || res.TombstonesCleared != 0 {
		t.Errorf("重跑增量 = (+%d,-%d)，期望全 0", res.TombstonesAdded, res.TombstonesCleared)
	}
	for table, want := range map[string]int{
		"key_binding": 4, "ruleset_setting": 2, "mod_preset": 1,
	} {
		if n := countRows(t, s, `SELECT COUNT(*) FROM `+table); n != want {
			t.Errorf("%s 行数 = %d，期望 %d", table, n, want)
		}
	}
}

func TestSettingsTombstoneLifecycle(t *testing.T) {
	s := openMem(t)
	applySnap(t, s, mkSettingsSnapshot("A", "g-v3"))
	// 二次收集：键位/设置/预设各消失一行 → 差集生成 tombstone（HB2）。
	snap2 := mkSettingsSnapshot("A", "g-v3")
	snap2.KeyBindings = snap2.KeyBindings[1:]
	snap2.RulesetSettings = snap2.RulesetSettings[1:]
	snap2.ModPresets = nil
	res := applySnap(t, s, snap2)
	if res.TombstonesAdded != 3 {
		t.Fatalf("TombstonesAdded = %d，期望 3", res.TombstonesAdded)
	}
	for kind, key := range map[EntityKind]string{
		KindKeyBinding:     KeyBindingContentKey(nil, nil, 100, "Ctrl,Shift+Z"),
		KindRulesetSetting: RulesetSettingContentKey("osu", 0, "hud_position"),
		KindModPreset:      ModPresetContentKey("osu", "My Preset|with|pipes"),
	} {
		if n := countRows(t, s, `SELECT COUNT(*) FROM tombstone WHERE fork_id=? AND kind=? AND content_key=?`,
			"A", kind, key); n != 1 {
			t.Errorf("tombstone(%s) 行数 = %d，期望 1", kind, n)
		}
	}
	// 同键重现 → 清除（第三道闸）：全量快照三次收集全部恢复。
	res = applySnap(t, s, mkSettingsSnapshot("A", "g-v3"))
	if res.TombstonesCleared != 3 || res.TombstonesAdded != 0 {
		t.Fatalf("全量重现增量 = (+%d,-%d)，期望 (0,3)", res.TombstonesAdded, res.TombstonesCleared)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM tombstone WHERE fork_id=?`, "A"); n != 0 {
		t.Errorf("残留 tombstone = %d，期望 0", n)
	}
}

// TestSettingsContentKeyEncoding 内容键编码函数的往返与边界（nil 段保真、
// 分隔符类字符无歧义、空串段不与 null 段混淆）。
func TestSettingsContentKeyEncoding(t *testing.T) {
	osuName := "osu"
	mania4, mania7 := 4, 7
	cases := []struct {
		key   string
		want  string
		rule  *string
		vnt   *int
		act   int
		combo string
	}{
		{KeyBindingContentKey(nil, nil, 100, "Ctrl,Shift+Z"), `[null,null,100,"Ctrl,Shift+Z"]`, nil, nil, 100, "Ctrl,Shift+Z"},
		{KeyBindingContentKey(&osuName, nil, 7, "Z"), `["osu",null,7,"Z"]`, &osuName, nil, 7, "Z"},
		{KeyBindingContentKey(&osuName, &mania4, 12, "F"), `["osu",4,12,"F"]`, &osuName, &mania4, 12, "F"},
		{KeyBindingContentKey(&osuName, &mania7, 12, "D,F,J,K"), `["osu",7,12,"D,F,J,K"]`, &osuName, &mania7, 12, "D,F,J,K"},
	}
	for _, c := range cases {
		if c.key != c.want {
			t.Errorf("KeyBindingContentKey = %s，期望 %s", c.key, c.want)
		}
		rule, vnt, act, combo, err := decodeKeyBindingContentKey(c.key)
		if err != nil {
			t.Fatalf("decodeKeyBindingContentKey(%s): %v", c.key, err)
		}
		if !ptrEqStr(rule, c.rule) || !ptrEqInt(vnt, c.vnt) || act != c.act || combo != c.combo {
			t.Errorf("键位键往返不一致: (%+v,%+v,%d,%q)", rule, vnt, act, combo)
		}
	}
	if got := RulesetSettingContentKey("osu", 0, "hud|position"); got != `["osu",0,"hud|position"]` {
		t.Errorf("RulesetSettingContentKey = %s", got)
	}
	if got := ModPresetContentKey("osu", "a\"b"); got != `["osu","a\"b"]` {
		t.Errorf("ModPresetContentKey = %s", got)
	}
	// 空串段与 null 段不混淆（编码位不同）。
	if KeyBindingContentKey(strPtr(""), nil, 1, "Z") == KeyBindingContentKey(nil, nil, 1, "Z") {
		t.Errorf("空串 RulesetName 与 null 编码冲突")
	}
	// 真库实证形态：同 (RulesetName, Variant, ActionInt) 不同键组合 =
	// 不同内容键（lazer 一动作多键，KeyCombination 必须入身份）。
	if KeyBindingContentKey(nil, nil, 9, "Z") == KeyBindingContentKey(nil, nil, 9, "X") {
		t.Errorf("同 action 不同键组合被编码为同一键（会吞掉副键位行）")
	}
	// 非法键形态如实报错。
	if _, _, _, _, err := decodeKeyBindingContentKey("not-json"); err == nil {
		t.Errorf("非法键位内容键未报错")
	}
}

func strPtr(s string) *string { return &s }

func ptrEqStr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func ptrEqInt(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// TestMigrateV1ToV3Settings v1 库迁移链直通 v3：三表就位可写、既有数据存活。
func TestMigrateV1ToV3Settings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	buildV1DB(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开 v1 库触发迁移: %v", err)
	}
	defer s.Close()
	if v, err := s.SchemaVersion(); err != nil || v != SchemaVersion {
		t.Fatalf("迁移后 schema 版本 = (%d,%v)，期望 (%d,nil)", v, err, SchemaVersion)
	}
	if _, _, ok, err := s.LoadCollection(context.Background(), "Fav"); err != nil || !ok {
		t.Fatalf("迁移后收藏 = (%v,%v)，期望存在", ok, err)
	}
	applySnap(t, s, mkSettingsSnapshot("A", "g-m"))
	if _, _, ok, err := s.LoadModPreset(context.Background(), ModPresetContentKey("osu", "My Preset|with|pipes")); err != nil || !ok {
		t.Fatalf("迁移后三表可写可读: (%v,%v)", ok, err)
	}
}

// --- §0 板块圈定 / 仅目标端快照 ---

// TestSnapshotKindsPartialRewritesOnlyIncluded 部分 kind 收集：未圈定 kind
// 的 presence 与 tombstone 原封不动（关掉板块不得把既有 presence 误标
// 删除），圈定 kind 照常重写。
func TestSnapshotKindsPartialRewritesOnlyIncluded(t *testing.T) {
	s := openMem(t)
	// fork A 首轮全量：两收藏 + 一皮肤。
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0,
		Collections: []Collection{mkCollection("C1", "g1", "m1"), mkCollection("C2", "g2", "m2")},
		Skins:       []Skin{mkSkin("sk1", "Skin", "maker", "g-sk")},
	})
	// 第二轮只圈定 collection：快照只带 C1（C2 在 A 侧被删），且皮肤面
	// 完全不投影——sk1 的 presence 必须原封保留（不得误标删除）。
	applySnap(t, s, Snapshot{
		ForkID: "A", CollectedAt: t0.Add(time.Hour),
		Kinds:       map[EntityKind]bool{KindCollection: true},
		Collections: []Collection{mkCollection("C1", "g1", "m1")},
	})
	var n int
	if err := s.DB().QueryRow(
		`SELECT COUNT(*) FROM presence WHERE fork_id='A' AND kind='skin'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("未圈定 skin 的 presence = %d（err %v），期望 1（原封不动）", n, err)
	}
	if err := s.DB().QueryRow(
		`SELECT COUNT(*) FROM presence WHERE fork_id='A' AND kind='collection'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("圈定 collection 的 presence = %d（err %v），期望 1（C2 消失）", n, err)
	}
	if err := s.DB().QueryRow(
		`SELECT COUNT(*) FROM tombstone WHERE fork_id='A' AND kind='collection'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("collection tombstone = %d（err %v），期望 1", n, err)
	}
	if err := s.DB().QueryRow(
		`SELECT COUNT(*) FROM tombstone WHERE fork_id='A' AND kind='skin'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("skin tombstone = %d（err %v），期望 0（未圈定不产 tombstone）", n, err)
	}
	// 未圈定 kind 的实体行也不新增。
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM skin`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("skin 实体行 = %d（err %v），期望 1", n, err)
	}
}

// TestPresenceOnlySkipsEntities PresenceOnly 快照：不插实体、不建身份/
// 版本链，只写 presence（+ tombstone/collect_log）。
func TestPresenceOnlySkipsEntities(t *testing.T) {
	s := openMem(t)
	ctx := context.Background()
	res := applySnap(t, s, Snapshot{
		ForkID: "B", CollectedAt: t0, PresenceOnly: true,
		Collections: []Collection{mkCollection("BOnly", "g-b", "m9")},
		BeatmapSets: []BeatmapSet{mkSet("hB", 9, "A", "T", "U", "Easy")},
		Skins:       []Skin{mkSkin("skB", "S", "m", "g-skb")},
	})
	if res.EntitiesWritten[KindCollection] != 0 || res.EntitiesWritten[KindBeatmapSet] != 0 ||
		res.EntitiesWritten[KindSkin] != 0 || res.VersionLinksCreated != 0 {
		t.Fatalf("PresenceOnly 实体/版本链增量 = %+v，期望全 0", res)
	}
	if _, _, ok, _ := s.LoadCollection(ctx, "BOnly"); ok {
		t.Error("PresenceOnly 不应插 canonical 实体")
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM presence WHERE fork_id='B'`); n != 3 {
		t.Errorf("presence 行数 = %d，期望 3", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM collect_log WHERE fork_id='B'`); n != 1 {
		t.Errorf("collect_log 行数 = %d，期望 1", n)
	}
	// presence 重写照常工作：B 的「BOnly」消失后产 tombstone。
	applySnap(t, s, Snapshot{ForkID: "B", CollectedAt: t0.Add(time.Hour), PresenceOnly: true})
	if n := countRows(t, s,
		`SELECT COUNT(*) FROM tombstone WHERE fork_id='B' AND kind='collection'`); n != 1 {
		t.Errorf("B 侧 tombstone = %d，期望 1", n)
	}
}

// TestReconcileSimpleKinds 五类无版本链实体（skin/score/key_binding/
// ruleset_setting/mod_preset）经 ReconcileAgainst 统一对账（原 deploy/appsvc
// 过渡直查收口到 hub）：canonical 有、目标 presence 无 → create（tombstone
// 命中 → Restorable）；presence 有且冲突字段不同 → conflict；一致 → 无动作。
func TestReconcileSimpleKinds(t *testing.T) {
	ctx := context.Background()
	s := openMem(t)
	t0 := time.UnixMilli(1770000000000)
	scoreKey := func(bh, h string) string { return ScoreContentKey(bh, h) }
	seed := Snapshot{ForkID: "src", CollectedAt: t0,
		Skins: []Skin{
			{ID: "a1111111-1111-4111-8111-1111111111a1", Hash: "sk-create", Name: "新皮", Creator: "c1"},
			{ID: "b2222222-2222-4222-8222-2222222222b2", Hash: "sk-same", Name: "同皮", Creator: "c2"},
			{ID: "c3333333-3333-4333-8333-3333333333c3", Hash: "sk-diff", Name: "改名了", Creator: "c3"},
		},
		Scores: []Score{
			{ID: "d4444444-4444-4444-8444-4444444444d4", BeatmapHash: "bh1", Hash: "sc-create", TotalScore: 100},
			{ID: "e5555555-5555-4555-8555-5555555555e5", BeatmapHash: "bh1", Hash: "sc-same", TotalScore: 200},
			{ID: "f6666666-6666-4666-8666-6666666666f6", BeatmapHash: "bh1", Hash: "sc-diff", TotalScore: 300},
		},
		RulesetSettings: []RulesetSetting{
			{RulesetName: "osu", Variant: 0, Key: "k-create", Value: "1"},
			{RulesetName: "osu", Variant: 0, Key: "k-diff", Value: "2"},
		},
	}
	if _, err := s.ApplySnapshot(ctx, seed); err != nil {
		t.Fatalf("收集 src: %v", err)
	}
	// 目标：同皮一致、改名了不同名、sc-same 同值、sc-diff 异分、k-diff 异值；
	// sk-create / sc-create / k-create 缺席（前两者先有再删 → tombstone → 恢复组）。
	tgt := Snapshot{ForkID: "tgt", CollectedAt: t0,
		Skins: []Skin{
			{ID: "b2222222-2222-4222-8222-2222222222b2", Hash: "sk-same", Name: "同皮", Creator: "c2"},
			{ID: "c3333333-3333-4333-8333-3333333333c3", Hash: "sk-diff", Name: "原名", Creator: "c3"},
		},
		Scores: []Score{
			{ID: "e5555555-5555-4555-8555-5555555555e5", BeatmapHash: "bh1", Hash: "sc-same", TotalScore: 200},
			{ID: "f6666666-6666-4666-8666-6666666666f6", BeatmapHash: "bh1", Hash: "sc-diff", TotalScore: 301},
		},
		RulesetSettings: []RulesetSetting{
			{RulesetName: "osu", Variant: 0, Key: "k-diff", Value: "3"},
		},
	}
	if _, err := s.ApplySnapshot(ctx, tgt); err != nil {
		t.Fatalf("收集 tgt: %v", err)
	}
	items, err := s.ReconcileAgainst(ctx, "tgt", []EntityKind{KindSkin, KindScore, KindRulesetSetting, KindKeyBinding, KindModPreset})
	if err != nil {
		t.Fatalf("ReconcileAgainst: %v", err)
	}
	byKey := map[string]ReconcileItem{}
	for _, it := range items {
		byKey[string(it.Kind)+"\x00"+it.ContentKey] = it
	}
	want := map[string]ReconcileCategory{
		"skin\x00sk-create":                        ReconcileCreate,
		"skin\x00sk-diff":                          ReconcileConflict,
		"score\x00" + scoreKey("bh1", "sc-create"): ReconcileCreate,
		"score\x00" + scoreKey("bh1", "sc-diff"):   ReconcileConflict,
		"ruleset_setting\x00" + RulesetSettingContentKey("osu", 0, "k-create"): ReconcileCreate,
		"ruleset_setting\x00" + RulesetSettingContentKey("osu", 0, "k-diff"):   ReconcileConflict,
	}
	if len(items) != len(want) {
		t.Fatalf("对账项数 = %d（期望 %d）: %+v", len(items), len(want), items)
	}
	for k, cat := range want {
		it, ok := byKey[k]
		if !ok {
			t.Errorf("缺对账项 %q", k)
			continue
		}
		if it.Category != cat {
			t.Errorf("%q 分类 = %s（期望 %s）", k, it.Category, cat)
		}
		// 成绩摘要交上层 summarizer（规则集 · 分数 · 日期走整体索引），
		// hub 不填；其余四类 hub 自带键级摘要。
		if it.Summary == "" && it.Kind != KindScore {
			t.Errorf("%q 摘要为空（hub 自带键级摘要）", k)
		}
	}
	// 冲突字段：皮肤 Name、成绩 TotalScore、设置 Value。
	if cf := byKey["skin\x00sk-diff"].ConflictFields; len(cf) != 1 || cf[0].Field != "Name" {
		t.Errorf("皮肤冲突字段 = %+v", cf)
	}
	if cf := byKey["score\x00"+scoreKey("bh1", "sc-diff")].ConflictFields; len(cf) != 1 || cf[0].Field != "TotalScore" {
		t.Errorf("成绩冲突字段 = %+v", cf)
	}
	if cf := byKey["ruleset_setting\x00"+RulesetSettingContentKey("osu", 0, "k-diff")].ConflictFields; len(cf) != 1 || cf[0].Field != "Value" {
		t.Errorf("设置冲突字段 = %+v", cf)
	}
	// 不支持类型：难度随父集整集管理，显式报错而非静默。
	if _, err := s.ReconcileAgainst(ctx, "tgt", []EntityKind{KindBeatmap}); err == nil {
		t.Error("KindBeatmap 应报不支持")
	}
}

// TestRejectIdentitySplitsWeakPairing 配对否决（ui-spec §3.5「不是同一谱面」）：
// 弱键配对被否决后，对账不再产出「疑似版本更新」，两个版本各自作为独立
// 的 create 出现；强键不可否决；已确认建链的弱键否决时解链。
func TestRejectIdentitySplitsWeakPairing(t *testing.T) {
	ctx := context.Background()
	s := openMem(t)
	at := time.UnixMilli(1770000000000)
	weak := func(hash, title string) BeatmapSet {
		return BeatmapSet{Hash: hash, Artist: "ar", Title: title, AuthorUsername: "au",
			Beatmaps: []Beatmap{{Hash: "bm-" + hash, MD5Hash: "md5-" + hash}}}
	}
	w1, w2 := weak("w1", "Same Title"), weak("w2", "Same Title")
	for fork, set := range map[string]BeatmapSet{"a": w1, "b": w2} {
		if _, err := s.ApplySnapshot(ctx, Snapshot{ForkID: fork, CollectedAt: at, BeatmapSets: []BeatmapSet{set}}); err != nil {
			t.Fatalf("收集 %s: %v", fork, err)
		}
	}
	ik, err := s.IdentityOf(ctx, "w1")
	if err != nil || ik == "" {
		t.Fatalf("IdentityOf(w1) = %q err=%v", ik, err)
	}
	if ik2, _ := s.IdentityOf(ctx, "w2"); ik2 != ik {
		t.Fatalf("弱键配对应同身份键: %q vs %q", ik, ik2)
	}
	// 否决前：a 侧对账产出 w2 的弱键 version-update（疑似）。
	items, err := s.ReconcileAgainst(ctx, "a", []EntityKind{KindBeatmapSet})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Category != ReconcileVersionUpdate || items[0].Evidence != EvidenceWeak {
		t.Fatalf("否决前对账 = %+v，期望 w1→w2 弱键 version-update", items)
	}
	if err := s.RejectIdentity(ctx, ik); err != nil {
		t.Fatalf("RejectIdentity: %v", err)
	}
	rej, err := s.RejectedIdentities(ctx)
	if err != nil || !rej[ik] {
		t.Fatalf("RejectedIdentities = %v err=%v", rej, err)
	}
	// 否决后：不再配对，w2 作为 a 侧缺席的独立 create 出现。
	items, err = s.ReconcileAgainst(ctx, "a", []EntityKind{KindBeatmapSet})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Category != ReconcileCreate || items[0].ContentKey != "w2" {
		t.Fatalf("否决后对账 = %+v，期望仅 w2 create", items)
	}
	// 强键不可否决。
	strong := BeatmapSet{Hash: "s1", OnlineID: 42, Beatmaps: []Beatmap{{Hash: "bm-s1", MD5Hash: "m"}}}
	if _, err := s.ApplySnapshot(ctx, Snapshot{ForkID: "a", CollectedAt: at, BeatmapSets: []BeatmapSet{strong}}); err != nil {
		t.Fatal(err)
	}
	if err := s.RejectIdentity(ctx, "online:42"); err == nil {
		t.Fatal("强键否决应报错")
	}
	// 未注册身份键如实报错。
	if err := s.RejectIdentity(ctx, "meta:none|none|none"); err == nil {
		t.Fatal("未注册身份键否决应报错")
	}
	// 已确认建链的弱键：否决时解链（两版本重新都是当前版本）。
	if _, err := s.db.Exec(`UPDATE beatmap_identity SET rejected=0, user_confirmed=1 WHERE identity_key=?`, ik); err != nil {
		t.Fatal(err)
	}
	// 重收集 w2 让链建立（confirmed=1 → w1.superseded_by = w2）。
	if _, err := s.ApplySnapshot(ctx, Snapshot{ForkID: "b", CollectedAt: at.Add(time.Second), BeatmapSets: []BeatmapSet{w2}}); err != nil {
		t.Fatal(err)
	}
	var sup sql.NullString
	if err := s.db.QueryRow(`SELECT superseded_by FROM beatmap_set WHERE content_hash='w1'`).Scan(&sup); err != nil || !sup.Valid || sup.String != "w2" {
		t.Fatalf("确认后应建链 w1→w2: %v err=%v", sup, err)
	}
	if err := s.RejectIdentity(ctx, ik); err != nil {
		t.Fatalf("RejectIdentity(已建链): %v", err)
	}
	if err := s.db.QueryRow(`SELECT superseded_by FROM beatmap_set WHERE content_hash='w1'`).Scan(&sup); err != nil || sup.Valid {
		t.Fatalf("否决应解链: %v err=%v", sup, err)
	}
	// ConfirmIdentity：置 user_confirmed=1 且把其余版本链向指定胜者（无需重收集）。
	if err := s.ConfirmIdentity(ctx, ik, "w2"); err != nil {
		t.Fatalf("ConfirmIdentity: %v", err)
	}
	if err := s.db.QueryRow(`SELECT superseded_by FROM beatmap_set WHERE content_hash='w1'`).Scan(&sup); err != nil || !sup.Valid || sup.String != "w2" {
		t.Fatalf("ConfirmIdentity 应将 w1 链向 w2: %v err=%v", sup, err)
	}
	if err := s.db.QueryRow(`SELECT superseded_by FROM beatmap_set WHERE content_hash='w2'`).Scan(&sup); err != nil || sup.Valid {
		t.Fatalf("ConfirmIdentity 胜者 w2 应为链尾: %v err=%v", sup, err)
	}
	var confirmed, rejected int
	if err := s.db.QueryRow(`SELECT user_confirmed, rejected FROM beatmap_identity WHERE identity_key=?`, ik).Scan(&confirmed, &rejected); err != nil || confirmed != 1 || rejected != 0 {
		t.Fatalf("ConfirmIdentity 状态 = (%d,%d) err=%v", confirmed, rejected, err)
	}
	// 已确认的弱键配对对账应按强键语义收敛，不再反复落「疑似待确认」。
	if _, err := s.ApplySnapshot(ctx, Snapshot{ForkID: "c", CollectedAt: at.Add(2 * time.Second), BeatmapSets: []BeatmapSet{w1}}); err != nil {
		t.Fatalf("收集 c: %v", err)
	}
	confirmedItems, err := s.ReconcileAgainst(ctx, "c", []EntityKind{KindBeatmapSet})
	if err != nil {
		t.Fatalf("ConfirmIdentity 后对账: %v", err)
	}
	var gotW1 *ReconcileItem
	for i := range confirmedItems {
		if confirmedItems[i].ContentKey == "w1" {
			gotW1 = &confirmedItems[i]
			break
		}
	}
	if gotW1 == nil || gotW1.Category != ReconcileVersionUpdate ||
		gotW1.CurrentKey != "w2" || gotW1.Evidence != EvidenceStrong {
		t.Fatalf("ConfirmIdentity 后对账 = %+v，期望 w1→w2 EvidenceStrong", confirmedItems)
	}
}

// buildV7DB 建一个停在 v7 的库（v1 建表 + v2..v7 迁移链）并播两个谱面集：
// s1 两个难度、s2 无难度。
func buildV7DB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("开 v7 库: %v", err)
	}
	defer db.Close()
	ctx := context.Background()
	for _, q := range append([]string{ddl}, migrations[:6]...) { // v1 + v2..v7 = 版本 7 的库
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("建 v7 库: %v", err)
		}
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO meta(key,value) VALUES('schema_version','7')`); err != nil {
		t.Fatalf("写 v7 版本号: %v", err)
	}
	for _, row := range []struct{ hash, payload string }{
		{"s1", `{"Artist":"a","Title":"t","Beatmaps":[{"Hash":"d1","MD5Hash":"m1"},{"Hash":"d2","MD5Hash":"m2"}]}`},
		{"s2", `{"Artist":"b","Title":"u","Beatmaps":[]}`},
	} {
		if _, err := db.ExecContext(ctx, `
INSERT INTO beatmap_set(content_hash,payload,origin_guid,origin_fork,first_seen,updated_at)
VALUES(?,?,?,?,?,?)`, row.hash, row.payload, "g", "lazer", 1, 1); err != nil {
			t.Fatalf("播 v7 谱面集 %s: %v", row.hash, err)
		}
	}
	// 存量 presence 行（载荷含隐藏难度）：v8 迁移的回填输入——按端口径的
	// 非隐藏清单必须从 pre-migration 数据里重建出来。
	if _, err := db.ExecContext(ctx, `
INSERT INTO presence(fork_id,kind,content_key,local_values,collected_at)
VALUES('lazer','beatmap_set','s1',?,1)`,
		`{"Beatmaps":[{"Hash":"d1","Hidden":true},{"Hash":"d5"}]}`); err != nil {
		t.Fatalf("播 v7 presence: %v", err)
	}
}

func TestMigrateToV8VisibleDifficultyLists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	buildV7DB(t, path)
	// 迁移应回填按端口径的非隐藏清单。
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开触发迁移: %v", err)
	}
	defer s.Close()
	if v, err := s.SchemaVersion(); err != nil || v != SchemaVersion {
		t.Fatalf("schema 版本 = (%d,%v)，期望 (%d,nil)", v, err, SchemaVersion)
	}
	// 准备：canonical s1 的载荷加隐藏难度；presence 行验按端口径回填。
	if _, err := s.DB().Exec(`UPDATE beatmap_set SET payload=? WHERE content_hash='s1'`,
		`{"Beatmaps":[{"Hash":"d1","Hidden":true},{"Hash":"d2"},{"Hash":"d3","Hidden":false}]}`); err != nil {
		t.Fatalf("改 s1 载荷: %v", err)
	}
	q := func(sql string, args ...any) string {
		t.Helper()
		var got string
		if err := s.DB().QueryRow(sql, args...).Scan(&got); err != nil {
			t.Fatalf("查询: %v", err)
		}
		return got
	}
	// canonical：可见口径剔除 Hidden=true（缺键按非隐藏）。
	if got := q(`SELECT vis_hash_list FROM beatmap_set_meta WHERE content_hash='s1'`); got != "d2,d3" {
		t.Errorf("s1 vis_hash_list = %q，期望 d2,d3（剔除隐藏）", got)
	}
	// presence：v8 迁移对**存量行**按端载荷回填非隐藏清单（行在迁移前
	// 就存在，d1 带 Hidden=true、d5 非隐藏）。
	if got := q(`SELECT vis_hash_list FROM presence_set_meta WHERE fork_id='lazer' AND content_key='s1'`); got != "d5" {
		t.Errorf("存量 presence vis_hash_list = %q，期望 d5（剔除隐藏）", got)
	}
	// 「全部难度」口径没有消费端（YAGNI）：两张 meta 表都不设 hash_list 列。
	for _, table := range []string{"beatmap_set_meta", "presence_set_meta"} {
		if has := countRows(t, s, `SELECT COUNT(*) FROM pragma_table_info('`+table+`') WHERE name='hash_list'`); has != 0 {
			t.Errorf("%s 不应有 hash_list 列（无消费端），实际存在", table)
		}
	}
	// INSERT 触发器同口径（迁移后新行）。
	if _, err := s.DB().Exec(`
INSERT INTO presence(fork_id,kind,content_key,local_values,collected_at)
VALUES('delta','beatmap_set','s2',?,1)`,
		`{"Beatmaps":[{"Hash":"d6","Hidden":true},{"Hash":"d7"}]}`); err != nil {
		t.Fatalf("插 presence: %v", err)
	}
	if got := q(`SELECT vis_hash_list FROM presence_set_meta WHERE fork_id='delta' AND content_key='s2'`); got != "d7" {
		t.Errorf("新插 presence vis_hash_list = %q，期望 d7", got)
	}
	// UPDATE 触发器同口径演进；DELETE 触发器仍在。
	if _, err := s.DB().Exec(`UPDATE presence SET local_values=? WHERE fork_id='lazer' AND content_key='s1'`,
		`{"Beatmaps":[{"Hash":"d1"}]}`); err != nil {
		t.Fatalf("改 presence 载荷: %v", err)
	}
	if got := q(`SELECT vis_hash_list FROM presence_set_meta WHERE fork_id='lazer' AND content_key='s1'`); got != "d1" {
		t.Errorf("改载荷后 vis_hash_list = %q，期望 d1（无 Hidden 键=非隐藏）", got)
	}
	if _, err := s.DB().Exec(`DELETE FROM presence WHERE fork_id='lazer' AND content_key='s1'`); err != nil {
		t.Fatalf("删 presence: %v", err)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM presence_set_meta WHERE fork_id='lazer'`); n != 0 {
		t.Errorf("删 presence 后 meta 行应清，命中 %d", n)
	}
}

func TestMigrateV7BackfillsVisibleDifficultyHashes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	buildV7DB(t, path)
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开 v7 库触发迁移: %v", err)
	}
	defer s.Close()
	if v, err := s.SchemaVersion(); err != nil || v != SchemaVersion {
		t.Fatalf("迁移后 schema 版本 = (%d,%v)，期望 (%d,nil)", v, err, SchemaVersion)
	}
	visList := func(hash string) string {
		t.Helper()
		var got string
		if err := s.DB().QueryRow(`SELECT vis_hash_list FROM beatmap_set_meta WHERE content_hash=?`, hash).Scan(&got); err != nil {
			t.Fatalf("读 %s 的 vis_hash_list: %v", hash, err)
		}
		return got
	}
	// 存量集回填（载荷无 Hidden 键 → 全部按非隐藏计）。
	if got := visList("s1"); got != "d1,d2" {
		t.Errorf("s1 vis_hash_list = %q，期望 d1,d2", got)
	}
	if got := visList("s2"); got != "" {
		t.Errorf("s2 vis_hash_list = %q，期望空", got)
	}
	// 触发器已重建为带 vis_hash_list 的版本：改载荷后随之更新，且剔除
	// 隐藏难度（v7 的 INSERT OR REPLACE 不列新列，会把它重置为默认值）。
	if _, err := s.DB().Exec(`UPDATE beatmap_set SET payload=? WHERE content_hash='s1'`,
		`{"Artist":"a2","Title":"t","Beatmaps":[{"Hash":"d9","MD5Hash":"m9"},{"Hash":"d10","Hidden":true}]}`); err != nil {
		t.Fatalf("改 s1 载荷: %v", err)
	}
	if got := visList("s1"); got != "d9" {
		t.Errorf("改载荷后 s1 vis_hash_list = %q，期望 d9（隐藏难度不进清单）", got)
	}
	// 新插集照常维护。
	if _, err := s.DB().Exec(`
INSERT INTO beatmap_set(content_hash,payload,origin_guid,origin_fork,first_seen,updated_at)
VALUES('s3',?, 'g', 'stable', 2, 2)`, `{"Beatmaps":[{"Hash":"d3"}]}`); err != nil {
		t.Fatalf("插 s3: %v", err)
	}
	if got := visList("s3"); got != "d3" {
		t.Errorf("s3 vis_hash_list = %q，期望 d3", got)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM beatmap_set_meta WHERE content_hash='s3' AND md5_list=''`); n != 1 {
		t.Errorf("s3 的 md5_list 应为空（无 MD5 的难度不进列表），命中行数 = %d", n)
	}
}
