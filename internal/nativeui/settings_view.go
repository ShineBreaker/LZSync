// 设置页（ui-spec.md §6 / settings.ts）：基础行 + 高级行 + 日志。
// Commit 5 实装；当前为可编译占位（显示页标题，供壳层路由测试定位）。

package nativeui

import (
	"github.com/egoist/mygo/ui"
)

// SettingsView 设置页：向当前父元素创建内容。
func SettingsView(a *AppState) {
	ui.Text(func() string { return T(a.Lang.Get(), "set.title") }).Style(TitleText)
}
