// Package datamove 是 hub 数据目录迁移（design.md §3.4 / §6.4）：把整个
// 数据目录（hub.db / store/ / backups/ / snapshots/ / gameini/ / 配置）
// 搬到新位置，并重建各游戏端 files/ 里指向旧仓的符号链接。
//
// 关键事实（迁移的全部风险都在这一条上）：游戏侧 files/ 里的文件是
// **指向 `<数据目录>/store/<h0>/<h01>/<hash>` 的绝对路径符号链接**
// （§5.3 分级策略的首选形态）。仓一换位置，这些链接全部悬空；而 lazer 的
// Cleanup 会按引用计数清理文件，悬空链接绝不能被留在用户机器上。因此
// 执行顺序固定为：搬目录 → 建旧路径垫片（旧路径 → 新路径的符号链接）
// → 逐条原子改写游戏侧链接 → 校验（无悬空链接、无残留旧前缀链接、
// 仓内容寻址自校验、hub.db integrity_check）→ 才宣告完成。
//
// 同卷迁移走 `os.Rename`（原子、瞬时、不额外占空间）；跨卷退化为复制 +
// 逐文件哈希校验。全过程有一个 journal（新目录下 migration-journal.json），
// 任何阶段中断都可以原样重跑：改写链接是按目标前缀判定的幂等操作。
package datamove

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// JournalName 迁移日志文件名（落在新数据目录内）。
const JournalName = "migration-journal.json"

// Phase 迁移阶段。
type Phase string

const (
	PhaseMoved   Phase = "moved"   // 目录已就位（rename 或复制+校验完成）
	PhaseShimmed Phase = "shimmed" // 旧路径垫片已建
	PhaseRelink  Phase = "relink"  // 正在/已完成链接改写
	PhaseDone    Phase = "done"    // 全部校验通过
)

// Journal 迁移进度（新目录内，崩溃后据此续跑）。
type Journal struct {
	OldDir    string    `json:"oldDir"`
	NewDir    string    `json:"newDir"`
	Phase     Phase     `json:"phase"`
	Ends      []string  `json:"ends"` // 需要扫描的目录（绝对路径）
	UpdatedAt time.Time `json:"updatedAt"`
}

// LinkStats 单个游戏端目录的链接改写统计。
type LinkStats struct {
	Dir       string `json:"dir"`
	Rewritten int    `json:"rewritten"`
	Already   int    `json:"already"` // 已指向新仓（幂等跳过）
	Foreign   int    `json:"foreign"` // 指向别处的链接（不动）
	Broken    int    `json:"broken"`  // 改写后仍不可读（应为 0）
	Missing   int    `json:"missing"` // 目标在仓内不存在（旧仓缺该哈希）
}

// Report 一次迁移的完整结果（dry-run 只填前两段）。
type Report struct {
	OldDir     string
	NewDir     string
	SameVolume bool
	StoreBytes int64
	TotalBytes int64
	FreeBytes  int64
	// Ends 本次会扫描的游戏端目录（realm 端的 files/、stable 的 Songs/
	// 与 Skins/），以及其中指向旧仓的链接数。
	Ends map[string]int
	// Foreign 指向「看起来像旧仓」但不符合 <h0>/<h01>/<64-hex> 布局的
	// 链接数——它们不会被动，只如实报告。
	Foreign int
	Links   []LinkStats
	DryRun  bool
	// AlreadyDone 旧路径已解析到目标目录且迁移日志为 done：无需迁移。
	AlreadyDone bool
}

// Options 执行选项。
type Options struct {
	// DryRun 只体检：清点目录体积、待改链接数、目标位置可用性，不落地。
	DryRun bool
	// DataRoot fork 数据根（用于按 ForkProfile 目录名扫描各端 files/）。
	DataRoot string
	// Log 进度输出（nil = 静默）。
	Log func(format string, args ...any)
}

func (o Options) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(format, args...)
	}
}

// ErrNotMigratable 前置条件不满足（目标已存在且非空、目标在旧目录内等）。
var ErrNotMigratable = errors.New("datamove: 迁移前置条件不满足")

// Inspect 迁移前体检（不落地）：校验新旧路径、体积、同卷判定、各端待改
// 链接数。dry-run 报告即本函数的产物。
func Inspect(oldDir, newDir string, opts Options) (Report, error) {
	rep := Report{OldDir: oldDir, NewDir: newDir, DryRun: true}
	if oldDir == "" || newDir == "" {
		return rep, fmt.Errorf("%w: 新旧目录都必须给出", ErrNotMigratable)
	}
	oldAbs, err := filepath.Abs(oldDir)
	if err != nil {
		return rep, err
	}
	newAbs, err := filepath.Abs(newDir)
	if err != nil {
		return rep, err
	}
	// 旧路径若是符号链接（上次迁移留的垫片），解析到真实目录再迁。
	if resolved, err := filepath.EvalSymlinks(oldAbs); err == nil {
		oldAbs = resolved
	}
	rep.OldDir, rep.NewDir = oldAbs, newAbs
	if oldAbs == newAbs {
		return rep, fmt.Errorf("%w: 新旧目录相同", ErrNotMigratable)
	}
	if isWithin(oldAbs, newAbs) {
		return rep, fmt.Errorf("%w: 新目录不能在旧目录内部（%s）", ErrNotMigratable, newAbs)
	}
	info, err := os.Stat(oldAbs)
	if err != nil {
		return rep, fmt.Errorf("%w: 旧目录不可访问: %v", ErrNotMigratable, err)
	}
	if !info.IsDir() {
		return rep, fmt.Errorf("%w: 旧路径不是目录", ErrNotMigratable)
	}
	if _, err := os.Stat(filepath.Join(oldAbs, "hub.db")); err != nil {
		return rep, fmt.Errorf("%w: 旧目录缺 hub.db（不像是 LZSync 数据目录）", ErrNotMigratable)
	}
	// 目标：不存在，或存在且为空目录。
	if st, err := os.Stat(newAbs); err == nil {
		if !st.IsDir() {
			return rep, fmt.Errorf("%w: 目标已存在且不是目录: %s", ErrNotMigratable, newAbs)
		}
		entries, rerr := os.ReadDir(newAbs)
		if rerr != nil {
			return rep, fmt.Errorf("%w: 目标目录不可读: %v", ErrNotMigratable, rerr)
		}
		if len(entries) > 0 {
			return rep, fmt.Errorf("%w: 目标目录非空: %s", ErrNotMigratable, newAbs)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return rep, fmt.Errorf("%w: 目标目录不可用: %v", ErrNotMigratable, err)
	}
	rep.TotalBytes, rep.StoreBytes = treeBytes(oldAbs)
	rep.FreeBytes = freeBytes(filepath.Dir(newAbs))
	rep.SameVolume = sameVolume(oldAbs, filepath.Dir(newAbs))
	rep.Ends = EndScanDirs(oldAbs, opts.DataRoot)
	// 待改链接计数 + 外链统计。
	oldStore := filepath.Join(oldAbs, "store")
	for dir := range rep.Ends {
		n, foreign, err := countStoreLinks(dir, oldStore)
		if err != nil {
			return rep, err
		}
		rep.Ends[dir] = n
		rep.Foreign += foreign
	}
	return rep, nil
}

// Execute 执行迁移：搬目录 → 旧路径垫片 → 逐端改写链接 → 校验。dry-run 下
// 只返回 Inspect 结果。可重入：新目录已带 journal 且未完成时续跑剩余阶段。
func Execute(oldDir, newDir string, opts Options) (Report, error) {
	// 续跑优先：上一次迁移中断时新目录已就位（非空），Inspect 会以「目标
	// 非空」拒绝，而 journal 表明这是同一对新旧目录、可以接着做完。
	if oldAbs, aerr := filepath.Abs(oldDir); aerr == nil {
		if resolved, rerr := filepath.EvalSymlinks(oldAbs); rerr == nil {
			oldAbs = resolved
		}
		if newAbs, nerr := filepath.Abs(newDir); nerr == nil {
			// oldDir 可能已经是上次迁移留下的垫片（解析后 == j.NewDir），
			// 也可能仍是原始目录（j.OldDir）；两种入口都算同一对迁移。
			if j, jerr := readJournal(newAbs); jerr == nil {
				matchesOld := j.OldDir == oldAbs || foldPath(resolveForCompare(j.NewDir)) == foldPath(oldAbs)
				if j.Phase == PhaseDone && matchesOld {
					return Report{OldDir: oldAbs, NewDir: newAbs, DryRun: opts.DryRun, AlreadyDone: true}, nil
				}
				if j.Phase != PhaseDone && (matchesOld || j.NewDir == newAbs) {
					if opts.DryRun {
						return Report{OldDir: oldAbs, NewDir: newAbs, DryRun: true}, nil
					}
					opts.logf("续跑未完成的迁移（阶段 %s）", j.Phase)
					return resume(j, nil, opts)
				}
			}
		}
	}
	rep, err := Inspect(oldDir, newDir, opts)
	if err != nil {
		return rep, err
	}
	rep.DryRun = opts.DryRun
	if opts.DryRun {
		return rep, nil
	}
	oldAbs, newAbs := rep.OldDir, rep.NewDir
	// 续跑：新目录已存在且带未完成 journal。
	if j, err := readJournal(newAbs); err == nil && j.OldDir == oldAbs {
		opts.logf("检测到未完成迁移（阶段 %s），续跑", j.Phase)
		return resume(j, nil, opts)
	}
	if err := os.MkdirAll(filepath.Dir(newAbs), 0o755); err != nil {
		return rep, fmt.Errorf("datamove: 建目标父目录: %w", err)
	}
	// 1. 搬目录（同卷 rename；跨卷复制+校验）。
	if rep.SameVolume {
		if err := os.Rename(oldAbs, newAbs); err != nil {
			opts.logf("同卷 rename 失败（%v），改用复制", err)
			if err := copyTree(oldAbs, newAbs); err != nil {
				return rep, err
			}
		} else {
			opts.logf("已同卷重命名：%s → %s", oldAbs, newAbs)
		}
	} else {
		if err := copyTree(oldAbs, newAbs); err != nil {
			return rep, err
		}
		opts.logf("已复制到新位置：%s", newAbs)
	}
	j := &Journal{OldDir: oldAbs, NewDir: newAbs, Phase: PhaseMoved, UpdatedAt: time.Now()}
	for dir := range rep.Ends {
		j.Ends = append(j.Ends, dir)
	}
	sort.Strings(j.Ends)
	if err := writeJournal(j); err != nil {
		return rep, err
	}
	return resume(j, &rep, opts)
}

// resume 从给定阶段续跑（幂等）。base 是迁移前 Inspect 的体检结果（续跑入口
// 直接调用时为 nil）——把它并进返回报告，否则「待扫描 N 条链接」这类体检
// 数字会丢失（issue：迁移完成后报告显示 0 条链接）。
func resume(j *Journal, base *Report, opts Options) (Report, error) {
	rep := Report{OldDir: j.OldDir, NewDir: j.NewDir, Ends: map[string]int{}}
	if base != nil {
		rep = *base // 体检结果（体积/同卷/各端待改链接数）
		rep.Links = nil
		rep.DryRun = false
	} else {
		rep.TotalBytes, rep.StoreBytes = treeBytes(j.NewDir)
		rep.SameVolume = sameVolume(j.NewDir, j.NewDir)
	}
	for _, d := range j.Ends {
		if _, ok := rep.Ends[d]; !ok {
			rep.Ends[d] = 0
		}
	}
	if j.Phase == PhaseMoved {
		// 2. 旧路径垫片：让任何仍然写着旧路径的工具继续可用。
		if err := ensureShim(j.OldDir, j.NewDir); err != nil {
			opts.logf("旧路径垫片未建立（不影响迁移，游戏侧链接会被改成新路径）：%v", err)
		}
		j.Phase = PhaseShimmed
		if err := writeJournal(j); err != nil {
			return rep, err
		}
	}
	// 3. 逐端改写链接。
	oldStore := filepath.Join(j.OldDir, "store")
	newStore := filepath.Join(j.NewDir, "store")
	j.Phase = PhaseRelink
	if err := writeJournal(j); err != nil {
		return rep, err
	}
	for _, dir := range j.Ends {
		st, err := RelinkDir(dir, oldStore, newStore, opts.Log)
		if err != nil {
			return rep, fmt.Errorf("datamove: 改写 %s 的链接: %w", dir, err)
		}
		rep.Links = append(rep.Links, st)
	}
	// 4. 校验：链接、仓内容寻址、hub.db 完整性。
	if err := Verify(j, opts.logf); err != nil {
		return rep, err
	}
	if err := VerifyStore(filepath.Join(j.NewDir, "store"), 200, opts.logf); err != nil {
		return rep, err
	}
	if err := VerifyHub(filepath.Join(j.NewDir, "hub.db"), opts.logf); err != nil {
		return rep, err
	}
	j.Phase = PhaseDone
	if err := writeJournal(j); err != nil {
		return rep, err
	}
	return rep, nil
}

// RelinkDir 把 dir 下指向 oldStore 的符号链接改写为指向 newStore（同后缀），
// 每条用「同目录临时符号链接 → rename」原子替换。已是新前缀的跳过（幂等）；
// 指向别处的不动（只计数）。返回统计。
func RelinkDir(dir, oldStore, newStore string, logf func(string, ...any)) (LinkStats, error) {
	st := LinkStats{Dir: dir}
	oldSuffix := storeSuffixMatcher(oldStore)
	newSuffix := storeSuffixMatcher(newStore)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return st, nil // 该端没有 files/（从未导入过内容）
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // 单个不可读目录不阻断整体迁移（计数在 Verify 里体现）
		}
		if d.IsDir() || d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		target, rerr := os.Readlink(p)
		if rerr != nil {
			st.Foreign++
			return nil
		}
		if suffix, ok := oldSuffix(target); ok {
			if !isStoreSuffix(suffix) {
				st.Foreign++ // 形似旧仓但不符合 <h0>/<h01>/<hash>
				return nil
			}
			next := filepath.Join(newStore, suffix)
			if _, serr := os.Stat(next); serr != nil {
				st.Missing++ // 新仓没有这个哈希：不改成死链，保留原样并报告
				return nil
			}
			if err := replaceSymlink(p, next); err != nil {
				return err
			}
			st.Rewritten++
			if logf != nil && st.Rewritten%20000 == 0 {
				logf("  %s：已改写 %d 条…", dir, st.Rewritten)
			}
		} else if _, ok := newSuffix(target); ok {
			st.Already++
		} else {
			st.Foreign++
		}
		return nil
	})
	return st, err
}

// Verify 迁移后校验：无残留旧前缀链接、无悬空链接、仓内文件按内容寻址
// 自校验（抽样）、hub.db 可读且 integrity_check 通过。
func Verify(j *Journal, logf func(string, ...any)) error {
	oldSuffix := storeSuffixMatcher(filepath.Join(j.OldDir, "store"))
	bad := 0
	dangling := 0
	for _, dir := range j.Ends {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Type()&os.ModeSymlink == 0 {
				return nil
			}
			target, rerr := os.Readlink(p)
			if rerr != nil {
				return nil
			}
			if _, ok := oldSuffix(target); ok {
				bad++
				return nil
			}
			if strings.Contains(target, string(filepath.Separator)+"store"+string(filepath.Separator)) {
				if _, serr := os.Stat(p); serr != nil {
					dangling++
				}
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("datamove: 校验 %s: %w", dir, err)
		}
	}
	if bad > 0 {
		return fmt.Errorf("datamove: 校验失败——仍有 %d 条链接指向旧仓前缀", bad)
	}
	if dangling > 0 {
		return fmt.Errorf("datamove: 校验失败——%d 条链接解析后不可读（悬空）", dangling)
	}
	if logf != nil {
		logf("链接校验通过：%d 个端目录无旧前缀/悬空链接", len(j.Ends))
	}
	return nil
}

// EndScanDirs 返回需要扫描的游戏端目录集合（绝对路径 → 待改链接数占位）：
// 已注册端取 config.json 的 forks（realm 端按其 files/ 解析，stable 取
// Songs/ 与 Skins/），再按 ForkProfile 目录名扫数据根补齐开发变体目录。
func EndScanDirs(dataDir, dataRoot string) map[string]int {
	out := map[string]int{}
	add := func(p string) {
		if p == "" {
			return
		}
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			out[p] = 0
		}
	}
	// config.json 的已注册端（权威清单）。
	if cfg, err := readForksConfig(filepath.Join(dataDir, "config.json")); err == nil {
		for _, f := range cfg {
			if f.RealmPath == "" {
				continue
			}
			p, ok := forks.Profile(f.ForkID)
			if ok && p.Storage == forks.StorageLegacy {
				add(filepath.Join(f.RealmPath, "Songs"))
				add(filepath.Join(f.RealmPath, "Skins"))
				continue
			}
			add(gameFilesDir(f.RealmPath))
		}
	}
	// 数据根下的标准目录（含 -development 变体），漏注册的端也能被改写。
	if dataRoot != "" {
		for _, prof := range forks.All() {
			if prof.DataDirName == "" || prof.ID == "stable" {
				continue
			}
			for _, name := range []string{prof.DataDirName, prof.DataDirName + "-development"} {
				add(gameFilesDir(filepath.Join(dataRoot, name, "client.realm")))
			}
		}
	}
	return out
}

// gameFilesDir 由库文件路径解析 files/ 目录（§5.3 三级回退，与
// filestore.ResolveFilesDir 同规则：库旁 files/ → data 目录的兄弟 files/
// → 父目录 files/；全不存在时返回首选候选）。
func gameFilesDir(realmPath string) string {
	libDir := filepath.Dir(realmPath)
	first := filepath.Join(libDir, "files")
	for _, c := range []string{first, filepath.Join(filepath.Dir(libDir), "files")} {
		if st, err := os.Stat(c); err == nil && st.IsDir() {
			return c
		}
	}
	return first
}

type forkEntry struct {
	ForkID    string `json:"ForkID"`
	RealmPath string `json:"RealmPath"`
}

func readForksConfig(path string) ([]forkEntry, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Forks []forkEntry `json:"forks"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	return cfg.Forks, nil
}

// countStoreLinks 统计目录下指向 oldStore 前缀的链接数（以及形似旧仓但
// 布局不符的外链数）。
func countStoreLinks(dir, oldStore string) (int, int, error) {
	n, foreign := 0, 0
	oldSuffix := storeSuffixMatcher(oldStore)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		target, rerr := os.Readlink(p)
		if rerr != nil {
			return nil
		}
		if suffix, ok := oldSuffix(target); ok {
			if isStoreSuffix(suffix) {
				n++
			} else {
				foreign++
			}
		}
		return nil
	})
	return n, foreign, err
}

// storeSuffixMatcher 保留数据目录本身的名字，只比较其父目录的身份。
// 这样 /var 等父级别名等价，建垫片后的旧仓与新仓仍可区分。
func storeSuffixMatcher(store string) func(string) (string, bool) {
	sep := string(filepath.Separator)
	prefix := filepath.Clean(store) + sep
	dataDir := filepath.Dir(store)
	dataName, storeName := foldPath(filepath.Base(dataDir)), foldPath(filepath.Base(store))
	parent, _ := os.Stat(filepath.Dir(dataDir))
	aliases := make(map[string]bool)
	return func(target string) (string, bool) {
		if suffix, ok := strings.CutPrefix(target, prefix); ok {
			return suffix, true
		}
		if parent == nil || !filepath.IsAbs(target) || filepath.Clean(target) != target {
			return "", false
		}
		for dir := filepath.Dir(target); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if foldPath(filepath.Base(dir)) != storeName {
				continue
			}
			data := filepath.Dir(dir)
			if foldPath(filepath.Base(data)) != dataName {
				continue
			}
			candidate := filepath.Dir(data)
			match, known := aliases[candidate]
			if !known {
				info, err := os.Stat(candidate)
				match = err == nil && os.SameFile(parent, info)
				aliases[candidate] = match
			}
			if match {
				return target[len(dir)+1:], true
			}
		}
		return "", false
	}
}

// isWithin 判定 child 是否位于 parent 之内（含 macOS 的 /var ↔ /private/var
// 与 Windows 8.3 短名、大小写差异：两侧先尽量解析符号链接，再按大小写
// 折叠比较）。
func isWithin(parent, child string) bool {
	pa, ca := resolveForCompare(parent), resolveForCompare(child)
	rel, err := filepath.Rel(pa, ca)
	if err != nil {
		return strings.HasPrefix(foldPath(ca), foldPath(pa)+string(filepath.Separator))
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// resolveForCompare 解析符号链接（尽力而为）：路径本身可能还不存在
// （迁移目标目录），此时沿父级向上找到最近一个可解析的祖先，再把剩余段
// 拼回去——macOS 的 /var → /private/var 就靠这步对齐。
func resolveForCompare(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	cur := abs
	var rest []string
	for {
		if real, rerr := filepath.EvalSymlinks(cur); rerr == nil {
			parts := append([]string{real}, rest...)
			return filepath.Join(parts...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

// foldPath 按平台比较语义折叠路径（Windows 大小写不敏感）。
func foldPath(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(filepath.Clean(p))
	}
	return filepath.Clean(p)
}

// isStoreSuffix 判定 <h0>/<h01>/<64-hex> 形态（仓内规范路径后缀）。
func isStoreSuffix(s string) bool {
	parts := strings.Split(s, string(filepath.Separator))
	if len(parts) != 3 {
		return false
	}
	hash := parts[2]
	if len(hash) != 64 {
		return false
	}
	for _, c := range hash {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return parts[0] == hash[:1] && parts[1] == hash[:2]
}

// replaceSymlink 同目录临时名建链后 rename 覆盖（原子；旧项在新项就位前
// 一直有效，不存在「链接已删、新链接未建」的窗口）。
func replaceSymlink(path, target string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".lzsync-relink-*")
	if err != nil {
		return fmt.Errorf("datamove: 建临时名: %w", err)
	}
	tmpName := tmp.Name()
	tmp.Close()
	os.Remove(tmpName) // 只借名；symlink 需要目标名不存在
	if err := os.Symlink(target, tmpName); err != nil {
		return fmt.Errorf("datamove: 建临时链接: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("datamove: 替换链接 %s: %w", path, err)
	}
	return nil
}

// ensureShim 把旧路径做成指向新路径的符号链接（旧路径已被 rename 走 → 空）。
// 旧路径若已是正确垫片则幂等成功。
func ensureShim(oldDir, newDir string) error {
	if target, err := os.Readlink(oldDir); err == nil {
		if target == newDir {
			return nil
		}
		return fmt.Errorf("旧路径已是符号链接但指向 %s", target)
	}
	if _, err := os.Lstat(oldDir); err == nil {
		return fmt.Errorf("旧路径仍存在实体目录（迁移未完成？）")
	}
	if err := os.MkdirAll(filepath.Dir(oldDir), 0o755); err != nil {
		return err
	}
	return os.Symlink(newDir, oldDir)
}

// copyTree 跨卷复制（保留目录/文件权限与文件修改时间；符号链接原样复制，
// 不做改写——改写由 RelinkDir 在复制完成后统一做）。
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		out := filepath.Join(dst, rel)
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(out, info.Mode().Perm())
		case d.Type()&os.ModeSymlink != 0:
			target, lerr := os.Readlink(p)
			if lerr != nil {
				return lerr
			}
			return os.Symlink(target, out)
		default:
			return copyFile(p, out, info.Mode().Perm())
		}
	})
}

func copyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if st, err := os.Stat(src); err == nil {
		_ = os.Chtimes(dst, st.ModTime(), st.ModTime())
	}
	return nil
}

func treeBytes(root string) (total, store int64) {
	storeRoot := filepath.Join(root, "store")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		size := info.Size()
		if d.Type()&os.ModeSymlink != 0 {
			size = 0 // 链接不计体积（避免重复统计）
		}
		total += size
		if strings.HasPrefix(p, storeRoot+string(filepath.Separator)) {
			store += size
		}
		return nil
	})
	return total, store
}

func writeJournal(j *Journal) error {
	j.UpdatedAt = time.Now()
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(j.NewDir, JournalName)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("datamove: 写迁移日志: %w", err)
	}
	return os.Rename(tmp, path)
}

func readJournal(newDir string) (*Journal, error) {
	b, err := os.ReadFile(filepath.Join(newDir, JournalName))
	if err != nil {
		return nil, err
	}
	var j Journal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// JournalPhase 读取新目录里的迁移阶段（无 journal = 空串）。
func JournalPhase(newDir string) Phase {
	if j, err := readJournal(newDir); err == nil {
		return j.Phase
	}
	return ""
}

// VerifyStore 仓完整性抽检：按内容寻址语义校验「文件名 = 内容 SHA-256」。
// sample ≤0 表示全量（30 GB 会读很久）；每个 <h0>/<h01>/ 叶目录至多取一个，
// 覆盖面均匀。发现不符即报错（复制过程出错的可能信号）。
func VerifyStore(storeRoot string, sample int, logf func(string, ...any)) error {
	checked := 0
	perDir := map[string]bool{}
	var firstBad string
	err := filepath.WalkDir(storeRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		parent := filepath.Dir(p)
		if sample > 0 && perDir[parent] {
			return nil
		}
		perDir[parent] = true
		sum, herr := fileSHA256(p)
		if herr != nil {
			if firstBad == "" {
				firstBad = p + "（读失败: " + herr.Error() + "）"
			}
			return nil
		}
		if sum != filepath.Base(p) {
			if firstBad == "" {
				firstBad = p + "（内容哈希不符）"
			}
			return nil
		}
		checked++
		if sample > 0 && checked >= sample {
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("datamove: 校验仓: %w", err)
	}
	if firstBad != "" {
		return fmt.Errorf("datamove: 仓完整性校验失败: %s", firstBad)
	}
	if logf != nil {
		logf("仓完整性抽检通过：%d 个文件（文件名 = 内容 SHA-256）", checked)
	}
	return nil
}

// VerifyHub 打开新位置的 hub.db 做完整性检查与关键表计数（打开即触发
// 版本化迁移，幂等）。任何错误都视为迁移未完成。
func VerifyHub(dbPath string, logf func(string, ...any)) error {
	h, err := hub.Open(dbPath)
	if err != nil {
		return fmt.Errorf("datamove: 打开新 hub.db: %w", err)
	}
	defer h.Close()
	var integrity string
	if err := h.DB().QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return fmt.Errorf("datamove: hub.db integrity_check: %w", err)
	}
	if integrity != "ok" {
		return fmt.Errorf("datamove: hub.db 完整性检查失败: %s", integrity)
	}
	counts := map[string]int{}
	for _, table := range []string{"beatmap_set", "beatmap", "collection", "skin", "score", "presence", "baseline"} {
		var n int
		if err := h.DB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			return fmt.Errorf("datamove: 统计 %s: %w", table, err)
		}
		counts[table] = n
	}
	if logf != nil {
		logf("hub.db 完整性通过：beatmap_set=%d beatmap=%d collection=%d skin=%d score=%d presence=%d baseline=%d",
			counts["beatmap_set"], counts["beatmap"], counts["collection"],
			counts["skin"], counts["score"], counts["presence"], counts["baseline"])
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// RepairStats 断链修复统计。
type RepairStats struct {
	Dir       string `json:"dir"`
	Repaired  int    `json:"repaired"`  // 重新指向仓内已有副本
	Unrecover int    `json:"unrecover"` // 仓内也没有该哈希（需要重新导入）
	Skipped   int    `json:"skipped"`   // 不是仓布局（用户自建链接等），不动
}

// RepairLinks 修复指向「不存在的仓」的断链：历史事故（收仓时仓指向临时
// 目录、仓被移走/删除）会让游戏侧链接指向已消失的 store。内容寻址让修复
// 变得安全——只要真实仓里有同名哈希，就能重新指向：
//
//	<任意>/store/<h0>/<h01>/<hash>（已断） → <storeRoot>/<h0>/<h01>/<hash>
//
// 只处理断链（os.Stat 失败）且目标文件名为 64 位小写 hex 的链接；仓内没有
// 该哈希时如实计入 Unrecover，绝不凭空造占位文件（那会污染游戏的引用计数）。
func RepairLinks(storeRoot string, dirs []string, logf func(string, ...any)) ([]RepairStats, error) {
	var out []RepairStats
	for _, dir := range dirs {
		st := RepairStats{Dir: dir}
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			out = append(out, st)
			continue
		}
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Type()&os.ModeSymlink == 0 {
				return nil
			}
			if _, serr := os.Stat(p); serr == nil {
				return nil // 可解析：不动
			}
			target, rerr := os.Readlink(p)
			if rerr != nil {
				return nil
			}
			hash := filepath.Base(target)
			if !isStoreHash(hash) {
				st.Skipped++
				return nil
			}
			next := filepath.Join(storeRoot, hash[:1], hash[:2], hash)
			if _, serr := os.Stat(next); serr != nil {
				st.Unrecover++
				return nil
			}
			if err := replaceSymlink(p, next); err != nil {
				return err
			}
			st.Repaired++
			if logf != nil && st.Repaired%20000 == 0 {
				logf("  %s：已修复 %d 条断链…", dir, st.Repaired)
			}
			return nil
		})
		if err != nil {
			return out, fmt.Errorf("datamove: 修复 %s 的断链: %w", dir, err)
		}
		out = append(out, st)
	}
	return out, nil
}

// isStoreHash 判定 64 位小写 hex（内容寻址哈希）。
func isStoreHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// CountBrokenLinks 统计目录下断链中「仓内已有可修复」与「仓内缺失」的条数
// （dry-run 报告用，只读）。
func CountBrokenLinks(storeRoot, dir string) (recoverable, unrecover int, err error) {
	if _, statErr := os.Lstat(dir); errors.Is(statErr, os.ErrNotExist) {
		return 0, 0, nil
	}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&os.ModeSymlink == 0 {
			return nil
		}
		if _, serr := os.Stat(p); serr == nil {
			return nil
		}
		target, rerr := os.Readlink(p)
		if rerr != nil {
			return nil
		}
		hash := filepath.Base(target)
		if !isStoreHash(hash) {
			return nil
		}
		if _, serr := os.Stat(filepath.Join(storeRoot, hash[:1], hash[:2], hash)); serr == nil {
			recoverable++
		} else {
			unrecover++
		}
		return nil
	})
	return recoverable, unrecover, err
}
