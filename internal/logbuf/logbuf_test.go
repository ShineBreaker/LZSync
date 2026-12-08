package logbuf

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestBufferRing 环形语义：按行切分、超容量丢最旧、Lines 取尾部。
func TestBufferRing(t *testing.T) {
	b := New(3)
	b.now = func() time.Time { return time.Date(2026, 12, 1, 10, 2, 3, 0, time.UTC) }
	for _, s := range []string{"a\n", "b\nc\n", "\n"} {
		if _, err := b.Write([]byte(s)); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	// 空行不入缓冲（TrimRight 后为空即忽略）。
	lines := b.Lines(0)
	if len(lines) != 3 {
		t.Fatalf("行数 = %d（期望 3：a/b/c）: %v", len(lines), lines)
	}
	// 第 4 行入缓冲 → 最旧一行（a）被淘汰。
	if _, err := b.Write([]byte("d\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	lines = b.Lines(0)
	want := []string{"10:02:03 b", "10:02:03 c", "10:02:03 d"}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("lines[%d] = %q，期望 %q", i, lines[i], want[i])
		}
	}
	if got := b.Lines(1); len(got) != 1 || got[0] != want[2] {
		t.Errorf("Lines(1) = %v", got)
	}
	if got := b.Lines(99); len(got) != 3 {
		t.Errorf("Lines(99) = %d 行，期望全部 3", len(got))
	}
}

// TestInstallCaptures log.Install 之后 log.Printf 与分级日志进缓冲，还原后不再进。
func TestInstallCaptures(t *testing.T) {
	prev := defaultBuf
	defaultBuf = New(20)
	prevDebug := DebugEnabled()
	SetDebug(false)
	t.Cleanup(func() {
		defaultBuf = prev
		SetDebug(prevDebug)
	})
	restore := Install()
	log.Printf("探测消息 %d", 42)
	Infof("同步启动 %s", "lazer")
	Warnf("端跳过 %s", "delta")
	Errorf("写入失败 %s", "boom")
	Debugf("关闭时不应出现")
	SetDebug(true)
	Debugf("开启后出现 %d", 7)
	restore()
	log.Printf("还原后消息")

	joined := strings.Join(Default().Lines(0), "\n")
	for _, want := range []string{"探测消息 42", "[INFO] 同步启动 lazer", "[WARN] 端跳过 delta", "[ERROR] 写入失败 boom", "[DEBUG] 开启后出现 7"} {
		if !strings.Contains(joined, want) {
			t.Errorf("缓冲缺少 %q:\n%s", want, joined)
		}
	}
	for _, forbid := range []string{"关闭时不应出现", "还原后消息"} {
		if strings.Contains(joined, forbid) {
			t.Errorf("缓冲不应包含 %q:\n%s", forbid, joined)
		}
	}
}

// TestInstallFilePersistsAndPrunes 日志文件落盘、FilePath 返回实际路径、旧日志按上限清理。
func TestInstallFilePersistsAndPrunes(t *testing.T) {
	prev := defaultBuf
	defaultBuf = New(20)
	t.Cleanup(func() { defaultBuf = prev })

	dir := t.TempDir()
	// 预先放 8 个旧日志文件，InstallFile 后应清理最旧的。
	for _, d := range []string{"20260101", "20260102", "20260103", "20260104", "20260105", "20260106", "20260107", "20260108"} {
		if err := os.WriteFile(filepath.Join(dir, "lzsync-"+d+".log"), []byte("old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	restore := Install()
	defer restore()

	path, closeFn, err := InstallFile(dir)
	if err != nil {
		t.Fatalf("InstallFile: %v", err)
	}
	defer closeFn()

	if FilePath() != path {
		t.Fatalf("FilePath() = %q, want %q", FilePath(), path)
	}
	Infof("落盘验证 %d", 99)

	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读日志文件: %v", err)
	}
	if !strings.Contains(string(b), "[INFO] 落盘验证 99") {
		t.Fatalf("日志文件缺少写入行: %q", string(b))
	}
	// 最旧的两个文件应已被清理（8 旧 + 1 今日 = 9 → 保留 7）。
	if _, err := os.Stat(filepath.Join(dir, "lzsync-20260101.log")); !os.IsNotExist(err) {
		t.Errorf("最旧日志文件未被清理")
	}
}
