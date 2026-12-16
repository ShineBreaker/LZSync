// 决策值卡（ui-spec.md §3.5/§4.4：收件箱与库行共享组件）：
// 冲突 → 逐端取值卡（缺席端置灰）+ 虚线「保留差异」卡；
// 待确认 → 单卡「更新为新版本」+ 虚线「不是同一谱面」卡（配对否决）；
// 删除行 → 单卡「恢复」。中枢行不提供（§0-B12 后 UI 不再给「以库为准」选项）。
// 三个页面只调用、不改签名；label 接受 string 或 func() string（跟随语言切换）。

package nativeui

import (
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
)

// DecideKind 处置动作种类（decide.ts DecideAction）。
type DecideKind uint8

const (
	DecideSelect DecideKind = iota // 普通勾选：以中枢为准
	DecideWinner                   // 以某端当前值为准
	DecideKeep                     // 保留差异
	DecideReject                   // 不是同一谱面（否决配对）
)

// DecideAction 一次处置：Winner 仅 DecideWinner 非空。
type DecideAction struct {
	Kind   DecideKind
	Winner string
}

// valueCardStyle 取值卡基底（.vcard）。
var valueCardStyle = s.Of(s.MinWidth(160), s.MaxWidth(320), s.Padding(Space3),
	s.Background(ColorRaise), s.BorderWidth(StrokeStrong), s.BorderColor(ColorBorder), s.Radius(RadiusLarge),
	s.Cursor(s.CursorPointer), s.Hover(s.BorderColor(ColorBorderStrong)))

// selectedCard 选中态（.vcard.sel）：警示色描边 + 内描边。
var selectedCard = s.Of(s.BorderColor(ColorWarn), s.Shadow(s.BoxShadow{Inset: true, Spread: StrokeBase, Color: ColorWarn}))

// cardHead 卡头（.vhead）：fork 色点 + 端名 / 标签。
func cardHead[V ui.StringValue](label V, forkID string) ui.Element {
	return ui.Row().Style(s.Gap(Space2), s.Align(s.Center)).Children(func() {
		if forkID != "" {
			ForkDot(forkID, 10, false, false)
		}
		ui.Text(label).Style(s.FontSize(FontBody), s.FontWeight(s.Bold), s.TextColor(ColorTextHi))
	})
}

// valueCard 逐端取值卡：缺席端（!Has）置灰不可点；sel = 已拍板；pre = 默认预选弱化高亮。
func valueCard(v appsvc.ConflictVariant, sel, pre bool, onPick func()) ui.Element {
	st := []s.Attr{valueCardStyle}
	switch {
	case sel:
		st = append(st, selectedCard)
	case pre:
		st = append(st, s.BorderColor(ColorBorderStrong))
	}
	card := ui.Box().Style(st...)
	if v.Has {
		card.OnClick(onPick)
	} else {
		card.Style(s.Disabled(s.Opacity(0.45), s.BorderColor(ColorBorder), s.Cursor(s.CursorDefault))).Disabled(true)
	}
	return card.Children(func() {
		cardHead(v.ForkID, v.ForkID)
		value := v.Value
		if value == "" {
			value = "—"
		}
		ui.Text(value).Style(s.MarginTop(Space1), s.FontSize(FontCaption), s.TextColor(ColorTextMid), s.MaxLines(3))
	})
}

// ConflictCards 冲突展开卡集：逐端取值卡（缺席端置灰），选中态由 selected 驱动；
// baseline = 默认预选端（排最前 + 未拍板时弱化高亮，不写入 staged；用户点卡后才正式
// 选中）。末尾虚线「保留差异」卡（KeepDifference）。label 跟随 a.Lang。
func ConflictCards(a *AppState, detail appsvc.ConflictDetail, selected, baseline string, onPick func(DecideAction)) ui.Element {
	variants := slices.Clone(detail.Variants)
	if baseline != "" {
		rank := func(id string) int {
			if id == baseline {
				return 1
			}
			return 0
		}
		slices.SortStableFunc(variants, func(x, y appsvc.ConflictVariant) int { return rank(y.ForkID) - rank(x.ForkID) })
	}
	return ui.Row().Style(s.Wrap(true), s.Gap(Space2), s.Align(s.Start)).Children(func() {
		for _, v := range variants {
			sel := selected == v.ForkID
			pre := selected == "" && baseline == v.ForkID && v.Has
			valueCard(v, sel, pre, func() { onPick(DecideAction{Kind: DecideWinner, Winner: v.ForkID}) })
		}
		DashedCard(func() string { return T(a.Lang.Get(), "decide.keep") }, false, false,
			func() { onPick(DecideAction{Kind: DecideKeep}) })
	})
}

// DashedCard 虚线处置卡：不选任何端的值、只改变「以后怎么判」的动作（保留差异 /
// 不是同一谱面）。veto = 否决配对（hover 危险色）；selected 选中态。
func DashedCard[V ui.StringValue](label V, veto bool, selected bool, onPick func()) ui.Element {
	hover := s.Hover(s.BorderColor(ColorWarn))
	if veto {
		hover = s.Hover(s.BorderColor(ColorDanger))
	}
	st := []s.Attr{valueCardStyle, s.BorderStyle(s.Dashed), s.BorderColor(ColorBorderStrong), hover}
	if selected {
		st = append(st, selectedCard)
	}
	return ui.Box().Style(st...).OnClick(onPick).Children(func() { cardHead(label, "") })
}

// SingleCard 单卡处置（待确认「更新为新版本」/ 删除行「恢复」）：警示色描边，选中态内描边。
func SingleCard[V ui.StringValue](label V, selected bool, onPick func()) ui.Element {
	st := []s.Attr{valueCardStyle, s.BorderColor(ColorWarn)}
	if selected {
		st = append(st, selectedCard)
	}
	return ui.Box().Style(st...).OnClick(onPick).Children(func() { cardHead(label, "") })
}
