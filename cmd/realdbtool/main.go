// Package main 真库全链测试驱动：不经 UI，直连 appsvc 真实后端走完整
// 功能面（扫描 → 收集 → 对比预演 → 计划 → 投放 → 收敛验证）。装配复刻
// main.go openDeps 的依赖布局（§3.4）。写目标库的投放必须显式传
// -confirm-write；只读阶段只写 LZSync 自有数据目录。
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"lzsync/internal/appsvc"
	"lzsync/internal/deploy"
	"lzsync/internal/filestore"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/inisettings"
)

func main() {
	home, _ := os.UserHomeDir()
	var (
		dataDir  = flag.String("data-dir", filepath.Join(home, ".local/share/lzsync-realdbtest"), "LZSync 自有数据目录（hub/store/snapshots/backups）")
		dataRoot = flag.String("data-root", filepath.Join(home, ".local/share"), "fork 数据根")
		phase    = flag.String("phase", "full", "scan|collect|compare|deploy|run|conflicts|resolve|verify|full")
		forkList = flag.String("forks", "lazer,delta,g0v0", "收集顺序（逗号分隔）")
		deployTo = flag.String("deploy-to", "delta", "投放目标 fork")
		maxSets  = flag.Int("max-sets", 3, "计划中谱面集上限")
		maxSkins = flag.Int("max-skins", 1, "计划中皮肤上限")
		maxScore = flag.Int("max-scores", 3, "计划中成绩上限")
		confirm  = flag.Bool("confirm-write", false, "允许执行投放（写目标库）")
		detail   = flag.Bool("detail", false, "conflicts 阶段打印逐项明细与待确认谱面集")
		base     = flag.String("base", "lazer", "resolve 阶段的默认胜者端（以它当前值为准）")
		override flagSet // -override "<标题子串>=<fork>"（可重复）
	)
	flag.Var(&override, "override", `resolve 阶段的例外胜者，形如 -override "Dance in the end=delta"（可重复）`)
	flag.Parse()

	b, closeHub, err := openBackend(*dataDir, *dataRoot)
	must(err)
	defer closeHub()

	switch *phase {
	case "scan":
		doScan(b)
	case "collect":
		doCollect(b, strings.Split(*forkList, ","))
	case "compare":
		doCompare(b, *deployTo, strings.Split(*forkList, ","))
	case "deploy":
		if !*confirm {
			must(errors.New("deploy 阶段需要 -confirm-write"))
		}
		doPlanDeploy(b, *deployTo, *maxSets, *maxSkins, *maxScore)
		doVerify(b, *deployTo)
	case "restore":
		must(doRestore(b, *deployTo, flag.Arg(0)))
	case "verify":
		doVerify(b, *deployTo)
	case "conflicts":
		// 冲突清单：快照态全类枚举 + 抽样展开两行明细验证 UnitConflict。
		doConflicts(b, *detail)
	case "bench":
		doBench(b)
	case "run":
		// §0.4 一轮同步编排真链路：PrepareRun（读范围→收集→三方判定→
		// 逐端计划）→ -confirm-write 才 CommitRun（逐目标端写入+基线推进）。
		pv := doPrepareRun(b)
		if *confirm {
			doCommitRun(b, pv.RunID)
		} else {
			fmt.Println("[run] 未传 -confirm-write，跳过 CommitRun（准备阶段已完成）")
		}
	case "resolve":
		// 一键拍板：全部冲突/待确认项按 -base（默认 lazer）取值，-override
		// 为指定条目改换胜者端；经 PrepareSelected → CommitRun 真实落地。
		doResolve(b, *base, []string(override), *confirm)
	case "full":
		doScan(b)
		doCollect(b, strings.Split(*forkList, ","))
		doCompare(b, *deployTo, strings.Split(*forkList, ","))
		if *confirm {
			doPlanDeploy(b, *deployTo, *maxSets, *maxSkins, *maxScore)
			doVerify(b, *deployTo)
		} else {
			fmt.Println("[plan] 未传 -confirm-write，跳过投放（只读链路已完成）")
		}
	default:
		must(fmt.Errorf("未知 phase %q", *phase))
	}
}

// openBackend 复刻 main.go openDeps 的装配（LZSYNC_DATA_DIR 语义改为
// -data-dir 显式传入）。
func openBackend(dataDir, dataRoot string) (*appsvc.Backend, func(), error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("创建数据目录 %s: %w", dataDir, err)
	}
	h, err := hub.Open(filepath.Join(dataDir, "hub.db"))
	if err != nil {
		return nil, nil, fmt.Errorf("打开 hub: %w", err)
	}
	store, err := filestore.Open(filepath.Join(dataDir, "store"))
	if err != nil {
		return nil, nil, fmt.Errorf("打开内容寻址仓: %w", err)
	}
	snaps, err := forks.OpenSnapshotStore(filepath.Join(dataDir, "snapshots"))
	if err != nil {
		return nil, nil, fmt.Errorf("打开结构档案目录: %w", err)
	}
	backups, err := guard.OpenBackups(filepath.Join(dataDir, "backups"))
	if err != nil {
		return nil, nil, fmt.Errorf("打开备份目录: %w", err)
	}
	gameIni, err := inisettings.OpenStore(filepath.Join(dataDir, "gameini"))
	if err != nil {
		return nil, nil, fmt.Errorf("打开 game.ini 快照仓: %w", err)
	}
	b, err := appsvc.NewRealBackend(appsvc.Deps{
		Hub:       h,
		Files:     filestore.NewEngine(store),
		Snapshots: snaps,
		Backups:   backups,
		Guard:     guard.NewGuard(builtinProcessNames()),
		DataRoot:  dataRoot,
		DataDir:   dataDir,
		GameIni:   gameIni,
	}, func(ev appsvc.ProgressEvent) {
		if ev.Total > 0 && ev.Current%100 == 0 && ev.Current != ev.Total {
			fmt.Printf("  [进度] %s %s %d/%d %s\n", ev.Service, ev.Stage, ev.Current, ev.Total, ev.Message)
		}
	})
	if err != nil {
		return nil, nil, err
	}
	return b, func() { _ = h.Close() }, nil
}

func builtinProcessNames() []string {
	seen := map[string]bool{}
	var names []string
	for _, p := range forks.All() {
		for _, n := range p.ProcessNames {
			if !seen[n] {
				seen[n] = true
				names = append(names, n)
			}
		}
	}
	return names
}

func doScan(b *appsvc.Backend) {
	fmt.Println("===== 1) 库扫描 =====")
	refs, err := b.Library.Scan()
	must(err)
	for _, r := range refs {
		fmt.Printf("[scan] %-8s realm=%s\n        ver=%d upstream=%d rev=%d source=%s\n",
			r.ForkID, r.RealmPath, r.DiskVersion, r.UpstreamVersion, r.ForkRev, r.VersionSource)
	}
	for _, c := range b.Library.List() {
		fmt.Printf("[card] %-8s %s realm=%d files=%d/%d running=%v(%v)\n",
			c.ForkID, c.VersionLabel, c.RealmSize, c.FilesSize, c.FilesCount, c.ProcessRunning, c.RunningNames)
	}
}

func doCollect(b *appsvc.Backend, forkIDs []string) {
	fmt.Println("===== 2) 收集 =====")
	for _, id := range forkIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		t0 := time.Now()
		rep, err := b.Sync.Collect(id)
		if err != nil {
			fmt.Printf("[collect:%s] 失败：%v\n", id, err)
			os.Exit(1)
		}
		var kinds []string
		for k, n := range rep.Entities {
			kinds = append(kinds, fmt.Sprintf("%s=%d", k, n))
		}
		sort.Strings(kinds)
		var skips []string
		for _, s := range rep.Skips {
			skips = append(skips, fmt.Sprintf("%s×%d", s.Reason, s.Count))
		}
		var modes []string
		for m, n := range rep.AdoptModeCounts {
			modes = append(modes, fmt.Sprintf("%s=%d", m, n))
		}
		sort.Strings(modes)
		fmt.Printf("[collect:%s] 耗时=%s 实体{%s} 跳过[%s] 文件收仓=%d(跳过%d) 形态{%s} ini键=%d\n",
			id, time.Since(t0).Round(time.Second), strings.Join(kinds, " "),
			strings.Join(skips, "; "), rep.FilesAdopted, rep.FilesSkipped,
			strings.Join(modes, " "), rep.IniKeysCollected)
	}
}

// rowCounts 按（类型,分类）聚合计数。
func rowCounts(rows []appsvc.DiffRow) map[string]int {
	m := map[string]int{}
	for _, r := range rows {
		m[string(r.Kind)+"|"+string(r.Category)]++
	}
	return m
}

func printRows(tag string, rows []appsvc.DiffRow) {
	m := rowCounts(rows)
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Printf("[%s] 共 %d 行：\n", tag, len(rows))
	for _, k := range keys {
		fmt.Printf("    %-40s %d\n", k, m[k])
	}
}

func doCompare(b *appsvc.Backend, target string, forkIDs []string) {
	fmt.Println("===== 3) 对比预演 =====")
	rows, err := b.Compare.PreviewDeploy(target)
	must(err)
	printRows("preview→"+target, rows)
	for i, r := range rows {
		if i >= 8 {
			fmt.Printf("    ……（其余省略）\n")
			break
		}
		fmt.Printf("    样例 %-11s %-18s %s%s\n", r.Kind, r.Category, r.Summary, skipNote(r))
	}
	del, err := b.Compare.DeletedEntries(target)
	must(err)
	fmt.Printf("[tombstone→%s] %d 行\n", target, len(del))
	for _, f := range forkIDs {
		f = strings.TrimSpace(f)
		if f == "" || f == target {
			continue
		}
		if _, err := b.Compare.CompareForks(f, target); err != nil {
			fmt.Printf("[fork↔fork %s→%s] 未接通：%v\n", f, target, err)
		}
	}
	st, err := b.Settings.Get()
	must(err)
	fmt.Printf("[settings] mode=%s nativeLib=%v symlink=%v hardlink=%v guard=%v 备份数=%d\n  hub=%s\n",
		st.Mode, st.NativeLibOK, st.LinkSymlink, st.LinkHardlink, st.GuardNames, st.BackupsCount, st.HubDBPath)
}

func skipNote(r appsvc.DiffRow) string {
	if r.SkipReason != "" {
		return "（" + r.SkipReason + "）"
	}
	return ""
}

// printTargets 逐目标端打印计划项与分解（预演结果）。
func printTargets(pv appsvc.RunPreview) {
	sort.Slice(pv.Targets, func(i, j int) bool { return pv.Targets[i].ForkID < pv.Targets[j].ForkID })
	for _, tp := range pv.Targets {
		var bd []string
		for k, n := range tp.Breakdown {
			bd = append(bd, fmt.Sprintf("%s=%d", k, n))
		}
		sort.Strings(bd)
		fmt.Printf("[target] %s 计划项=%d {%s}\n", tp.ForkID, tp.Items, strings.Join(bd, " "))
	}
	for _, sk := range pv.Skipped {
		fmt.Printf("[skipped] %s：%s\n", sk.ForkID, sk.Reason)
	}
	fmt.Printf("[pending] 冲突=%d 需确认=%d 恢复=%d 不支持=%d\n",
		pv.Pending.Conflicts, pv.Pending.NeedsConfirm, pv.Pending.Restore, pv.Pending.Unsupported)
}

// doPrepareRun 一轮同步准备段（§0.4 步骤 1-4 真链路）：逐端收集 → 三方
// 判定 → 逐端计划计数与待处理计数打印。
func doPrepareRun(b *appsvc.Backend) appsvc.RunPreview {
	fmt.Println("===== R1) PrepareRun（收集+三方判定+逐端计划）=====")
	pv, err := b.Sync.PrepareRun()
	if err != nil {
		fmt.Printf("[run] PrepareRun 失败：%v\n", err)
		os.Exit(1)
	}
	printTargets(pv)
	if len(pv.Pending.ByKind) > 0 {
		kinds := make([]string, 0, len(pv.Pending.ByKind))
		for k := range pv.Pending.ByKind {
			kinds = append(kinds, k)
		}
		sort.Strings(kinds)
		for _, k := range kinds {
			fmt.Printf("    冲突 %-18s %d\n", k, pv.Pending.ByKind[k])
		}
	}
	return pv
}

// doConflicts 冲突清单面：ListConflicts 全类枚举（按 kind 汇总 + 全量
// 行明细计数），并对每个 kind 抽样一行展开 UnitConflict 验证取值面。
func doConflicts(b *appsvc.Backend, detail bool) {
	rows, err := b.Compare.ListConflicts()
	if err != nil {
		must(fmt.Errorf("ListConflicts: %w", err))
	}
	byKind := map[string]int{}
	noLazerByKind := map[string]int{}
	for _, r := range rows {
		byKind[r.Kind]++
		hasLazer := false
		for _, f := range r.Forks {
			if f == "lazer" {
				hasLazer = true
				break
			}
		}
		if !hasLazer {
			noLazerByKind[r.Kind]++
		}
	}
	fmt.Printf("[conflicts] 共 %d 行\n", len(rows))
	kinds := make([]string, 0, len(byKind))
	for k := range byKind {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Printf("    %-18s %d (无 lazer=%d)\n", k, byKind[k], noLazerByKind[k])
	}
	// 基准端分布：默认勾选时按它入暂存（StageWinner），直接影响本轮写入。
	baseDist := map[string]int{}
	for _, r := range rows {
		key := r.Kind + "|" + r.BaselineFork
		if r.BaselineFork == "" {
			key = r.Kind + "|(无)"
		}
		baseDist[key]++
	}
	bkeys := make([]string, 0, len(baseDist))
	for k := range baseDist {
		bkeys = append(bkeys, k)
	}
	sort.Strings(bkeys)
	fmt.Println("--- 基准端分布 ---")
	for _, k := range bkeys {
		fmt.Printf("    %-28s %d\n", k, baseDist[k])
	}
	if detail {
		fmt.Println("--- 全部 beatmap_set / ruleset_setting 冲突 ---")
		for _, r := range rows {
			if r.Kind != string(hub.KindBeatmapSet) && r.Kind != string(hub.KindRulesetSetting) && !strings.Contains(strings.ToLower(r.Label), "dance") {
				continue
			}
			fmt.Printf("  [%s] key=%s label=%q baseline=%s forks=%v\n", r.Kind, r.ContentKey, r.Label, r.BaselineFork, r.Forks)
			if d, err := b.Compare.UnitConflict(hub.EntityKind(r.Kind), r.ContentKey); err == nil {
				for _, v := range d.Variants {
					if v.Has {
						fmt.Printf("      %-10s %s\n", v.ForkID, v.Value)
					}
				}
			}
		}
		fmt.Println("--- 待确认谱面集 (confirm) ---")
		if items, err := b.Compare.Library(hub.KindBeatmapSet); err == nil {
			for _, it := range items {
				if it.State == "confirm" {
					fmt.Printf("  [confirm] key=%s summary=%q forks=%+v\n", it.ContentKey, it.Summary, it.Forks)
				}
			}
		}
		return
	}
	// 抽样：每 kind 第一行展开明细。
	sampled := map[string]bool{}
	for _, r := range rows {
		if sampled[r.Kind] {
			continue
		}
		sampled[r.Kind] = true
		d, err := b.Compare.UnitConflict(hub.EntityKind(r.Kind), r.ContentKey)
		if err != nil {
			fmt.Printf("  [sample] %s %q 明细失败: %v\n", r.Kind, r.Label, err)
			continue
		}
		fmt.Printf("  [sample] %s %q（中枢可选=%v）\n", r.Kind, r.Label, d.CanPickHub)
		fmt.Printf("      中枢: %s\n", d.Canonical)
		for _, v := range d.Variants {
			mark := "缺席"
			if v.Has {
				mark = v.Value
			}
			fmt.Printf("      %-10s %s\n", v.ForkID, mark)
		}
	}
}

// doCommitRun 一轮执行段（§0.4 步骤 6-7）：逐端报告收集/投放/跳过面。
func doCommitRun(b *appsvc.Backend, runID string) {
	fmt.Println("===== R2) CommitRun（逐目标端写入+基线推进）=====")
	t0 := time.Now()
	rep, err := b.Sync.CommitRun(runID)
	if err != nil {
		fmt.Printf("[commit] 失败：%v\n", err)
		os.Exit(1)
	}
	fmt.Printf("[commit] 耗时=%s\n", time.Since(t0).Round(time.Second))
	for _, fr := range rep.Forks {
		var parts []string
		if fr.Skipped {
			parts = append(parts, "跳过:"+fr.SkipReason)
		}
		if fr.Collect != nil {
			var kinds []string
			for k, n := range fr.Collect.Entities {
				kinds = append(kinds, fmt.Sprintf("%s=%d", k, n))
			}
			sort.Strings(kinds)
			var skips []string
			for _, s := range fr.Collect.Skips {
				skips = append(skips, fmt.Sprintf("%s×%d", s.Reason, s.Count))
			}
			parts = append(parts, fmt.Sprintf("收集{%s} 跳过[%s]", strings.Join(kinds, " "), strings.Join(skips, "; ")))
		}
		if fr.Deploy != nil {
			cnt := map[string]int{}
			for _, a := range fr.Deploy.Applied {
				cnt[string(a.Kind)+"|"+string(a.Action)]++
			}
			var applied []string
			for k, n := range cnt {
				applied = append(applied, fmt.Sprintf("%s=%d", k, n))
			}
			sort.Strings(applied)
			parts = append(parts, fmt.Sprintf("投放{%s} 备份=%s", strings.Join(applied, " "), fr.Deploy.BackupPath))
			for _, s := range fr.Deploy.Skipped {
				parts = append(parts, fmt.Sprintf("投放skip[%s×%d]", s.Reason, s.Count))
			}
			for _, f := range fr.Deploy.FailedBatches {
				parts = append(parts, fmt.Sprintf("FAIL批#%d[%s]", f.BatchIndex, f.Reason))
			}
		}
		if fr.Error != "" {
			parts = append(parts, "错误:"+fr.Error)
		}
		fmt.Printf("[fork] %-8s src=%v tgt=%v %s\n", fr.ForkID, fr.Source, fr.Target, strings.Join(parts, " | "))
	}
	fmt.Printf("[pending] 冲突=%d 需确认=%d 恢复=%d 不支持=%d\n",
		rep.Pending.Conflicts, rep.Pending.NeedsConfirm, rep.Pending.Restore, rep.Pending.Unsupported)
	if rep.BaselineError != "" {
		fmt.Printf("[baseline] 推进失败：%s\n", rep.BaselineError)
	}
}

// pickSelection 从预演行选计划勾选集：收藏夹全量 + 各类型限量 create 项。
func pickSelection(rows []appsvc.DiffRow, maxSets, maxSkins, maxScores int) []appsvc.Selection {
	var sel []appsvc.Selection
	caps := map[hub.EntityKind]int{
		hub.KindBeatmapSet: maxSets,
		hub.KindSkin:       maxSkins,
		hub.KindScore:      maxScores,
	}
	for _, r := range rows {
		if !r.DefaultChecked {
			continue
		}
		switch r.Kind {
		case hub.KindCollection:
			sel = append(sel, appsvc.Selection{Kind: r.Kind, ContentKey: r.ContentKey})
		case hub.KindBeatmapSet, hub.KindSkin, hub.KindScore:
			if caps[r.Kind] > 0 {
				caps[r.Kind]--
				sel = append(sel, appsvc.Selection{Kind: r.Kind, ContentKey: r.ContentKey})
			}
		}
	}
	return sel
}

func doPlanDeploy(b *appsvc.Backend, target string, maxSets, maxSkins, maxScores int) {
	fmt.Println("===== 4) 计划与投放（写目标库）=====")
	rows, err := b.Compare.PreviewDeploy(target)
	must(err)
	sel := pickSelection(rows, maxSets, maxSkins, maxScores)
	fmt.Printf("[select] 勾选 %d 项\n", len(sel))
	plan, err := b.Compare.BuildPlan(target, sel)
	must(err)
	for _, it := range plan.Items {
		fmt.Printf("  [plan] %-15s %-14s %s%s\n", it.Action, it.Kind, it.Summary, skipNotePlan(it))
	}
	t0 := time.Now()
	rep, err := b.Sync.DeployCurrentPlan()
	if err != nil {
		fmt.Printf("[deploy] 失败：%v\n", err)
		os.Exit(1)
	}
	cnt := map[string]int{}
	for _, a := range rep.Applied {
		cnt[string(a.Kind)+"|"+string(a.Action)]++
	}
	var applied []string
	for k, n := range cnt {
		applied = append(applied, fmt.Sprintf("%s=%d", k, n))
	}
	sort.Strings(applied)
	fmt.Printf("[deploy] 耗时=%s applied{%s} 备份=%s\n", time.Since(t0).Round(time.Second),
		strings.Join(applied, " "), rep.BackupPath)
	for _, s := range rep.Skipped {
		fmt.Printf("    skip %s×%d\n", s.Reason, s.Count)
	}
	for _, f := range rep.FailedBatches {
		fmt.Printf("    FAIL 批#%d：%s（%d 项）\n", f.BatchIndex, f.Reason, len(f.Items))
	}
	for _, r := range rep.Repointed {
		fmt.Printf("    repoint %s %s：%s\n", r.Item.Kind, r.Item.ContentKey, r.Reason)
	}
	for _, g := range rep.GimmickWarnings {
		fmt.Printf("    gimmick告警 %s %s %s\n", g.Kind, g.ContentKey, g.Summary)
	}
	for _, n := range rep.NotRun {
		fmt.Printf("    notRun %s %s\n", n.Kind, n.ContentKey)
	}
}

func skipNotePlan(it deploy.PlanItem) string {
	if it.SkipReason != "" {
		return "（" + it.SkipReason + "）"
	}
	return ""
}

func doVerify(b *appsvc.Backend, target string) {
	fmt.Println("===== 5) 收敛验证（重收集 + 复预演）=====")
	rep, err := b.Sync.Collect(target)
	must(err)
	var kinds []string
	for k, n := range rep.Entities {
		kinds = append(kinds, fmt.Sprintf("%s=%d", k, n))
	}
	sort.Strings(kinds)
	fmt.Printf("[recollect:%s] 实体{%s}\n", target, strings.Join(kinds, " "))
	rows, err := b.Compare.PreviewDeploy(target)
	must(err)
	printRows("复预演→"+target, rows)
	plan, err := b.Compare.CurrentPlan()
	if err != nil {
		return
	}
	applied := map[string]bool{}
	for _, it := range plan.Items {
		if it.Action == deploy.ActionSkip {
			continue
		}
		applied[string(it.Kind)+"\x00"+it.ContentKey] = true
	}
	var remain []string
	for _, r := range rows {
		if applied[string(r.Kind)+"\x00"+r.ContentKey] {
			remain = append(remain, string(r.Kind)+"|"+r.ContentKey)
		}
	}
	if len(remain) == 0 {
		fmt.Println("[converge] 已投放键全部收敛（预演不再出现）")
	} else {
		for _, k := range remain {
			fmt.Printf("    未收敛：%s\n", k)
		}
	}
}

func must(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "realdbtool: %v\n", err)
		os.Exit(1)
	}
}

func doBench(b *appsvc.Backend) {
	measure := func(name string, fn func() string) {
		t0 := time.Now()
		extra := fn()
		fmt.Printf("[bench] %-32s %10s  %s\n", name, time.Since(t0).Round(time.Microsecond), extra)
	}
	for _, pass := range []string{"COLD", "WARM"} {
		fmt.Printf("===== %s =====\n", pass)
		measure("Library.List", func() string {
			cs := b.Library.List()
			return fmt.Sprintf("cards=%d", len(cs))
		})
		measure("Settings.Get", func() string {
			st, err := b.Settings.Get()
			must(err)
			return fmt.Sprintf("backups=%d", st.BackupsCount)
		})
		measure("Settings.GetAdvanced", func() string {
			_, err := b.Settings.GetAdvanced()
			must(err)
			return ""
		})
		measure("Compare.HubCounts", func() string {
			m, err := b.Compare.HubCounts()
			must(err)
			return fmt.Sprintf("%v", m)
		})
		measure("Compare.ListConflicts", func() string {
			rows, err := b.Compare.ListConflicts()
			must(err)
			return fmt.Sprintf("rows=%d", len(rows))
		})
		for _, k := range []hub.EntityKind{hub.KindBeatmapSet, hub.KindCollection, hub.KindSkin, hub.KindScore} {
			measure("Compare.Library("+string(k)+")", func() string {
				items, err := b.Compare.Library(k)
				must(err)
				return fmt.Sprintf("items=%d", len(items))
			})
		}
		measure("Compare.UnitConflict(game_ini)", func() string {
			d, err := b.Compare.UnitConflict(hub.EntityKind(hub.BaselineKindGameIni), "EditorDim")
			must(err)
			return fmt.Sprintf("variants=%d", len(d.Variants))
		})
	}
}

// doRestore 从备份还原目标库（SyncService.RestoreBackup，§6.3 恢复入口）。
// 用法：-phase restore -deploy-to delta -- <备份路径>。还原后重收集报告
// 实体数，供与还原前对照。
func doRestore(b *appsvc.Backend, target, backupPath string) error {
	fmt.Printf("===== 6) 从备份还原 %s ← %s =====\n", target, backupPath)
	if backupPath == "" {
		return errors.New("restore 需要位置参数 <备份路径>（deploy 报告的 BackupPath）")
	}
	if err := b.Sync.RestoreBackup(target, backupPath); err != nil {
		return err
	}
	rep, err := b.Sync.Collect(target)
	if err != nil {
		return fmt.Errorf("还原后重收集: %w", err)
	}
	var kinds []string
	for k, n := range rep.Entities {
		kinds = append(kinds, fmt.Sprintf("%s=%d", k, n))
	}
	sort.Strings(kinds)
	fmt.Printf("[restore:%s] 还原完成，重收集实体{%s}\n", target, strings.Join(kinds, " "))
	return nil
}
