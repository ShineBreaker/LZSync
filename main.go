// LZSync 应用装配（design.md §3.1/§3.4/§1.4）：解析平台数据目录（P-3）→
// 装配 hub/store/snapshots/backups/guard 协作依赖 → 构造 appsvc 五服务并
// BindAs 暴露给前端（M-1）→ 真实/Mock 后端切换（M-4：native 库不可用或
// LZSYNC_MOCK=1 时降级 Mock，P-2 不闪退）→ 同步进度经 mygo 事件推送（M-2）。
package main

import (
	_ "embed"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/egoist/mygo"

	"lzsync/internal/appsvc"
	"lzsync/internal/datamove"
	"lzsync/internal/filestore"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/inisettings"
	"lzsync/internal/logbuf"
)

//go:embed resources/icon.png
var iconPNG []byte

// SyncProgress 同步长任务进度事件（M-2：收集/投放执行不阻塞 UI，批级
// 进度实时推送，main.go:36 的 Tick 先例的同款机制）。
var SyncProgress = mygo.NewEvent[appsvc.ProgressEvent]("sync-progress")

// 主窗口指针：进度事件按窗口定向投递（WhenReady 前的早期事件安全丢弃）。
var mainWindow atomic.Pointer[mygo.Window]

func main() {
	// 子命令：数据目录迁移（design §3.4/§6.4）。必须在 mygo 启动前处理——
	// 迁移会把数据目录整个搬走，不能在应用已持有 hub/store 句柄时做。
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "migrate-data":
			os.Exit(runMigrateData(os.Args[2:]))
		case "repair-links":
			os.Exit(runRepairLinks(os.Args[2:]))
		}
	}
	backend := assembleBackend()

	mygo.BindAs("LibraryService", backend.Library)
	mygo.BindAs("CompareService", backend.Compare)
	mygo.BindAs("SyncService", backend.Sync)
	mygo.BindAs("ExportService", backend.Export)
	mygo.BindAs("SettingsService", backend.Settings)
	mygo.BindAs("DialogService", DialogService{})

	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "LZSync",
			Width:           1080,
			Height:          720,
			MinWidth:        720,
			MinHeight:       480,
			BackgroundColor: "light-dark(#f6f7f9, #0f1115)", // src/style.css 的 --bg
			StateKey:        "main",
			URL:             "/",
		})
		if err := win.SetIcon(iconPNG); err != nil {
			log.Printf("设置窗口图标失败: %v", err)
		}
		mainWindow.Store(win)
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// assembleBackend 装配依赖并按可用性选择真实/Mock 后端（M-4）。
func assembleBackend() *appsvc.Backend {
	// 日志查看器（design §6.4）：把 log 输出旁路进进程内环形缓冲（stderr
	// 照常输出），设置页经 SettingsService.GetLogs 回看。
	logbuf.Install()
	prog := func(ev appsvc.ProgressEvent) {
		if w := mainWindow.Load(); w != nil {
			if err := SyncProgress.Emit(w, ev); err != nil {
				log.Printf("进度事件投递失败: %v", err)
			}
		}
	}

	if os.Getenv("LZSYNC_MOCK") != "" {
		return appsvc.NewMockBackend("mock", "LZSYNC_MOCK=1 强制 Mock 后端（M-4 开发模式）", prog)
	}

	deps, err := openDeps()
	if err != nil {
		return appsvc.NewMockBackend("mock-fallback",
			fmt.Sprintf("数据目录装配失败，已降级 Mock：%s", err), prog)
	}
	backend, err := appsvc.NewRealBackend(deps, prog)
	if err != nil {
		return appsvc.NewMockBackend("mock-fallback",
			fmt.Sprintf("真实后端不可用（P-2 降级）：%s", err), prog)
	}
	return backend
}

// openDeps 解析平台数据目录（P-3）并按 §3.4 hub 目录布局装配协作依赖。
func openDeps() (appsvc.Deps, error) {
	dataDir, err := resolveDataDir()
	if err != nil {
		return appsvc.Deps{}, err
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return appsvc.Deps{}, fmt.Errorf("创建数据目录 %s: %w", dataDir, err)
	}
	h, err := hub.Open(filepath.Join(dataDir, "hub.db"))
	if err != nil {
		return appsvc.Deps{}, fmt.Errorf("打开 hub: %w", err)
	}
	store, err := filestore.Open(filepath.Join(dataDir, "store"))
	if err != nil {
		return appsvc.Deps{}, fmt.Errorf("打开内容寻址仓: %w", err)
	}
	snaps, err := forks.OpenSnapshotStore(filepath.Join(dataDir, "snapshots"))
	if err != nil {
		return appsvc.Deps{}, fmt.Errorf("打开结构档案目录: %w", err)
	}
	backupsDir := filepath.Join(dataDir, "backups")
	backups, err := guard.OpenBackups(backupsDir)
	if err != nil {
		return appsvc.Deps{}, fmt.Errorf("打开备份目录: %w", err)
	}
	// game.ini 快照仓（§5.1-M3 收集面）：开仓失败不拦主链路（ini 面是
	// 辅助面，collect 报 IniKeysCollected=0 如实呈现），只留日志。
	gameIni, giErr := inisettings.OpenStore(filepath.Join(dataDir, "gameini"))
	if giErr != nil {
		log.Printf("game.ini 快照仓不可用（本会话不含 ini 收集面）: %v", giErr)
		gameIni = nil
	}
	return appsvc.Deps{
		Hub:       h,
		Files:     filestore.NewEngine(store),
		Snapshots: snaps,
		Backups:   backups,
		Guard:     guard.NewGuard(builtinProcessNames()),
		DataRoot:  resolveDataRoot(),
		DataDir:   dataDir,
		GameIni:   gameIni,
	}, nil
}

// defaultDataDir 返回平台默认数据目录的**原始**路径（不解析符号链接）：
// 迁移子命令需要它来认出「旧路径是上次迁移留的垫片」。
func defaultDataDir() (string, error) {
	if dir := os.Getenv("LZSYNC_DATA_DIR"); dir != "" {
		return filepath.Abs(dir)
	}
	switch runtime.GOOS {
	case "windows":
		base, err := os.UserConfigDir()
		if err != nil {
			return "", fmt.Errorf("解析 %%AppData%%: %w", err)
		}
		return filepath.Join(base, "lzsync"), nil
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("解析家目录: %w", err)
		}
		return filepath.Join(home, "Library", "Application Support", "lzsync"), nil
	default:
		base := os.Getenv("XDG_DATA_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("解析家目录: %w", err)
			}
			base = filepath.Join(home, ".local", "share")
		}
		return filepath.Join(base, "lzsync"), nil
	}
}

// resolveDataDir 解析 LZSync 自有数据目录（§3.4；LZSYNC_DATA_DIR 覆盖，
// 供开发与测试）。迁移留下的旧路径垫片会被解析成真实目录。
func resolveDataDir() (string, error) {
	if dir := os.Getenv("LZSYNC_DATA_DIR"); dir != "" {
		return dir, nil
	}
	switch runtime.GOOS {
	case "windows":
		base, err := os.UserConfigDir() // %AppData%
		if err != nil {
			return "", fmt.Errorf("解析 %%AppData%%: %w", err)
		}
		return filepath.Join(base, "lzsync"), nil
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("解析家目录: %w", err)
		}
		return filepath.Join(home, "Library", "Application Support", "lzsync"), nil
	default:
		base := os.Getenv("XDG_DATA_HOME")
		if base == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", fmt.Errorf("解析家目录: %w", err)
			}
			base = filepath.Join(home, ".local", "share")
		}
		return resolvedDir(filepath.Join(base, "lzsync")), nil
	}
}

// resolvedDir 把「迁移留下的旧路径垫片」（旧路径 → 新路径的符号链接）解析
// 成真实目录：应用的一切绝对路径（尤其 store/ 与游戏侧链接目标）都应该写
// 真实位置，删掉垫片也不会断。
func resolvedDir(p string) string {
	if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeSymlink != 0 {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return real
		}
	}
	return p
}

// runRepairLinks 断链修复子命令：
//
//	lzsync repair-links [--dry-run]
//
// 把游戏侧指向「不存在的仓」的断链重新指向当前数据目录的仓（内容寻址：
// 仓内有同名哈希即可修复）。只处理断链，不改可解析的链接。
func runRepairLinks(args []string) int {
	fs := flag.NewFlagSet("repair-links", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "只统计，不修改")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "用法: lzsync repair-links [--dry-run]\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if err := guard.NewGuard(builtinProcessNames()).EnsureClear(); err != nil {
		fmt.Fprintf(os.Stderr, "修复前请关闭游戏客户端: %v\n", err)
		return 1
	}
	dataDir, err := resolveDataDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "解析数据目录失败: %v\n", err)
		return 1
	}
	storeRoot := filepath.Join(dataDir, "store")
	if _, err := os.Stat(storeRoot); err != nil {
		fmt.Fprintf(os.Stderr, "仓目录不存在: %v\n", err)
		return 1
	}
	ends := datamove.EndScanDirs(dataDir, resolveDataRoot())
	dirs := make([]string, 0, len(ends))
	for d := range ends {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	if *dry {
		// dry-run：只统计断链，不做任何改写。
		recoverable, unrecover := 0, 0
		for _, d := range dirs {
			r, u, err := datamove.CountBrokenLinks(filepath.Join(dataDir, "store"), d)
			if err != nil {
				fmt.Fprintf(os.Stderr, "统计 %s: %v\n", d, err)
				return 1
			}
			if r+u == 0 {
				continue
			}
			fmt.Printf("%-70s 可修复 %d / 仓内缺失 %d\n", d, r, u)
			recoverable += r
			unrecover += u
		}
		fmt.Printf("\n合计：可修复 %d 条，仓内缺失 %d 条（dry-run，未改动）\n", recoverable, unrecover)
		return 0
	}
	stats, err := datamove.RepairLinks(storeRoot, dirs, func(format string, a ...any) {
		fmt.Printf(format+"\n", a...)
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "修复失败: %v\n", err)
		return 1
	}
	repaired, unrecover, skipped := 0, 0, 0
	for _, st := range stats {
		if st.Repaired+st.Unrecover+st.Skipped == 0 {
			continue
		}
		fmt.Printf("%-70s 修复 %d / 无法修复 %d / 非仓链接 %d\n", st.Dir, st.Repaired, st.Unrecover, st.Skipped)
		repaired += st.Repaired
		unrecover += st.Unrecover
		skipped += st.Skipped
	}
	fmt.Printf("\n合计：修复 %d 条，无法修复 %d 条，非仓链接 %d 条\n", repaired, unrecover, skipped)
	if unrecover > 0 {
		fmt.Println("无法修复的断链说明仓内也没有该哈希：需要从对应客户端重新导入或重新收集。")
		return 1
	}
	return 0
}

// runMigrateData 数据目录迁移子命令：
//
//	lzsync migrate-data <新目录> [--dry-run]
//
// 前置要求：LZSync 主程序已退出、所有游戏客户端已关闭。dry-run 只体检
// （体积、同卷判定、各端待改写链接数），确认后再去掉 --dry-run 执行。
func runMigrateData(args []string) int {
	fs := flag.NewFlagSet("migrate-data", flag.ContinueOnError)
	dry := fs.Bool("dry-run", false, "只体检：打印体积、同卷判定与各端待改写链接数，不落地")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "用法: lzsync migrate-data <新目录> [--dry-run]\n")
		fs.PrintDefaults()
	}
	// 允许标志写在位置参数之后（`migrate-data <目录> --dry-run`）。
	var positional, flags []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
		} else {
			positional = append(positional, a)
		}
	}
	if err := fs.Parse(flags); err != nil {
		return 2
	}
	if len(positional) != 1 {
		fs.Usage()
		return 2
	}
	newDir := positional[0]
	// 用未解析符号链接的默认路径：上次迁移后它是指向新目录的垫片，
	// Execute 会解析它并识别出「这是同一对迁移的续跑」。
	oldDir, err := defaultDataDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "解析数据目录失败: %v\n", err)
		return 1
	}
	// 游戏进程守卫：迁移期间游戏若在读 files/，链接会在它眼皮底下变。
	if err := guard.NewGuard(builtinProcessNames()).EnsureClear(); err != nil {
		fmt.Fprintf(os.Stderr, "迁移前请关闭游戏客户端: %v\n", err)
		return 1
	}
	if n, err := datamove.OtherInstances("lzsync"); err == nil && n > 0 {
		fmt.Fprintf(os.Stderr, "检测到 %d 个其他 lzsync 实例在运行，请先退出主程序再迁移\n", n)
		return 1
	}
	rep, err := datamove.Execute(oldDir, newDir, datamove.Options{
		DryRun:   *dry,
		DataRoot: resolveDataRoot(),
		Log:      func(format string, a ...any) { fmt.Printf(format+"\n", a...) },
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "迁移失败（旧目录与已改写的链接都保持可用，可原样重跑）: %v\n", err)
		return 1
	}
	if rep.AlreadyDone {
		fmt.Printf("数据目录已经在该位置（迁移日志标记完成）：%s\n", rep.NewDir)
		return 0
	}
	fmt.Printf("\n数据目录: %s\n目标目录: %s\n", rep.OldDir, rep.NewDir)
	fmt.Printf("体积: 总计 %.1f GB（其中仓 %.1f GB）；%s\n",
		float64(rep.TotalBytes)/(1<<30), float64(rep.StoreBytes)/(1<<30),
		map[bool]string{true: "同一文件系统，rename 瞬时完成", false: "跨文件系统，需复制并校验"}[rep.SameVolume])
	ends := make([]string, 0, len(rep.Ends))
	for d := range rep.Ends {
		ends = append(ends, d)
	}
	sort.Strings(ends)
	fmt.Printf("待扫描的游戏端目录 %d 个：\n", len(ends))
	for _, d := range ends {
		fmt.Printf("  %-70s %d 条链接\n", d, rep.Ends[d])
	}
	if rep.Foreign > 0 {
		fmt.Printf("注意：%d 条形似旧仓但布局不符的链接不会被动（如需处理请人工检查）\n", rep.Foreign)
	}
	for _, st := range rep.Links {
		fmt.Printf("改写 %s：%d 条 → 新仓（跳过已改 %d，外链 %d，仓内缺目标 %d，改写后不可读 %d）\n",
			st.Dir, st.Rewritten, st.Already, st.Foreign, st.Missing, st.Broken)
	}
	if rep.DryRun {
		fmt.Println("\n（dry-run：未做任何改动）")
		return 0
	}
	fmt.Printf("\n迁移完成。旧路径已留作指向新目录的符号链接（可随时删除）；迁移日志见 %s\n",
		filepath.Join(rep.NewDir, datamove.JournalName))
	return 0
}

// resolveDataRoot 解析 fork 数据根（P-3：与游戏数据目录同规则）。
func resolveDataRoot() string {
	if root := os.Getenv("LZSYNC_DATA_ROOT"); root != "" {
		return root
	}
	switch runtime.GOOS {
	case "windows":
		if base, err := os.UserConfigDir(); err == nil {
			return base
		}
	case "darwin":
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, "Library", "Application Support")
		}
	default:
		if base := os.Getenv("XDG_DATA_HOME"); base != "" {
			return base
		}
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, ".local", "share")
		}
	}
	return "."
}

// builtinProcessNames 汇总四端 ForkProfile 的内置守卫名单（§6.4 用户可
// 扩展；delta 进程名未记录 T2，待运行时枚举补充）。
func builtinProcessNames() []string {
	seen := map[string]bool{}
	var names []string
	for _, p := range forks.All() {
		for _, n := range p.ProcessNames {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	sort.Strings(names)
	return names
}
