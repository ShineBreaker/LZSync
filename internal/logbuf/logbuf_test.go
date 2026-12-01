package logbuf

import (
	"log"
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

// TestInstallCaptures log.Install 之后 log.Printf 的内容进缓冲，还原后不再进。
func TestInstallCaptures(t *testing.T) {
	prev := defaultBuf
	defaultBuf = New(10)
	t.Cleanup(func() { defaultBuf = prev })
	restore := Install()
	log.Printf("探测消息 %d", 42)
	restore()
	log.Printf("还原后消息")
	var found bool
	var sawRestored bool
	for _, l := range Default().Lines(0) {
		if strings.Contains(l, "探测消息 42") {
			found = true
		}
		if strings.Contains(l, "还原后消息") {
			sawRestored = true
		}
	}
	if !found {
		t.Fatalf("缓冲未捕获 log 输出: %v", Default().Lines(0))
	}
	if sawRestored {
		t.Fatal("还原后不应再写入缓冲")
	}
}
