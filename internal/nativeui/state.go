// 共享态（ui-spec.md §5）：路由、暂存处置表、一轮同步状态机、未识别客户端列表、
// 文件拖拽高亮。移植 src/state.ts：state 是各页之间的唯一共享面——页切换重建元素，
// 暂存与运行态不丢。
//
// 读访问器（StagedTable.Len/Get/All、RunState.CanStart、CoverCache.Get）内部用 Get
// 读版本 / 相位 signal：放进绑定（func()、Show、For、Dynamic）即自动跟随；在事件
// 处理器里读是无跟踪读（不报告）；唯独不要在 view 体里直接调用（Tester 会报 Untracked）。

package nativeui

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
	"lzsync/internal/logbuf"
)

// Route 侧栏路由。
type Route uint8

const (
	RouteSync Route = iota
	RouteBeatmapSets
	RouteCollections
	RouteSkins
	RouteScores
	RouteSettings
)

var routeKeys = [...]string{
	RouteSync:        "nav.sync",
	RouteBeatmapSets: "nav.beatmap_set",
	RouteCollections: "nav.collection",
	RouteSkins:       "nav.skin",
	RouteScores:      "nav.score",
	RouteSettings:    "nav.settings",
}

// TitleKey 路由的文案键。
func (r Route) TitleKey() string { return routeKeys[r] }

// Kind 资料库路由对应的实体类；非资料库路由返回 ""。
func (r Route) Kind() hub.EntityKind {
	switch r {
	case RouteBeatmapSets:
		return hub.KindBeatmapSet
	case RouteCollections:
		return hub.KindCollection
	case RouteSkins:
		return hub.KindSkin
	case RouteScores:
		return hub.KindScore
	}
	return ""
}

// AppState 全部页面共享的状态；只在主线程读写（goroutine 经 c.Post 回来）。
type AppState struct {
	Backend Backend
	Lang    *ui.Signal[Lang]
	Route   *ui.Signal[Route]
	Staged  *StagedTable
	Run     *RunState
	Inbox   *ui.Signal[[]InboxItem]
	Counts  *ui.Signal[map[string]int]
	Data    *ui.Signal[uint64] // 数据变更版本；bump 后各页重新取数
	Cover   *CoverCache
	// PendingClients 未识别文件夹（Register 返回空 ForkID / 文件拖入），等用户指认。
	PendingClients *ui.Signal[[]forks.LibraryRef]
	// DragOver 文件正拖在「＋」节点上（高亮）。
	DragOver *ui.Signal[bool]
	// ScanTried 本会话已自动扫描过一次（空列表时的引导）。
	ScanTried bool

	inboxGen  uint64 // 收件箱请求代数：迟到结果丢弃
	countsGen uint64 // 计数请求代数
}

// NewAppState 建共享态；coverBudget <= 0 → 封面缓存 64 MiB（按解码像素记账）。
func NewAppState(b Backend, coverBudget int) *AppState {
	return &AppState{
		Backend: b,
		Lang:    ui.NewSignal(LangZH),
		Route:   ui.NewSignal(RouteSync),
		Staged:  NewStagedTable(),
		Run:     NewRunState(),
		Inbox:   ui.NewSignalFunc([]InboxItem{}, func(a, b []InboxItem) bool { return slices.EqualFunc(a, b, inboxItemEqual) }),
		Counts:  ui.NewSignalFunc(map[string]int{}, maps.Equal),
		Data:    ui.NewSignal[uint64](0),
		Cover:   NewCoverCache(coverBudget),
		PendingClients: ui.NewSignalFunc([]forks.LibraryRef{}, func(a, b []forks.LibraryRef) bool {
			return slices.EqualFunc(a, b, func(x, y forks.LibraryRef) bool { return x == y })
		}),
		DragOver: ui.NewSignal(false),
	}
}

// Bump 触发一轮数据刷新（处置 / 注册 / 同步完成后各页与侧栏重取）。
func (a *AppState) Bump() {
	a.Data.Update(func(v uint64) uint64 { return v + 1 })
}

// ToastLevel toast 级别：info / ok / warn / err。
type ToastLevel uint8

const (
	ToastInfo ToastLevel = iota
	ToastOK
	ToastWarn
	ToastErr
)

// Toast 瞬态提示：err 停留 8 秒并落日志，warn 6 秒，其余 3.5-4 秒；均带关闭按钮。
// msg 为已翻译文本（T(a.Lang.Get(), …)），在事件处理器 / Post 回调里调用。
func (a *AppState) Toast(c *ui.Context, level ToastLevel, msg string) {
	a.ToastDetail(c, level, msg, "")
}

// ToastDetail 带次行详情的提示（如逐端跳过/错误原因）。
func (a *AppState) ToastDetail(c *ui.Context, level ToastLevel, title, desc string) {
	title = TrBackend(title)
	desc = TrBackend(desc)
	typ := ""
	timeout := 3500 * time.Millisecond
	switch level {
	case ToastOK:
		typ = "ok"
		timeout = 4 * time.Second
	case ToastWarn:
		typ = "warn"
		timeout = 6 * time.Second
		if desc != "" {
			logbuf.Warnf("ui: %s — %s", title, desc)
		} else {
			logbuf.Warnf("ui: %s", title)
		}
	case ToastErr:
		typ = "error"
		timeout = 8 * time.Second
		if desc != "" {
			logbuf.Errorf("ui: %s — %s", title, desc)
		} else {
			logbuf.Errorf("ui: %s", title)
		}
	}
	c.AddToast(ui.Toast{Title: title, Description: desc, Type: typ, Timeout: timeout})
}

// RegisterPaths 注册一组文件夹（「＋」选择文件夹与全局文件拖入共用）：逐个上
// goroutine；识别成功的 toast 并在结果落地后 Bump，未识别的进 PendingClients，失败 toast。
func (a *AppState) RegisterPaths(c *ui.Context, paths []string) {
	for _, path := range paths {
		Go(c, func() (forks.LibraryRef, error) { return a.Backend.Register(path) }, func(ref forks.LibraryRef, err error) {
			defer a.Bump()
			if err != nil {
				a.Toast(c, ToastErr, err.Error())
				return
			}
			if ref.ForkID != "" {
				a.Toast(c, ToastOK, T(a.Lang.Get(), "toast.registered", ref.ForkID))
				return
			}
			a.PendingClients.Update(func(v []forks.LibraryRef) []forks.LibraryRef {
				if slices.ContainsFunc(v, func(p forks.LibraryRef) bool { return p.RealmPath == ref.RealmPath }) {
					return v
				}
				return append(slices.Clone(v), forks.LibraryRef{RealmPath: ref.RealmPath, DiskVersion: ref.DiskVersion})
			})
		})
	}
}

// ---------- 暂存处置（§5：跨页存续，底部暂存条驱动） ----------

// StageAction 暂存处置动作。
type StageAction uint8

const (
	StageSelect StageAction = iota // 普通勾选：以中枢为准
	StageWinner                    // 以某端当前值为准
	StageKeep                      // 保留差异
	StageReject                    // 不是同一谱面（否决配对）
)

// StagedEntry 一条暂存项。
type StagedEntry struct {
	Kind       hub.EntityKind
	ContentKey string
	Label      string
	Action     StageAction
	Winner     string // 仅 StageWinner 非空
}

type stageKey struct {
	Kind       hub.EntityKind
	ContentKey string
}

// StagedTable 暂存处置表（结构键：Kind + ContentKey）。
type StagedTable struct {
	entries map[stageKey]StagedEntry
	version *ui.Signal[uint64]
}

// NewStagedTable 建空表。
func NewStagedTable() *StagedTable {
	return &StagedTable{entries: map[stageKey]StagedEntry{}, version: ui.NewSignal[uint64](0)}
}

// Version 表内容变更版本。
func (t *StagedTable) Version() *ui.Signal[uint64] { return t.version }

func (t *StagedTable) bump() { t.version.Update(func(v uint64) uint64 { return v + 1 }) }

// Len 暂存项数（内部读 Version，绑定内调用即跟随）。
func (t *StagedTable) Len() int {
	t.version.Get()
	return len(t.entries)
}

// Get 取一条暂存项。
func (t *StagedTable) Get(kind hub.EntityKind, contentKey string) (StagedEntry, bool) {
	t.version.Get()
	e, ok := t.entries[stageKey{Kind: kind, ContentKey: contentKey}]
	return e, ok
}

// Put 写入 / 覆盖一条暂存项。
func (t *StagedTable) Put(e StagedEntry) {
	t.entries[stageKey{Kind: e.Kind, ContentKey: e.ContentKey}] = e
	t.bump()
}

// Remove 摘除一条；不存在则不动。
func (t *StagedTable) Remove(kind hub.EntityKind, contentKey string) {
	k := stageKey{Kind: kind, ContentKey: contentKey}
	if _, ok := t.entries[k]; ok {
		delete(t.entries, k)
		t.bump()
	}
}

// PutBatch 批量写入 / 覆盖（只触发一次 signal 更新，供收件箱一键全选用）。
func (t *StagedTable) PutBatch(entries []StagedEntry) {
	if len(entries) == 0 {
		return
	}
	for _, e := range entries {
		t.entries[stageKey{Kind: e.Kind, ContentKey: e.ContentKey}] = e
	}
	t.bump()
}

// RemoveBatch 批量摘除（只触发一次 signal 更新，供收件箱取消全选用）。
func (t *StagedTable) RemoveBatch(entries []StagedEntry) {
	changed := false
	for _, e := range entries {
		k := stageKey{Kind: e.Kind, ContentKey: e.ContentKey}
		if _, ok := t.entries[k]; ok {
			delete(t.entries, k)
			changed = true
		}
	}
	if changed {
		t.bump()
	}
}

// Clear 清空（暂存条 ✕）。
func (t *StagedTable) Clear() {
	if len(t.entries) > 0 {
		clear(t.entries)
		t.bump()
	}
}

// All 全部暂存项的副本，按 Kind、ContentKey 排序。
func (t *StagedTable) All() []StagedEntry {
	t.version.Get()
	out := make([]StagedEntry, 0, len(t.entries))
	for _, e := range t.entries {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b StagedEntry) int {
		if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return cmp.Compare(a.ContentKey, b.ContentKey)
	})
	return out
}

// ---------- 一轮状态机（§3.2：idle→preparing→ready→committing→done→idle） ----------

// RunPhase 一轮同步的相位。
type RunPhase uint8

const (
	RunIdle RunPhase = iota
	RunPreparing
	RunReady
	RunCommitting
	RunDone
)

// RunSource 本轮来源：全量（库卡）或勾选（暂存条）。
type RunSource uint8

const (
	RunAll RunSource = iota
	RunSelection
)

// LaneProgress 单端两条轨道的进度（0..1）：Pull 收集方向、Write 写入方向。
type LaneProgress struct {
	Pull  float32
	Write float32
}

// RunState 一轮同步状态机。相位 / 预览 / 报告 / 轨道进度都是 signal；gen、execStaged、
// disposing 与两个定时器的取消函数只在主线程（事件处理器、After、Post 回调）读写。
type RunState struct {
	Phase     *ui.Signal[RunPhase]
	Source    *ui.Signal[RunSource]
	Total     *ui.Signal[int]                // 预览写入项合计
	Preview   *ui.Signal[*appsvc.RunPreview] // nil = 无
	Report    *ui.Signal[*appsvc.RunReport]  // nil = 无
	Lanes     *ui.Signal[map[string]LaneProgress]
	Status    *ui.Signal[string] // 当前进度消息（Pull/Write 阶段实时反馈）
	DoneFlash *ui.Signal[int]    // 完成闪示计数（暂存条「✓ N」）

	execStaged  []StagedEntry // 勾选轮已执行的暂存项（done 后从表摘除）
	disposing   bool          // 勾选轮的否决 / 保留处置链在途（取消时丢弃后续步骤）
	doneCancel  func()        // 1.8 秒闪示定时器的取消函数
	readyCancel func()        // 0 项「已是最新」2 秒定时器的取消函数
	gen         uint64        // 一轮的代数：reset 递增，上一轮迟到的回调 / 定时器按它丢弃
}

// NewRunState 建 idle 状态机。
func NewRunState() *RunState {
	return &RunState{
		Phase:     ui.NewSignal(RunIdle),
		Source:    ui.NewSignal(RunAll),
		Total:     ui.NewSignal(0),
		Preview:   ui.NewSignal[*appsvc.RunPreview](nil),
		Report:    ui.NewSignal[*appsvc.RunReport](nil),
		Lanes:     ui.NewSignalFunc(map[string]LaneProgress{}, maps.Equal),
		Status:    ui.NewSignal(""),
		DoneFlash: ui.NewSignal(0),
	}
}

// CanStart busy 期间不可起步（内部读 Phase，绑定内调用即跟随）。
func (r *RunState) CanStart() bool {
	p := r.Phase.Get()
	return p == RunIdle || p == RunDone
}

// reset 进入 preparing：清空上轮预览 / 报告 / 轨道 / 闪示（相位最后置，让读到的已是重置后的值），
// 并递增代数让上一轮迟到的回调 / 定时器作废。
func (r *RunState) reset(src RunSource) {
	r.cancelDone()
	r.cancelReady()
	r.disposing = false
	r.gen++
	r.Source.Set(src)
	r.Total.Set(0)
	r.Preview.Set(nil)
	r.Report.Set(nil)
	r.Lanes.Set(map[string]LaneProgress{})
	r.Status.Set("")
	r.DoneFlash.Set(0)
	r.Phase.Set(RunPreparing)
}

func previewTotal(p *appsvc.RunPreview) int {
	n := 0
	for _, t := range p.Targets {
		n += t.Items
	}
	return n
}

func previewSkippedItems(p *appsvc.RunPreview) int {
	n := 0
	for _, t := range p.Targets {
		for key, c := range t.Breakdown {
			if strings.HasSuffix(key, "|skip") {
				n += c
			}
		}
	}
	return n
}

func formatSkippedForks(skips []appsvc.RunSkippedFork) string {
	parts := make([]string, 0, len(skips))
	for _, sk := range skips {
		if sk.Reason != "" {
			parts = append(parts, sk.ForkID+": "+sk.Reason)
		} else {
			parts = append(parts, sk.ForkID)
		}
	}
	return strings.Join(parts, "；")
}

// StartAll 库卡主按钮：全量轮。
func (r *RunState) StartAll(c *ui.Context, a *AppState) {
	if !r.CanStart() {
		return
	}
	logbuf.Debugf("ui: StartAll 触发")
	r.reset(RunAll)
	r.prepare(c, a, a.Backend.PrepareRun)
}

// prepare 上 goroutine 预演；结果回来按代数校验（被取消 / 取代的一轮迟到结果丢弃）后
// 进 ready / fail。
func (r *RunState) prepare(c *ui.Context, a *AppState, run func() (appsvc.RunPreview, error)) {
	gen := r.gen
	Go(c, func() (*appsvc.RunPreview, error) {
		p, err := run()
		return &p, err
	}, func(p *appsvc.RunPreview, err error) {
		if gen != r.gen {
			return
		}
		if err != nil {
			r.fail(c, a, err)
			return
		}
		r.ready(c, a, p)
	})
}

// StartStaged 暂存条「同步」：先逐个否决配对（RejectPairing）、再保留差异
// （KeepDifference），最后勾选轮。前两类是「以后怎么判」的处置，不进本轮写入；
// 每步失败即 toast 停止（此前已处置的项已从表摘除）。起步即进 busy：处置链在途
// 期间不可再起步，取消则丢弃后续步骤。
func (r *RunState) StartStaged(c *ui.Context, a *AppState) {
	if !r.CanStart() {
		return
	}
	entries := a.Staged.All()
	var rejects, keeps, rest []StagedEntry
	for _, e := range entries {
		switch e.Action {
		case StageReject:
			rejects = append(rejects, e)
		case StageKeep:
			keeps = append(keeps, e)
		default:
			rest = append(rest, e)
		}
	}
	logbuf.Debugf("ui: StartStaged 触发（总=%d reject=%d keep=%d sync=%d）", len(entries), len(rejects), len(keeps), len(rest))
	r.reset(RunSelection)
	r.disposing = true
	r.execStaged = entries
	sel := make([]appsvc.Selection, 0, len(rest))
	for _, e := range rest {
		sel = append(sel, appsvc.Selection{Kind: e.Kind, ContentKey: e.ContentKey, Winner: e.Winner})
	}
	r.rejectStaged(c, a, rejects, keeps, sel, 0)
}

// rejectStaged 逐个否决配对：每个后端调用上 goroutine，串行推进（settled = 已否决数）。
// 回调时处置链已被取消（disposing=false）就停。
func (r *RunState) rejectStaged(c *ui.Context, a *AppState, rejects, keeps []StagedEntry, sel []appsvc.Selection, settled int) {
	if !r.disposing {
		return
	}
	if len(rejects) > 0 {
		e := rejects[0]
		GoErr(c, func() error { return a.Backend.RejectPairing(e.Kind, e.ContentKey) }, func(err error) {
			if !r.disposing {
				return
			}
			if err != nil {
				r.fail(c, a, err)
				return
			}
			a.Staged.Remove(e.Kind, e.ContentKey)
			r.rejectStaged(c, a, rejects[1:], keeps, sel, settled+1)
		})
		return
	}
	if settled > 0 {
		a.Bump()
		a.Toast(c, ToastOK, T(a.Lang.Get(), "decide.rejected"))
	}
	if len(keeps) > 0 {
		ks := make([]appsvc.Selection, 0, len(keeps))
		for _, k := range keeps {
			ks = append(ks, appsvc.Selection{Kind: k.Kind, ContentKey: k.ContentKey})
		}
		GoErr(c, func() error { return a.Backend.KeepDifference(ks) }, func(err error) {
			if !r.disposing {
				return
			}
			if err != nil {
				r.fail(c, a, err)
				return
			}
			for _, k := range keeps {
				a.Staged.Remove(k.Kind, k.ContentKey)
			}
			a.Bump()
			r.prepareStaged(c, a, sel, settled+len(keeps))
		})
		return
	}
	r.prepareStaged(c, a, sel, settled)
}

// prepareStaged 勾选轮：无剩余勾选直接闪示，否则 PrepareSelected。
func (r *RunState) prepareStaged(c *ui.Context, a *AppState, sel []appsvc.Selection, settled int) {
	r.disposing = false
	if len(sel) == 0 {
		r.flashDone(c, settled)
		return
	}
	r.prepare(c, a, func() (appsvc.RunPreview, error) { return a.Backend.PrepareSelected(sel) })
}

// ready 预览就绪：合计写入项；跳过端或 0 项均经右下角提示说明原因，避免静默回 idle。
// 0 项时「已是最新」约 2 秒回 idle。定时器按代数守卫、离开 ready 或新一轮 reset 时取消。
func (r *RunState) ready(c *ui.Context, a *AppState, p *appsvc.RunPreview) {
	total := previewTotal(p)
	r.Status.Set("")
	r.Preview.Set(p)
	r.Total.Set(total)
	r.Phase.Set(RunReady)

	lang := a.Lang.Peek()
	if total > 0 {
		if len(p.Skipped) > 0 {
			a.ToastDetail(c, ToastWarn, T(lang, "toast.prepareSkipped", len(p.Skipped)), formatSkippedForks(p.Skipped))
		}
		return
	}

	// 0 项可写入：明确告诉用户究竟是「已是最新」，还是因为端被跳过 / 勾选项全被跳过。
	skippedItems := previewSkippedItems(p)
	switch {
	case len(p.Skipped) > 0:
		level := ToastWarn
		for _, sk := range p.Skipped {
			if !strings.HasPrefix(sk.Reason, "游戏运行中") {
				level = ToastErr
				break
			}
		}
		a.ToastDetail(c, level, T(lang, "toast.zeroSkippedForks", len(p.Skipped)), formatSkippedForks(p.Skipped))
	case skippedItems > 0:
		a.Toast(c, ToastWarn, T(lang, "toast.zeroSkippedItems", skippedItems))
	default:
		a.Toast(c, ToastOK, T(lang, "toast.uptodate"))
	}

	gen := r.gen
	r.readyCancel = c.After(2*time.Second, func() {
		r.readyCancel = nil
		if r.gen == gen && r.Phase.Peek() == RunReady && r.Total.Peek() == 0 {
			r.Phase.Set(RunIdle)
			r.Preview.Set(nil)
		}
	})
}

// Confirm 二步确认：ready → committing → CommitRun → done；汇总逐端结果与错误并提示。
func (r *RunState) Confirm(c *ui.Context, a *AppState) {
	p := r.Preview.Peek()
	if r.Phase.Peek() != RunReady || p == nil {
		return
	}
	runID, source, gen := p.RunID, r.Source.Peek(), r.gen
	logbuf.Debugf("ui: Confirm 触发 runID=%s source=%v", runID, source)
	r.cancelReady()
	r.Status.Set("")
	r.Phase.Set(RunCommitting)
	Go(c, func() (*appsvc.RunReport, error) {
		rep, err := a.Backend.CommitRun(runID)
		return &rep, err
	}, func(rep *appsvc.RunReport, err error) {
		if gen != r.gen {
			return
		}
		if err != nil {
			r.fail(c, a, err)
			return
		}
		r.Status.Set("")
		hasErr := notifyRunReport(c, a, rep)
		r.Report.Set(rep)
		r.Phase.Set(RunDone)
		r.afterDone(c, a, source, hasErr)
		a.Bump()
	})
}

// notifyRunReport 汇总 CommitRun 报告并弹右下角反馈：绝不静默吞掉单端失败或跳过。
func notifyRunReport(c *ui.Context, a *AppState, rep *appsvc.RunReport) bool {
	lang := a.Lang.Peek()
	applied := 0
	var errParts, skipParts []string
	for _, fr := range rep.Forks {
		if fr.Deploy != nil {
			applied += len(fr.Deploy.Applied)
			if fr.Deploy.GameIni != nil {
				applied += len(fr.Deploy.GameIni.Applied)
			}
		}
		if fr.Error != "" {
			errParts = append(errParts, fr.ForkID+": "+fr.Error)
		} else if fr.Skipped {
			if fr.SkipReason != "" {
				skipParts = append(skipParts, fr.ForkID+": "+fr.SkipReason)
			} else {
				skipParts = append(skipParts, fr.ForkID)
			}
		}
	}
	if rep.BaselineError != "" {
		errParts = append(errParts, rep.BaselineError)
	}
	if len(errParts) > 0 {
		errForks := 0
		for _, fr := range rep.Forks {
			if fr.Error != "" {
				errForks++
			}
		}
		desc := strings.Join(errParts, "；")
		switch {
		case errForks == 0 && rep.BaselineError != "":
			a.Toast(c, ToastErr, rep.BaselineError)
		case applied > 0:
			a.ToastDetail(c, ToastErr, T(lang, "toast.syncPartialErr", applied, errForks), desc)
		default:
			a.ToastDetail(c, ToastErr, T(lang, "toast.syncErr", errForks), desc)
		}
		return true
	}
	if len(skipParts) > 0 {
		a.ToastDetail(c, ToastWarn, T(lang, "toast.syncDoneSkipped", applied, len(skipParts)), strings.Join(skipParts, "；"))
		return false
	}
	if applied > 0 {
		a.Toast(c, ToastOK, T(lang, "toast.syncDone", applied))
	} else {
		a.Toast(c, ToastOK, T(lang, "toast.syncDoneEmpty"))
	}
	return false
}

// Cancel 取消：ready → 本地丢弃预览；preparing/committing → CancelRun（后端让在途
// 调用以错误返回，经 fail 回 idle；CancelRun 只是置取消标志，可直接调）；处置链
// 在途时没有可取消的在途调用，直接作废后续步骤回 idle。
func (r *RunState) Cancel(c *ui.Context, a *AppState) {
	switch r.Phase.Peek() {
	case RunReady:
		r.cancelReady()
		r.Status.Set("")
		r.Phase.Set(RunIdle)
		r.Preview.Set(nil)
		r.Total.Set(0)
	case RunPreparing:
		if r.disposing {
			r.disposing = false
			r.execStaged = nil
			r.Status.Set("")
			r.Phase.Set(RunIdle)
			a.Toast(c, ToastInfo, T(a.Lang.Peek(), "toast.cancelled"))
			return
		}
		a.Backend.CancelRun()
	case RunCommitting:
		a.Backend.CancelRun()
	}
}

// fail 失败回 idle：toast + 清预览 / 报告 / 轨道 / 状态。
func (r *RunState) fail(c *ui.Context, a *AppState, err error) {
	a.Toast(c, ToastErr, err.Error())
	r.disposing = false
	r.execStaged = nil
	r.Status.Set("")
	r.Preview.Set(nil)
	r.Report.Set(nil)
	r.Total.Set(0)
	r.Lanes.Set(map[string]LaneProgress{})
	r.Phase.Set(RunIdle)
}

func (r *RunState) cancelDone() {
	if r.doneCancel != nil {
		r.doneCancel()
		r.doneCancel = nil
	}
}

// cancelReady 取消 0 项「已是最新」的 2 秒定时器（若有）。
func (r *RunState) cancelReady() {
	if r.readyCancel != nil {
		r.readyCancel()
		r.readyCancel = nil
	}
}

// flashDone 处置类（否决 / 保留）完成闪示「✓ n」，1.8 秒后回 idle。
func (r *RunState) flashDone(c *ui.Context, n int) {
	r.cancelDone()
	r.Phase.Set(RunDone)
	r.DoneFlash.Set(n)
	r.doneCancel = c.After(1800*time.Millisecond, func() {
		r.doneCancel = nil
		r.Phase.Set(RunIdle)
		r.DoneFlash.Set(0)
	})
}

// afterDone 勾选轮完成：无错误时已执行的暂存项在 1.8 秒闪示后从表摘除并回 idle；
// 有错误时保留 RunDone 报告与暂存项，不假报「✓ N」，方便用户看报错或重试。全量轮不动暂存表。
func (r *RunState) afterDone(c *ui.Context, a *AppState, source RunSource, hasErr bool) {
	if source != RunSelection {
		return
	}
	keys := r.execStaged
	r.execStaged = nil
	if hasErr {
		return
	}
	r.cancelDone()
	r.DoneFlash.Set(len(keys))
	r.doneCancel = c.After(1800*time.Millisecond, func() {
		r.doneCancel = nil
		for _, k := range keys {
			// 只摘仍与本轮执行时一致的项：闪示期间同一行被重新勾选 / 改选是新决定，保留。
			if cur, ok := a.Staged.Get(k.Kind, k.ContentKey); ok && cur == k {
				a.Staged.Remove(k.Kind, k.ContentKey)
			}
		}
		r.Phase.Set(RunIdle)
		r.DoneFlash.Set(0)
	})
}

// 阶段 → 轨道比例区间：收集三段 / 写入五段（进度单调不减）。
var (
	pullStages  = map[string][2]float32{"project": {0, 1.0 / 3}, "apply": {1.0 / 3, 2.0 / 3}, "adopt": {2.0 / 3, 1}}
	writeStages = map[string][2]float32{"guard": {0, 0.2}, "backup": {0.2, 0.4}, "link": {0.4, 0.6}, "write": {0.6, 0.8}, "verify": {0.8, 1}}
)

// HandleProgress 连线进度分派（主线程；ev.ForkID 空 = 全局步序事件，忽略）：
// preparing 记 pull、committing 记 write，按阶段区间折算，只前进不后退。
// 每次更新都换新 map（signal 以 maps.Equal 判等）。
func (r *RunState) HandleProgress(ev appsvc.ProgressEvent) {
	phase := r.Phase.Peek()
	if (phase == RunPreparing || phase == RunCommitting) && ev.Message != "" {
		r.Status.Set(ev.Message)
	}
	if ev.ForkID == "" {
		return
	}
	stages, pull := writeStages, false
	switch phase {
	case RunPreparing:
		stages, pull = pullStages, true
	case RunCommitting:
	default:
		return
	}
	from, ok := stages[ev.Stage]
	if !ok {
		return
	}
	frac := float32(0)
	if ev.Total > 0 {
		frac = min(1, float32(ev.Current)/float32(ev.Total))
	}
	next := from[0] + (from[1]-from[0])*frac
	lanes := maps.Clone(r.Lanes.Peek())
	lane := lanes[ev.ForkID]
	if pull {
		if next <= lane.Pull {
			return
		}
		lane.Pull = next
	} else {
		if next <= lane.Write {
			return
		}
		lane.Write = next
	}
	lanes[ev.ForkID] = lane
	r.Lanes.Set(lanes)
}
