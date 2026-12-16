// 共享小组件（ui-spec.md §9 / ui.ts）：几何图标、胶囊、标题、空态、徽标、
// 就地两步确认、覆盖态圆点、运行中指示器、品牌图标解码。错误只走 toast。

package nativeui

import (
	s "github.com/egoist/mygo/style"
	"strconv"

	"github.com/egoist/mygo/ui"
)

// 几何图标（ui.ts ICONS 内联 SVG 逐字移植；Icon 以文字色画 currentColor）。
var (
	IconChevron = ui.MustParseSVG([]byte(`<svg viewBox="0 0 12 12" width="12" height="12"><path d="M3 4.5l3 3 3-3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>`))
	IconX       = ui.MustParseSVG([]byte(`<svg viewBox="0 0 12 12" width="12" height="12"><path d="M3 3l6 6M9 3l-6 6" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>`))
	IconDots    = ui.MustParseSVG([]byte(`<svg viewBox="0 0 14 4" width="14" height="4"><circle cx="2" cy="2" r="1.4" fill="currentColor"/><circle cx="7" cy="2" r="1.4" fill="currentColor"/><circle cx="12" cy="2" r="1.4" fill="currentColor"/></svg>`))
	IconPlus    = ui.MustParseSVG([]byte(`<svg viewBox="0 0 12 12" width="12" height="12"><path d="M6 2v8M2 6h8" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>`))
	IconScan    = ui.MustParseSVG([]byte(`<svg viewBox="0 0 14 14" width="14" height="14"><circle cx="6" cy="6" r="4" fill="none" stroke="currentColor" stroke-width="1.5"/><path d="M9.2 9.2L12 12" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>`))
	IconFolder  = ui.MustParseSVG([]byte(`<svg viewBox="0 0 14 12" width="14" height="12"><path d="M1 2.5A1.5 1.5 0 0 1 2.5 1h3l1.2 1.5h4.8A1.5 1.5 0 0 1 13 4v5.5A1.5 1.5 0 0 1 11.5 11h-9A1.5 1.5 0 0 1 1 9.5z" fill="none" stroke="currentColor" stroke-width="1.2"/></svg>`))
	IconCheck   = ui.MustParseSVG([]byte(`<svg viewBox="0 0 12 12" width="12" height="12"><path d="M2.5 6.5l2.4 2.4 4.6-5.3" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	IconLib     = ui.MustParseSVG([]byte(`<svg viewBox="0 0 14 14" width="14" height="14"><rect x="1.5" y="1.5" width="3.4" height="11" rx="1" fill="none" stroke="currentColor" stroke-width="1.3"/><rect x="5.6" y="1.5" width="3.4" height="11" rx="1" fill="none" stroke="currentColor" stroke-width="1.3"/><rect x="9.7" y="1.5" width="3.4" height="11" rx="1" fill="none" stroke="currentColor" stroke-width="1.3"/></svg>`))
)

// 按钮样式（.btn 系）：普通 / 主按钮 / 成功 / 危险 / 图标按钮。
var (
	BtnStyle     = s.Of(s.Padding(Space2, Space4), s.Background(ColorHover), s.BorderWidth(StrokeBase), s.BorderColor(ColorBorder), s.Radius(RadiusSmall), s.TextColor(ColorTextMid), s.FontSize(FontBody), s.Hover(s.Background(ColorBorder), s.TextColor(ColorTextHi)))
	BtnPrimary   = s.Of(s.Background(ColorBrand), s.BorderColor(ColorBrand), s.TextColor(ColorTextMax), s.FontWeight(s.Semibold), s.Hover(s.Background(ColorBrandHi), s.BorderColor(ColorBrandHi)))
	BtnOk        = s.Of(s.Background(ColorOk), s.BorderColor(ColorOk), s.TextColor(ColorOnOk), s.FontWeight(s.Semibold))
	BtnDanger    = s.Of(s.Background(ColorDangerSoft), s.BorderColor(ColorDanger), s.TextColor(ColorDanger))
	BtnMain      = s.Of(s.Padding(Space3, Space5), s.FontSize(FontStrong), s.Radius(RadiusLarge))
	BtnSmall     = s.Of(s.Padding(Space1, Space3), s.FontSize(FontCaption))
	BtnIconStyle = s.Of(s.Padding(Space1, Space2))
)

// IconButton 图标按钮（无文字）；label 供辅助技术与 Tester 定位。
func IconButton(icon *ui.SVG, label string) ui.Element {
	return ui.Button("").Style(BtnStyle, BtnIconStyle).Label(label).Children(func() { ui.Icon(icon) })
}

// Chip 标签胶囊（库卡板块 .sec）：label 可跟随语言；count 非 nil 时右侧显示计数
// （实心高对比）；off = 板块关闭（虚线强描边、低色）。attrs 追加样式，OnClick 由调用方链式。
func Chip[V ui.StringValue](label V, count func() int, off bool, attrs ...s.Attr) ui.Element {
	st := []s.Attr{chipStyle}
	if off {
		st = append(st, DashedStyle, s.TextColor(ColorTextLow))
	}
	st = append(st, attrs...)
	return ui.Row().Style(st...).Children(func() {
		ui.Text(label)
		if count != nil {
			ui.Text(func() string { return strconv.Itoa(count()) }).Style(chipCount)
		}
	})
}

var (
	chipStyle = s.Of(s.Align(s.Center), s.Gap(Space1), s.Padding(Space1, Space3), s.BorderWidth(StrokeBase), s.BorderColor(ColorBorder), s.Radius(RadiusFull), s.TextColor(ColorTextMid), s.FontSize(FontBody))
	chipCount = s.Of(s.FontWeight(s.Bold), s.TextColor(ColorTextHi))
)

// SectionTitle 小节标题（14 粗体高对比）：收件箱标题、设置高级标题。
func SectionTitle[V ui.StringValue](label V) ui.Element {
	return ui.Text(label).Style(s.FontSize(FontSection), s.FontWeight(s.Bold), s.TextColor(ColorTextHi))
}

// EmptyState 空态占位：占满、居中灰字（「暂无日志」等）。
func EmptyState[V ui.StringValue](label V) ui.Element {
	return ui.Box().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Padding(Space6)).Children(func() {
		ui.Text(label).Style(MutedText)
	})
}

// BadgePill 徽标胶囊：accent = 危险色底白字（侧栏收件箱计数 .nav-badge）；
// 否则低色小字（侧栏类目计数 .nav-count）。
func BadgePill[V ui.StringValue](text V, accent bool) ui.Element {
	if !accent {
		return ui.Text(text).Style(s.FontSize(FontCaption), s.TextColor(ColorTextLow))
	}
	return ui.Box().Style(s.MinWidth(18), s.Height(18), s.Padding(0, Space1), s.Radius(RadiusFull), s.Background(ColorDanger),
		s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		ui.Text(text).Style(s.FontSize(FontCaption), s.FontWeight(s.Bold), s.TextColor(ColorTextMax))
	})
}

// InlineConfirm 就地两步确认（还原 / 移除共用）：label + [btn][✕]。点 btn 跑 run
// （后台调用由调用方经 Go/GoErr 完成，结束时调 done(err)）：成功回原态（onDone），
// 失败 toast 并恢复可点；✕ 直接回原态。danger = 危险色按钮（移除），否则主按钮。
// 调用方用 Show(confirming, …) 切回原内容，onDone 里置 confirming 为 false。
func InlineConfirm(c *ui.Context, st *AppState, label, btn string, danger bool, run func(done func(error)), onDone func()) ui.Element {
	busy := ui.NewSignal(false)
	action := BtnPrimary
	if danger {
		action = BtnDanger
	}
	return ui.Row().Style(s.Gap(Space2), s.MarginTop(Space1)).Children(func() {
		ui.Text(label).Style(s.FontWeight(s.Semibold), s.TextColor(ColorTextHi))
		ui.Button(btn).Style(action).Disabled(busy).OnClick(func() {
			if busy.Peek() {
				return
			}
			busy.Set(true)
			run(func(err error) {
				busy.Set(false)
				if err != nil {
					st.Toast(c, ToastErr, err.Error())
					return
				}
				onDone()
			})
		})
		IconButton(IconX, "✕").OnClick(onDone)
	})
}

// CoverageDot 覆盖态圆点（.cov-dot 10px）：has = fork 色实心；incoming = fork 色空心；
// conflict = 危险色空心；confirm = 警示色空心；deleted = 灰实心；none = 灰实心半透明。
func CoverageDot(state, forkID string) ui.Element {
	switch state {
	case "has":
		return ForkDot(forkID, 10, false, false)
	case "incoming":
		return drawDot(dotSpec{size: 10, edge: ForkColor(forkID)})
	case "conflict":
		return drawDot(dotSpec{size: 10, edge: ColorDanger})
	case "confirm":
		return drawDot(dotSpec{size: 10, edge: ColorWarn})
	case "deleted":
		return drawDot(dotSpec{size: 10, fill: ColorBorderStrong})
	}
	return drawDot(dotSpec{size: 10, fill: ColorBorderStrong, dim: true})
}

// StatusSpinner 运行中的进度圈（.nav-progress：12 品牌色旋转）。
func StatusSpinner() ui.Element {
	return ui.Spinner().Style(s.FontSize(FontCaption), s.TextColor(ColorBrand))
}

// LoadIconBitmap 解码品牌图标（resources/icon.png）；失败返回 nil（不显示品牌图标）。
func LoadIconBitmap(png []byte) *ui.Bitmap {
	b, err := ui.DecodeBitmap(png)
	if err != nil {
		return nil
	}
	return b
}
