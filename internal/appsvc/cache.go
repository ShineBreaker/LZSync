package appsvc

// 只读视图的代号校验缓存（compareCache + dirStatsCache）：
//   - compareCache 按 (hub.Epoch, cfg.epoch, reg.epoch, gameIni.Epoch) 做 O(1)
//     一致性校验：任意表写入（含外部进程）、配置变更、注册表变更或 ini 快照变更
//     均即时失效，绝不返回过期数据；未变时跨页面/重复调用直接命中内存快照。
//   - dirStatsCache 缓存大目录（≥256 项）的 files/ / Songs/ 体积、文件数与复制
//     形态探测，并落盘到 DataDir/dirstats.json 使冷启动也能跳过 50 万次 lstat；
//     小目录（测试夹具）始终实时扫描；库文件或目录 mtime 变化时自动重算。

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// compareCacheSnap 单一数据代号下共享的全部只读派生视图。
type compareCacheSnap struct {
	epoch string

	sum          *summarizer
	anchor       map[string]string
	hubCounts    map[string]int
	hasDecideIn  bool
	decIn        *decideInput
	decUnits     map[unitKey]*unitRow
	decIx        map[string][]unitKey
	overlayDecs  map[unitKey]*unitDecision
	conflictDecs map[unitKey]*unitDecision

	hasConflicts bool
	conflicts    []ConflictRow

	libraries map[hub.EntityKind][]LibraryItem
}

func (s *realCompare) readEpoch(ctx context.Context) string {
	hubEp := ""
	if s.deps.Hub != nil {
		if ep, err := s.deps.Hub.Epoch(ctx); err == nil {
			hubEp = ep
		}
	}
	cfgEp := uint64(0)
	if s.cfg != nil {
		cfgEp = s.cfg.epoch()
	}
	regEp := uint64(0)
	if s.reg != nil {
		regEp = s.reg.epoch()
	}
	iniEp := ""
	if s.deps.GameIni != nil {
		iniEp = s.deps.GameIni.Epoch()
	}
	return hubEp + "|" + strconv.FormatUint(cfgEp, 10) + "|" + strconv.FormatUint(regEp, 10) + "|" + iniEp
}

// snapshotLocked 在持有 s.cacheMu 时确保当前代号的缓存槽就绪。
func (s *realCompare) snapshotLocked(ctx context.Context) *compareCacheSnap {
	ep := s.readEpoch(ctx)
	if s.cache != nil && s.cache.epoch == ep {
		return s.cache
	}
	s.cache = &compareCacheSnap{
		epoch:     ep,
		libraries: map[hub.EntityKind][]LibraryItem{},
	}
	return s.cache
}

func (s *realCompare) cachedSummarizer(ctx context.Context) *summarizer {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	snap := s.snapshotLocked(ctx)
	if snap.sum == nil {
		snap.sum = newSummarizer(s.deps.Hub)
	}
	return snap.sum
}

func (s *realCompare) cachedIdentityAnchor(ctx context.Context) (map[string]string, error) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	snap := s.snapshotLocked(ctx)
	if snap.anchor != nil {
		return snap.anchor, nil
	}
	anchor, err := s.setIdentityAnchor(ctx)
	if err != nil {
		return nil, err
	}
	snap.anchor = anchor
	return anchor, nil
}

// ensureDecideLocked 装载当前快照态的 decideInput 与 units/ckIx（同一代号内
// 只读 SQLite 一次，供 ListConflicts / decisionOverlay / Library 共同复用）。
func (s *realCompare) ensureDecideLocked(ctx context.Context, snap *compareCacheSnap) error {
	if snap.hasDecideIn {
		return nil
	}
	if s.cfg == nil {
		return nil
	}
	live := map[string]bool{}
	freshIni := map[string]bool{}
	for _, f := range s.participants() {
		live[f] = true
		freshIni[f] = true
	}
	wantIni := s.cfg.sectionEnabled(SectionGameIni)
	in, err := loadDecideInput(ctx, &s.deps, s.cfg.sourceForkIDs(), s.cfg.targetForkIDs(),
		live, scopeKinds(s.cfg), wantIni, freshIni)
	if err != nil {
		return err
	}
	if snap.sum != nil {
		in.sum = snap.sum
	} else {
		snap.sum = in.sum
	}
	units, ix := buildUnits(in)
	snap.decIn = in
	snap.decUnits = units
	snap.decIx = ix
	snap.hasDecideIn = true
	return nil
}

func cloneConflictRows(rows []ConflictRow) []ConflictRow {
	if rows == nil {
		return nil
	}
	out := make([]ConflictRow, len(rows))
	for i, r := range rows {
		r.Forks = slices.Clone(r.Forks)
		out[i] = r
	}
	return out
}

func cloneLibraryItems(items []LibraryItem) []LibraryItem {
	if items == nil {
		return nil
	}
	out := make([]LibraryItem, len(items))
	for i, it := range items {
		it.Forks = slices.Clone(it.Forks)
		out[i] = it
	}
	return out
}

func cloneCounts(m map[string]int) map[string]int {
	return maps.Clone(m)
}

// --- dirStatsCache（客户端卡片的 files/ / Songs/ 体积缓存） ---

const dirStatsCacheThreshold = 256 // 小于此文件数的目录始终实时扫描（测试夹具 0 延迟）

type dirStatEntry struct {
	Size     int64 `json:"size"`
	Count    int   `json:"count"`
	CopyMode bool  `json:"copy_mode"`
	DirMtime int64 `json:"dir_mtime"`
	DBPath   string `json:"db_path"`
	DBSize   int64 `json:"db_size"`
	DBMtime  int64 `json:"db_mtime"`
}

type dirStatsCache struct {
	mu      sync.Mutex
	path    string
	loaded  bool
	entries map[string]dirStatEntry
}

func newDirStatsCache(dataDir string) *dirStatsCache {
	p := ""
	if dataDir != "" {
		p = filepath.Join(dataDir, "dirstats.json")
	}
	return &dirStatsCache{path: p, entries: map[string]dirStatEntry{}}
}

func (c *dirStatsCache) loadLocked() {
	if c.loaded {
		return
	}
	c.loaded = true
	if c.path == "" {
		return
	}
	b, err := os.ReadFile(c.path)
	if err != nil {
		return
	}
	var m map[string]dirStatEntry
	if json.Unmarshal(b, &m) == nil && m != nil {
		c.entries = m
	}
}

func (c *dirStatsCache) persistLocked() {
	if c.path == "" {
		return
	}
	b, err := json.Marshal(c.entries)
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".lzsync-dirstats-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return
	}
	_ = os.Rename(tmpName, c.path)
}

func (c *dirStatsCache) invalidate(dir string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if dir == "" {
		c.entries = map[string]dirStatEntry{}
	} else {
		delete(c.entries, dir)
	}
	if c.loaded {
		c.persistLocked()
	}
}

func statStampForCard(ref forks.LibraryRef, filesDir string) (dirMtime int64, dbPath string, dbSize, dbMtime int64) {
	if filesDir != "" {
		if st, err := os.Stat(filesDir); err == nil {
			dirMtime = st.ModTime().UnixNano()
		}
	}
	if p, ok := forks.Profile(ref.ForkID); ok && p.Storage == forks.StorageLegacy {
		dbPath = filepath.Join(ref.DataDir, "osu!.db")
	} else {
		dbPath = ref.RealmPath
	}
	if dbPath != "" {
		if st, err := os.Stat(dbPath); err == nil {
			dbSize = st.Size()
			dbMtime = st.ModTime().UnixNano()
		}
	}
	return dirMtime, dbPath, dbSize, dbMtime
}

func (c *dirStatsCache) lookup(ref forks.LibraryRef, filesDir string) (size int64, count int, copyMode bool, ok bool) {
	if c == nil || filesDir == "" {
		return 0, 0, false, false
	}
	dirMtime, dbPath, dbSize, dbMtime := statStampForCard(ref, filesDir)
	if dirMtime == 0 {
		return 0, 0, false, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	e, found := c.entries[filesDir]
	if !found || e.Count < dirStatsCacheThreshold {
		return 0, 0, false, false
	}
	if e.DirMtime == dirMtime && e.DBPath == dbPath && e.DBSize == dbSize && e.DBMtime == dbMtime {
		return e.Size, e.Count, e.CopyMode, true
	}
	return 0, 0, false, false
}

func (c *dirStatsCache) store(ref forks.LibraryRef, filesDir string, size int64, count int, copyMode bool) {
	if c == nil || filesDir == "" || count < dirStatsCacheThreshold {
		return
	}
	dirMtime, dbPath, dbSize, dbMtime := statStampForCard(ref, filesDir)
	if dirMtime == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.loadLocked()
	c.entries[filesDir] = dirStatEntry{
		Size: size, Count: count, CopyMode: copyMode,
		DirMtime: dirMtime, DBPath: dbPath, DBSize: dbSize, DBMtime: dbMtime,
	}
	c.persistLocked()
}
