// 同步台页（ui-spec.md §3 / src/pages/home.ts）：拓扑（客户端行 + 双轨连线 | 库卡）与
// 待处理收件箱。页面数据随 Data 变更整体重取，迟到结果按代数丢弃；一轮运行态来自
// AppState.Run，连线进度按端隔离（各端自己的 memo）。

package nativeui

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/forks"
)

// 同步台样式（style.css .client / .client.add / .track .pill / .run-summary / .irow /
// .popover .p-item）。
var (
	syncClientStyle = s.Of(s.Width(220), s.MinHeight(64), s.NoShrink(true), s.Padding(0, Space3), s.Gap(Space2),
		s.Align(s.Center), s.Radius(RadiusLarge), s.Hover(s.Background(ColorRaise)))
	syncAddStyle = s.Of(s.Width(220), s.Height(44), s.NoShrink(true), s.Justify(s.Center), s.Cursor(s.CursorPointer),
		s.TextColor(ColorTextLow), s.Hover(s.BorderColor(ColorTextLow), s.TextColor(ColorTextMid)))
	syncAddDrag   = s.Of(s.BorderColor(ColorBrand), s.TextColor(ColorBrand))
	syncPillStyle = s.Of(s.Padding(0, Space2), s.Radius(RadiusFull), s.Background(ColorBase))
	// syncSummaryStyle .run-summary：库卡里就绪时展开的摘要。
	syncSummaryStyle  = s.Of(s.Width(s.Fill), s.Padding(Space2, Space3), s.Gap(Space2), s.BorderWidth(StrokeBase), s.BorderColor(ColorBorder), s.Radius(RadiusLarge))
	syncCountStyle    = s.Of(s.FontSize(FontCaption), s.TextColor(ColorTextMid))
	syncNoteStyle     = s.Of(s.FontSize(FontCaption), s.TextColor(ColorTextLow))
	syncInboxRowStyle = s.Of(s.Background(ColorCard), s.BorderWidth(StrokeBase), s.BorderColor(ColorBorder), s.Radius(RadiusLarge),
		s.MarginBottom(Space2), s.Cursor(s.CursorPointer), s.Hover(s.Background(ColorHover)))
	// 菜单气泡与报告气泡同属锚定弹层（高度 1 级）：浮层表面、强调描边、大圆角与 ShadowPopover。
	syncMenuPopoverStyle = s.Of(overlaySurface, s.Padding(Space1), s.Gap(Space1), s.MinWidth(150),
		s.BorderWidth(StrokeStrong), s.Radius(RadiusLarge), s.Shadow(ShadowPopover))
	syncPopoverStyle = s.Of(overlaySurface, s.Padding(Space3), s.Gap(Space2), s.MinWidth(220), s.MaxWidth(340),
		s.BorderWidth(StrokeStrong), s.Radius(RadiusLarge), s.Shadow(ShadowPopover))
	syncMenuItemStyle = s.Of(s.Justify(s.Start), s.Gap(Space2), s.Padding(Space1, Space2), s.Radius(RadiusSmall), s.TextColor(ColorTextMid),
		s.FontSize(FontBody), s.Cursor(s.CursorPointer), s.Hover(s.Background(ColorCard), s.TextColor(ColorTextHi)))
)

// ---------- 页面数据 ----------

// syncData 一次装载的结果：客户端卡（基准端前置，其余按 ForkID 字母序）、同步范围、
// 备份目录（「还原…」的文件对话框默认目录）。scope 是上次落盘成功的值；开关的翻转
// 基准与串行落盘由 saver 管（页面存活期唯一，随拷贝借用）。
type syncData struct {
	cards   []appsvc.LibraryCard
	scope   appsvc.SyncScope
	backups string
	saver   *scopeSaver
}

// loadSyncData 在 goroutine 上取页面数据：设置 → 同步范围 → 客户端列表。
func loadSyncData(b Backend) (*syncData, error) {
	settings, err := b.Settings()
	if err != nil {
		return nil, err
	}
	scope, err := b.SyncScope()
	if err != nil {
		return nil, err
	}
	return &syncData{cards: sortClients(b.Clients(), settings.BaselineFork), scope: scope, backups: settings.BackupsDir}, nil
}

// sortClients 基准端排最前（设置页默认值），其余按 ForkID 字母序。
func sortClients(cards []appsvc.LibraryCard, baseline string) []appsvc.LibraryCard {
	out := slices.Clone(cards)
	rank := func(id string) int {
		if baseline != "" && id == baseline {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(out, func(x, y appsvc.LibraryCard) int {
		if c := cmp.Compare(rank(y.ForkID), rank(x.ForkID)); c != 0 {
			return c
		}
		return cmp.Compare(x.ForkID, y.ForkID)
	})
	return out
}

// roleOf 端的同步角色；未登记 → ok=false。
func roleOf(scope appsvc.SyncScope, forkID string) (appsvc.ForkRole, bool) {
	for _, f := range scope.Forks {
		if f.ForkID == forkID {
			return f, true
		}
	}
	return appsvc.ForkRole{}, false
}

// cloneScope 复制同步范围：开关在副本上改，保存成功才生效。
func cloneScope(scope appsvc.SyncScope) appsvc.SyncScope {
	return appsvc.SyncScope{Sections: slices.Clone(scope.Sections), Forks: slices.Clone(scope.Forks)}
}

// toggleRole 翻转某端的拉取（pull）/ 写入角色，返回新范围；端未登记 → ok=false。
func toggleRole(scope appsvc.SyncScope, forkID string, pull bool) (appsvc.SyncScope, bool) {
	next := cloneScope(scope)
	for i := range next.Forks {
		if next.Forks[i].ForkID != forkID {
			continue
		}
		if pull {
			next.Forks[i].Source = !next.Forks[i].Source
		} else {
			next.Forks[i].Target = !next.Forks[i].Target
		}
		return next, true
	}
	return appsvc.SyncScope{}, false
}

// toggleSection 翻转某板块的参与开关，返回新范围；板块不在范围里 → ok=false。
func toggleSection(scope appsvc.SyncScope, section appsvc.Section) (appsvc.SyncScope, bool) {
	next := cloneScope(scope)
	for i := range next.Sections {
		if next.Sections[i].Section == section {
			next.Sections[i].Enabled = !next.Sections[i].Enabled
			return next, true
		}
	}
	return appsvc.SyncScope{}, false
}

// saveScope 保存同步范围：成功后写回页面数据（开关即时生效），失败只 toast、界面不动。
func saveScope(c *ui.Context, a *AppState, data *ui.Signal[*syncData], next appsvc.SyncScope) {
	data.Peek().saver.save(c, a, data, next)
}

// scopeSaver 串行落盘同步范围：同一时刻只有一个 SetSyncScope 在途，在途期间的新改动只留
// 最新一份（每次都是整份范围，中间值不必落盘），前一个回来再发。开关的下次翻转基于 intent
// 而不是尚未写回的页面值，否则快速连点时第二次基于旧值、把第一次覆盖掉。失败只 toast：
// 在途之后的新意图照样接着发（它是整份快照，不依赖前一次成功）。
type scopeSaver struct {
	saving bool
	intent *appsvc.SyncScope // 在途 / 积压的最新意图；nil = 无
}

// scope 开关下一次翻转的基准。
func (s *scopeSaver) scope(page appsvc.SyncScope) appsvc.SyncScope {
	if s.intent != nil {
		return *s.intent
	}
	return page
}

func (s *scopeSaver) save(c *ui.Context, a *AppState, data *ui.Signal[*syncData], next appsvc.SyncScope) {
	s.intent = &next
	s.flush(c, a, data)
}

func (s *scopeSaver) flush(c *ui.Context, a *AppState, data *ui.Signal[*syncData]) {
	if s.saving || s.intent == nil {
		return
	}
	s.saving = true
	sent := s.intent
	next := *sent
	GoErr(c, func() error { return a.Backend.SetSyncScope(next) }, func(err error) {
		s.saving = false
		if s.intent == sent {
			s.intent = nil // 没有更新的意图：基准回到页面值
		}
		if err != nil {
			a.Toast(c, ToastErr, err.Error())
		} else {
			data.Update(func(d *syncData) *syncData {
				cp := *d
				cp.scope = next
				return &cp
			})
		}
		s.flush(c, a, data)
	})
}

// scanClients 扫描。feedback = 「＋」菜单的手动扫描：0 个 → 引导提示，命中 → 「发现 N 个
// 客户端」；首次打开的自动扫描静默（用户没点过东西，不弹提示）。命中则重载。
func scanClients(c *ui.Context, a *AppState, feedback bool) {
	Go(c, func() ([]forks.LibraryRef, error) { return a.Backend.Scan() }, func(found []forks.LibraryRef, err error) {
		if err != nil {
			a.Toast(c, ToastErr, err.Error())
			return
		}
		if len(found) == 0 {
			if feedback {
				a.Toast(c, ToastInfo, T(a.Lang.Get(), "toast.scanNone"))
			}
			return
		}
		if feedback {
			a.Toast(c, ToastOK, T(a.Lang.Get(), "toast.scanFound", len(found)))
		}
		a.Bump()
	})
}

// ---------- 页面 ----------

// SyncView 同步台页：向当前父元素创建内容。
func SyncView(a *AppState) {
	c := ui.Current()
	data := ui.NewSignal[*syncData](nil) // nil = 未装载
	saver := &scopeSaver{}               // 开关的翻转基准 + 串行落盘，页面存活期唯一
	gen := uint64(0)                     // 装载代数：迟到结果丢弃；离页时作废在途请求
	ui.Effect(func() {
		a.Data.Get()
		gen++
		g := gen
		Go(c, func() (*syncData, error) { return loadSyncData(a.Backend) }, func(d *syncData, err error) {
			if g != gen {
				return
			}
			if err != nil {
				a.Toast(c, ToastErr, err.Error())
				return
			}
			d.saver = saver
			data.Set(d)
			// 首次打开且没有任何客户端：自动扫描一次（每会话一次）
			if len(d.cards) > 0 || a.ScanTried {
				return
			}
			a.ScanTried = true
			scanClients(c, a, false)
		})
	})
	ui.OnCleanup(func() { gen++ })

	ui.ScrollView().Style(s.Grow(1)).Children(func() {
		// .topo：左 = 行列（客户端 | 连线），右 = 库卡（随行拉伸）；连线贴库卡左缘
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Stretch)).Children(func() {
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Justify(s.Center)).Children(func() {
				ui.For(func() []appsvc.LibraryCard {
					if d := data.Get(); d != nil {
						return d.cards
					}
					return nil
				}, func(card appsvc.LibraryCard) string { return card.ForkID }, func(card appsvc.LibraryCard) {
					clientRow(a, card, data)
				})
				ui.For(a.PendingClients, func(p forks.LibraryRef) string { return p.RealmPath }, func(p forks.LibraryRef) {
					pendingRow(a, p)
				})
				addRow(a)
			})
			hubCard(a, data)
		})
		ui.Show(func() bool { return len(a.Inbox.Get()) > 0 }, func() { inboxList(a) })
	})
}

// ---------- 客户端节点 ----------

// clientConfirm 客户端节点的就地两步确认：移除，或还原到所选备份。
type clientConfirm struct {
	remove bool
	path   string // 还原的备份路径
}

// clientRow 一行：客户端节点（220）+ 双轨连线。
func clientRow(a *AppState, card appsvc.LibraryCard, data *ui.Signal[*syncData]) {
	ui.Row().Style(s.Height(92), s.Align(s.Center)).Children(func() {
		clientNode(a, card, data)
		laneNode(a, card.ForkID, data)
	})
}

// clientNode 客户端节点：色点（运行中琥珀环）+ 主体（名称 / 副行 / 健康）+ ⋯ 菜单
// （悬浮显现）；还原 / 移除时主体就地换成两步确认。
func clientNode(a *AppState, card appsvc.LibraryCard, data *ui.Signal[*syncData]) {
	confirm := ui.NewSignal[*clientConfirm](nil)
	menuOpen := ui.NewSignal(false)
	var menuBtn ui.Element

	ui.Row().Style(syncClientStyle).Group().Children(func() {
		if card.ProcessRunning {
			drawDot(dotSpec{size: 12, fill: ForkColor(card.ForkID), outer: ColorWarn})
		} else {
			ForkDot(card.ForkID, 12, false, false)
		}
		ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Dynamic(func() {
				if cf := confirm.Get(); cf != nil {
					clientConfirmUI(a, card, cf, confirm)
					return
				}
				clientMain(a, card)
			})
		})
		IconButton(IconDots, "⋯ "+card.ForkID).Ref(&menuBtn).
			Style(s.Opacity(0), s.GroupHover(s.Opacity(1))).
			OnClick(func() { menuOpen.Set(!menuOpen.Peek()) })
	})
	ui.Popover(menuBtn, menuOpen, func(panel ui.Element) { clientMenu(a, card, panel, menuOpen, confirm, data) },
		ui.Placement{Side: ui.SideBottom, Align: s.End})
}

// clientMain 常态主体：名称行（健康「!」徽标 + 端名）、副行（版本 · 体积；运行中追加
// 「运行中」并转琥珀色）、健康原文。
func clientMain(a *AppState, card appsvc.LibraryCard) {
	ui.Column().Style(s.Gap(Space1)).Children(func() {
		ui.Row().Style(s.Gap(Space1), s.Align(s.Center)).Children(func() {
			if card.HealthNote != "" {
				drawDot(dotSpec{size: 14, fill: ColorWarn, glyph: "!", glyphC: ColorOnWarn}).
					Role(ui.RoleImage).Label(card.HealthNote).Tooltip(card.HealthNote)
			}
			ui.Text(card.ForkID).Style(s.Grow(1), s.MinWidth(0), s.FontSize(FontStrong), s.FontWeight(s.Semibold),
				s.TextColor(ColorTextHi), s.MaxLines(1), s.SingleLine(true))
		})
		sub := FormatBytes(card.FilesSize)
		if card.UpstreamVersion > 0 {
			sub = "v" + strconv.Itoa(card.UpstreamVersion) + " · " + sub
		} else if card.DiskVersion > 0 {
			sub = "v" + strconv.FormatUint(card.DiskVersion, 10) + " · " + sub
		}
		subColor := ColorTextLow
		if card.ProcessRunning {
			subColor = ColorWarn
		}
		ui.Text(func() string {
			if card.ProcessRunning {
				return sub + " · " + T(a.Lang.Get(), "client.running")
			}
			return sub
		}).Style(s.FontSize(FontCaption), s.TextColor(subColor), s.MaxLines(1), s.SingleLine(true))
		if card.HealthNote != "" {
			ui.Text(card.HealthNote).Style(s.FontSize(FontCaption), s.TextColor(ColorWarn), s.MaxLines(1), s.SingleLine(true))
		}
	})
}

// clientConfirmUI 就地两步确认：标签 + [动作][✕]；成功 toast 并重载，✕ 回原态。
func clientConfirmUI(a *AppState, card appsvc.LibraryCard, cf *clientConfirm, confirm *ui.Signal[*clientConfirm]) {
	c := ui.Current()
	lang := a.Lang.Get()
	var label, btn string
	var danger bool
	var run func(done func(error))
	if cf.remove {
		label, btn, danger = T(lang, "client.remove"), T(lang, "client.remove"), true
		run = func(done func(error)) {
			GoErr(c, func() error { return a.Backend.RemoveFork(card.ForkID) }, func(err error) {
				if err == nil {
					a.Toast(c, ToastOK, T(a.Lang.Get(), "toast.removed"))
					a.Bump()
				}
				done(err)
			})
		}
	} else {
		label, btn = T(lang, "client.restoreAt", FormatBackupTime(cf.path)), T(lang, "decide.restore")
		run = func(done func(error)) {
			GoErr(c, func() error { return a.Backend.RestoreBackup(card.ForkID, cf.path) }, func(err error) {
				if err == nil {
					a.Toast(c, ToastOK, T(a.Lang.Get(), "toast.restored"))
					a.Bump()
				}
				done(err)
			})
		}
	}
	InlineConfirm(c, a, label, btn, danger, run, func() { confirm.Set(nil) }).Style(s.Wrap(true))
}

// clientMenu ⋯ 菜单：还原…（选备份文件后就地确认）/ 移除（就地确认）。
func clientMenu(a *AppState, card appsvc.LibraryCard, panel ui.Element, menuOpen *ui.Signal[bool],
	confirm *ui.Signal[*clientConfirm], data *ui.Signal[*syncData]) {
	c := ui.Current()
	panel.Style(syncMenuPopoverStyle).Children(func() {
		syncMenuItem(func() string { return T(a.Lang.Get(), "client.restore") }, nil, false, func() {
			menuOpen.Set(false)
			dir := ""
			if d := data.Peek(); d != nil {
				dir = d.backups
			}
			Go(c, func() (string, error) { return a.Backend.PickFile(dir) }, func(path string, err error) {
				if err != nil {
					a.Toast(c, ToastErr, err.Error())
					return
				}
				if path != "" {
					confirm.Set(&clientConfirm{path: path})
				}
			})
		})
		syncMenuItem(func() string { return T(a.Lang.Get(), "client.remove") }, nil, true, func() {
			menuOpen.Set(false)
			confirm.Set(&clientConfirm{remove: true})
		})
	})
}

// syncMenuItem 悬浮层菜单项（.p-item）：可选图标 + 文案（跟随语言）；danger = 危险色。
func syncMenuItem(label func() string, icon *ui.SVG, danger bool, onClick func()) ui.Element {
	st := []s.Attr{syncMenuItemStyle}
	if danger {
		st = append(st, s.TextColor(ColorDanger))
	}
	item := ui.ButtonBase().Style(st...).Label(label).OnClick(onClick)
	if icon == nil {
		return item.Children(func() { ui.Text(label) })
	}
	return item.Children(func() {
		ui.Icon(icon)
		ui.Text(label)
	})
}

// pendingRow 未识别客户端行：「?」头像 + 文件夹名 + 指认色点（点哪个即指认为哪个）；无连线。
func pendingRow(a *AppState, p forks.LibraryRef) {
	ui.Row().Style(s.Height(92), s.Align(s.Center)).Children(func() {
		ui.Row().Style(syncClientStyle).Children(func() {
			UnknownDot()
			ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text(syncBaseName(p.RealmPath)).Style(s.FontSize(FontStrong), s.FontWeight(s.Semibold), s.TextColor(ColorTextMid), s.MaxLines(1), s.SingleLine(true))
				ui.Row().Style(s.Gap(Space1), s.Align(s.Center), s.MarginTop(Space1)).Children(func() {
					for _, id := range IdentifyForkOrder {
						ForkDot(id, 9, false, false).Style(s.Cursor(s.CursorPointer)).Tooltip(id).Label(id).
							OnClick(func() { assignFork(a, p.RealmPath, id) })
					}
				})
			})
		})
		ui.Box().Style(s.Grow(1))
	})
}

// assignFork 指认未识别客户端：AssignFork → 从待指认列表摘除 → toast → 重载。
func assignFork(a *AppState, realmPath, forkID string) {
	c := ui.Current()
	Go(c, func() (forks.LibraryRef, error) { return a.Backend.AssignFork(realmPath, forkID) }, func(_ forks.LibraryRef, err error) {
		if err != nil {
			a.Toast(c, ToastErr, err.Error())
			return
		}
		a.PendingClients.Update(func(v []forks.LibraryRef) []forks.LibraryRef {
			return slices.DeleteFunc(slices.Clone(v), func(p forks.LibraryRef) bool { return p.RealmPath == realmPath })
		})
		a.Toast(c, ToastOK, T(a.Lang.Get(), "toast.assigned"))
		a.Bump()
	})
}

// addRow 「＋」行：点击弹菜单（扫描 / 选择文件夹…）；文件拖入窗口时高亮。
func addRow(a *AppState) {
	open := ui.NewSignal(false)
	ui.Row().Style(s.Height(92), s.Align(s.Center)).Children(func() {
		node := ui.Row().Style(syncAddStyle, DashedStyle, s.When(a.DragOver, syncAddDrag)).Label("+").
			OnClick(func() { open.Set(!open.Peek()) }).
			Children(func() { ui.Icon(IconPlus) })
		ui.Box().Style(s.Grow(1))
		ui.Popover(node, open, func(panel ui.Element) { addMenu(a, panel, open) }, ui.Placement{Side: ui.SideBottom, Align: s.Start})
	})
}

// addMenu 「＋」菜单：扫描（带反馈）/ 选择文件夹…（系统对话框 → 注册）。
func addMenu(a *AppState, panel ui.Element, open *ui.Signal[bool]) {
	c := ui.Current()
	panel.Style(syncMenuPopoverStyle).Children(func() {
		syncMenuItem(func() string { return T(a.Lang.Get(), "client.scan") }, IconScan, false, func() {
			open.Set(false)
			scanClients(c, a, true)
		})
		syncMenuItem(func() string { return T(a.Lang.Get(), "client.pickDir") }, IconFolder, false, func() {
			open.Set(false)
			Go(c, func() (string, error) { return a.Backend.PickFolder("") }, func(path string, err error) {
				if err != nil {
					a.Toast(c, ToastErr, err.Error())
					return
				}
				if path != "" {
					a.RegisterPaths(c, []string{path})
				}
			})
		})
	})
}

// ---------- 连线 ----------

// laneNode 连线：上轨拉取（端 → 库，Source）、下轨写入（库 → 端，Target）；本轮跳过的端
// 整条 40% 透明。进度按端隔离：每个端自己的 memo，别的端的进度更新不重画这条连线。
func laneNode(a *AppState, forkID string, data *ui.Signal[*syncData]) {
	progress := ui.NewMemo(func() LaneProgress { return a.Run.Lanes.Get()[forkID] })
	skipped := ui.NewMemo(func() bool { return laneSkipped(a, forkID) })
	lane := ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(Space2), s.PaddingRight(Space1),
		s.Opacity(func() float32 {
			if skipped.Get() {
				return 0.4
			}
			return 1
		}))
	lane.Children(func() {
		laneTrack(a, data, forkID, true, progress)
		laneTrack(a, data, forkID, false, progress)
	})
}

// laneSkipped 本轮跳过的端：预览的 Skipped 列表，或报告里该端 Skipped。
func laneSkipped(a *AppState, forkID string) bool {
	if p := a.Run.Preview.Get(); p != nil && slices.ContainsFunc(p.Skipped, func(sk appsvc.RunSkippedFork) bool { return sk.ForkID == forkID }) {
		return true
	}
	if r := a.Run.Report.Get(); r != nil {
		for _, fr := range r.Forks {
			if fr.ForkID == forkID {
				return fr.Skipped
			}
		}
	}
	return false
}

// laneTrack 一条轨道（高 14，点击即开关对应角色）：线 + 箭头（关 = 虚线低色、无箭头）、
// 按该端进度的填充（拉取从左向右、写入从右向左）、下轨中央胶囊（就绪 +N / 完成 ✓ N 或
// ✕，点开报告）。
func laneTrack(a *AppState, data *ui.Signal[*syncData], forkID string, pull bool, progress *ui.Memo[LaneProgress]) {
	c := ui.Current()
	key := "lane.write"
	if pull {
		key = "lane.pull"
	}
	on := ui.NewMemo(func() bool {
		d := data.Get()
		if d == nil {
			return true // 未装载 / 未登记：视为开（home.ts 的 `?? true`）
		}
		r, ok := roleOf(d.scope, forkID)
		if !ok {
			return true
		}
		if pull {
			return r.Source
		}
		return r.Target
	})
	color := func() s.Color {
		if on.Get() {
			return ColorTextMid
		}
		return ColorBorderStrong
	}
	lineStyle := func() s.LineStyle {
		if on.Get() {
			return s.Solid
		}
		return s.Dashed
	}

	track := ui.Box().Style(s.Height(14), s.Cursor(s.CursorPointer)).Role(ui.RoleSwitch).Checked(on).
		Label(func() string { return forkID + " " + T(a.Lang.Get(), key) }).
		Tooltip(func() string { return T(a.Lang.Get(), key) }).
		OnClick(func() {
			d := data.Peek()
			if d == nil {
				return
			}
			next, ok := toggleRole(d.saver.scope(d.scope), forkID, pull)
			if !ok {
				return
			}
			saveScope(c, a, data, next)
		})
	track.Children(func() {
		// 线：拉取左 0 → 右 6（箭头位），写入左 6 → 右 0
		line := ui.Box().Style(s.Position(s.Absolute), s.Top(6.25), s.Height(StrokeStrong), s.BorderWidth(StrokeStrong, 0, 0, 0),
			s.BorderColor(color), s.BorderStyle(lineStyle))
		// 箭头：7×7 的上右边框旋转 45°（向右）/ -135°（向左）；关时不画
		head := ui.Box().Style(s.Position(s.Absolute), s.Top(3.5), s.Width(7), s.Height(7), s.BorderWidth(StrokeStrong, StrokeStrong, 0, 0),
			s.BorderColor(color), s.Opacity(func() float64 {
				if on.Get() {
					return 1
				}
				return 0
			}))
		// 填充容器：与线同跨度，胶囊式进度条在其中按百分比铺开
		fillBox := ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Justify(s.Center)).PassThrough(true)
		if pull {
			line.Style(s.Left(0), s.Right(6))
			head.Style(s.Right(0), s.Rotate(45))
			fillBox.Style(s.Left(0), s.Right(6), s.Align(s.Start))
		} else {
			line.Style(s.Left(6), s.Right(0))
			head.Style(s.Left(0), s.Rotate(-135))
			fillBox.Style(s.Left(6), s.Right(0), s.Align(s.End))
		}
		fillBox.Children(func() {
			ui.Box().Style(s.Height(3), s.Radius(RadiusFull), s.Background(ColorBrand), s.Width(func() s.Length {
				frac := progress.Get().Write
				if pull {
					frac = progress.Get().Pull
				}
				return s.Percent(frac * 100)
			}))
		})
		if !pull {
			lanePill(a, forkID)
		}
	})
}

// syncPill 下轨胶囊的内容。
type syncPill struct {
	kind uint8
	n    int
}

const (
	syncPillNone uint8 = iota
	syncPillPlus
	syncPillOK
	syncPillErr
)

// lanePill 胶囊（居中于下轨）：就绪且该端有写入项 → +N；完成 → ✓ N（投放项数）或 ✕
// （出错 / 未投放），被跳过的端不显示。
func lanePill(a *AppState, forkID string) {
	pill := ui.NewMemo(func() syncPill {
		switch a.Run.Phase.Get() {
		case RunReady:
			p := a.Run.Preview.Get()
			if a.Run.Total.Get() == 0 || p == nil {
				return syncPill{}
			}
			for _, t := range p.Targets {
				if t.ForkID == forkID && t.Items > 0 {
					return syncPill{kind: syncPillPlus, n: t.Items}
				}
			}
		case RunDone:
			if r := a.Run.Report.Get(); r != nil {
				for _, fr := range r.Forks {
					if fr.ForkID != forkID {
						continue
					}
					if fr.Skipped {
						return syncPill{}
					}
					if fr.Error != "" || fr.Deploy == nil {
						return syncPill{kind: syncPillErr}
					}
					return syncPill{kind: syncPillOK, n: len(fr.Deploy.Applied)}
				}
			}
		}
		return syncPill{}
	})
	open := ui.NewSignal(false)
	ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Bottom(0),
		s.Align(s.Center), s.Justify(s.Center)).PassThrough(true).Children(func() {
		ui.Show(func() bool { return pill.Get().kind == syncPillPlus }, func() {
			pillBox(pill)
		}, func() {
			ui.Show(func() bool { return pill.Get().kind != syncPillNone }, func() {
				el := pillBox(pill).Style(s.Cursor(s.CursorPointer)).OnClick(func() { open.Set(!open.Peek()) })
				ui.Popover(el, open, func(panel ui.Element) { reportPopover(a, panel, forkID) },
					ui.Placement{Side: ui.SideBottom, Align: s.Center})
			})
		})
	})
}

// pillBox 胶泡本体：文字与颜色跟随内容（+N 品牌 / ✓ N 成功 / ✕ 危险）。
func pillBox(pill *ui.Memo[syncPill]) ui.Element {
	return ui.Box().Style(syncPillStyle, s.TextColor(func() s.Color {
		switch pill.Get().kind {
		case syncPillOK:
			return ColorOk
		case syncPillErr:
			return ColorDanger
		}
		return ColorBrand
	})).Children(func() {
		ui.Text(func() string {
			p := pill.Get()
			switch p.kind {
			case syncPillOK:
				return "✓ " + strconv.Itoa(p.n)
			case syncPillErr:
				return "✕"
			}
			return "+" + strconv.Itoa(p.n)
		}).Style(s.FontSize(FontCaption), s.FontWeight(s.Bold))
	})
}

// reportPopover 完成胶囊的报告：错误原文、新增 / 更新 / 跳过、备份文件名、失败批数
// （「重续」按钮重跑一轮即从失败处续）、不支持数。面板每次打开重建，读报告用 Peek。
func reportPopover(a *AppState, panel ui.Element, forkID string) {
	c := ui.Current()
	var fr *appsvc.ForkRunReport
	unsupported := 0
	if r := a.Run.Report.Peek(); r != nil {
		unsupported = r.Pending.Unsupported
		for i := range r.Forks {
			if r.Forks[i].ForkID == forkID {
				fr = &r.Forks[i]
			}
		}
	}
	if fr == nil {
		return
	}
	panel.Style(syncPopoverStyle).Children(func() {
		if fr.Error != "" {
			ui.Text(TrBackend(fr.Error)).Style(s.FontSize(FontCaption), s.TextColor(ColorDanger))
		}
		if d := fr.Deploy; d != nil {
			created, updated, skipped := 0, 0, 0
			for _, it := range d.Applied {
				if it.Action == "create" {
					created++
				} else {
					updated++
				}
			}
			for _, st := range d.Skipped {
				skipped += st.Count
			}
			ui.Text(func() string {
				lang := a.Lang.Get()
				return T(lang, "result.created", created) + " · " + T(lang, "result.updated", updated) + " · " + T(lang, "result.skipped", skipped)
			}).Style(s.FontSize(FontCaption), s.TextColor(ColorTextMid))
			backup := d.BackupPath
			if backup == "" && d.GameIni != nil {
				backup = d.GameIni.BackupPath
			}
			if backup != "" {
				ui.Text(func() string { return T(a.Lang.Get(), "result.backup", syncBaseName(backup)) }).Style(syncNoteStyle)
			}
			if failed := len(d.FailedBatches); failed > 0 {
				ui.Row().Style(s.Gap(Space2), s.Align(s.Center)).Children(func() {
					ui.Text(func() string { return T(a.Lang.Get(), "result.failed", failed) }).
						Style(s.FontSize(FontCaption), s.TextColor(ColorDanger), s.Grow(1))
					ui.Button(func() string { return T(a.Lang.Get(), "result.resume") }).Style(BtnStyle, BtnSmall).
						OnClick(func() { a.Run.StartAll(c, a) })
				})
			}
		}
		if unsupported > 0 {
			ui.Text(func() string { return T(a.Lang.Get(), "pend.unsupported", unsupported) }).Style(syncNoteStyle)
		}
	})
}

// syncBaseName 路径的最后一段（备份文件名 / 文件夹名）；Windows 路径的反斜杠也切段。
func syncBaseName(path string) string {
	return path[strings.LastIndexAny(path, "/\\")+1:]
}

// ---------- 库卡 ----------

// hubCard 库卡：品牌 + 八个板块胶囊（前四类带中枢计数，点击切换参与并即时保存）+ 运行
// 摘要（就绪时）+ 主按钮状态机。
func hubCard(a *AppState, data *ui.Signal[*syncData]) {
	ui.Column().Style(CardStyle, s.Width(280), s.NoShrink(true)).Children(func() {
		ui.Text("LZSync").Style(s.FontSize(FontTitle), s.FontWeight(s.Bold), s.TextColor(ColorTextHi))
		ui.Row().Style(s.Wrap(true), s.Gap(Space2), s.Justify(s.Center)).Children(func() {
			ui.For(func() []appsvc.SectionToggle {
				if d := data.Get(); d != nil {
					return d.scope.Sections
				}
				return nil
			}, func(t appsvc.SectionToggle) appsvc.Section { return t.Section }, func(t appsvc.SectionToggle) {
				sectionChip(a, data, t)
			})
		})
		ui.Show(func() bool {
			p := a.Run.Phase.Get()
			return (p == RunPreparing || p == RunCommitting) && a.Run.Status.Get() != ""
		}, func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(Space2), s.Align(s.Center), s.Padding(Space2, Space3),
				s.Background(ColorBase), s.BorderWidth(StrokeBase), s.BorderColor(ColorBorder), s.Radius(RadiusMedium)).Children(func() {
				StatusSpinner()
				ui.Text(a.Run.Status).Style(s.FontSize(FontCaption), s.TextColor(ColorTextMid), s.Grow(1), s.MinWidth(0), s.MaxLines(1), s.SingleLine(true))
			})
		})
		ui.Show(func() bool { return a.Run.Phase.Get() == RunReady && a.Run.Preview.Get() != nil }, func() {
			runSummary(a)
		})
		ui.Show(func() bool { return a.Run.Phase.Get() == RunDone && a.Run.Report.Get() != nil }, func() {
			runDoneSummary(a)
		})
		hubButtons(a, data)
	})
}

// sectionChip 板块胶囊：四类数据板块显示中枢计数；点击翻转参与开关并保存（失败只 toast）。
func sectionChip(a *AppState, data *ui.Signal[*syncData], t appsvc.SectionToggle) {
	c := ui.Current()
	var count func() int
	switch t.Section {
	case appsvc.SectionBeatmaps, appsvc.SectionCollections, appsvc.SectionSkins, appsvc.SectionScores:
		count = func() int { return a.Counts.Get()[string(t.Section)] }
	}
	Chip(func() string { return KindLabel(a.Lang.Get(), string(t.Section)) }, count, !t.Enabled, s.NoShrink(true), s.Cursor(s.CursorPointer)).
		Label(func() string { return KindLabel(a.Lang.Get(), string(t.Section)) }).
		Role(ui.RoleSwitch).Checked(t.Enabled).
		OnClick(func() {
			d := data.Peek()
			if d == nil {
				return
			}
			next, ok := toggleSection(d.saver.scope(d.scope), t.Section)
			if !ok {
				return
			}
			saveScope(c, a, data, next)
		})
}

// runSummary 运行摘要（就绪且有预览）：逐目标端一行「端名 + 新增 / 更新 / 跳过」，再列
// 待处理总数、不支持、运行中跳过。
func runSummary(a *AppState) {
	ui.Box().Style(syncSummaryStyle).Children(func() {
		ui.For(func() []appsvc.RunTargetPreview {
			if p := a.Run.Preview.Get(); p != nil {
				return p.Targets
			}
			return nil
		}, func(t appsvc.RunTargetPreview) string { return t.ForkID }, func(t appsvc.RunTargetPreview) {
			added, updated, skipped := breakdownCounts(t.Breakdown)
			ui.Column().Style(s.Gap(Space1)).Children(func() {
				ui.Text(t.ForkID).Style(s.FontSize(FontCaption), s.FontWeight(s.Semibold), s.TextColor(ColorTextHi))
				ui.Row().Style(s.Gap(Space2), s.Justify(s.End)).Children(func() {
					ui.Text(func() string { return T(a.Lang.Get(), "run.added", added) }).Style(syncCountStyle)
					ui.Text(func() string { return T(a.Lang.Get(), "run.updated", updated) }).Style(syncCountStyle)
					ui.Text(func() string { return T(a.Lang.Get(), "run.skipped", skipped) }).Style(syncCountStyle)
				})
				// R6 告警（delta gimmick 谱面流出等）：琥珀色小字显著呈现。
				for _, w := range t.Warnings {
					ui.Text(w).Style(s.FontSize(FontCaption), s.TextColor(ColorWarn))
				}
			})
		})
		syncSummaryNote(a, "run.pending", func(p *appsvc.RunPreview) int {
			return p.Pending.Conflicts + p.Pending.NeedsConfirm + p.Pending.Restore
		})
		syncSummaryNote(a, "run.unsupported", func(p *appsvc.RunPreview) int { return p.Pending.Unsupported })
		syncSummaryNote(a, "run.runningSkipped", func(p *appsvc.RunPreview) int { return len(p.Skipped) })
		ui.For(func() []appsvc.RunSkippedFork {
			if p := a.Run.Preview.Get(); p != nil {
				return p.Skipped
			}
			return nil
		}, func(sk appsvc.RunSkippedFork) string { return sk.ForkID + "|" + sk.Reason }, func(sk appsvc.RunSkippedFork) {
			clr := ColorDanger
			if strings.HasPrefix(sk.Reason, "游戏运行中") {
				clr = ColorWarn
			}
			ui.Text(sk.ForkID + ": " + TrBackend(sk.Reason)).Style(s.FontSize(FontCaption), s.TextColor(clr), s.MaxLines(2))
		})
	})
}

// runDoneSummary 本轮完成摘要：逐端展示写入结果 / 跳过原因 / 报错详情，避免完成后无动静。
func runDoneSummary(a *AppState) {
	ui.Column().Style(syncSummaryStyle).Children(func() {
		ui.For(func() []appsvc.ForkRunReport {
			if r := a.Run.Report.Get(); r != nil {
				return r.Forks
			}
			return nil
		}, func(fr appsvc.ForkRunReport) string { return fr.ForkID }, func(fr appsvc.ForkRunReport) {
			switch {
			case fr.Error != "":
				ui.Column().Style(s.Gap(Space1)).Children(func() {
					ui.Text(func() string { return fr.ForkID + " · " + T(a.Lang.Get(), "run.failed") }).
						Style(s.FontSize(FontCaption), s.FontWeight(s.Semibold), s.TextColor(ColorDanger))
					ui.Text(TrBackend(fr.Error)).Style(s.FontSize(FontCaption), s.TextColor(ColorDanger), s.MaxLines(2))
				})
			case fr.Skipped:
				ui.Column().Style(s.Gap(Space1)).Children(func() {
					ui.Text(func() string { return fr.ForkID + " · " + T(a.Lang.Get(), "run.skippedFork") }).
						Style(s.FontSize(FontCaption), s.FontWeight(s.Semibold), s.TextColor(ColorWarn))
					if fr.SkipReason != "" {
						ui.Text(TrBackend(fr.SkipReason)).Style(s.FontSize(FontCaption), s.TextColor(ColorWarn), s.MaxLines(2))
					}
				})
			case fr.Deploy != nil:
				created, updated, skipped := 0, 0, 0
				for _, it := range fr.Deploy.Applied {
					if it.Action == "create" {
						created++
					} else {
						updated++
					}
				}
				for _, st := range fr.Deploy.Skipped {
					skipped += st.Count
				}
				ui.Row().Style(s.Gap(Space2), s.Align(s.Center)).Children(func() {
					ui.Text(fr.ForkID).Style(s.FontSize(FontCaption), s.FontWeight(s.Semibold), s.TextColor(ColorOk))
					ui.Text(func() string {
						lang := a.Lang.Get()
						return T(lang, "result.created", created) + " · " + T(lang, "result.updated", updated) + " · " + T(lang, "result.skipped", skipped)
					}).Style(syncCountStyle)
				})
			}
		})
		ui.Show(func() bool {
			r := a.Run.Report.Get()
			return r != nil && r.BaselineError != ""
		}, func() {
			ui.Text(func() string {
				if r := a.Run.Report.Get(); r != nil {
					return TrBackend(r.BaselineError)
				}
				return ""
			}).Style(s.FontSize(FontCaption), s.TextColor(ColorDanger), s.MaxLines(2))
		})
	})
}

// syncSummaryNote 摘要附注：预览里 n(p) > 0 时显示「文案 N」。
func syncSummaryNote(a *AppState, key string, n func(*appsvc.RunPreview) int) {
	ui.Show(func() bool {
		p := a.Run.Preview.Get()
		return p != nil && n(p) > 0
	}, func() {
		ui.Text(func() string { return T(a.Lang.Get(), key, n(a.Run.Preview.Get())) }).Style(syncNoteStyle)
	})
}

// breakdownCounts 预览分解计数：键 `kind|action`，create → 新增，skip → 跳过，其余 → 更新。
func breakdownCounts(b map[string]int) (added, updated, skipped int) {
	for key, n := range b {
		switch key[strings.LastIndexByte(key, '|')+1:] {
		case "create":
			added += n
		case "skip":
			skipped += n
		default:
			updated += n
		}
	}
	return
}

// hubButtons 库卡按钮行（贴底）：主按钮（状态机）+ ✕ 中断（拉取 / 写入中）或「取消」放弃
// 预览（就绪且有写入项）。
func hubButtons(a *AppState, data *ui.Signal[*syncData]) {
	c := ui.Current()
	ui.Row().Style(s.MarginTop(s.AutoMargin), s.Gap(Space2), s.Align(s.Center)).Children(func() {
		ui.Button(func() string { return hubMainLabel(a) }).
			Style(BtnStyle, BtnMain, s.Dynamic(func() s.Attr {
				switch a.Run.Phase.Get() {
				case RunPreparing:
					return s.Of() // 拉取中：普通按钮
				case RunReady:
					if a.Run.Total.Get() == 0 {
						return BtnOk
					}
				}
				return BtnPrimary
			})).
			Disabled(func() bool { return hubMainDisabled(a, data) }).
			OnClick(func() {
				switch a.Run.Phase.Peek() {
				case RunIdle, RunDone:
					a.Run.StartAll(c, a)
				case RunReady:
					if a.Run.Total.Peek() > 0 {
						a.Run.Confirm(c, a)
					}
				}
			})
		ui.Show(func() bool {
			p := a.Run.Phase.Get()
			return p == RunPreparing || p == RunCommitting
		}, func() {
			IconButton(IconX, "").Label(func() string { return T(a.Lang.Get(), "btn.cancel") }).
				OnClick(func() { a.Run.Cancel(c, a) })
		}, func() {
			ui.Show(func() bool { return a.Run.Phase.Get() == RunReady && a.Run.Total.Get() > 0 }, func() {
				ui.Button(func() string { return T(a.Lang.Get(), "btn.cancel") }).Style(BtnStyle).
					OnClick(func() { a.Run.Cancel(c, a) })
			})
		})
	})
}

// hubMainLabel 主按钮文案：同步 → 拉取中… → 写入 N 项 / 已是最新 → 写入中… → 同步。
func hubMainLabel(a *AppState) string {
	lang := a.Lang.Get()
	switch a.Run.Phase.Get() {
	case RunPreparing:
		return T(lang, "btn.pulling")
	case RunCommitting:
		return T(lang, "btn.writing")
	case RunReady:
		if a.Run.Total.Get() > 0 {
			return T(lang, "btn.writeN", a.Run.Total.Get())
		}
		return T(lang, "btn.uptodate")
	}
	return T(lang, "btn.sync")
}

// hubMainDisabled 主按钮禁用：拉取 / 写入中、就绪且 0 项；空闲 / 完成时无客户端或无写入轨。
func hubMainDisabled(a *AppState, data *ui.Signal[*syncData]) bool {
	switch a.Run.Phase.Get() {
	case RunPreparing, RunCommitting:
		return true
	case RunReady:
		return a.Run.Total.Get() == 0
	}
	d := data.Get()
	if d == nil || len(d.cards) == 0 { // 只算已识别的客户端：待指认的不算
		return true
	}
	for _, f := range d.scope.Forks {
		if f.Target {
			return false
		}
	}
	return true
}

// ---------- 待处理收件箱 ----------

// defaultStageEntry 收件箱一行的默认暂存处置：有基准端时按基准端胜出，否则走默认勾选。
func defaultStageEntry(it InboxItem) StagedEntry {
	if it.BaselineFork != "" {
		return StagedEntry{Kind: it.Kind, ContentKey: it.ContentKey, Label: it.Label, Action: StageWinner, Winner: it.BaselineFork}
	}
	return StagedEntry{Kind: it.Kind, ContentKey: it.ContentKey, Label: it.Label, Action: StageSelect}
}

// inboxList 待处理收件箱：标题「待处理 N」+ 一键「全选 / 取消全选」+ 逐行。
func inboxList(a *AppState) {
	allStaged := ui.NewMemo(func() bool {
		items := a.Inbox.Get()
		if len(items) == 0 {
			return false
		}
		for _, it := range items {
			if _, ok := a.Staged.Get(it.Kind, it.ContentKey); !ok {
				return false
			}
		}
		return true
	})
	ui.Column().Style(s.MarginTop(Space6)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.MarginBottom(Space2)).Children(func() {
			SectionTitle(func() string { return T(a.Lang.Get(), "lib.pending") + " " + strconv.Itoa(len(a.Inbox.Get())) })
			ui.Spacer()
			ui.Button(func() string {
				if allStaged.Get() {
					return T(a.Lang.Get(), "inbox.deselectAll")
				}
				return T(a.Lang.Get(), "inbox.selectAll")
			}).Style(BtnStyle, BtnSmall).OnClick(func() {
				items := a.Inbox.Peek()
				if allStaged.Peek() {
					batch := make([]StagedEntry, 0, len(items))
					for _, it := range items {
						batch = append(batch, StagedEntry{Kind: it.Kind, ContentKey: it.ContentKey})
					}
					a.Staged.RemoveBatch(batch)
					return
				}
				batch := make([]StagedEntry, 0, len(items))
				for _, it := range items {
					if _, ok := a.Staged.Get(it.Kind, it.ContentKey); ok {
						continue // 保留用户已单独拍板的项（如单独切了胜者端或保留差异）
					}
					batch = append(batch, defaultStageEntry(it))
				}
				a.Staged.PutBatch(batch)
			})
		})
		ui.For(a.Inbox, func(it InboxItem) string {
			return strconv.Itoa(int(it.Mode)) + "|" + string(it.Kind) + "|" + it.ContentKey
		}, func(it InboxItem) {
			inboxRow(a, it)
		})
	})
}

// syncMark 持有端色点的标记端：fork = 已拍板的 winner，未拍板时为配置基准端；byUser = 已拍板。
type syncMark struct {
	fork   string
	byUser bool
}

// inboxRow 收件箱行：左缘色条（冲突红 / 待确认黄）+ 复选框 + 板块 + 条目名 + 持有端色点
// （基准端前置带环；已拍板 winner 实环，未拍板弱化）+ 展开箭头。点行展开 / 收起，首次
// 展开才取冲突详情。勾选 = 入暂存（已拍板 winner 则 winner，否则 select），取消 = 摘出。
func inboxRow(a *AppState, it InboxItem) {
	c := ui.Current()
	open := ui.NewSignal(false)
	detail := ui.NewSignal[*appsvc.ConflictDetail](nil)
	requested := false // 冲突详情已请求（失败后复位，可重试）
	checked := ui.NewSignal(false)
	ui.Watch(func() bool { _, ok := a.Staged.Get(it.Kind, it.ContentKey); return ok }, func(on, _ bool) { checked.Set(on) })
	marked := ui.NewMemo(func() syncMark {
		e, ok := a.Staged.Get(it.Kind, it.ContentKey)
		if ok && e.Action == StageWinner {
			return syncMark{fork: e.Winner, byUser: true}
		}
		return syncMark{fork: it.BaselineFork}
	})
	pick := func(act DecideAction) {
		a.Staged.Put(StagedEntry{Kind: it.Kind, ContentKey: it.ContentKey, Label: it.Label, Action: stageOf(act), Winner: act.Winner})
		open.Set(false)
	}
	bar := ColorDanger
	if it.Mode == InboxConfirm {
		bar = ColorWarn
	}

	ui.Box().Style(syncInboxRowStyle).
		Label(func() string { return KindLabel(a.Lang.Get(), string(it.Kind)) + " " + it.Label }).
		OnClick(func() {
			open.Set(!open.Peek())
			if !open.Peek() || requested {
				return
			}
			requested = true
			Go(c, func() (*appsvc.ConflictDetail, error) {
				d, err := a.Backend.UnitConflict(it.Kind, it.ContentKey)
				return &d, err
			}, func(d *appsvc.ConflictDetail, err error) {
				if err != nil {
					requested = false
					if it.Mode == InboxConflict {
						a.Toast(c, ToastErr, err.Error())
					} else {
						// 待确认行取详情失败时回退到单卡「更新为新版本」+「不是同一谱面」
						detail.Set(&appsvc.ConflictDetail{})
					}
					return
				}
				detail.Set(d)
			})
		}).Children(func() {
		ui.Row().Style(s.Gap(Space3), s.Align(s.Center), s.Padding(Space2, Space4, Space2, 0)).Children(func() {
			ui.Box().Style(s.Width(3), s.AlignSelf(s.Stretch), s.Radius(RadiusFull), s.Background(bar))
			ui.Checkbox(checked, "").Label(it.Label).OnChange(func() {
				if !checked.Peek() {
					a.Staged.Remove(it.Kind, it.ContentKey)
					return
				}
				if e, ok := a.Staged.Get(it.Kind, it.ContentKey); ok && e.Action != StageSelect {
					a.Staged.Put(e) // 已拍板（winner/keep/reject）：保持
					return
				}
				a.Staged.Put(defaultStageEntry(it))
			})
			// 板块小字是条目名的注脚，同组间距 8；右侧色点与展开箭头同属行尾指示组。
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Gap(Space2), s.Align(s.Center)).Children(func() {
				ui.Text(func() string { return KindLabel(a.Lang.Get(), string(it.Kind)) }).
					Style(s.FontSize(FontCaption), s.TextColor(ColorTextLow), s.NoShrink(true))
				ui.Text(it.Label).Style(s.FontSize(FontStrong), s.TextColor(ColorTextHi), s.Grow(1), s.MinWidth(0), s.MaxLines(1), s.SingleLine(true))
			})
			ui.Row().Style(s.Gap(Space2), s.Align(s.Center), s.NoShrink(true)).Children(func() {
				ui.Dynamic(func() {
					m := marked.Get()
					for _, f := range orderedHolders(it) {
						ForkDot(f, 10, f == m.fork, f == m.fork && !m.byUser)
					}
				})
				ui.Icon(IconChevron).Style(s.TextColor(ColorTextLow), s.Rotate(func() float64 {
					if open.Get() {
						return 180
					}
					return 0
				}))
			})
		})
		ui.Show(open, func() {
			ui.Box().Style(s.BorderWidth(StrokeBase, 0, 0, 0), s.BorderColor(ColorBorder), s.MarginTop(Space1), s.Padding(Space2, Space4)).Children(func() {
				ui.Dynamic(func() {
					e, staged := a.Staged.Get(it.Kind, it.ContentKey)
					d := detail.Get()
					if d == nil {
						ui.Text("…").Style(syncNoteStyle)
						return
					}
					selected := ""
					if staged && e.Action == StageWinner {
						selected = e.Winner
					}
					if it.Mode == InboxConfirm {
						hasVariants := slices.ContainsFunc(d.Variants, func(v appsvc.ConflictVariant) bool { return v.Has })
						ui.Column().Style(s.Gap(Space2)).Children(func() {
							if hasVariants {
								ConflictCards(a, *d, selected, it.BaselineFork, pick)
							} else {
								SingleCard(func() string { return T(a.Lang.Get(), "decide.update") }, staged && e.Action == StageSelect,
									func() { pick(DecideAction{Kind: DecideSelect}) })
							}
							DashedCard(func() string { return T(a.Lang.Get(), "decide.reject") }, true, staged && e.Action == StageReject,
								func() { pick(DecideAction{Kind: DecideReject}) })
						})
						return
					}
					ConflictCards(a, *d, selected, it.BaselineFork, pick)
				})
			})
		})
	})
}

// stageOf 处置卡动作 → 暂存动作。
func stageOf(act DecideAction) StageAction {
	switch act.Kind {
	case DecideWinner:
		return StageWinner
	case DecideKeep:
		return StageKeep
	case DecideReject:
		return StageReject
	}
	return StageSelect
}

// orderedHolders 持有端展示顺序：基准端最前（凸显默认值），其余保持已排序顺序。
func orderedHolders(it InboxItem) []string {
	if it.BaselineFork == "" {
		return it.Holders
	}
	out := []string{it.BaselineFork}
	for _, f := range it.Holders {
		if f != it.BaselineFork {
			out = append(out, f)
		}
	}
	return out
}
