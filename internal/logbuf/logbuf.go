// Package logbuf 是进程内日志环形缓冲 + 可选落盘日志文件（design.md §6.4「日志查看器」）：
// 把标准库 log 与本包的分级日志旁路进内存缓冲（供设置页回看）与每日日志文件
// （<dataDir>/logs/lzsync-YYYYMMDD.log，崩溃或关闭后仍可排查）。
//
// 复用面：main 装配时 Install 把 log 输出改成「stderr + 缓冲」多路；数据目录就绪后
// InstallFile 追加每日日志文件。设置页经 SettingsService.GetLogs 读取最近行，
// AdvancedSettings.DebugLog 或环境变量 LZSYNC_DEBUG=1 打开 [DEBUG] 详尽日志。
package logbuf

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultCapacity 进程内保留的行数上限（按行计；2000 行足以覆盖完整多端同步与排查）。
const DefaultCapacity = 2000

// maxLogFiles 每日日志文件保留上限（超出按文件名清理最旧的）。
const maxLogFiles = 7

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

// debugOn 控制 Debugf 是否输出；可由设置页高级项或环境变量 LZSYNC_DEBUG=1 开启。
var debugOn atomic.Bool

// fileMu 保护当前落盘日志文件句柄、路径与基础输出流（供 Install/InstallFile 重建多路 writer）。
var (
	fileMu     sync.Mutex
	baseWriter io.Writer
	logFile    *os.File
	logPath    string
)

// Default 返回进程级缓冲（设置页读取用）。
func Default() *Buffer { return defaultBuf }

// SetDebug 切换调试日志开关。
func SetDebug(on bool) { debugOn.Store(on) }

// DebugEnabled 返回当前是否启用调试日志。
func DebugEnabled() bool { return debugOn.Load() }

// EnvDebug 返回进程启动环境变量 LZSYNC_DEBUG 是否请求开启调试日志。
func EnvDebug() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("LZSYNC_DEBUG")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// FilePath 返回当前激活的落盘日志文件路径（未开启落盘时为空）。
func FilePath() string {
	fileMu.Lock()
	defer fileMu.Unlock()
	return logPath
}

// Install 把标准库 log 的默认输出改为「原输出 + 进程缓冲（+ 已打开日志文件）」多路，
// 返回还原函数。重复调用安全。若设置了 LZSYNC_DEBUG=1 同时开启调试级别。
func Install() (restore func()) {
	if EnvDebug() {
		debugOn.Store(true)
	}
	fileMu.Lock()
	prev := log.Writer()
	baseWriter = prev
	rebuildOutputLocked()
	fileMu.Unlock()
	return func() {
		fileMu.Lock()
		baseWriter = nil
		if logFile != nil {
			_ = logFile.Close()
			logFile = nil
			logPath = ""
		}
		log.SetOutput(prev)
		fileMu.Unlock()
	}
}

// InstallFile 在 logsDir 下打开当日日志文件（lzsync-YYYYMMDD.log，追加写入）并接入
// 标准库 log 多路输出；同时清理超出保留上限的旧日志文件。失败不影响内存缓冲与主流程。
func InstallFile(logsDir string) (path string, closeFn func(), err error) {
	if strings.TrimSpace(logsDir) == "" {
		return "", func() {}, nil
	}
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		return "", func() {}, fmt.Errorf("创建日志目录 %s: %w", logsDir, err)
	}
	name := "lzsync-" + time.Now().Format("20060102") + ".log"
	path = filepath.Join(logsDir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return "", func() {}, fmt.Errorf("打开日志文件 %s: %w", path, err)
	}
	pruneOldLogs(logsDir, maxLogFiles)

	fileMu.Lock()
	if logFile != nil {
		_ = logFile.Close()
	}
	if baseWriter == nil {
		baseWriter = log.Writer()
	}
	logFile = f
	logPath = path
	rebuildOutputLocked()
	fileMu.Unlock()

	return path, func() {
		fileMu.Lock()
		if logFile == f {
			_ = logFile.Close()
			logFile = nil
			logPath = ""
			rebuildOutputLocked()
		}
		fileMu.Unlock()
	}, nil
}

// rebuildOutputLocked 按当前 baseWriter / defaultBuf / logFile 重建 log 输出多路。
func rebuildOutputLocked() {
	ws := make([]io.Writer, 0, 3)
	if baseWriter != nil {
		ws = append(ws, baseWriter)
	}
	ws = append(ws, defaultBuf)
	if logFile != nil {
		ws = append(ws, &safeFileWriter{w: logFile})
	}
	log.SetOutput(io.MultiWriter(ws...))
}

// safeFileWriter 包装文件写入：写入失败吞错（不影响 stderr 与环形缓冲）。
type safeFileWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *safeFileWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	_, _ = s.w.Write(p)
	s.mu.Unlock()
	return len(p), nil
}

// pruneOldLogs 保留 logsDir 下最近 keep 个 lzsync-*.log，清理更旧的文件。
func pruneOldLogs(logsDir string, keep int) {
	if keep <= 0 {
		return
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "lzsync-") && strings.HasSuffix(e.Name(), ".log") {
			names = append(names, e.Name())
		}
	}
	if len(names) <= keep {
		return
	}
	sort.Strings(names)
	for _, old := range names[:len(names)-keep] {
		_ = os.Remove(filepath.Join(logsDir, old))
	}
}

// Infof 记录普通行为日志（同步开始/完成、配置变更等）。
func Infof(format string, args ...any) {
	log.Printf("[INFO] "+format, args...)
}

// Warnf 记录异常但不中断流程的告警（端跳过、部分项被跳过等）。
func Warnf(format string, args ...any) {
	log.Printf("[WARN] "+format, args...)
}

// Errorf 记录错误详情（收集/投放/基线/后端错误）。
func Errorf(format string, args ...any) {
	log.Printf("[ERROR] "+format, args...)
}

// Debugf 仅在开启调试日志（DebugLog 设置或 LZSYNC_DEBUG=1）时输出详细排查信息。
func Debugf(format string, args ...any) {
	if !debugOn.Load() {
		return
	}
	log.Printf("[DEBUG] "+format, args...)
}
