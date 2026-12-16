// 四类资料库页（ui-spec.md §4）：页头（标题 / 计数 / 搜索 / 分段筛选）+ 虚拟化列表。
// 每一行照 src/pages/library.ts 的 DOM 行移植：封面（谱面集）、勾选框、标题 / 副标题 /
// meta、逐端覆盖点；冲突 / 待确认 / 已删除行可展开处置卡（decide_view.go 共享组件）。
// 3,000+ 行由 ui.List 虚拟化：只构建可见行 + overscan，行高按需测量，展开的详情在
// 同一行内追加，List 重新测量而不裁剪。

package nativeui

import (
	"maps"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/hub"
)

// libSeg 资料库分段筛选（src/library.ts Seg）。
type libSeg uint8

const (
	libSegAll     libSeg = iota
	libSegPending        // 冲突 + 待确认
	libSegDeleted
)

// libPageData 一次取数：库行 + 基准端（冲突卡默认预选端）。
type libPageData struct {
	items    []appsvc.LibraryItem
	baseline string
}

// libCountPending 待处理条数：冲突 + 待确认。
func libCountPending(items []appsvc.LibraryItem) int {
	n := 0
	for _, it := range items {
		if it.State == "conflict" || it.State == "confirm" {
			n++
		}
	}
	return n
}

// libCountDeleted 已删除条数。
func libCountDeleted(items []appsvc.LibraryItem) int {
	n := 0
	for _, it := range items {
		if it.Deleted {
			n++
		}
	}
	return n
}

// libSegModes 按现有数据裁剪分段：全部恒在，待处理 / 已删除为 0 时省略（§4.1）。
func libSegModes(items []appsvc.LibraryItem) []libSeg {
	out := []libSeg{libSegAll}
	if libCountPending(items) > 0 {
		out = append(out, libSegPending)
	}
	if libCountDeleted(items) > 0 {
		out = append(out, libSegDeleted)
	}
	return out
}

// libSegLabel 分段按钮文案：标签 + 计数（`待处理 2`）。
func libSegLabel(lang Lang, m libSeg, items []appsvc.LibraryItem) string {
	switch m {
	case libSegPending:
		return T(lang, "lib.pending") + " " + strconv.Itoa(libCountPending(items))
	case libSegDeleted:
		return T(lang, "lib.deleted") + " " + strconv.Itoa(libCountDeleted(items))
	}
	return T(lang, "lib.all") + " " + strconv.Itoa(len(items))
}

// libOnlineID IdentityKey 形如 online:<id> 的在线编号；空、-1、0 不显示。
func libOnlineID(identityKey string) string {
	prefix, id, ok := strings.Cut(identityKey, ":")
	if !ok || prefix != "online" || id == "" || id == "-1" || id == "0" {
		return ""
	}
	return id
}

// libHasPreparedRun 有已准备（或正在写入）的一轮：覆盖词用「将写入」而不是「可补齐」。
func libHasPreparedRun(r *RunState) bool {
	phase := r.Phase.Get()
	return (phase == RunReady || phase == RunCommitting) && r.Preview.Get() != nil
}

// 资料库样式（与 style.css §4 对应）。
var (
	libHeadStyle = s.Of(s.Width(s.Fill), s.Align(s.Center), s.Gap(Space3))
	libRowStyle  = s.Of(s.Width(s.Fill), s.Align(s.Center), s.Gap(Space3), s.Padding(0, Space4, 0, Space3),
		s.Background(ColorCard), s.BorderWidth(StrokeBase), s.Radius(RadiusLarge))
	libMainStyle  = s.Of(s.Grow(1), s.MinWidth(0), s.Padding(Space2, 0), s.Gap(Space1))
	libCoverStyle = s.Of(s.Position(s.Absolute), s.Top(0), s.Left(0),
		s.Width(s.Fill), s.Height(s.Fill))
	libScrimStyle = s.Of(s.Position(s.Absolute), s.Top(0), s.Left(0),
		s.Width(s.Fill), s.Height(s.Fill), s.Background(ColorScrim))
	libBarStyle  = s.Of(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Left(0), s.Width(3))
	libCovStyle  = s.Of(s.Align(s.Center), s.Gap(Space1), s.NoShrink(true))
	libMetaStyle = s.Of(s.Align(s.Center), s.Gap(Space2))
	libDotsRow   = s.Of(s.Gap(Space2), s.Wrap(true), s.Align(s.Start))
)

// LibraryView 资料库页（beatmap_set / collection / skin / score 共用）。
func LibraryView(a *AppState, kind hub.EntityKind) {
	c := ui.Current()
	lang := a.Lang
	items := ui.NewSignalFunc([]appsvc.LibraryItem{}, nil)
	baseline := ui.NewSignal("")
	query := ui.NewSignal("")
	segIndex := ui.NewSignal(0)
	expanded := ui.NewSignal("") // 展开的行（内容键）；同时只开一行
	details := ui.NewSignalFunc(map[string]appsvc.ConflictDetail{}, nil)
	loading := map[string]bool{} // 在途的 UnitConflict 请求（主线程）

	var loadGen uint64
	ui.OnCleanup(func() { loadGen++ })

	// 数据加载：a.Data 每次变更重取；迟到结果按代数丢弃。
	ui.Effect(func() {
		a.Data.Get()
		loadGen++
		gen := loadGen
		Go(c, func() (libPageData, error) {
			list, err := a.Backend.Library(kind)
			if err != nil {
				return libPageData{}, err
			}
			return libPageData{items: list, baseline: a.Backend.Baseline()}, nil
		}, func(d libPageData, err error) {
			if gen != loadGen {
				return
			}
			if err != nil {
				a.Toast(c, ToastErr, err.Error())
				items.Set(nil)
			} else {
				items.Set(d.items)
				baseline.Set(d.baseline)
			}
			// 重载后收起详情；当前分段已不存在时干净回落到「全部」。
			expanded.Set("")
			if segIndex.Peek() >= len(libSegModes(items.Peek())) {
				segIndex.Set(0)
			}
		})
	})

	// 行集合：搜索（小写包含）+ 分段筛选，全部作为绑定读取。
	rows := func() []appsvc.LibraryItem {
		its := items.Get()
		q := strings.ToLower(strings.TrimSpace(query.Get()))
		modes := libSegModes(its)
		mode := libSegAll
		if i := segIndex.Get(); i >= 0 && i < len(modes) {
			mode = modes[i]
		}
		if mode == libSegAll && q == "" {
			return its
		}
		out := make([]appsvc.LibraryItem, 0, len(its))
		for _, it := range its {
			if mode == libSegPending && it.State != "conflict" && it.State != "confirm" {
				continue
			}
			if mode == libSegDeleted && !it.Deleted {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(it.Summary), q) {
				continue
			}
			out = append(out, it)
		}
		return out
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(Space3)).Children(func() {
		ui.Row().Style(libHeadStyle).Children(func() {
			ui.Text(func() string { return KindLabel(lang.Get(), string(kind)) }).Style(TitleText)
			ui.Text(func() string { return strconv.Itoa(len(items.Get())) }).Style(MutedText)
			ui.Box().Style(s.Grow(1)) // spacer
			ui.SearchField(query).
				Placeholder(func() string { return T(lang.Get(), "lib.search") }).
				Label(func() string { return T(lang.Get(), "lib.search") }).
				Style(s.Width(240))
		})

		// 分段控件：计数为 0 的段不显示；只剩「全部」时整个控件隐藏。
		ui.Dynamic(func() {
			its := items.Get()
			modes := libSegModes(its)
			if len(modes) <= 1 {
				return
			}
			labels := make([]string, len(modes))
			for i, m := range modes {
				labels[i] = libSegLabel(lang.Get(), m, its)
			}
			ui.Segmented(segIndex, labels...)
		})

		ui.List(rows, func(it appsvc.LibraryItem) string { return it.ContentKey },
			func(it appsvc.LibraryItem, _ ui.ListRow) {
				libraryRow(c, a, kind, it, baseline, expanded, details, loading)
			}).
			EstimatedRowHeight(56).
			Overscan(4).
			Style(s.Grow(1), s.MinHeight(0), s.Gap(Space2)).
			RowLabel(func(it appsvc.LibraryItem) string {
				if it.Summary != "" {
					return it.Summary
				}
				return it.ContentKey
			})
	})
}

// libraryRow 一行（虚拟列表行函数，只对可见行构建一次）。
func libraryRow(c *ui.Context, a *AppState, kind hub.EntityKind, it appsvc.LibraryItem,
	baseline, expanded *ui.Signal[string],
	details *ui.Signal[map[string]appsvc.ConflictDetail], loading map[string]bool) {
	lang := a.Lang
	key := it.ContentKey
	stagedOf := func() (StagedEntry, bool) { return a.Staged.Get(kind, key) }
	actionable := it.State == "conflict" || it.State == "confirm" || it.Deleted
	open := func() bool { return expanded.Get() == key }

	minH := float32(56)
	switch kind {
	case hub.KindBeatmapSet:
		minH = 80
	case hub.KindScore:
		minH = 48
	}

	pick := func(act DecideAction) {
		e := StagedEntry{Kind: kind, ContentKey: key, Label: it.Summary, Action: StageSelect}
		switch act.Kind {
		case DecideWinner:
			e.Action, e.Winner = StageWinner, act.Winner
		case DecideKeep:
			e.Action = StageKeep
		case DecideReject:
			e.Action = StageReject
		}
		a.Staged.Put(e)
		expanded.Set("")
	}

	rowStyle := []s.Attr{libRowStyle, s.MinHeight(minH),
		s.BorderColor(func() s.Color {
			if _, ok := stagedOf(); ok {
				return ColorBrand
			}
			return ColorBorder
		}),
	}
	if actionable {
		rowStyle = append(rowStyle, s.Cursor(s.CursorPointer))
	}

	outer := []s.Attr{s.Width(s.Fill)}
	if it.Deleted {
		// 已删除行整体降为 60%（含展开的详情）。
		outer = append(outer, s.Opacity(0.6))
	}
	ui.Column().Style(outer...).Children(func() {
		main := ui.Row().Style(rowStyle...)
		if actionable {
			main.OnClick(func() {
				if open() {
					expanded.Set("")
				} else {
					expanded.Set(key)
				}
			})
		}
		main.Children(func() {
			// 封面（仅谱面集）：懒加载，未就绪 / 失败时纯色卡。
			if kind == hub.KindBeatmapSet {
				a.Cover.Request(c, a.Backend, key)
				ui.Image(func() ui.ImageSource {
					if b := a.Cover.Get(key); b != nil {
						return b
					}
					return nil
				}).Fit(ui.Cover).Style(libCoverStyle)
				ui.Show(func() bool { return a.Cover.Get(key) != nil }, func() {
					ui.Box().Style(libScrimStyle)
				})
			}

			// 左缘色条：冲突红、待确认琥珀。
			bar := ui.Box().Style(libBarStyle)
			switch it.State {
			case "conflict":
				bar.Style(s.Background(ColorDanger))
			case "confirm":
				bar.Style(s.Background(ColorWarn))
			}

			// 勾选框：勾选 = 暂存存在；勾选加入 select，取消移出。无障碍名称 = 「暂存 <条目摘要>」。
			name := it.Summary
			if name == "" {
				name = it.ContentKey
			}
			title, sub := SplitSummary(name)
			checked := ui.NewSignal(false)
			ui.Watch(func() bool { _, ok := stagedOf(); return ok },
				func(v, _ bool) { checked.Set(v) })
			ui.Checkbox(checked, "").Label(func() string { return T(a.Lang.Get(), "lib.stageItem", name) }).OnClick(func() {
				if _, ok := stagedOf(); ok {
					a.Staged.Remove(kind, key)
				} else {
					a.Staged.Put(StagedEntry{Kind: kind, ContentKey: key, Label: it.Summary, Action: StageSelect})
				}
			})

			// 主列：标题 / 副标题 / meta。
			ui.Column().Style(libMainStyle).Children(func() {
				titleColor := func() s.Color {
					if kind == hub.KindBeatmapSet && a.Cover.Get(key) != nil {
						return ColorTextMax
					}
					return ColorTextHi
				}
				ui.Text(title).Style(s.FontSize(FontTitle), s.FontWeight(s.Bold), s.MaxLines(1),
					s.TextColor(titleColor))
				if sub != "" {
					ui.Text(sub).Style(s.FontSize(FontBody), s.TextColor(ColorTextMid), s.MaxLines(1))
				}
				if id := libOnlineID(it.IdentityKey); id != "" || (it.Deleted && it.DeletedAt > 0) {
					ui.Row().Style(libMetaStyle).Children(func() {
						if id != "" {
							ui.Text("#"+id).Style(s.FontSize(FontCaption), s.TextColor(ColorTextLow))
						}
						if it.Deleted && it.DeletedAt > 0 {
							ui.Text(func() string {
								return T(lang.Get(), "lib.deletedAt", FormatDate(it.DeletedAt))
							}).Style(s.FontSize(FontCaption), s.TextColor(ColorTextLow))
						}
					})
				}
			})

			// 逐端覆盖点：悬浮词表 + 原因（冲突不附原因）。
			ui.Row().Style(libCovStyle).Children(func() {
				for _, fc := range it.Forks {
					fc := fc
					word := func() string {
						return CoverageWord(lang.Get(), fc.State, fc.Reason, libHasPreparedRun(a.Run))
					}
					detail := func() string {
						w := fc.ForkID + ": " + word()
						if fc.Reason != "" && fc.State != "conflict" {
							w += " · " + TrBackend(fc.Reason)
						}
						return w
					}
					CoverageDot(fc.State, fc.ForkID).Role(ui.RoleImage).Label(word).Tooltip(detail)
				}
			})
		})

		// 行内处置卡：冲突 / 待确认 / 已删除行展开。
		ui.Show(func() bool { return actionable && open() }, func() {
			libraryDetail(c, a, kind, it, baseline, details, loading, pick)
		})
	})
}

// libraryDetail 展开的处置区：冲突 → 逐端取值卡（异步取 UnitConflict）；
// 已删除 → 「恢复」；待确认 → 「更新为新版本」+ 虚线「不是同一谱面」。
func libraryDetail(c *ui.Context, a *AppState, kind hub.EntityKind, it appsvc.LibraryItem,
	baseline *ui.Signal[string], details *ui.Signal[map[string]appsvc.ConflictDetail],
	loading map[string]bool, pick func(DecideAction)) {
	lang := a.Lang
	key := it.ContentKey
	ui.Column().Style(s.Width(s.Fill), s.Padding(0, Space4, Space3, Space4), s.Gap(Space2)).Children(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(ColorBorder))
		switch {
		case it.State == "conflict":
			// 懒取一次：已缓存 / 在途不重复请求；结果只写 signal，由 Dynamic 重建卡片。
			if _, ok := details.Peek()[key]; !ok && !loading[key] {
				loading[key] = true
				Go(c, func() (appsvc.ConflictDetail, error) {
					return a.Backend.UnitConflict(kind, key)
				}, func(d appsvc.ConflictDetail, err error) {
					delete(loading, key)
					if err != nil {
						a.Toast(c, ToastErr, err.Error())
						return
					}
					details.Update(func(m map[string]appsvc.ConflictDetail) map[string]appsvc.ConflictDetail {
						next := maps.Clone(m)
						if next == nil {
							next = map[string]appsvc.ConflictDetail{}
						}
						next[key] = d
						return next
					})
				})
			}
			ui.Dynamic(func() {
				d, ok := details.Get()[key]
				if !ok {
					ui.Text("…").Style(MutedText)
					return
				}
				entry, staged := a.Staged.Get(kind, key)
				winner := ""
				if staged && entry.Action == StageWinner {
					winner = entry.Winner
				}
				ConflictCards(a, d, winner, baseline.Get(), pick)
			})
		case it.Deleted && it.State == "ok":
			SingleCard(func() string { return T(lang.Get(), "decide.restore") }, false,
				func() { pick(DecideAction{Kind: DecideSelect}) })
		default: // 待确认
			ui.Row().Style(libDotsRow).Children(func() {
				SingleCard(func() string { return T(lang.Get(), "decide.update") }, false,
					func() { pick(DecideAction{Kind: DecideSelect}) })
				DashedCard(func() string { return T(lang.Get(), "decide.reject") }, true, false,
					func() { pick(DecideAction{Kind: DecideReject}) })
			})
		}
	})
}
