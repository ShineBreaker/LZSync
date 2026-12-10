// Package guard 承载写入安全三件套（design.md §3.1）：进程守卫（S5）、
// 时间戳备份（S2）与写入后 mtime 戳（mmap 写入不更新 mtime 的坑）。
package guard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"lzsync/internal/forks"
)

// ErrGameRunning 目标游戏进程正在运行（§3.3 用户可解错误四值枚举中的
// FileInUse）：写入前必须拒绝，把「请先关闭游戏」作为一等公民提示，
// 不做等待重试写入。
var ErrGameRunning = errors.New("guard: 目标游戏进程正在运行，请先关闭游戏后再同步")

// Guard 是按进程名名单工作的进程守卫。占用探测的最强形式是「写会话打开
// 本身」（realmc.OpenDynamicReadWrite，S5）——本守卫只负责提前给出友好
// 提示。名单来自 ForkProfile.ProcessNames + 用户补充（§6.4；注意 g0v0
// 进程名为 g0v0! 带感叹号，不可想当然去掉）。
type Guard struct {
	ProcessNames []string
	// Extras 用户按端补充的进程名（forkID → 名单，§6.4）：EnsureClearFork
	// 把它并入该端 Profile.ProcessNames 一起检测；Running() 把全部补充名
	// 并入全局检测。SetExtras 可在运行期更新（设置页即时生效）。
	Extras map[string][]string

	// Enumerate 进程枚举注入缝（nil = 平台枚举）。itests 注入恒空枚举
	// 保证 hermetic：EnsureClearFork 按 ForkProfile 名单检测时，宿主机上
	// 恰好运行名单内进程（如真实的 osu!.exe）不再误拦集成测试。
	Enumerate func() map[string]bool
}

// NewGuard 创建守卫。
func NewGuard(processNames []string) *Guard {
	return &Guard{ProcessNames: processNames, Extras: map[string][]string{}}
}

// SetExtras 替换用户补充的按端进程名（nil/空 = 清空）。拷贝入参，调用方
// 持有的切片后续改动不影响守卫。
func (g *Guard) SetExtras(extras map[string][]string) {
	m := make(map[string][]string, len(extras))
	for fork, names := range extras {
		var kept []string
		for _, n := range names {
			if n = strings.TrimSpace(n); n != "" {
				kept = append(kept, n)
			}
		}
		if len(kept) > 0 {
			m[fork] = kept
		}
	}
	g.Extras = m
}

// ExtraNamesFor 某端用户补充的进程名（nil = 无）。
func (g *Guard) ExtraNamesFor(forkID string) []string {
	return g.Extras[forkID]
}

// NewNoScanGuard 返回不做进程枚举的恒放行守卫——测试的 hermetic 形态：
// 结果不吃宿主机进程现场（开发者本机恰好运行名单内进程时，走
// ForkProfile 名单的 EnsureClearFork 不再误拦用例）。生产环境用 NewGuard。
func NewNoScanGuard() *Guard {
	return &Guard{Enumerate: func() map[string]bool { return nil }}
}

// Running 返回当前正在运行的名单内进程名（全平台枚举；含用户补充的全部
// 端外名单）。返回按名排序，便于错误消息稳定可断言。
func (g *Guard) Running() []string {
	names := append([]string(nil), g.ProcessNames...)
	for _, ex := range g.Extras {
		names = append(names, ex...)
	}
	return g.RunningAmong(names)
}

// RunningAmong 返回给定进程名名单中当前正在运行的进程名（逐端守卫，
// §0-B1/G3：只检测相关 fork 的进程，别的端在跑不拦本端）。返回按名排序。
// names 为空 = 无需检测，返回 nil。
func (g *Guard) RunningAmong(names []string) []string {
	wanted := make(map[string]bool, len(names))
	for _, n := range names {
		if n != "" {
			wanted[n] = true
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	enumerate := g.Enumerate
	if enumerate == nil {
		enumerate = listProcessNames
	}
	var hit []string
	for proc := range enumerate() {
		if matchProcess(proc, wanted) {
			hit = append(hit, proc)
		}
	}
	sort.Strings(hit)
	return hit
}

// matchProcess 判断枚举到的进程名是否命中名单：精确相等；Windows 的
// tasklist 映像名自带 .exe 后缀而名单按程序集名登记（osu! vs osu!.exe），
// 故把 .exe 追加到名单名上对齐枚举名（追加方向不能反：proc 已带 .exe，
// 再加成 osu!.exe.exe 永远匹配不上名单），大小写不敏感（Win32 映像名
// 语义）。
func matchProcess(proc string, names map[string]bool) bool {
	if names[proc] {
		return true
	}
	if runtime.GOOS == "windows" {
		for n := range names {
			if strings.EqualFold(proc, n+".exe") {
				return true
			}
		}
	}
	return false
}

// EnsureClear 确认无名单内进程在运行；有则返回 ErrGameRunning
// （错误消息携带运行中进程名单）。
func (g *Guard) EnsureClear() error {
	return g.EnsureClearFor(g.ProcessNames)
}

// EnsureClearFor 只检测给定名单中的进程是否在运行（逐端守卫，§0-B1/G3）：
// 无匹配返回 nil；有匹配返回包装 ErrGameRunning 的错误并携带命中名单。
func (g *Guard) EnsureClearFor(names []string) error {
	running := g.RunningAmong(names)
	if len(running) == 0 {
		return nil
	}
	return fmt.Errorf("%w：%s", ErrGameRunning, strings.Join(running, "、"))
}

// EnsureClearFork 逐端守卫入口（§0-B1/G3）：按 forkID 的 ForkProfile.
// ProcessNames 只检测该端进程；fork 未注册（无 Profile）回落全名单
// EnsureClear——身份未知的库无法圈定进程名，保守用全名单。Profile 已知但
// ProcessNames 为空（如 delta 进程名未记录）= 该端无可检测进程，恒放行。
func (g *Guard) EnsureClearFork(forkID string) error {
	if p, ok := forks.Profile(forkID); ok {
		names := p.ProcessNames
		if ex := g.Extras[forkID]; len(ex) > 0 {
			names = append(append([]string(nil), names...), ex...)
		}
		return g.EnsureClearFor(names)
	}
	return g.EnsureClear()
}

// listProcessNames 枚举当前系统全部进程名（每进程贡献两个候选名：
// 内核进程名与 argv[0] 基名——脚本/解释器启动的进程后者更可靠）。
// 平台实现：Linux 读 /proc（无子进程开销）；darwin 走 ps；windows 走
// tasklist。枚举自身的失败按「无进程」降级（守卫是友好提示层，最强
// 占用探测在写会话打开本身，S5）。
func listProcessNames() map[string]bool {
	out := map[string]bool{}
	switch runtime.GOOS {
	case "linux":
		entries, err := os.ReadDir("/proc")
		if err != nil {
			return out
		}
		for _, e := range entries {
			if !e.IsDir() || !isAllDigits(e.Name()) {
				continue
			}
			dir := filepath.Join("/proc", e.Name())
			if b, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil {
				out[strings.TrimSpace(string(b))] = true
			}
			if b, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil && len(b) > 0 {
				// NUL 分隔，首段即 argv[0]
				argv0, _, _ := bytes.Cut(b, []byte{0})
				if len(argv0) > 0 {
					out[filepath.Base(string(argv0))] = true
				}
			}
		}
	case "darwin":
		// ps -axco command：仅输出每个进程的可执行名（无路径），逐行一条。
		if b, err := exec.Command("ps", "-axco", "command").Output(); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if name := strings.TrimSpace(line); name != "" && !strings.HasPrefix(name, "COMMAND") {
					out[name] = true
				}
			}
		}
	case "windows":
		// tasklist /FO CSV /NH：每行 "\"映像名\",\"PID\",…"。
		if b, err := exec.Command("tasklist", "/FO", "CSV", "/NH").Output(); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				fields := strings.Split(line, ",")
				if len(fields) > 0 {
					out[strings.Trim(fields[0], "\"")] = true
				}
			}
		}
	}
	return out
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// nowFunc 是时间戳备份的时钟（唯一注入缝：S2「同名绝不覆盖」分支的
// 可测性）。时间戳格式带毫秒，两次自然调用通常不撞名；固定时钟时
// 第二次备份必然撞名。
var nowFunc = time.Now

// backupStamp 是备份文件名的时间戳格式（UTC，毫秒精度）。
const backupStamp = "20060102T150405.000Z"

// Backups 是集中管理的时间戳备份目录（hub 目录布局下的 backups/，§3.4）。
type Backups struct {
	Dir string
	// Keep 每端保留份数（§6.4「备份保留策略」）：>0 时每次成功备份后把
	// 同一源文件名的最旧备份（含 .sha256）移出份数的部分删除；0 = 不清理。
	// 「写前有备份」不受影响：最新一份就是本次写入的基准。
	Keep int
	// mu 串行化备份的创建与保留清理：一轮同步的各端并行做写前备份，
	// 多端同名的库文件（client.realm）靠串行自然错开文件名。清理按源
	// 文件名分组、不分端（三个 lazer 系端的库都叫 client.realm，共用
	// 份数）：投放进行中由 hold 暂挂，否则会把对端刚建好的那份（对端
	// 本次写入的还原基准，S2）挤出保留份数。
	mu    sync.Mutex
	hold  int             // 清理暂挂层数（>0：并行投放进行中）
	dirty map[string]bool // 暂挂期间新建过备份的源文件名
}

// OpenBackups 打开（不存在则创建）备份目录。
func OpenBackups(dir string) (*Backups, error) {
	if dir == "" {
		return nil, errors.New("guard: 备份目录路径为空")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("guard: 创建备份目录 %s: %w", dir, err)
	}
	return &Backups{Dir: dir}, nil
}

// SetKeep 更新每端保留份数（设置页即时生效）。
func (b *Backups) SetKeep(n int) {
	b.mu.Lock()
	b.Keep = n
	b.mu.Unlock()
}

// HoldPrune 暂挂保留清理，直到对应的 ReleasePrune：并行投放期间各端
// 先后做写前备份，途中清理会删掉对端本次写入的还原基准。可嵌套。
func (b *Backups) HoldPrune() {
	b.mu.Lock()
	b.hold++
	b.mu.Unlock()
}

// ReleasePrune 解除一层暂挂；最后一层解除时补做暂挂期间的清理，返回
// 首个清理错误（nil = 无错或无可清理）。
func (b *Backups) ReleasePrune() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hold == 0 {
		return nil
	}
	b.hold--
	if b.hold > 0 {
		return nil // 嵌套暂挂仍在：dirty 留给最外层解除时统一结算
	}
	dirty := b.dirty
	b.dirty = nil
	if b.Keep <= 0 {
		return nil // 保留策略已关（0 = 全部保留，不清理）
	}
	var firstErr error
	for base := range dirty {
		pruned, err := b.prune(base, b.Keep)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("guard: 清理 %s 的超额备份失败: %w", base, err)
			}
			continue
		}
		if pruned > 0 {
			log.Printf("guard: 按保留策略清理 %s 的 %d 份旧备份（保留 %d）", base, pruned, b.Keep)
		}
	}
	return firstErr
}

// BackupFile 为 srcPath 生成时间戳备份（S2 写前自动备份）：复制为
// <Dir>/<文件名>.<UTC 时间戳>；已存在同名备份绝不覆盖（返回错误）；
// 目录不可写时由调用方退化为库同目录带时间戳副本。
// 毫秒级时间戳同 tick 内会撞名（测试连续两次 Backup 常见）：撞名时等
// 一毫秒重试，最多三次。「绝不覆盖」语义保留。
func (b *Backups) BackupFile(srcPath string) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	src, err := os.Open(srcPath)
	if err != nil {
		return "", fmt.Errorf("guard: 打开备份源 %s: %w", srcPath, err)
	}
	defer src.Close()
	var dst string
	var dstFile *os.File
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Millisecond)
		}
		dst = filepath.Join(b.Dir, filepath.Base(srcPath)+"."+nowFunc().UTC().Format(backupStamp))
		dstFile, err = os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("guard: 创建备份文件 %s: %w", dst, err)
		}
		// 撞名，等下一毫秒重试。
	}
	if dstFile == nil {
		return "", fmt.Errorf("guard: 同名备份已存在，绝不覆盖: %s", dst)
	}
	if _, err := io.Copy(dstFile, src); err != nil {
		dstFile.Close()
		return "", fmt.Errorf("guard: 写备份 %s: %w", dst, err)
	}
	if err := dstFile.Close(); err != nil {
		return "", fmt.Errorf("guard: 关闭备份 %s: %w", dst, err)
	}
	digest, err := hashFile(dst)
	if err != nil {
		return "", fmt.Errorf("guard: 计算备份摘要 %s: %w", srcPath, err)
	}
	if err := os.WriteFile(dst+".sha256", []byte(digest), 0o644); err != nil {
		return "", fmt.Errorf("guard: 写备份摘要 %s: %w", dst, err)
	}
	if b.Keep > 0 {
		if b.hold > 0 {
			if b.dirty == nil {
				b.dirty = map[string]bool{}
			}
			b.dirty[filepath.Base(srcPath)] = true // 解除暂挂时统一清理
		} else if pruned, err := b.prune(filepath.Base(srcPath), b.Keep); err != nil {
			return dst, fmt.Errorf("guard: 备份已生成 %s，但清理超额备份失败: %w", dst, err)
		} else if pruned > 0 {
			log.Printf("guard: 按保留策略清理 %s 的 %d 份旧备份（保留 %d）", filepath.Base(srcPath), pruned, b.Keep)
		}
	}
	return dst, nil
}

// prune 把 base 同名备份（base.<UTC 时间戳> 与其 .sha256）按时间戳降序
// 保留 keep 份，其余删除；返回删除的备份份数。时间戳字典序即时间序
// （backupStamp 定长）。
func (b *Backups) prune(base string, keep int) (int, error) {
	entries, err := os.ReadDir(b.Dir)
	if err != nil {
		return 0, err
	}
	prefix := base + "."
	var stamps []string
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, prefix) || strings.HasSuffix(n, ".sha256") ||
			strings.HasSuffix(n, ".lzsync-tmp") {
			continue
		}
		stamps = append(stamps, strings.TrimPrefix(n, prefix))
	}
	sort.Sort(sort.Reverse(sort.StringSlice(stamps)))
	if len(stamps) <= keep {
		return 0, nil // 还没攒够保留份数
	}
	removed := 0
	for _, st := range stamps[keep:] {
		if err := os.Remove(filepath.Join(b.Dir, prefix+st)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		if err := os.Remove(filepath.Join(b.Dir, prefix+st+".sha256")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, err
		}
		removed++
	}
	return removed, nil
}

func (b *Backups) validateBackupPath(path string) error {
	if b == nil || b.Dir == "" {
		return errors.New("guard: 未配置备份目录")
	}
	root, err := filepath.EvalSymlinks(b.Dir)
	if err != nil {
		return fmt.Errorf("guard: 解析备份目录 %s: %w", b.Dir, err)
	}
	candidate, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("guard: 解析备份路径 %s: %w", path, err)
	}
	info, err := os.Lstat(candidate)
	if err != nil {
		return fmt.Errorf("guard: 检查备份 %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("guard: 备份必须是受控目录内的普通文件: %s", path)
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return fmt.Errorf("guard: 解析备份路径 %s: %w", path, err)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("guard: 备份路径必须位于备份目录内: %s", path)
	}
	digestPath := candidate + ".sha256"
	digestInfo, err := os.Lstat(digestPath)
	if err != nil {
		return fmt.Errorf("guard: 检查备份摘要 %s: %w", digestPath, err)
	}
	if digestInfo.Mode()&os.ModeSymlink != 0 || !digestInfo.Mode().IsRegular() {
		return fmt.Errorf("guard: 备份摘要必须是普通文件: %s", digestPath)
	}
	digestResolved, err := filepath.EvalSymlinks(digestPath)
	if err != nil {
		return fmt.Errorf("guard: 解析备份摘要 %s: %w", digestPath, err)
	}
	digestRel, err := filepath.Rel(root, digestResolved)
	if err != nil || digestRel == ".." || strings.HasPrefix(digestRel, ".."+string(filepath.Separator)) || filepath.IsAbs(digestRel) {
		return fmt.Errorf("guard: 备份摘要必须位于备份目录内: %s", digestPath)
	}
	return nil
}

// Restore 从 backupPath 还原到 targetPath：只接受受控备份目录内的普通文件；
// 还原前自动对 targetPath 再做一次安全备份（ezrealmsync-design §5.2），
// 校验后覆盖（临时名 + rename 原子替换——还原途中崩溃不留半份文件）。
func (b *Backups) Restore(backupPath, targetPath string) error {
	if err := b.validateBackupPath(backupPath); err != nil {
		return err
	}
	bf, err := os.Open(backupPath)
	if err != nil {
		return fmt.Errorf("guard: 打开备份 %s: %w", backupPath, err)
	}
	defer bf.Close()
	expected, err := backupDigest(backupPath)
	if err != nil {
		return err
	}
	// 还原前安全备份（目标存在时；S2 同源纪律）。
	if _, err := os.Stat(targetPath); err == nil {
		if _, err := b.BackupFile(targetPath); err != nil {
			return fmt.Errorf("guard: 还原前安全备份失败: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("guard: 检查还原目标 %s: %w", targetPath, err)
	}
	// 校验后覆盖：先整份复制到同目录临时名，再原子替换。
	tmp, err := os.CreateTemp(filepath.Dir(targetPath), ".lzsync-restore-*")
	if err != nil {
		return fmt.Errorf("guard: 建还原临时文件: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, bf); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("guard: 复制备份到临时文件: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("guard: 关闭还原临时文件: %w", err)
	}
	actual, err := hashFile(tmpName)
	if err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("guard: 校验还原临时文件: %w", err)
	}
	if actual != expected {
		os.Remove(tmpName)
		return fmt.Errorf("guard: 备份校验不符：期望 %s 实得 %s", expected, actual)
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("guard: 原子替换还原目标 %s: %w", targetPath, err)
	}
	return nil
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func backupDigest(path string) (string, error) {
	if data, err := os.ReadFile(path + ".sha256"); err == nil {
		value := strings.TrimSpace(string(data))
		if len(value) == sha256.Size*2 {
			return value, nil
		}
		return "", fmt.Errorf("guard: 备份摘要格式无效 %s", path)
	} else if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("guard: 备份缺少完整性摘要 %s", path)
	} else {
		return "", fmt.Errorf("guard: 读取备份摘要 %s: %w", path, err)
	}
}

// TouchAfterWrite 在 realm 写事务提交后更新文件 mtime：mmap 写入不更新
// mtime，快照过期判定（presence.collected_at vs 库文件 mtime）会失真
// （ezrealmsync-design §5.6）。
func TouchAfterWrite(path string) error {
	now := nowFunc()
	if err := os.Chtimes(path, now, now); err != nil {
		return fmt.Errorf("guard: 更新 mtime %s: %w", path, err)
	}
	return nil
}
