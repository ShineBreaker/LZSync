// 视觉（DESIGN.md §6 / src/style.css）：暗色 only、无渐变；fork 色点与共享样式包。
// 色值与 CSS 变量一一对应；状态文字色、描边色都从这里取，页面不写裸色值。

package nativeui

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 十六进制色值只在此处出现（ui-spec.md §6.1）；窗口背景与所有样式均引用 token。
const hexBase = "#0E1116"

// 调色板（ui-spec.md §6.1），按层级关系取用：
//
//	表面：ColorBase（窗口底 / 凹陷井）→ ColorRaise（侧栏 / 内嵌块 / 悬停抬升）
//	      → ColorCard（内容卡片）→ ColorHover（浮层 / 控件 / 激活态）；
//	      嵌套块选与容器拉开对比的层，浮层取最高层。
//	文字：ColorTextMax（高饱和面 / 封面反白）→ ColorTextHi（主文）
//	      → ColorTextMid（次要）→ ColorTextLow（弱化元信息）；亮色填充上的深墨用 ColorOnOk / ColorOnWarn。
//	边框：ColorBorder（基础）→ ColorBorderStrong（强调 / 关闭态）。
var (
	ColorBase         = s.Hex(hexBase)          // --bg-base 窗口底 / 凹陷井
	ColorRaise        = s.Hex("#161B22")        // --bg-raise 侧栏 / 内嵌块 / 悬停抬升
	ColorCard         = s.Hex("#1D232C")        // --bg-card 内容卡片
	ColorHover        = s.Hex("#262D38")        // --bg-hover 浮层 / 控件 / 激活
	ColorBorder       = s.Hex("#2E3540")        // --border 基础边框
	ColorBorderStrong = s.Hex("#4A5265")        // --border-strong 强调边框
	ColorTextMax      = s.Hex("#FFFFFF")        // 高饱和面 / 封面反白
	ColorTextHi       = s.Hex("#E9EDF3")        // --text-hi 主文字
	ColorTextMid      = s.Hex("#AAB2BF")        // --text-mid 次要文字
	ColorTextLow      = s.Hex("#6B7280")        // --text-low 弱化元信息
	ColorBrand        = s.Hex("#7C6CF0")        // --brand
	ColorBrandHi      = s.Hex("#8F80F3")        // --brand-hi
	ColorCyan         = s.Hex("#57C8E8")        // --cyan 图标
	ColorOk           = s.Hex("#3DDC97")        // --ok
	ColorWarn         = s.Hex("#F0B35C")        // --warn
	ColorDanger       = s.Hex("#F06C7A")        // --danger
	ColorOnOk         = s.Hex("#082B1A")        // 成功色填充上的深墨
	ColorOnWarn       = s.Hex("#1A1A1A")        // 警示色填充上的深墨
	ColorForkUnknown  = s.Hex("#3A4150")        // 未识别客户端色点
	ColorDangerSoft   = ColorDanger.Alpha(0.12) // 危险按钮的淡危险底色
	ColorScrim        = ColorBase.Alpha(0.55)   // 封面遮罩
	ColorShadow       = s.RGBA(0, 0, 0, 0.45)   // 浮层投影
)

// 字号阶梯（ui-spec.md §6.2），按信息层级赋值；同一层级共用一个 token，
// 子层级不大于父层级，页面不写裸字号。
const (
	FontDisplay = 22 // 页面标题
	FontTitle   = 15 // 条目标题、品牌字
	FontSection = 14 // 分区 / 分组标题
	FontStrong  = 13 // 重点正文：条目名、客户端名、设置项名、主按钮
	FontBody    = 12 // 正文与控件：说明、胶囊、普通按钮、表单值
	FontCaption = 11 // 次要信息：元信息、计数、徽标、小按钮、小图形
)

// 间距标度（ui-spec.md §6.4）：1 档 = 4 DIP，所有 padding / gap / margin 只从
// 这里取值。按元素关系分档：同组紧邻取小档，容器内边距取大档，嵌套子容器
// 不压过外层内边距（格式塔：邻近 / 共同区域）。
const (
	Space1 = 4  // 紧邻：图标与文字、卡头与正文
	Space2 = 8  // 组内：按钮组、色点组、菜单项、列表行间
	Space3 = 12 // 容器内：元素间距、行内元素、紧凑容器内边距
	Space4 = 16 // 容器内边距：页面、卡片、列表与设置行
	Space5 = 20 // 一级分区：页面区块、主按钮水平内边距
	Space6 = 24 // 页面级留白：待处理区上方、空态
)

// 圆角与描边（ui-spec.md §6.3），按容器体量与层级取用；页面不写裸值。
const (
	RadiusSmall  = 6   // 小控件：按钮、导航项、菜单项、关闭钮
	RadiusMedium = 8   // 紧凑容器：日志框、状态条
	RadiusLarge  = 10  // 卡片 / 行 / 弹层 / 主按钮
	RadiusXLarge = 12  // 顶层主卡片（库卡）
	RadiusFull   = 999 // 胶囊 / 徽标 / 色条 / 进度填充（渲染时收束到短边一半）
)

const (
	StrokeBase   = 1   // 结构描边：卡片、行、控件、分隔线、轻提示
	StrokeStrong = 1.5 // 强调描边：弹层、取值卡、关闭态虚线、连线
)

// 弹层高度层级（ui-spec.md §6.3）：表面统一取浮层面，高度靠阴影偏移 / 模糊递增。
// 提示 < 锚定气泡 < Toast < 底部暂存条。
var (
	ShadowTip     = s.BoxShadow{Y: 2, Blur: 8, Color: ColorShadow}
	ShadowPopover = s.BoxShadow{Y: 4, Blur: 16, Color: ColorShadow}
	ShadowToast   = s.BoxShadow{Y: 6, Blur: 20, Color: ColorShadow}
	ShadowBar     = s.BoxShadow{Y: 8, Blur: 24, Color: ColorShadow}
)

// overlaySurface 弹层共用表面：最高层色面 + 强边框，描边宽度与圆角按高度层级叠加。
var overlaySurface = s.Of(s.Background(ColorHover), s.BorderColor(ColorBorderStrong))

// overlayTipStyle 轻提示（ε 层）：小圆角、结构描边与最浅阴影。
var overlayTipStyle = s.Of(overlaySurface, s.BorderWidth(StrokeBase), s.Padding(Space1, Space2),
	s.Radius(RadiusSmall), s.FontSize(FontBody), s.TextColor(ColorTextHi), s.Shadow(ShadowTip))

// DarkTheme LZSync 暗色主题：在 MyGo 暗色主题上换成调色板颜色；控件圆角与正文取 token。
func DarkTheme() *ui.Theme {
	t := ui.DarkTheme()
	t.Background = ColorBase
	t.Surface = ColorRaise
	t.SurfaceHover = ColorHover
	t.SurfacePressed = ColorCard
	t.Border = ColorBorder
	t.BorderStrong = ColorBorderStrong
	t.Text = ColorTextHi
	t.TextMuted = ColorTextMid
	t.Accent = ColorBrand
	t.AccentHover = ColorBrandHi
	t.AccentPressed = ColorBrand
	t.AccentText = ColorTextMax
	t.InactiveAccent = ColorBorderStrong
	t.Danger = ColorDanger
	t.Warning = ColorWarn
	t.Success = ColorOk
	t.Selection = ColorBrand.Alpha(0.35)
	t.Focus = ColorBrand
	t.Scrollbar = ColorBorderStrong
	t.Inverse = ColorCard
	t.InverseText = ColorTextHi
	t.Radius = RadiusSmall
	t.FontSize = FontStrong
	return t
}

// forkColors 各端色点（ui-spec.md §6.1）。
var forkColors = map[string]s.Color{
	"lazer":    s.Hex("#66CCFF"),
	"delta":    s.Hex("#C88BF5"),
	"ez2lazer": s.Hex("#FF7EB6"),
	"g0v0":     s.Hex("#7CE8B8"),
	"stable":   s.Hex("#F5C86B"),
}

// KnownForkOrder 已知端的通用顺序（lazer 优先）。
var KnownForkOrder = []string{"lazer", "delta", "ez2lazer", "g0v0", "stable"}

// IdentifyForkOrder 未识别客户端指认栏的 fork 点顺序（home.ts pendingNode，逐字保留）。
var IdentifyForkOrder = []string{"delta", "ez2lazer", "g0v0", "lazer", "stable"}

// ForkColor fork 色点颜色；未知端取 ColorForkUnknown。
func ForkColor(forkID string) s.Color {
	if c, ok := forkColors[forkID]; ok {
		return c
	}
	return ColorForkUnknown
}

// dotSpec 一个圆点的画法（Draw 内只画常量，不读 signal）。
type dotSpec struct {
	size   float32 // 圆点直径
	fill   s.Color // 零值 = 不填充
	edge   s.Color // 零值 = 无边缘描边（1.5，画在圆点边缘内侧）
	outer  s.Color // 零值 = 无外圈（2 宽，离圆点边缘 1.5）
	dim    bool    // 55% 不透明
	glyph  string  // 非空 = 居中文字（"?"）
	glyphC s.Color
}

// drawDot 用 Box + Draw 画圆点：外圈占位 1.5 偏移 + 2 线宽，元素盒随之放大。
func drawDot(d dotSpec) ui.Element {
	box := d.size
	if d.outer.IsSet() {
		box += 7
	}
	el := ui.Box().Style(s.Width(box), s.Height(box))
	if d.dim {
		el.Style(s.Opacity(0.55))
	}
	return el.Draw(func(p *ui.Painter, r ui.Rect) {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		if d.outer.IsSet() {
			p.Border(ui.Rect{X: r.X, Y: r.Y, W: r.W, H: r.H}, d.outer, 2, r.W/2)
		}
		dot := ui.Rect{X: cx - d.size/2, Y: cy - d.size/2, W: d.size, H: d.size}
		if d.fill.IsSet() {
			p.Fill(dot, d.fill, d.size/2)
		}
		if d.edge.IsSet() {
			p.Border(dot, d.edge, 1.5, d.size/2)
		}
		if d.glyph != "" {
			l := p.ShapeText(d.glyph, s.FontSize(FontCaption), r.W)
			p.Text(l, cx-l.Width/2, cy-l.Height/2, d.glyphC)
		}
	})
}

// ForkDot fork 色点：size 直径；ring = 外圈同色描边（基准端标记）；dim = 半透明
// （默认基准预选、未拍板）。
func ForkDot(forkID string, size float32, ring, dim bool) ui.Element {
	c := ForkColor(forkID)
	return ForkDotStyled(c, size, ring, dim)
}

// ForkDotStyled 是 ForkDot 的取色版：任意颜色的圆点（ring/dim 同 ForkDot）。
func ForkDotStyled(color s.Color, size float32, ring, dim bool) ui.Element {
	var outer s.Color
	if ring {
		outer = color
	}
	return drawDot(dotSpec{size: size, fill: color, outer: outer, dim: dim})
}

// UnknownDot 未识别客户端的「?」头像（qdot：18 灰底、强描边、低色问号）。
func UnknownDot() ui.Element {
	return drawDot(dotSpec{size: 18, fill: ColorHover, edge: ColorBorderStrong, glyph: "?", glyphC: ColorTextLow})
}

// 共享样式包（s.Of 一次做好；后写的属性覆盖先写的）。
var (
	// PageStyle 页面根：占满、内边距 16、纵向间距 12。
	PageStyle = s.Of(s.Width(s.Fill), s.Height(s.Fill), s.Padding(Space4), s.Gap(Space3))
	// CardStyle 内容卡片（库卡 hub）：卡片面、基础描边、大圆角；内边距大于内部元素间距。
	CardStyle = s.Of(s.Padding(Space4), s.Gap(Space3), s.Align(s.Center),
		s.Background(ColorCard), s.BorderWidth(StrokeBase), s.BorderColor(ColorBorder), s.Radius(RadiusXLarge))
	// RowStyle 横向行：居中对齐、间距 12。
	RowStyle = s.Of(s.Align(s.Center), s.Gap(Space3))
	// MutedText 辅助小字（正文档、低色）。
	MutedText = s.Of(s.FontSize(FontBody), s.TextColor(ColorTextLow))
	// TitleText 页面标题（展示档、粗体高对比）。
	TitleText = s.Of(s.FontSize(FontDisplay), s.FontWeight(s.Bold), s.TextColor(ColorTextHi))
	// NavItem 侧栏导航项；激活态叠 NavActive。
	NavItem = s.Of(s.Align(s.Center), s.Gap(Space2), s.Padding(Space2), s.Radius(RadiusSmall),
		s.TextColor(ColorTextMid), s.Cursor(s.CursorPointer), s.Hover(s.Background(ColorHover)))
	// NavActive 导航项激活态。
	NavActive = s.Of(s.Background(ColorHover), s.TextColor(ColorTextHi), s.FontWeight(s.Semibold))
	// DashedStyle 「关」态统一：强调虚线强描边（虚线卡 / 「＋」节点 / 关闭板块）。
	DashedStyle = s.Of(s.BorderWidth(StrokeStrong), s.BorderStyle(s.Dashed), s.BorderColor(ColorBorderStrong), s.Radius(RadiusLarge))
)
