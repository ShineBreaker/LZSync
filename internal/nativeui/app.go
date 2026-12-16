// 应用壳与路由（ui-spec.md §9 / main.ts）：侧栏 = 品牌 + 导航（同步徽标 / 四类计数）
// + 底部设置；内容区按路由重建（Dynamic）；底部居中暂存条；进度事件接 RunState；
// 数据变更重取收件箱与计数；窗口级文件拖入全页可注册。

package nativeui

import (
	"log"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/hub"
)

// Options App 装配选项。
type Options struct {
	Icon   []byte // resources/icon.png；nil = 不设窗口图标、不显示品牌图标
	Covers int    // CoverCache 预算（字节，按解码像素记账）；0 → 64 MiB
	Lang   Lang   // 空 → LangZH
}

// App 原生 UI 应用：共享态 + 选项 + 解码好的品牌图标（nil = 无）。
type App struct {
	State *AppState
	Opts  Options
	icon  *ui.Bitmap
}

// New 建应用（窗口打开前调用）。
func New(b Backend, opts Options) *App {
	st := NewAppState(b, opts.Covers)
	if opts.Lang != "" {
		st.Lang.Set(opts.Lang)
	}
	return &App{State: st, Opts: opts, icon: LoadIconBitmap(opts.Icon)}
}

// Run WhenReady 建主窗口（1080×720，最小 720×480，暗底）并跑 mygo 事件循环。
func (a *App) Run() error {
	mygo.App.WhenReady(func() {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title: "LZSync", Width: 1080, Height: 720, MinWidth: 720, MinHeight: 480,
			BackgroundColor: hexBase, StateKey: "main", Content: ui.View(a.View),
		})
		if a.Opts.Icon != nil {
			if err := win.SetIcon(a.Opts.Icon); err != nil {
				log.Printf("设置窗口图标失败: %v", err)
			}
		}
		win.OnFileDrop(func(e *mygo.FileDropEvent) {
			if len(e.Paths) == 0 {
				return
			}
			paths := e.Paths
			win.Update(func() { a.State.RegisterPaths(ui.Current(), paths) })
		})
	})
	return mygo.App.Run()
}

// View 根 view：主题、进度订阅（任意 goroutine → c.Post 主线程）、数据刷新 Effect、
// 侧栏 + 路由内容 + 底部暂存条。每个窗口跑一次。
func (a *App) View() {
	c := ui.Current()
	st := a.State
	c.SetTheme(DarkTheme())
	installToastViewport(st)
	off := st.Backend.OnProgress(func(ev appsvc.ProgressEvent) {
		c.Post(func() { st.Run.HandleProgress(ev) })
	})
	ui.OnCleanup(off)
	ui.Effect(func() {
		st.Data.Get()
		refreshInbox(c, st)
		refreshCounts(c, st)
	})

	ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(ColorBase)).Children(func() {
		// ui.Row 默认 Align(Center)：侧栏 / 内容区要拉满整高，需显式 Stretch。
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch)).Children(func() {
			a.sidebar(st)
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Padding(Space4), s.Gap(Space3)).Children(func() {
				ui.Dynamic(func() {
					switch st.Route.Get() {
					case RouteSync:
						SyncView(st)
					case RouteBeatmapSets:
						LibraryView(st, hub.KindBeatmapSet)
					case RouteCollections:
						LibraryView(st, hub.KindCollection)
					case RouteSkins:
						LibraryView(st, hub.KindSkin)
					case RouteScores:
						LibraryView(st, hub.KindScore)
					case RouteSettings:
						SettingsView(st)
					}
				})
			})
		})
		stagedBar(c, st)
	})
}

// navRoutes 侧栏顶部五个导航项（设置固定在底部）。
var navRoutes = []Route{RouteSync, RouteBeatmapSets, RouteCollections, RouteSkins, RouteScores}

// sidebar 侧栏（176 宽、浮起底、右描边）：品牌 + 导航 + 底部设置。
func (a *App) sidebar(st *AppState) {
	ui.Column().Style(s.Width(176), s.Background(ColorRaise), s.BorderWidth(0, 1, 0, 0), s.BorderColor(ColorBorder),
		s.Padding(Space4, Space3, Space3, Space3)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(Space2), s.Padding(0, Space2), s.MarginBottom(Space5)).Children(func() {
			if a.icon != nil {
				ui.Image(a.icon).Style(s.Width(26), s.Height(26))
			}
			ui.Text("LZSync").Style(s.FontSize(FontTitle), s.FontWeight(s.Bold), s.TextColor(ColorTextHi))
		})
		ui.Column().Style(s.Grow(1), s.Gap(Space1)).Children(func() {
			for _, r := range navRoutes {
				navItem(st, r)
			}
		})
		ui.Divider().Style(s.MarginTop(Space3))
		navItem(st, RouteSettings)
	})
}

// navItem 导航项：标签（跟随语言）+ 可选尾饰；点击切路由。
func navItem(st *AppState, r Route) {
	active := func() bool { return st.Route.Get() == r }
	ui.Row().Style(NavItem, s.When(active, NavActive)).OnClick(func() { st.Route.Set(r) }).Children(func() {
		ui.Text(func() string { return T(st.Lang.Get(), r.TitleKey()) }).
			Style(s.Grow(1), s.MinWidth(0), s.MaxLines(1), s.SingleLine(true))
		switch r {
		case RouteSync:
			navSyncBadge(st)
		case RouteSettings:
		default:
			navCount(st, string(r.Kind()))
		}
	})
}

// navSyncBadge 同步项尾饰：拉取 / 写入中显示进度圈，否则收件箱非空显示计数徽标。
func navSyncBadge(st *AppState) {
	busy := func() bool {
		p := st.Run.Phase.Get()
		return p == RunPreparing || p == RunCommitting
	}
	ui.Show(busy, func() { StatusSpinner() }, func() {
		ui.Show(func() bool { return len(st.Inbox.Get()) > 0 }, func() {
			BadgePill(func() string { return strconv.Itoa(len(st.Inbox.Get())) }, true)
		})
	})
}

// navCount 资料库项尾饰：中枢该类条目数（后端未给该键则不显示）。
func navCount(st *AppState, kind string) {
	ui.Show(func() bool { _, ok := st.Counts.Get()[kind]; return ok }, func() {
		BadgePill(func() string { return strconv.Itoa(st.Counts.Get()[kind]) }, false)
	})
}

// barShell 暂存条外壳（#staged-bar：胶囊、强描边、投影）。
var barShell = s.Of(s.Align(s.Center), s.Gap(Space3), s.Padding(Space2, Space3, Space2, Space4), s.Background(ColorHover),
	s.BorderWidth(1), s.BorderColor(ColorBorderStrong), s.Radius(22),
	s.Shadow(s.BoxShadow{Y: 8, Blur: 24, Color: ColorShadow}))

// barStatusStyle 暂存条内实时阶段 / 目标摘要小字。
var barStatusStyle = s.Of(s.FontSize(FontCaption), s.TextColor(ColorTextMid), s.MaxWidth(260), s.MaxLines(1), s.SingleLine(true))

// toastCardStyle 右下角提示卡样式（避免与底部居中暂存条重叠，ui-spec §7）。
var toastCardStyle = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(Space2),
	s.Padding(Space3), s.Radius(10), s.MaxWidth(420),
	s.Background(ColorHover), s.BorderWidth(1), s.BorderColor(ColorBorderStrong),
	s.Shadow(s.BoxShadow{Y: 6, Blur: 20, Color: ColorShadow}))

// installToastViewport 右下角自定义提示层：按级别区分语义色条与边框，带显式关闭按钮，
// 永不遮挡底部居中的暂存条。
func installToastViewport(st *AppState) {
	ui.ToastViewportBase(func(v ui.Element) {
		v.Style(s.Position(s.Absolute), s.Right(Space4), s.Bottom(Space4), s.Gap(Space2), s.Align(s.End))
	}, func(t ui.ToastParts) {
		accent := ColorBrand
		border := ColorBorderStrong
		titleColor := ColorTextHi
		switch t.Type {
		case "error":
			accent, border, titleColor = ColorDanger, ColorDanger.Alpha(0.7), ColorDanger
		case "warn":
			accent, border, titleColor = ColorWarn, ColorWarn.Alpha(0.7), ColorWarn
		case "ok":
			accent, border = ColorOk, ColorOk.Alpha(0.6)
		}
		t.Root.Style(toastCardStyle, s.BorderColor(border))
		ui.Box().Style(s.Width(3), s.MinHeight(18), s.AlignSelf(s.Stretch), s.Radius(2), s.Background(accent))
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(Space1)).Children(func() {
			ui.Text(t.Title).Style(s.FontSize(FontBody), s.FontWeight(s.Semibold), s.TextColor(titleColor), s.MaxLines(2))
			if t.Description != "" {
				ui.Text(t.Description).Style(s.FontSize(FontCaption), s.TextColor(ColorTextMid), s.MaxLines(4))
			}
		})
		if t.Action != "" {
			t.ActionButton().Style(BtnStyle, BtnSmall).Children(func() { ui.Text(t.Action) })
		}
		t.CloseButton().Style(s.Padding(Space1), s.Radius(6), s.TextColor(ColorTextLow),
			s.Hover(s.Background(ColorCard), s.TextColor(ColorTextHi))).
			Label(func() string { return T(st.Lang.Get(), "btn.close") }).
			Children(func() { ui.Icon(IconX) })
	})
}

// doneFlash 闪示文字（.done-flash：成功色粗体）。
var doneFlash = s.Of(s.FontSize(FontStrong), s.FontWeight(s.Bold), s.TextColor(ColorOk))

// stagedBar 底部居中暂存条（main.ts paintBar）：完成闪示「✓ N」→ 暂存非空显示
// 「已选 N」+ 实时进度 / 目标预览摘要 + 主按钮（同步 / 拉取中… / 写入 N 项 / 已是最新 / 写入中…）
// + ✕（运行或预演中取消当前轮，空闲时清空暂存）。
// 外层绝对定位容器通栏、底部 12、居中，PassThrough 让指针穿过（CSS pointer-events: none）：
// 只有条本身拦截点击。
func stagedBar(c *ui.Context, st *AppState) {
	ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(Space3), s.Align(s.Center)).
		PassThrough(true).Children(func() {
		ui.Show(func() bool { return st.Run.DoneFlash.Get() > 0 }, func() {
			ui.Row().Style(barShell).Children(func() {
				ui.Icon(IconCheck).Style(s.TextColor(ColorOk))
				ui.Textf("✓ %d", st.Run.DoneFlash).Style(doneFlash)
			})
		}, func() {
			ui.Show(func() bool { return st.Staged.Len() > 0 }, func() {
				ui.Row().Style(barShell).Children(func() {
					ui.Show(func() bool {
						p := st.Run.Phase.Get()
						return p == RunPreparing || p == RunCommitting
					}, func() { StatusSpinner() })
					ui.Text(func() string { return T(st.Lang.Get(), "bar.staged", st.Staged.Len()) }).
						Style(s.FontSize(FontStrong), s.FontWeight(s.Semibold), s.TextColor(ColorTextHi), s.NoShrink(true))
					ui.Show(func() bool { return barHintText(st) != "" }, func() {
						ui.Text(func() string { return barHintText(st) }).Style(barStatusStyle)
					})
					barGo(c, st)
					IconButton(IconX, "✕").
						Tooltip(func() string {
							if barCancelRun(st) {
								return T(st.Lang.Get(), "btn.cancel")
							}
							return T(st.Lang.Get(), "btn.close")
						}).
						OnClick(func() {
							if barCancelRunPeek(st) {
								st.Run.Cancel(c, st)
								return
							}
							st.Staged.Clear()
						})
				})
			})
		})
	})
}

// barCancelRun 运行中或勾选轮就绪时，暂存条 ✕ 取消当前轮（保住用户的勾选列表）。
func barCancelRun(st *AppState) bool {
	p := st.Run.Phase.Get()
	return p == RunPreparing || p == RunCommitting || (p == RunReady && st.Run.Source.Get() == RunSelection)
}

func barCancelRunPeek(st *AppState) bool {
	p := st.Run.Phase.Peek()
	return p == RunPreparing || p == RunCommitting || (p == RunReady && st.Run.Source.Peek() == RunSelection)
}

// barHintText 暂存条次要状态文字：拉取 / 写入中显示实时阶段，勾选轮就绪时显示逐端 +N 摘要。
func barHintText(st *AppState) string {
	switch st.Run.Phase.Get() {
	case RunPreparing, RunCommitting:
		return st.Run.Status.Get()
	case RunReady:
		if st.Run.Source.Get() != RunSelection || st.Run.Total.Get() == 0 {
			return ""
		}
		p := st.Run.Preview.Get()
		if p == nil {
			return ""
		}
		var parts []string
		for _, t := range p.Targets {
			if t.Items > 0 {
				parts = append(parts, t.ForkID+" +"+strconv.Itoa(t.Items))
			}
		}
		return strings.Join(parts, " · ")
	}
	return ""
}

// barGo 暂存条主按钮（paintBar 的 phase 分支，全部绑定）：ready+勾选轮+有项 → 「写入 N 项」
// 确认；ready+勾选轮+0 项 → 「已是最新」（成功色、禁用）；ready+全量轮 → 「同步」禁用
// （确认在库卡）；preparing → 「拉取中…」禁用；committing → 「写入中…」禁用；其余 → 「同步」跑暂存。
func barGo(c *ui.Context, st *AppState) {
	ui.Button(func() string { return barGoLabel(st) }).Style(s.Dynamic(func() s.Attr {
		if barGoUptodate(st) {
			return BtnOk
		}
		return BtnPrimary
	})).Disabled(func() bool {
		p := st.Run.Phase.Get()
		if p == RunPreparing || p == RunCommitting {
			return true
		}
		return p == RunReady && !barGoWriteN(st)
	}).OnClick(func() {
		switch st.Run.Phase.Peek() {
		case RunReady:
			if barGoWriteN(st) {
				st.Run.Confirm(c, st)
			}
		case RunIdle, RunDone:
			st.Run.StartStaged(c, st)
		}
	})
}

// barGoWriteN ready + 勾选轮 + 有写入项：按钮是「写入 N 项」确认。
func barGoWriteN(st *AppState) bool {
	return st.Run.Phase.Get() == RunReady && st.Run.Source.Get() == RunSelection && st.Run.Total.Get() > 0
}

// barGoUptodate ready + 勾选轮 + 0 项：「已是最新」成功色。
func barGoUptodate(st *AppState) bool {
	return st.Run.Phase.Get() == RunReady && st.Run.Source.Get() == RunSelection && st.Run.Total.Get() == 0
}

// barGoLabel 按钮文案（跟随语言 / 相位 / 项数）。
func barGoLabel(st *AppState) string {
	lang := st.Lang.Get()
	switch st.Run.Phase.Get() {
	case RunReady:
		switch {
		case barGoWriteN(st):
			return T(lang, "btn.writeN", st.Run.Total.Get())
		case barGoUptodate(st):
			return T(lang, "btn.uptodate")
		}
	case RunPreparing:
		return T(lang, "btn.pulling")
	case RunCommitting:
		return T(lang, "btn.writing")
	}
	return T(lang, "btn.sync")
}
