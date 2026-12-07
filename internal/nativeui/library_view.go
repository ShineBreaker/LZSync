// 四类资料库页（ui-spec.md §4）：标题 + 计数 + 搜索 + 分段 + 可展开行（决策卡）。
// Commit 4 实装；当前为可编译占位（显示页标题，供壳层路由测试定位）。

package nativeui

import (
	"github.com/egoist/mygo/ui"

	"lzsync/internal/hub"
)

// LibraryView 资料库页（beatmap_set / collection / skin / score 共用）。
func LibraryView(a *AppState, kind hub.EntityKind) {
	ui.Text(func() string { return T(a.Lang.Get(), "nav."+string(kind)) }).Style(TitleText)
}
