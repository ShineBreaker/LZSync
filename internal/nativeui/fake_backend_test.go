package nativeui

// Backend 的内存假实现：视图 / 状态机测试复用。

import (
	"errors"
	"sync"

	"lzsync/internal/appsvc"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// errCancelled 模拟后端在途调用被 CancelRun 取消后的返回。
var errCancelled = errors.New("run cancelled")

// fakeBackend Backend 的内存假实现。所有方法同步返回，字段在 mu 下读写（Go 会把它们
// 放到 goroutine 上调）。errs 按方法名注入错误；calls 记录方法名（waitCalls 等 goroutine
// 侧的调用落地）；三个 gate 非 nil 时对应方法阻塞到它关闭（测取消 / 在途重入 / 串行落盘），
// 由测试在触发调用前设好。
type fakeBackend struct {
	mu    sync.Mutex
	calls []string
	errs  map[string]error

	settings appsvc.SettingsInfo
	baseline string
	scope    appsvc.SyncScope
	advanced appsvc.AdvancedSettings
	logs     []string

	clients    []appsvc.LibraryCard
	scan       []forks.LibraryRef
	registered map[string]forks.LibraryRef // 路径 → 结果；无该键 → 未识别（ForkID 空）
	assigned   map[string]string           // 路径 → 指派的 fork ID
	removed    []string

	conflicts []appsvc.ConflictRow
	library   map[hub.EntityKind][]appsvc.LibraryItem
	units     map[string]appsvc.ConflictDetail // "kind|contentKey"
	counts    map[string]int
	covers    map[string]string

	preview     appsvc.RunPreview
	report      appsvc.RunReport
	progress    []appsvc.ProgressEvent // CommitRun 时经 hub 发出
	prepareGate chan struct{}          // Prepare* / Commit*
	disposeGate chan struct{}          // Reject* / Keep*
	saveGate    chan struct{}          // SetAdvanced / SetSyncScope
	cancelled   bool
	gateWaiting int  // 正在 gate 上等的调用数
	overlapped  bool // 同一 gate 上并发重入过

	preparedSel [][]appsvc.Selection // 每次 Prepare* 的勾选集（PrepareRun 为 nil）
	committed   []string             // CommitRun 的 runID
	rejected    []string             // "kind|contentKey"
	kept        []appsvc.Selection

	hub *ProgressHub
}

// newFakeBackend 建空假后端（计数 / 封面 / 冲突图都为空 map，可按测试填充）。
func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		errs:       map[string]error{},
		registered: map[string]forks.LibraryRef{},
		assigned:   map[string]string{},
		library:    map[hub.EntityKind][]appsvc.LibraryItem{},
		units:      map[string]appsvc.ConflictDetail{},
		counts:     map[string]int{},
		covers:     map[string]string{},
		hub:        &ProgressHub{},
	}
}

// record 记一次调用并返回该方法注入的错误。
func (f *fakeBackend) record(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	return f.errs[name]
}

// called 某方法至今的调用次数。
func (f *fakeBackend) called(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == name {
			n++
		}
	}
	return n
}

// waitGate gate 非 nil 时阻塞到它关闭；之后若已取消则返回 errCancelled。同一个 gate 上
// 同时有两个调用在等 = 并发重入，记进 overlapped 供测试断言。
func (f *fakeBackend) waitGate(gate chan struct{}) error {
	if gate != nil {
		f.mu.Lock()
		f.gateWaiting++
		if f.gateWaiting > 1 {
			f.overlapped = true
		}
		f.mu.Unlock()
		<-gate
		f.mu.Lock()
		f.gateWaiting--
		f.mu.Unlock()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cancelled {
		return errCancelled
	}
	return nil
}

// setProgress 走一轮的进度事件（测试在 CommitRun 前注入）。
func (f *fakeBackend) setProgress(evs ...appsvc.ProgressEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.progress = evs
}

// ---------- 设置 ----------

func (f *fakeBackend) Settings() (appsvc.SettingsInfo, error) {
	if err := f.record("Settings"); err != nil {
		return appsvc.SettingsInfo{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.settings, nil
}

func (f *fakeBackend) SyncScope() (appsvc.SyncScope, error) {
	if err := f.record("SyncScope"); err != nil {
		return appsvc.SyncScope{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scope, nil
}

func (f *fakeBackend) SetSyncScope(s appsvc.SyncScope) error {
	if err := f.record("SetSyncScope"); err != nil {
		return err
	}
	if err := f.waitGate(f.saveGate); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scope = s
	return nil
}

func (f *fakeBackend) Baseline() string {
	f.record("Baseline")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.baseline
}

func (f *fakeBackend) SetBaseline(forkID string) error {
	if err := f.record("SetBaseline"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.baseline = forkID
	return nil
}

func (f *fakeBackend) Advanced() (appsvc.AdvancedSettings, error) {
	if err := f.record("Advanced"); err != nil {
		return appsvc.AdvancedSettings{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.advanced, nil
}

func (f *fakeBackend) SetAdvanced(s appsvc.AdvancedSettings) error {
	if err := f.record("SetAdvanced"); err != nil {
		return err
	}
	if err := f.waitGate(f.saveGate); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.advanced = s
	return nil
}

func (f *fakeBackend) Logs(limit int) ([]string, error) {
	if err := f.record("Logs"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit < len(f.logs) {
		return f.logs[:limit], nil
	}
	return f.logs, nil
}

// ---------- 库 ----------

func (f *fakeBackend) Clients() []appsvc.LibraryCard {
	f.record("Clients")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clients
}

func (f *fakeBackend) Scan() ([]forks.LibraryRef, error) {
	if err := f.record("Scan"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scan, nil
}

func (f *fakeBackend) Register(path string) (forks.LibraryRef, error) {
	if err := f.record("Register"); err != nil {
		return forks.LibraryRef{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if ref, ok := f.registered[path]; ok {
		return ref, nil
	}
	return forks.LibraryRef{RealmPath: path, DiskVersion: 42}, nil
}

func (f *fakeBackend) AssignFork(path, forkID string) (forks.LibraryRef, error) {
	if err := f.record("AssignFork"); err != nil {
		return forks.LibraryRef{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assigned[path] = forkID
	return forks.LibraryRef{ForkID: forkID, RealmPath: path}, nil
}

func (f *fakeBackend) RemoveFork(forkID string) error {
	if err := f.record("RemoveFork"); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, forkID)
	return nil
}

func (f *fakeBackend) RestoreBackup(forkID, backupPath string) error {
	if err := f.record("RestoreBackup"); err != nil {
		return err
	}
	return nil
}

// ---------- 对比 ----------

func (f *fakeBackend) Conflicts() ([]appsvc.ConflictRow, error) {
	if err := f.record("Conflicts"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conflicts, nil
}

func (f *fakeBackend) Library(kind hub.EntityKind) ([]appsvc.LibraryItem, error) {
	if err := f.record("Library"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.library[kind], nil
}

func (f *fakeBackend) UnitConflict(kind hub.EntityKind, contentKey string) (appsvc.ConflictDetail, error) {
	if err := f.record("UnitConflict"); err != nil {
		return appsvc.ConflictDetail{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.units[string(kind)+"|"+contentKey], nil
}

func (f *fakeBackend) HubCounts() (map[string]int, error) {
	if err := f.record("HubCounts"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]int, len(f.counts))
	for k, v := range f.counts {
		out[k] = v
	}
	return out, nil
}

func (f *fakeBackend) CoverImage(contentKey string) (string, error) {
	if err := f.record("CoverImage"); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	url, ok := f.covers[contentKey]
	if !ok {
		return "", errors.New("no cover")
	}
	return url, nil
}

// ---------- 同步 ----------

func (f *fakeBackend) PrepareRun() (appsvc.RunPreview, error) {
	if err := f.record("PrepareRun"); err != nil {
		return appsvc.RunPreview{}, err
	}
	if err := f.waitGate(f.prepareGate); err != nil {
		return appsvc.RunPreview{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preparedSel = append(f.preparedSel, nil)
	return f.preview, nil
}

func (f *fakeBackend) PrepareSelected(sel []appsvc.Selection) (appsvc.RunPreview, error) {
	if err := f.record("PrepareSelected"); err != nil {
		return appsvc.RunPreview{}, err
	}
	if err := f.waitGate(f.prepareGate); err != nil {
		return appsvc.RunPreview{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preparedSel = append(f.preparedSel, sel)
	return f.preview, nil
}

func (f *fakeBackend) CommitRun(runID string) (appsvc.RunReport, error) {
	if err := f.record("CommitRun"); err != nil {
		return appsvc.RunReport{}, err
	}
	if err := f.waitGate(f.prepareGate); err != nil {
		return appsvc.RunReport{}, err
	}
	f.mu.Lock()
	f.committed = append(f.committed, runID)
	evs, rep := f.progress, f.report
	f.mu.Unlock()
	for _, ev := range evs {
		f.hub.Emit(ev)
	}
	return rep, nil
}

func (f *fakeBackend) CancelRun() {
	f.record("CancelRun")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = true
}

func (f *fakeBackend) RejectPairing(kind hub.EntityKind, contentKey string) error {
	if err := f.record("RejectPairing"); err != nil {
		return err
	}
	if err := f.waitGate(f.disposeGate); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rejected = append(f.rejected, string(kind)+"|"+contentKey)
	return nil
}

func (f *fakeBackend) KeepDifference(sel []appsvc.Selection) error {
	if err := f.record("KeepDifference"); err != nil {
		return err
	}
	if err := f.waitGate(f.disposeGate); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kept = append(f.kept, sel...)
	return nil
}

// ---------- 系统对话框 ----------

func (f *fakeBackend) PickFolder(defaultPath string) (string, error) {
	if err := f.record("PickFolder"); err != nil {
		return "", err
	}
	return "", nil
}

func (f *fakeBackend) PickFile(defaultPath string) (string, error) {
	if err := f.record("PickFile"); err != nil {
		return "", err
	}
	return "", nil
}

// ---------- 进度 ----------

func (f *fakeBackend) OnProgress(fn func(appsvc.ProgressEvent)) (off func()) {
	f.record("OnProgress")
	return f.hub.Subscribe(fn)
}
