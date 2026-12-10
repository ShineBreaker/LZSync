package guard

// 单测：进程守卫（Linux 实测；darwin/windows 枚举分支仅交叉编译验证）、
// 时间戳备份（同名不覆盖、还原前安全备份、原子替换）、mtime 戳。

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGuardClearWhenNotListed(t *testing.T) {
	g := NewGuard([]string{"definitely-not-running-process-xyz"})
	if got := g.Running(); len(got) != 0 {
		t.Fatalf("Running() = %v，期望空（名单进程未运行）", got)
	}
	if err := g.EnsureClear(); err != nil {
		t.Fatalf("EnsureClear() = %v，期望 nil", err)
	}
}

func TestGuardDetectsOwnProcess(t *testing.T) {
	// go test 进程自身的可执行名（Linux：comm 与 argv[0] 基名一致），
	// 是「名单内进程正在运行」的最小可复现夹具。
	self := filepath.Base(os.Args[0])
	g := NewGuard([]string{self})
	if got := g.Running(); len(got) != 1 || got[0] != self {
		t.Fatalf("Running() = %v，期望 [%s]", got, self)
	}
	err := g.EnsureClear()
	if !errors.Is(err, ErrGameRunning) {
		t.Fatalf("EnsureClear() = %v，期望 ErrGameRunning", err)
	}
	if !strings.Contains(err.Error(), self) {
		t.Errorf("错误消息 %q 应携带运行中进程名 %s", err.Error(), self)
	}
}

func TestGuardEmptyListNeverBlocks(t *testing.T) {
	g := NewGuard(nil)
	if got := g.Running(); got != nil {
		t.Fatalf("Running() = %v，期望 nil（空名单恒放行）", got)
	}
}

// TestMatchProcess 后缀对齐表驱动（Windows 语义在 Linux 上不可达，期望
// 值按平台表达——Windows 门禁接入后于该平台真跑同一断言）。
func TestMatchProcess(t *testing.T) {
	win := runtime.GOOS == "windows"
	cases := []struct {
		name string
		proc string
		list []string
		want bool
	}{
		{"精确命中", "osu!", []string{"osu!"}, true},
		{"无关进程", "chrome", []string{"osu!"}, false},
		{"stable 名单自带 exe 精确命中", "osu!.exe", []string{"osu!.exe"}, true},
		{"exe 后缀对齐名单名", "osu!.exe", []string{"osu!"}, win},
		{"exe 后缀大小写不敏感", "EZ2LAZER.EXE", []string{"Ez2Lazer"}, win},
		{"g0v0 感叹号名对齐", "g0v0!.exe", []string{"g0v0!"}, win},
		// 回归锚：旧实现把后缀加在枚举名上（osu!.exe.exe），此方向必须恒 false。
		{"双后缀名单不命中", "osu!.exe", []string{"osu!.exe.exe"}, false},
	}
	for _, c := range cases {
		names := make(map[string]bool, len(c.list))
		for _, n := range c.list {
			names[n] = true
		}
		if got := matchProcess(c.proc, names); got != c.want {
			t.Errorf("%s: matchProcess(%q, %v) = %v，期望 %v",
				c.name, c.proc, c.list, got, c.want)
		}
	}
}

func TestBackupsBackupFileAndNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenBackups(filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatalf("OpenBackups: %v", err)
	}
	src := filepath.Join(dir, "client.realm")
	if err := os.WriteFile(src, []byte("payload-v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 固定时钟：第二次备份必然生成同名文件 → 必须报错且原件不动。
	defer func() { nowFunc = time.Now }()
	nowFunc = func() time.Time { return time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC) }

	p1, err := b.BackupFile(src)
	if err != nil {
		t.Fatalf("BackupFile: %v", err)
	}
	if filepath.Base(p1) != "client.realm.20261024T100000.000Z" {
		t.Errorf("备份名 = %q，期望时间戳形态 client.realm.20261024T100000.000Z", filepath.Base(p1))
	}
	got, err := os.ReadFile(p1)
	if err != nil || string(got) != "payload-v1" {
		t.Fatalf("备份内容 = %q, %v，期望 payload-v1", got, err)
	}
	digest, err := os.ReadFile(p1 + ".sha256")
	if err != nil || string(digest) == "" {
		t.Fatalf("备份摘要读取失败: %q, %v", digest, err)
	}

	// 同名不覆盖（S2）。
	if _, err := b.BackupFile(src); err == nil {
		t.Fatal("同名备份第二次调用应报错（绝不覆盖）")
	} else if !strings.Contains(err.Error(), "绝不覆盖") {
		t.Errorf("错误消息 %q 应说明绝不覆盖语义", err)
	}
	// 原备份内容未被触碰。
	got, _ = os.ReadFile(p1)
	if string(got) != "payload-v1" {
		t.Errorf("首份备份被改写: %q", got)
	}

	// 时钟推进 1ms → 新名，成功。
	nowFunc = func() time.Time { return time.Date(2026, 10, 24, 10, 0, 0, int(time.Millisecond), time.UTC) }
	if _, err := b.BackupFile(src); err != nil {
		t.Fatalf("毫秒推进后的备份应成功: %v", err)
	}
}

func TestBackupsRestoreMakesSafetyBackupAndReplaces(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenBackups(filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatalf("OpenBackups: %v", err)
	}
	src := filepath.Join(dir, "client.realm")
	if err := os.WriteFile(src, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	nowFunc = func() time.Time { return time.Date(2026, 10, 24, 10, 0, 0, 0, time.UTC) }
	bp, err := b.BackupFile(src)
	if err != nil {
		t.Fatal(err)
	}

	// 目标漂移后还原：还原前应自动为漂移后状态留安全备份（§5.2）。
	if err := os.WriteFile(src, []byte("drifted"), 0o644); err != nil {
		t.Fatal(err)
	}
	nowFunc = func() time.Time { return time.Date(2026, 10, 24, 11, 0, 0, 0, time.UTC) }
	if err := b.Restore(bp, src); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	got, err := os.ReadFile(src)
	if err != nil || string(got) != "before" {
		t.Fatalf("还原后内容 = %q, %v，期望 before", got, err)
	}
	// 安全备份存在且为漂移后内容。
	safety := filepath.Join(dir, "backups", "client.realm.20261024T110000.000Z")
	sg, err := os.ReadFile(safety)
	if err != nil || string(sg) != "drifted" {
		t.Fatalf("还原前安全备份 = %q, %v，期望 drifted", sg, err)
	}
}

func TestBackupsRestoreMissingTarget(t *testing.T) {
	dir := t.TempDir()
	b, _ := OpenBackups(filepath.Join(dir, "backups"))
	src := filepath.Join(dir, "client.realm")
	os.WriteFile(src, []byte("x"), 0o644)
	bp, err := b.BackupFile(src)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "elsewhere.realm")
	if err := b.Restore(bp, target); err != nil {
		t.Fatalf("还原到不存在目标应直接落位: %v", err)
	}
	got, _ := os.ReadFile(target)
	if string(got) != "x" {
		t.Errorf("还原内容 = %q，期望 x", got)
	}
}

func TestBackupsRestoreRejectsOutsideBackupDir(t *testing.T) {
	root := t.TempDir()
	b, err := OpenBackups(filepath.Join(root, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "outside.realm")
	target := filepath.Join(root, "client.realm")
	if err := os.WriteFile(source, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source+".sha256", []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("current"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(source, target); err == nil {
		t.Fatal("备份目录外的恢复源应被拒绝")
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "current" {
		t.Fatalf("拒绝目录外恢复后目标 = %q，%v，期望 current", got, err)
	}
}

func TestBackupsRestoreRejectsSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	b, err := OpenBackups(filepath.Join(root, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(b.Dir, "alias")
	if err := os.Symlink(outside, alias); err != nil {
		t.Skipf("当前平台不支持创建符号链接: %v", err)
	}
	source := filepath.Join(alias, "backup.realm")
	if err := os.WriteFile(source, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source+".sha256", []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "client.realm")
	if err := os.WriteFile(target, []byte("current"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := b.Restore(source, target); err == nil {
		t.Fatal("经中间符号链接逃逸的恢复源应被拒绝")
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "current" {
		t.Fatalf("拒绝符号链接逃逸后目标 = %q，%v，期望 current", got, err)
	}
}

func TestTouchAfterWrite(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "client.realm")
	os.WriteFile(p, []byte("x"), 0o644)
	past := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(p, past, past); err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return want }
	if err := TouchAfterWrite(p); err != nil {
		t.Fatalf("TouchAfterWrite: %v", err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if !st.ModTime().Equal(want) {
		t.Errorf("mtime = %v，期望 %v", st.ModTime(), want)
	}
}

// TestRunningAmong 逐端名单过滤（§0-B1/G3）：只有名单内进程名才计数；
// 名单外进程（测试进程自身）不误报。进程枚举不可注入（真实 /proc），
// 本测试以测试进程自身的可执行名做最小可复现夹具。
func TestRunningAmong(t *testing.T) {
	self := filepath.Base(os.Args[0])
	g := NewGuard([]string{self, "definitely-not-running-xyz"})
	// RunningAmong 只检测给定子名单：含自身命中；不含自身恒放行。
	if got := g.RunningAmong([]string{self}); len(got) != 1 || got[0] != self {
		t.Fatalf("RunningAmong(self) = %v，期望 [%s]", got, self)
	}
	if got := g.RunningAmong([]string{"definitely-not-running-xyz"}); len(got) != 0 {
		t.Fatalf("RunningAmong(未运行名) = %v，期望空", got)
	}
	if got := g.RunningAmong(nil); got != nil {
		t.Fatalf("RunningAmong(nil) = %v，期望 nil", got)
	}
	// Running() 仍是全名单口径。
	if got := g.Running(); len(got) != 1 || got[0] != self {
		t.Fatalf("Running() = %v，期望 [%s]", got, self)
	}
}

// TestEnsureClearFor 逐端守卫（§0-B1/G3）：名单外进程运行不拦；
// 名单内命中包装 ErrGameRunning 并携带名单。
func TestEnsureClearFor(t *testing.T) {
	self := filepath.Base(os.Args[0])
	g := NewGuard([]string{self})
	if err := g.EnsureClearFor([]string{"definitely-not-running-xyz"}); err != nil {
		t.Fatalf("EnsureClearFor(未运行名) = %v，期望 nil（名单外进程不拦）", err)
	}
	err := g.EnsureClearFor([]string{self})
	if !errors.Is(err, ErrGameRunning) {
		t.Fatalf("EnsureClearFor(self) = %v，期望 ErrGameRunning", err)
	}
	if !strings.Contains(err.Error(), self) {
		t.Errorf("错误消息 %q 应携带命中进程名 %s", err.Error(), self)
	}
}

// TestEnsureClearForkPerForkNames 逐端 Profile 判定（§0-B1/G3）：
// 名单内进程 = 测试进程自身——已知 fork 各自的 ProcessNames 不含它
// → 不拦；未注册 fork 回落全名单 → 命中拦截；delta（ProcessNames 未
// 记录，nil 名单）恒放行。伪造已知 fork 进程名（exec -a "osu!"）会
// 与并行跑的其他包的真实收集互相污染，不在测试里造。
func TestEnsureClearForkPerForkNames(t *testing.T) {
	self := filepath.Base(os.Args[0])
	g := NewGuard([]string{self})
	// 逐端：已知 fork 只看自己的名单——lazer 名单是 ["osu!","osu"]，
	// 不含测试进程名 → 放行。
	if err := g.EnsureClearFork("lazer"); err != nil {
		t.Fatalf("EnsureClearFork(lazer) = %v，期望 nil（名单外进程不拦）", err)
	}
	if err := g.EnsureClearFork("delta"); err != nil {
		t.Fatalf("EnsureClearFork(delta) = %v，期望 nil（delta 无可检测进程名）", err)
	}
	// 未注册 fork 回落全名单 → 测试进程自身在名单内 → 拦截。
	if err := g.EnsureClearFork("ghost-fork"); !errors.Is(err, ErrGameRunning) {
		t.Fatalf("EnsureClearFork(ghost) = %v，期望 ErrGameRunning（回落全名单）", err)
	}
}

func TestRestoreRejectsChangedBackup(t *testing.T) {
	root := t.TempDir()
	backups, err := OpenBackups(filepath.Join(root, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "client.realm")
	if err := os.WriteFile(target, []byte("current"), 0o644); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(backups.Dir, "backup.realm")
	if err := os.WriteFile(backup, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup+".sha256", []byte("0682c5f2076f099c34cfdd15a9e063849ed437a49677e6fcc5b4198c76575be5"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := backups.Restore(backup, target); err == nil {
		t.Fatal("changed backup should be rejected")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "current" {
		t.Fatalf("target changed after rejection: %q, %v", data, err)
	}
}

// TestGuardExtras 按端补充进程名（§6.4）：EnsureClearFork 并入该端
// Profile.ProcessNames 一起检测；他端不受影响；Running() 含全部补充名。
func TestGuardExtras(t *testing.T) {
	running := map[string]bool{}
	g := NewGuard([]string{"osu!"})
	g.Enumerate = func() map[string]bool { return running }
	if err := g.EnsureClearFork("delta"); err != nil {
		t.Fatalf("delta 无内置名单且无补充：应放行: %v", err)
	}
	g.SetExtras(map[string][]string{"delta": {" DeltaLazer ", ""}})
	running["DeltaLazer"] = true
	if err := g.EnsureClearFork("delta"); !errors.Is(err, ErrGameRunning) {
		t.Fatalf("delta 补充名在运行应拦: %v", err)
	}
	if err := g.EnsureClearFork("g0v0"); err != nil {
		t.Fatalf("g0v0 不受 delta 补充名影响: %v", err)
	}
	if got := g.Running(); len(got) != 1 || got[0] != "DeltaLazer" {
		t.Fatalf("Running() = %v，期望含补充名", got)
	}
	g.SetExtras(nil)
	if err := g.EnsureClearFork("delta"); err != nil {
		t.Fatalf("清空补充后应放行: %v", err)
	}
}

// TestBackupsKeep 保留策略：Keep=2 时第三次备份后最旧一份（含 .sha256）
// 被清理，最新两份保留；Keep=0 不清理。
func TestBackupsKeep(t *testing.T) {
	dir := t.TempDir()
	b, err := OpenBackups(filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "client.realm")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() { nowFunc = time.Now }()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return base }
	if _, err := b.BackupFile(src); err != nil {
		t.Fatal(err)
	}
	nowFunc = func() time.Time { return base.Add(time.Second) }
	if _, err := b.BackupFile(src); err != nil {
		t.Fatal(err)
	}
	if n := countBackups(t, b.Dir); n != 2 {
		t.Fatalf("Keep=0 时不应清理：%d 份", n)
	}
	b.Keep = 2
	nowFunc = func() time.Time { return base.Add(2 * time.Second) }
	if _, err := b.BackupFile(src); err != nil {
		t.Fatal(err)
	}
	names := listBackups(t, b.Dir)
	if len(names) != 2 || names[0] != "client.realm."+base.Add(time.Second).Format(backupStamp) ||
		names[1] != "client.realm."+base.Add(2*time.Second).Format(backupStamp) {
		t.Fatalf("保留 2 份后应为最新两份: %v", names)
	}
	if _, err := os.Stat(filepath.Join(b.Dir, names[0]+".sha256")); err != nil {
		t.Fatal("保留份的摘要应随之保留")
	}
}

func listBackups(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".sha256") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names
}

func countBackups(t *testing.T, dir string) int {
	t.Helper()
	return len(listBackups(t, dir))
}

// 一轮同步的各端并行做写前备份：创建与保留清理串行化——并发不撞名，
// 保留份数之外不残留孤儿摘要，留下的每份摘要齐全。
func TestBackupsConcurrentBackupAndPrune(t *testing.T) {
	for _, keep := range []int{0, 3} {
		src := filepath.Join(t.TempDir(), "client.realm")
		if err := os.WriteFile(src, []byte("realm"), 0o644); err != nil {
			t.Fatal(err)
		}
		b, err := OpenBackups(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		b.SetKeep(keep)
		want := 9
		if keep > 0 {
			want = keep
		}
		var wg sync.WaitGroup
		errs := make(chan error, 9)
		for i := 0; i < 9; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := b.BackupFile(src); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("Keep=%d: %v", keep, err)
		}
		names := listBackups(t, b.Dir)
		if len(names) != want {
			t.Errorf("Keep=%d: 备份 %d 份，期望 %d", keep, len(names), want)
		}
		for _, n := range names {
			if _, err := os.Stat(filepath.Join(b.Dir, n+".sha256")); err != nil {
				t.Errorf("Keep=%d: 备份 %s 的摘要缺失", keep, n)
			}
		}
		// 每份备份恰好一个主体 + 一个摘要：没有孤儿摘要。
		if total := len(allFiles(t, b.Dir)); total != len(names)*2 {
			t.Errorf("Keep=%d: 目录内 %d 个文件，期望 %d（%d 份 × 主体与摘要）", keep, total, len(names)*2, len(names))
		}
	}
}

func allFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// 保留份数大于现有份数：不清理、不越界。
func TestBackupsKeepAboveExistingCount(t *testing.T) {
	src := filepath.Join(t.TempDir(), "client.realm")
	if err := os.WriteFile(src, []byte("realm"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := OpenBackups(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b.SetKeep(5)
	if _, err := b.BackupFile(src); err != nil {
		t.Fatalf("保留份数 5 > 现有 0 份时应正常备份: %v", err)
	}
	if n := countBackups(t, b.Dir); n != 1 {
		t.Errorf("备份 %d 份，期望 1", n)
	}
}

// 并行投放途中（HoldPrune 与 ReleasePrune 之间）新建备份不触发清理：
// 否则第一份备份（对端本次写入的还原基准）会被后续端挤掉。解除暂挂时
// 补做清理（Keep=2 → 第 1 份最旧的被删，第 2/3 份保留）。
func TestBackupsHoldPruneDefersCleanup(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "client.realm")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := OpenBackups(filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	b.Keep = 2
	defer func() { nowFunc = time.Now }()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	step := 0
	nowFunc = func() time.Time {
		step++
		return base.Add(time.Duration(step) * time.Second)
	}
	b.HoldPrune()
	for i := 0; i < 3; i++ {
		if _, err := b.BackupFile(src); err != nil {
			t.Fatalf("备份 %d: %v", i, err)
		}
	}
	if n := countBackups(t, b.Dir); n != 3 {
		t.Fatalf("暂挂期间不应清理：%d 份，期望 3（第 1 份是还原基准）", n)
	}
	if err := b.ReleasePrune(); err != nil {
		t.Fatalf("ReleasePrune: %v", err)
	}
	names := listBackups(t, b.Dir)
	if len(names) != 2 {
		t.Fatalf("解除暂挂后应清理到保留份数：%v，期望 2 份", names)
	}
	oldest := "client.realm." + base.Add(time.Second).Format(backupStamp)
	for _, n := range names {
		if n == oldest {
			t.Fatalf("解除暂挂后最旧的备份 %s 应被清理，实际仍存: %v", oldest, names)
		}
	}
}

// 嵌套暂挂：内层 Release 不清理也不丢 dirty，外层才结算；未配对的多余
// Release 是无害空操作。两份备份都落在**嵌套暂挂期间**（dirty 在内层
// Release 之前就已置位——旧实现在内层 Release 把 dirty 清零，外层结算
// 不到，超量备份残留）。
func TestBackupsNestedHoldPrune(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "client.realm")
	if err := os.WriteFile(src, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	b, err := OpenBackups(filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	b.Keep = 1
	defer func() { nowFunc = time.Now }()
	base := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	step := 0
	nowFunc = func() time.Time {
		step++
		return base.Add(time.Duration(step) * time.Second)
	}
	b.HoldPrune()
	b.HoldPrune()
	for i := 0; i < 2; i++ {
		if _, err := b.BackupFile(src); err != nil {
			t.Fatalf("备份 %d: %v", i, err)
		}
	}
	if err := b.ReleasePrune(); err != nil {
		t.Fatalf("内层 Release: %v", err)
	}
	if err := b.ReleasePrune(); err != nil {
		t.Fatalf("外层 Release: %v", err)
	}
	if err := b.ReleasePrune(); err != nil {
		t.Fatalf("多余 Release: %v", err)
	}
	if n := countBackups(t, b.Dir); n != 1 {
		t.Errorf("嵌套解除后应补清理到保留份数：%d 份，期望 1", n)
	}
}
