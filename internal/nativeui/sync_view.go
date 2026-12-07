// 同步台页（ui-spec.md §3）：拓扑（客户端行 + 双轨）、库卡、待处理收件箱。
// Commit 3 实装；当前为可编译占位（显示页标题，供壳层路由测试定位）。

package nativeui

import (
	"github.com/egoist/mygo/ui"
)

// SyncView 同步台页：向当前父元素创建内容。
func SyncView(a *AppState) {
	ui.Text(func() string { return T(a.Lang.Get(), RouteSync.TitleKey()) }).Style(TitleText)
}
