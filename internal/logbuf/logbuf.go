// Package logbuf 是进程内日志环形缓冲（design.md §6.4「日志查看器」）：
// 把标准库 log 的输出旁路进内存，供设置页回看最近若干行——不开文件、
// 不做轮转、不依赖平台日志目录，进程退出即丢弃。
//
// 复用面：main 装配时 Install 一次把 log 的默认输出改成「stderr + 缓冲」
// 多路（原有 stderr 行为不变，崩溃诊断仍可看终端）；设置页经
// SettingsService.GetLogs 读取。
package logbuf

import (
	"io"
	"log"
	"strings"
	"sync"
	"time"
)

// DefaultCapacity 保留的行数上限（每条日志可能含换行，按行计）。
const DefaultCapacity = 500

// Buffer 是固定容量的行环形缓冲，并发安全（log 可能被多 goroutine 写）。
type Buffer struct {
	mu    sync.Mutex
	lines []string
	cap   int
	// now 时间前缀时钟（测试注入；生产 time.Now）。
	now func() time.Time
}

// New 创建容量为 capacity 行的缓冲（≤0 取 DefaultCapacity）。
func New(capacity int) *Buffer {
	if capacity <= 0 {
		capacity = DefaultCapacity
	}
	return &Buffer{cap: capacity, now: time.Now}
}

// Write 实现 io.Writer：按行切分入缓冲；超容量时丢最旧的行。
func (b *Buffer) Write(p []byte) (int, error) {
	text := strings.TrimRight(string(p), "\n")
	if text == "" {
		return len(p), nil
	}
	ts := b.now().Format("15:04:05")
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, line := range strings.Split(text, "\n") {
		b.lines = append(b.lines, ts+" "+line)
	}
	if over := len(b.lines) - b.cap; over > 0 {
		b.lines = append(b.lines[:0], b.lines[over:]...)
	}
	return len(p), nil
}

// Lines 返回最近 limit 行（≤0 或超过现有行数 = 全部），按时间顺序。
func (b *Buffer) Lines(limit int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	start := 0
	if limit > 0 && limit < len(b.lines) {
		start = len(b.lines) - limit
	}
	out := make([]string, len(b.lines)-start)
	copy(out, b.lines[start:])
	return out
}

// Len 当前缓冲行数。
func (b *Buffer) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.lines)
}

// defaultBuf 进程级单例（main 装配时 Install；未安装时读取为空）。
var defaultBuf = New(DefaultCapacity)

// Default 返回进程级缓冲（设置页读取用）。
func Default() *Buffer { return defaultBuf }

// Install 把标准库 log 的默认输出改为「原 stderr + 进程缓冲」多路，返回
// 还原函数。重复调用安全（每次包裹当时的 log 输出）。
func Install() (restore func()) {
	prev := log.Writer()
	log.SetOutput(io.MultiWriter(prev, defaultBuf))
	return func() { log.SetOutput(prev) }
}
