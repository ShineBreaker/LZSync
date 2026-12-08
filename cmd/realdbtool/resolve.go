package main

// -phase resolve：把当前冲突清单与待确认行按「基准端优先、例外覆写」一键拍板，
// 再走与 UI 完全相同的 PrepareSelected → CommitRun 链路真实落地。
//
// 规则：
//   - 每个冲突单位的胜者端 = -override 命中标题子串者为指定端，否则 -base（默认 lazer）。
//   - 胜者端不持有该单位（如 lazer 的 game.ini 为空）→ 跳过并记原因：无法以它为准，
//     不猜测、不改写其它端（宁可保留差异）。
//   - 待确认（弱键版本配对）行按同一规则选端，同一身份只取一次。

import (
	"fmt"
	"sort"
	"strings"

	"lzsync/internal/appsvc"
	"lzsync/internal/hub"
)

// flagSet 可重复的字符串列表（"-override a=delta" 多次）。
type flagSet []string

func (f *flagSet) String() string { return strings.Join(*f, ",") }
func (f *flagSet) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// overrideRules 解析 -override 列表为「标题子串（小写）→ 胜者端」。
func overrideRules(raw []string) map[string]string {
	out := map[string]string{}
	for _, item := range raw {
		k, v, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	return out
}

// resolveSelections 冲突/待确认清单 → 拍板选集（按胜者端规则匹配）。
func resolveSelections(rows []appsvc.ConflictRow, confirms []appsvc.LibraryItem,
	base string, overrides map[string]string) (sel []appsvc.Selection, skipped map[string][]string) {
	skipped = map[string][]string{}
	pick := func(kind hub.EntityKind, label, forkDefault string, holders []string) (string, string) {
		lower := strings.ToLower(label)
		best, bestFork := -1, ""
		for needle, fork := range overrides {
			if strings.Contains(lower, needle) && len(needle) > best {
				best, bestFork = len(needle), fork
			}
		}
		want := base
		if bestFork != "" {
			want = bestFork
		}
		for _, h := range holders {
			if h == want {
				return want, ""
			}
		}
		if want == base {
			return "", fmt.Sprintf("%s 不持有（内部=%s）", base, forkDefault)
		}
		return "", fmt.Sprintf("%s 不持有", want)
	}

	for _, r := range rows {
		if r.Kind == hub.BaselineKindGameIni {
			// game.ini 只在持有快照键的端之间才有值可比；胜者端缺席时不猜。
		}
		winner, why := pick(hub.EntityKind(r.Kind), r.Label, r.BaselineFork, r.Forks)
		if winner == "" {
			skipped[r.Kind] = append(skipped[r.Kind], r.Label+" ← "+why)
			continue
		}
		sel = append(sel, appsvc.Selection{Kind: hub.EntityKind(r.Kind), ContentKey: r.ContentKey, Winner: winner})
	}

	seen := map[string]bool{}
	// 同一身份的两个版本行会各出一条 confirm 项：先把同一 IdentityKey 的持有端
	// 并起来再选端，否则「先出现的那一行」会把胜者端挡在外面（例如 lazer 只
	// 持有新版本、旧版本行里没有它）。
	type confirmGroup struct {
		item    appsvc.LibraryItem
		holders map[string]bool
		order   []string
	}
	var groups []*confirmGroup
	byIdentity := map[string]*confirmGroup{}
	for _, it := range confirms {
		g := byIdentity[it.IdentityKey]
		if g == nil {
			g = &confirmGroup{item: it, holders: map[string]bool{}}
			byIdentity[it.IdentityKey] = g
			groups = append(groups, g)
		}
		for _, f := range it.Forks {
			if (f.State == "confirm" || f.State == "has") && !g.holders[f.ForkID] {
				g.holders[f.ForkID] = true
				g.order = append(g.order, f.ForkID)
			}
		}
	}
	for _, g := range groups {
		winner, why := pick(g.item.Kind, g.item.Summary, "", g.order)
		if winner == "" {
			skipped["confirm"] = append(skipped["confirm"], g.item.Summary+" ← "+why)
			continue
		}
		if seen[g.item.IdentityKey] {
			continue
		}
		seen[g.item.IdentityKey] = true
		sel = append(sel, appsvc.Selection{Kind: g.item.Kind, ContentKey: g.item.ContentKey, Winner: winner})
	}
	return sel, skipped
}

// doResolve 一键拍板入口：拍板 → 预演 → （-confirm-write）真实写入 → 复检剩余冲突。
func doResolve(b *appsvc.Backend, base string, rawOverrides []string, commit bool) {
	overrides := overrideRules(rawOverrides)
	rows, err := b.Compare.ListConflicts()
	if err != nil {
		must(fmt.Errorf("ListConflicts: %w", err))
	}
	beatmaps, err := b.Compare.Library(hub.KindBeatmapSet)
	if err != nil {
		must(fmt.Errorf("Library: %w", err))
	}
	var confirms []appsvc.LibraryItem
	for _, it := range beatmaps {
		if it.State == "confirm" {
			confirms = append(confirms, it)
		}
	}

	sel, skipped := resolveSelections(rows, confirms, base, overrides)
	fmt.Printf("===== resolve：基准端=%s 例外=%v =====\n", base, overrides)
	fmt.Printf("[plan] 冲突 %d 行 + 待确认 %d 行 → 拍板 %d 项\n", len(rows), len(confirms), len(sel))
	byKind := map[string]int{}
	for _, s := range sel {
		byKind[string(s.Kind)+"|"+s.Winner]++
	}
	keys := make([]string, 0, len(byKind))
	for k := range byKind {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("    %-28s %d\n", k, byKind[k])
	}
	if len(skipped) > 0 {
		fmt.Println("[skip] 无法按基准端拍板（保留原状）：")
		sk := make([]string, 0, len(skipped))
		for k := range skipped {
			sk = append(sk, k)
		}
		sort.Strings(sk)
		for _, k := range sk {
			fmt.Printf("    %s：%d 项\n", k, len(skipped[k]))
			for i, item := range skipped[k] {
				if i >= 3 {
					fmt.Printf("        ……（其余 %d 项同理）\n", len(skipped[k])-3)
					break
				}
				fmt.Printf("        %s\n", item)
			}
		}
	}
	if len(sel) == 0 {
		fmt.Println("[resolve] 无可拍板项，结束")
		return
	}

	pv, err := b.Sync.PrepareSelected(sel)
	if err != nil {
		must(fmt.Errorf("PrepareSelected: %w", err))
	}
	printTargets(pv)
	if !commit {
		fmt.Println("[resolve] 未传 -confirm-write，跳过写入（预演已完成）")
		return
	}
	doCommitRun(b, pv.RunID)

	// 复检：写入 + 基线推进后再列一次冲突，看还剩多少。
	after, err := b.Compare.ListConflicts()
	if err != nil {
		fmt.Printf("[verify] 复检失败：%v\n", err)
		return
	}
	left := map[string]int{}
	for _, r := range after {
		left[r.Kind]++
	}
	fmt.Printf("[verify] 本轮后剩余冲突 %d 行\n", len(after))
	ks := make([]string, 0, len(left))
	for k := range left {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	for _, k := range ks {
		fmt.Printf("    %-18s %d\n", k, left[k])
	}
}
