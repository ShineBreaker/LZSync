// Backend：原生 UI 需要的全部后端能力（appsvc 五服务 + 系统对话框 + 进度）。
// ServicesBackend 是唯一生产实现；测试用内存 fake。页面调用后端的唯一方式是
// Go/GoErr：fn 在 goroutine 上跑，结果经 c.Post 回主线程再改 signal。

package nativeui

import (
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// Backend 页面可见的后端面。方法都可能阻塞（走 appsvc / 原生库），只能在
// Go/GoErr 的 fn 里调用；OnProgress 的回调在任意 goroutine，订阅方必须转成 c.Post。
type Backend interface {
	// 设置
	Settings() (appsvc.SettingsInfo, error)
	SyncScope() (appsvc.SyncScope, error)
	SetSyncScope(appsvc.SyncScope) error
	Baseline() string
	SetBaseline(forkID string) error
	Advanced() (appsvc.AdvancedSettings, error)
	SetAdvanced(appsvc.AdvancedSettings) error
	Logs(limit int) ([]string, error)

	// 库
	Clients() []appsvc.LibraryCard
	Scan() ([]forks.LibraryRef, error)
	Register(path string) (forks.LibraryRef, error)
	AssignFork(path, forkID string) (forks.LibraryRef, error)
	RemoveFork(forkID string) error
	RestoreBackup(forkID, backupPath string) error

	// 对比
	Conflicts() ([]appsvc.ConflictRow, error)
	Library(kind hub.EntityKind) ([]appsvc.LibraryItem, error)
	UnitConflict(kind hub.EntityKind, contentKey string) (appsvc.ConflictDetail, error)
	HubCounts() (map[string]int, error)
	CoverImage(contentKey string) (string, error)

	// 同步
	PrepareRun() (appsvc.RunPreview, error)
	PrepareSelected(sel []appsvc.Selection) (appsvc.RunPreview, error)
	CommitRun(runID string) (appsvc.RunReport, error)
	CancelRun()
	RejectPairing(kind hub.EntityKind, contentKey string) error
	KeepDifference(sel []appsvc.Selection) error

	// 系统对话框（取消返回空串不报错）
	PickFolder(defaultPath string) (string, error)
	PickFile(defaultPath string) (string, error)

	// 进度订阅；off 退订
	OnProgress(fn func(appsvc.ProgressEvent)) (off func())
}

// ProgressHub 线程安全的进度订阅表：后端在任意 goroutine Emit，订阅方各自转主线程。
type ProgressHub struct {
	mu   sync.Mutex
	next int
	subs map[int]func(appsvc.ProgressEvent)
}

// Subscribe 登记回调，返回退订函数。
func (h *ProgressHub) Subscribe(fn func(appsvc.ProgressEvent)) (off func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs == nil {
		h.subs = map[int]func(appsvc.ProgressEvent){}
	}
	id := h.next
	h.next++
	h.subs[id] = fn
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs, id)
	}
}

// Emit 向全部订阅方分发一个进度事件（在调用方 goroutine 上同步调用）。
func (h *ProgressHub) Emit(ev appsvc.ProgressEvent) {
	h.mu.Lock()
	subs := make([]func(appsvc.ProgressEvent), 0, len(h.subs))
	for _, fn := range h.subs {
		subs = append(subs, fn)
	}
	h.mu.Unlock()
	for _, fn := range subs {
		fn(ev)
	}
}

// ServicesBackend 是 Backend 的唯一生产实现：appsvc 五服务 + 对话框 + 进度分发。
type ServicesBackend struct {
	svc *appsvc.Backend
	hub *ProgressHub
}

// NewServicesBackend 包装 appsvc.Backend；main 的 ProgressSink 调 EmitProgress 分发。
func NewServicesBackend(svc *appsvc.Backend) *ServicesBackend {
	return &ServicesBackend{svc: svc, hub: &ProgressHub{}}
}

// EmitProgress 由 main 的 ProgressSink 调用（任意 goroutine）。
func (s *ServicesBackend) EmitProgress(ev appsvc.ProgressEvent) { s.hub.Emit(ev) }

// OnProgress 订阅进度；回调在任意 goroutine，页面必须转成 c.Post。
func (s *ServicesBackend) OnProgress(fn func(appsvc.ProgressEvent)) (off func()) {
	return s.hub.Subscribe(fn)
}

func (s *ServicesBackend) Settings() (appsvc.SettingsInfo, error) {
	return s.svc.Settings.Get()
}
func (s *ServicesBackend) SyncScope() (appsvc.SyncScope, error) {
	return s.svc.Settings.GetSyncScope()
}
func (s *ServicesBackend) SetSyncScope(scope appsvc.SyncScope) error {
	return s.svc.Settings.SetSyncScope(scope)
}
func (s *ServicesBackend) Baseline() string { return s.svc.Settings.GetBaseline() }
func (s *ServicesBackend) SetBaseline(forkID string) error {
	return s.svc.Settings.SetBaseline(forkID)
}
func (s *ServicesBackend) Advanced() (appsvc.AdvancedSettings, error) {
	return s.svc.Settings.GetAdvanced()
}
func (s *ServicesBackend) SetAdvanced(a appsvc.AdvancedSettings) error {
	return s.svc.Settings.SetAdvanced(a)
}
func (s *ServicesBackend) Logs(limit int) ([]string, error) {
	return s.svc.Settings.GetLogs(limit)
}

func (s *ServicesBackend) Clients() []appsvc.LibraryCard { return s.svc.Library.List() }
func (s *ServicesBackend) Scan() ([]forks.LibraryRef, error) {
	return s.svc.Library.Scan()
}
func (s *ServicesBackend) Register(path string) (forks.LibraryRef, error) {
	return s.svc.Library.Register(path)
}
func (s *ServicesBackend) AssignFork(path, forkID string) (forks.LibraryRef, error) {
	return s.svc.Library.AssignFork(path, forkID)
}
func (s *ServicesBackend) RemoveFork(forkID string) error {
	return s.svc.Library.Remove(forkID)
}
func (s *ServicesBackend) RestoreBackup(forkID, backupPath string) error {
	return s.svc.Sync.RestoreBackup(forkID, backupPath)
}

func (s *ServicesBackend) Conflicts() ([]appsvc.ConflictRow, error) {
	return s.svc.Compare.ListConflicts()
}
func (s *ServicesBackend) Library(kind hub.EntityKind) ([]appsvc.LibraryItem, error) {
	return s.svc.Compare.Library(kind)
}
func (s *ServicesBackend) UnitConflict(kind hub.EntityKind, contentKey string) (appsvc.ConflictDetail, error) {
	return s.svc.Compare.UnitConflict(kind, contentKey)
}
func (s *ServicesBackend) HubCounts() (map[string]int, error) { return s.svc.Compare.HubCounts() }
func (s *ServicesBackend) CoverImage(contentKey string) (string, error) {
	return s.svc.Compare.CoverImage(contentKey)
}

func (s *ServicesBackend) PrepareRun() (appsvc.RunPreview, error) {
	return s.svc.Sync.PrepareRun()
}
func (s *ServicesBackend) PrepareSelected(sel []appsvc.Selection) (appsvc.RunPreview, error) {
	return s.svc.Sync.PrepareSelected(sel)
}
func (s *ServicesBackend) CommitRun(runID string) (appsvc.RunReport, error) {
	return s.svc.Sync.CommitRun(runID)
}
func (s *ServicesBackend) CancelRun() { s.svc.Sync.Cancel() }
func (s *ServicesBackend) RejectPairing(kind hub.EntityKind, contentKey string) error {
	return s.svc.Sync.RejectPairing(kind, contentKey)
}
func (s *ServicesBackend) KeepDifference(sel []appsvc.Selection) error {
	return s.svc.Sync.KeepDifference(sel)
}

// PickFolder 选择目录（注册客户端「选择文件夹…」）；挂在当前聚焦窗口下。
func (s *ServicesBackend) PickFolder(defaultPath string) (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: mygo.FocusedWindow(), Title: "选择文件夹",
		DefaultPath: defaultPath, Directory: true,
	})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// PickFile 选择文件（「还原…」选备份；defaultPath 开备份目录）。
func (s *ServicesBackend) PickFile(defaultPath string) (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: mygo.FocusedWindow(), Title: "选择文件",
		DefaultPath: defaultPath,
	})
	if err != nil || len(paths) == 0 {
		return "", err
	}
	return paths[0], nil
}

// Go 在 goroutine 上调用 fn，并把 (v, err) 经 c.Post 投递回主线程：view 调用
// Backend 的唯一方式。fn 里不得碰 signal / ui.Current；done 在主线程跑（事件处理
// 器语义），可在里面改 signal。
func Go[T any](c *ui.Context, fn func() (T, error), done func(v T, err error)) {
	go func() {
		v, err := fn()
		c.Post(func() { done(v, err) })
	}()
}

// GoErr 是 Go 的无返回值形态：fn 只报错。
func GoErr(c *ui.Context, fn func() error, done func(err error)) {
	Go(c, func() (struct{}, error) { return struct{}{}, fn() }, func(_ struct{}, err error) { done(err) })
}
