package datamove

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lzsync/internal/hub"
)

// hash 生成 64 位小写 hex 形状的假哈希（内容无关，只测链接布局）。
func hash(seed byte) string {
	const hex = "0123456789abcdef"
	b := make([]byte, 64)
	for i := range b {
		b[i] = hex[(int(seed)+i)%16]
	}
	return string(b)
}

// seedStore 在 root/store/<h0>/<h01>/<hash> 写入文件（文件名 = 内容
// SHA-256，与真实仓的内容寻址语义一致），返回哈希。
func seedStore(t *testing.T, root string, seed byte) string {
	t.Helper()
	content := []byte(fmt.Sprintf("blob-%d", seed))
	sum := sha256.Sum256(content)
	h := hex.EncodeToString(sum[:])
	dir := filepath.Join(root, "store", h[:1], h[:2])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, h), content, 0o644); err != nil {
		t.Fatal(err)
	}
	return h
}

// seedLink 在游戏侧建一条指向 store 的符号链接。
func seedLink(t *testing.T, dir, name, storeRoot, h string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	target := filepath.Join(storeRoot, h[:1], h[:2], h)
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestRelinkDir 改写：旧前缀 → 新前缀（同后缀）、已新前缀跳过、外链不动、
// 仓内缺目标时不改成死链。
func TestRelinkDir(t *testing.T) {
	base := t.TempDir()
	oldRoot := filepath.Join(base, "old")
	newRoot := filepath.Join(base, "new")
	h1 := seedStore(t, oldRoot, 1)
	// 迁移语义：新仓是旧仓的搬家结果 → h1 在新仓也有一份。
	seedStore(t, newRoot, 1)
	h2 := seedStore(t, newRoot, 2)
	hMissing := hash(9) // 两边都没有

	files := filepath.Join(base, "game", "files")
	p1 := seedLink(t, files, "a.osu", filepath.Join(oldRoot, "store"), h1)
	p2 := seedLink(t, files, "b.osu", filepath.Join(newRoot, "store"), h2)
	p3 := seedLink(t, files, "c.osu", filepath.Join(oldRoot, "store"), hMissing)
	foreignTarget := filepath.Join(base, "outside", "other.bin")
	foreign := filepath.Join(files, "d.osu")
	if err := os.Symlink(foreignTarget, foreign); err != nil {
		t.Fatal(err)
	}
	// 旧仓也补一份 h2 之外的「已被搬走一半」形态：h1 只在旧仓。
	st, err := RelinkDir(files, filepath.Join(oldRoot, "store"), filepath.Join(newRoot, "store"), nil)
	if err != nil {
		t.Fatalf("RelinkDir: %v", err)
	}
	if st.Rewritten != 1 || st.Already != 1 || st.Foreign != 1 || st.Missing != 1 {
		t.Fatalf("统计 = %+v，期望 rewritten=1 already=1 foreign=1 missing=1", st)
	}
	target, _ := os.Readlink(p1)
	if want := filepath.Join(newRoot, "store", h1[:1], h1[:2], h1); target != want {
		t.Errorf("改写后目标 = %q，期望 %q", target, want)
	}
	if target, _ := os.Readlink(p2); !strings.HasPrefix(target, filepath.Join(newRoot, "store")) {
		t.Errorf("已新前缀的链接不应被改: %q", target)
	}
	if target, _ := os.Readlink(p3); !strings.HasPrefix(target, filepath.Join(oldRoot, "store")) {
		t.Errorf("仓内缺目标的链接不应被改成死链: %q", target)
	}
	if target, _ := os.Readlink(foreign); target != foreignTarget {
		t.Errorf("外链不应被改: %q", target)
	}
	// 幂等：再跑一次什么都不改。
	st2, err := RelinkDir(files, filepath.Join(oldRoot, "store"), filepath.Join(newRoot, "store"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Rewritten != 0 {
		t.Errorf("二次改写 %d 条，期望 0（幂等）", st2.Rewritten)
	}
}

// TestInspectRejects 前置条件：新旧相同、新在旧内、旧无 hub.db、目标非空。
func TestInspectRejects(t *testing.T) {
	base := t.TempDir()
	old := filepath.Join(base, "old")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "hub.db"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		new  string
	}{
		{"相同", old},
		{"新在旧内", filepath.Join(old, "sub")},
	}
	for _, tc := range cases {
		if _, err := Inspect(old, tc.new, Options{}); err == nil {
			t.Errorf("%s：应报错", tc.name)
		}
	}
	empty := filepath.Join(base, "novel")
	if _, err := Inspect(filepath.Join(base, "missing"), empty, Options{}); err == nil {
		t.Error("旧目录不存在应报错")
	}
	notEmpty := filepath.Join(base, "nonempty")
	if err := os.MkdirAll(notEmpty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(notEmpty, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(old, notEmpty, Options{}); err == nil {
		t.Error("目标非空应报错")
	}
}

// TestExecuteFullCycle 端到端（小规模）：旧目录含 hub.db + store + 一条链接
// → 执行 → 新目录就位、旧路径成垫片、链接指向新仓且可读、journal 完成、
// 二次 Inspect 会把垫片解析到真实目录。
func TestExecuteFullCycle(t *testing.T) {
	realBase := t.TempDir()
	base := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(realBase, base); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(base, "old")
	newDir := filepath.Join(base, "new")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	// 真实 hub.db（VerifyHub 会做 integrity_check，假字节过不了）。
	h0, err := hub.Open(filepath.Join(old, "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h0.Close(); err != nil {
		t.Fatal(err)
	}
	h := seedStore(t, old, 3)
	gameDir := filepath.Join(base, "game", "files")
	link := seedLink(t, gameDir, "x.osu", filepath.Join(old, "store"), h)

	// 让 EndScanDirs 能发现该端：写一份最小 config.json。
	cfg, err := json.Marshal(map[string][]forkEntry{
		"forks": {{ForkID: "lazer", RealmPath: filepath.Join(base, "game", "client.realm")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "config.json"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Execute(old, newDir, Options{Log: t.Logf})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if rep.DryRun {
		t.Fatal("非 dry-run 的报告不应标 dry-run")
	}
	// 报告要保留迁移前的体检数字（体积与各端待改链接数），否则界面上
	// 「待扫描 N 条链接」会误显示 0。
	if rep.StoreBytes == 0 {
		t.Error("报告缺仓体积（体检数字丢失）")
	}
	if rep.Ends[gameDir] != 1 || len(rep.Links) != 1 || rep.Links[0].Rewritten != 1 {
		t.Errorf("期望体检和改写各一条链接: %v %+v", rep.Ends, rep.Links)
	}
	if _, err := os.Stat(filepath.Join(newDir, "hub.db")); err != nil {
		t.Fatalf("新目录缺 hub.db: %v", err)
	}
	if target, err := os.Readlink(old); err != nil || target != newDir {
		t.Fatalf("旧路径应为指向新目录的垫片: %q %v", target, err)
	}
	if target, err := os.Readlink(link); err != nil || target != filepath.Join(newDir, "store", h[:1], h[:2], h) {
		t.Fatalf("游戏链接应直接指向新仓: %q %v", target, err)
	}
	if got, err := os.ReadFile(link); err != nil || string(got) != "blob-3" {
		t.Fatalf("改写后链接应可读: %q %v", string(got), err)
	}
	if phase := JournalPhase(newDir); phase != PhaseDone {
		t.Fatalf("journal 阶段 = %q，期望 done", phase)
	}
	if again, err := Execute(old, newDir, Options{}); err != nil || !again.AlreadyDone {
		t.Fatalf("迁移重跑应识别已完成的日志: %+v %v", again, err)
	}
	// Inspect 对垫片路径应解析到真实目录（避免二次迁移把垫片当目录）。
	rep2, err := Inspect(old, filepath.Join(base, "new2"), Options{DataRoot: base})
	if err != nil {
		t.Fatalf("垫片路径 Inspect: %v", err)
	}
	wantReal, _ := filepath.EvalSymlinks(newDir)
	gotReal, _ := filepath.EvalSymlinks(rep2.OldDir)
	if gotReal != wantReal {
		t.Errorf("旧目录解析 = %q，期望真实目录 %q", gotReal, wantReal)
	}
}

// TestExecuteDryRun 不落地：目标不出现、旧目录原样、链接原样。
func TestExecuteDryRun(t *testing.T) {
	base := t.TempDir()
	old := filepath.Join(base, "old")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "hub.db"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := seedStore(t, old, 4)
	link := seedLink(t, filepath.Join(base, "game", "files"), "y.osu", filepath.Join(old, "store"), h)
	newDir := filepath.Join(base, "new")
	rep, err := Execute(old, newDir, Options{DryRun: true, DataRoot: base})
	if err != nil {
		t.Fatalf("Execute(dry-run): %v", err)
	}
	if !rep.DryRun || rep.StoreBytes == 0 {
		t.Fatalf("dry-run 报告 = %+v", rep)
	}
	if _, err := os.Stat(newDir); !os.IsNotExist(err) {
		t.Error("dry-run 不应创建新目录")
	}
	if target, _ := os.Readlink(link); !strings.HasPrefix(target, filepath.Join(old, "store")) {
		t.Errorf("dry-run 不应改链接: %q", target)
	}
}

// TestIsStoreSuffix 布局判定：合法三级哈希路径 true；越界/非 hex/层级不符
// false（外链保护）。
func TestIsStoreSuffix(t *testing.T) {
	h := hash(5)
	ok := filepath.Join(h[:1], h[:2], h)
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{ok, true},
		{filepath.Join("a", "b", "c"), false},
		{filepath.Join(h[:1], h[:2], "../../etc/passwd"), false},
		{"../../etc/passwd", false},
		{filepath.Join(h[:1], h[:2], strings.ToUpper(h)), false},
		{filepath.Join(h[:1], h[:2], h[:32]), false},
	} {
		if got := isStoreSuffix(tc.in); got != tc.want {
			t.Errorf("isStoreSuffix(%q) = %v，期望 %v", tc.in, got, tc.want)
		}
	}
}

// TestIsWithin 包含判定（跨平台）：子目录/自身 true；兄弟/父/绝对外路径
// false；符号链接指向的目录按真实路径比较。
func TestIsWithin(t *testing.T) {
	base := t.TempDir()
	inner := filepath.Join(base, "a", "b")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "c")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		parent, child string
		want          bool
	}{
		{filepath.Join(base, "a"), inner, true},
		{filepath.Join(base, "a"), filepath.Join(base, "a"), true},
		{filepath.Join(base, "a"), filepath.Join(base, "a2"), false},
		{filepath.Join(base, "a"), outside, false},
		{inner, base, false},
	} {
		if got := isWithin(tc.parent, tc.child); got != tc.want {
			t.Errorf("isWithin(%q, %q) = %v，期望 %v", tc.parent, tc.child, got, tc.want)
		}
	}
	// 符号链接：父目录是链接时仍按真实路径判定。
	link := filepath.Join(base, "linka")
	if err := os.Symlink(filepath.Join(base, "a"), link); err != nil {
		t.Skipf("本环境不支持符号链接: %v", err)
	}
	if !isWithin(link, inner) {
		t.Error("经符号链接的父目录应仍判定为包含")
	}
}

// TestIsWithinNonExistentChild 目标目录尚不存在时也要正确判定（macOS 的
// /var → /private/var 场景：父目录经符号链接解析，子路径保留字面量）。
func TestIsWithinNonExistentChild(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("本环境不支持符号链接: %v", err)
	}
	// 子路径不存在，父级是符号链接 → 解析后仍应判为包含。
	if !isWithin(link, filepath.Join(link, "inner", "notyet")) {
		t.Error("符号链接父目录下的不存在子路径应判为包含")
	}
	if !isWithin(real, filepath.Join(link, "inner", "notyet")) {
		t.Error("真实父目录与链接构造的子路径应判为包含")
	}
}
