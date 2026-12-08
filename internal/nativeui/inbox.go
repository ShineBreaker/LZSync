// 待处理收件箱（ui-spec.md §3.5）：冲突单位 + 谱面集「待确认」行；侧栏徽标与
// 同步台共用一次读取，数据变更（AppState.Data）后重取，迟到结果按 generation 丢弃。

package nativeui

import (
	"slices"

	"github.com/egoist/mygo/ui"

	"lzsync/internal/hub"
	"lzsync/internal/logbuf"
)

// InboxMode 收件箱行类型。
type InboxMode uint8

const (
	InboxConflict InboxMode = iota
	InboxConfirm
)

// InboxItem 收件箱一行。
type InboxItem struct {
	Mode         InboxMode
	Kind         hub.EntityKind
	ContentKey   string
	Label        string
	Holders      []string // 已排序；展示时基准端前置
	BaselineFork string   // confirm 行留空
}

// inboxItemEqual 行相等（Holder 顺序相关）。
func inboxItemEqual(a, b InboxItem) bool {
	return a.Mode == b.Mode && a.Kind == b.Kind && a.ContentKey == b.ContentKey &&
		a.Label == b.Label && a.BaselineFork == b.BaselineFork && equalStrings(a.Holders, b.Holders)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// LoadInbox 在 goroutine 上跑：冲突（ListConflicts）∪ 谱面集 State=="confirm" 行。
// 冲突行 holders = 全部持有端字母序；待确认行 holders = 处于 confirm 态的端字母序。
func LoadInbox(b Backend) ([]InboxItem, error) {
	conflicts, err := b.Conflicts()
	if err != nil {
		return nil, err
	}
	beatmaps, err := b.Library(hub.KindBeatmapSet)
	if err != nil {
		return nil, err
	}
	items := make([]InboxItem, 0, len(conflicts)+len(beatmaps))
	for _, c := range conflicts {
		label := c.Label
		if label == "" {
			label = c.ContentKey
		}
		holders := slices.Clone(c.Forks)
		slices.Sort(holders)
		items = append(items, InboxItem{
			Mode: InboxConflict, Kind: hub.EntityKind(c.Kind), ContentKey: c.ContentKey,
			Label: label, Holders: holders, BaselineFork: c.BaselineFork,
		})
	}
	baseFork := b.Baseline()
	confirmByID := map[string]int{} // IdentityKey → items 下标（弱键双版本归并成一行）
	for _, it := range beatmaps {
		if it.State != "confirm" {
			continue
		}
		label := it.Summary
		if label == "" {
			label = it.ContentKey
		}
		holders := make([]string, 0, len(it.Forks))
		for _, f := range it.Forks {
			if f.State == "confirm" || f.State == "has" {
				holders = append(holders, f.ForkID)
			}
		}
		if it.IdentityKey != "" {
			if idx, dup := confirmByID[it.IdentityKey]; dup {
				for _, h := range holders {
					if !slices.Contains(items[idx].Holders, h) {
						items[idx].Holders = append(items[idx].Holders, h)
					}
				}
				slices.Sort(items[idx].Holders)
				if items[idx].BaselineFork == "" && baseFork != "" && slices.Contains(items[idx].Holders, baseFork) {
					items[idx].BaselineFork = baseFork
				}
				continue
			}
		}
		slices.Sort(holders)
		bf := ""
		if baseFork != "" && slices.Contains(holders, baseFork) {
			bf = baseFork
		}
		if it.IdentityKey != "" {
			confirmByID[it.IdentityKey] = len(items)
		}
		items = append(items, InboxItem{
			Mode: InboxConfirm, Kind: it.Kind, ContentKey: it.ContentKey, Label: label,
			Holders: holders, BaselineFork: bf,
		})
	}
	return items, nil
}

// refreshInbox 重取收件箱（由 Data 的 Effect 触发）；迟到的旧结果按 generation 丢弃。
func refreshInbox(c *ui.Context, st *AppState) {
	st.inboxGen++
	gen := st.inboxGen
	Go(c, func() ([]InboxItem, error) { return LoadInbox(st.Backend) }, func(items []InboxItem, err error) {
		if gen != st.inboxGen {
			return
		}
		if err != nil {
			logbuf.Warnf("ui: 刷新待处理列表失败：%v", err)
			return
		}
		st.Inbox.Set(items)
	})
}

// refreshCounts 重取侧栏类目计数（由 Data 的 Effect 触发）；失败只影响徽标，不 toast。
func refreshCounts(c *ui.Context, st *AppState) {
	st.countsGen++
	gen := st.countsGen
	Go(c, func() (map[string]int, error) { return st.Backend.HubCounts() }, func(m map[string]int, err error) {
		if gen != st.countsGen {
			return
		}
		if err != nil {
			logbuf.Warnf("ui: 刷新库计数失败：%v", err)
			return
		}
		st.Counts.Set(m)
	})
}
