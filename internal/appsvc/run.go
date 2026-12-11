package appsvc

// 一轮同步编排（design.md §0.4）：PrepareRun/PrepareSelected 读同步范围 →
// 逐端守卫 → 按角色收集 → 全局交集预演 → CommitRun 逐目标端写入 →
// 重收集刷新快照。冲突/需确认/恢复项一律不进自动计划（§0-B4/B5），
// 在 Pending 计数中呈现供用户手动处置。

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lzsync/internal/collect"
	"lzsync/internal/deploy"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
	"lzsync/internal/logbuf"
	"lzsync/internal/realmc"
)

// PendingSummary 一轮同步的待处理计数（§0-B4/B5/B6：绝不自动落地的行）。
type PendingSummary struct {
	Conflicts    int            // 冲突：多端取值不同（B5 无歧义检查拦下的 create 也在此计）
	NeedsConfirm int            // 需确认：版本更新（P1 一律不自动执行）
	Restore      int            // 恢复组（tombstone 命中的已删除项）
	Unsupported  int            // 不支持：全局交集排除等兼容跳过（预演即计，含无处拍板的冲突单位；CommitRun 后加上写入器的实际跳过数）
	ByKind       map[string]int // 冲突按 kind 分解（数据页未展示的类仍可处置——经服务面 Selection 拍板）
}

// RunTargetPreview 单个目标端的预览（将写入的动作项数，不含 skip）。
// Breakdown 是 kind|action → 项数的聚合诊断面（realdbtool 与执行页可
// 复核计划构成；键序按字典序序列化为 "kind|action" 形式）。
// Warnings 是计划项告警文案的去重视图（R6 delta gimmick 流出告警等，
// 预演期呈现给用户，默认仍可同步）。
type RunTargetPreview struct {
	ForkID    string
	Items     int
	Breakdown map[string]int
	Warnings  []string
}

// RunSkippedFork 本轮被跳过的端（运行中/收集失败等），携原因。
type RunSkippedFork struct {
	ForkID string
	Reason string
}

// RunPreview PrepareRun/PrepareSelected 的返回：runID + 逐目标端预览 +
// 跳过端 + 待处理计数。
type RunPreview struct {
	RunID   string
	Targets []RunTargetPreview
	Skipped []RunSkippedFork
	Pending PendingSummary
}

// ForkRunReport 单端的一轮执行摘要（收集/投放报告指针，nil = 未走到该步）。
type ForkRunReport struct {
	ForkID     string
	Source     bool // 本轮按角色拉取
	Target     bool // 本轮按角色写入
	Skipped    bool // 守卫/收集跳过（本轮不读不写）
	SkipReason string
	Collect    *collect.Report // 首轮收集；写入成功的目标端为投放后重收集
	Deploy     *deploy.Report
	Error      string // 投放/收尾失败（如实记录，不阻断其余目标端）
}

// RunReport CommitRun 的执行摘要。
type RunReport struct {
	Forks   []ForkRunReport
	Pending PendingSummary
	// BaselineError 基线推进失败（§0.3：推进失败下一轮会重判——写入本身
	// 幂等，如实呈现不阻断）。
	BaselineError string
}

// preparedRun 是 Prepare 与 Commit 之间的计划快照（只保留最新一轮）。
type preparedRun struct {
	plans          map[string]*deploy.Plan
	ini            map[string]map[string]deploy.IniValue // 逐端 ini 决定值（§0.3 逐键）
	forced         map[unitKey]*unitDecision             // 勾选拍板的 forced 判定（基线推进写决定值）
	skipped        map[string]string
	modes          map[string]collect.Mode // 各端本轮收集模式（写后重收集复用）
	roles          map[string]ForkRole
	refs           map[string]forks.LibraryRef
	kinds          map[hub.EntityKind]bool
	gameIni        bool
	sources        []string // 全部 Source 端（含被跳过——最后已知值参与判定）
	intersection   []string // 全局交集端清单（全部 Target=true 端）
	collectReports map[string]*collect.Report
	pending        PendingSummary
	order          []string        // 参与端排序（ForkID 序）
	fresh          map[string]bool // 本轮收集成功的端（presence 快照可信）
	freshIni       map[string]bool // 本轮 ini 快照成功的端
	// 基线推进面（§0.3）：全量轮 = 全部评估单位；勾选轮 = selUnits 子集。
	units    map[unitKey]*unitRow
	decs     map[unitKey]*unitDecision
	sel      []Selection
	selUnits map[unitKey]bool
	in       *decideInput // 判定输入面（写后重读取值时复用其索引）
}

var runSeq atomic.Int64

// sectionKinds 板块 → 实体类的圈定（game_ini 无实体类，只控 ini 收集面；
// beatmap_set 板块含 beatmap 难度）。
var sectionKinds = map[Section][]hub.EntityKind{
	SectionBeatmaps:        {hub.KindBeatmapSet, hub.KindBeatmap},
	SectionCollections:     {hub.KindCollection},
	SectionSkins:           {hub.KindSkin},
	SectionScores:          {hub.KindScore},
	SectionKeyBindings:     {hub.KindKeyBinding},
	SectionRulesetSettings: {hub.KindRulesetSetting},
	SectionModPresets:      {hub.KindModPreset},
}

// scopeKinds 板块开关 → 本轮收集/预演的 kind 面（§0：全板块开时恒非 nil
// 也无妨——恒真映射；全关时 nil 会让 hub 当「全部」处理，故恒给非 nil）。
func scopeKinds(cfg *configStore) map[hub.EntityKind]bool {
	out := map[hub.EntityKind]bool{}
	for _, sec := range AllSections {
		if cfg.sectionEnabled(sec) {
			for _, k := range sectionKinds[sec] {
				out[k] = true
			}
		}
	}
	return out
}

// collectMode 按角色取收集模式（§0 角色模型）。
func collectMode(role ForkRole) collect.Mode {
	switch {
	case role.Source && role.Target:
		return collect.ModeFull
	case role.Source:
		return collect.ModeSourceOnly
	default:
		return collect.ModeSnapshotOnly
	}
}

// applyGate 并行收集的「入 hub」排序闸门（collect.ApplyGate 的实现）：各端
// 投影并行，入 hub 按端序（parts 的 ForkID 升序——与顺序收集时一致）逐个
// 放行。canonical 首见即定且不可改（§0-B2）：若让入 hub 随 goroutine 调度
// 先后进行，同一内容键多端持有且载荷有别时（如 Hidden 各端不同），每轮
// 的 canonical 载荷与来源端都可能不同。
type applyGate struct {
	mu   sync.Mutex
	cond *sync.Cond
	next int // 下一个可入 hub 的端序号
}

// applyTicket 闸门的一个端位（序号即放行顺序）。
type applyTicket struct {
	gate *applyGate
	i    int
}

// Enter 阻塞到轮到本端入 hub。
func (t applyTicket) Enter() {
	t.gate.mu.Lock()
	for t.gate.next != t.i {
		t.gate.cond.Wait()
	}
	t.gate.mu.Unlock()
}

// Leave 放行下一端：入 hub 完成后调用；没走到 Enter 的端（投影失败、守卫
// 拦截）也必须调用——等到轮到自己再跳过，否则后续端永久等待。幂等。
func (t applyTicket) Leave() {
	t.gate.mu.Lock()
	defer t.gate.mu.Unlock()
	for t.gate.next < t.i {
		t.gate.cond.Wait()
	}
	if t.gate.next == t.i {
		t.gate.next++
		t.gate.cond.Broadcast()
	}
}

// newApplyGate 造一个从 0 号位开始放行的闸门。cond 必须随实例建好：零值
// applyGate 上 Enter/Leave 会对着 nil 调 Wait。
func newApplyGate() *applyGate {
	g := &applyGate{}
	g.cond = sync.NewCond(&g.mu)
	return g
}

// PrepareRun 准备一轮同步（§0.4 步骤 1-4）：参与端 = 已注册且 Source||Target；
// 逐端守卫（运行中 → 跳过，本轮不读不写）；按角色选 Mode、按开启板块圈定
// Kinds 逐端收集；对每个未跳过的目标端预演 —— 只取 create 且非恢复组的项
// 入计划（冲突/版本更新/恢复计入 Pending，B4/B5/B6）。计划保存在内存
// （只保留最新一轮），CommitRun 凭 runID 执行。
func (s *realSync) PrepareRun() (RunPreview, error) {
	return s.prepareRun(context.Background(), nil)
}

// PrepareSelected 数据页勾选触发的一轮：计划只含 sel 中的项；sel 中的
// 冲突（→update）、恢复（Restore）、弱键版本（NeedsConfirm）视为用户
// 显式处置，允许入计划；仍受板块开关、目标角色与全局交集约束。不在任何
// 目标端预演中的勾选按「快照过期」记 skip 项。
func (s *realSync) PrepareSelected(sel []Selection) (RunPreview, error) {
	return s.prepareRun(context.Background(), sel)
}

func (s *realSync) prepareRun(ctx context.Context, sel []Selection) (RunPreview, error) {
	startedAt := time.Now()
	modeLabel := "全量"
	if sel != nil {
		modeLabel = fmt.Sprintf("勾选(%d项)", len(sel))
	}
	if err := s.begin("run", ""); err != nil {
		logbuf.Warnf("sync: 预演被拒（%s）: %v", modeLabel, err)
		return RunPreview{}, err
	}
	defer s.finish()
	ctx, cancel := context.WithCancel(ctx)
	s.setCancel(cancel)
	defer cancel()

	kinds := scopeKinds(s.cfg)
	// ini：板块开即收快照 + 建判定单位（勾选轮的 ini 处置项需要单位
	// 在场且值为当前值——快照仓可能从未填充，不能只靠存量）。
	wantGameIni := s.cfg.sectionEnabled(SectionGameIni)
	intersection := s.cfg.targetForkIDs() // 全部 Target 端（含将被跳过的）

	// 参与端：已注册且 Source||Target。
	var parts []struct {
		ref  forks.LibraryRef
		role ForkRole
	}
	for _, ref := range s.reg.all() {
		role, ok := s.cfg.role(ref.ForkID)
		if !ok || (!role.Source && !role.Target) {
			continue
		}
		parts = append(parts, struct {
			ref  forks.LibraryRef
			role ForkRole
		}{ref, role})
	}
	logbuf.Infof("sync: 开始预演 [%s] 参与端=%d 目标交集=%v gameIni=%v", modeLabel, len(parts), intersection, wantGameIni)
	if sel != nil {
		for i, sl := range sel {
			if i >= 20 {
				logbuf.Debugf("sync: 勾选明细（其余 %d 项省略）", len(sel)-i)
				break
			}
			logbuf.Debugf("sync: sel[%d] kind=%s key=%s winner=%q", i, sl.Kind, hashPrefixFor(sl.ContentKey), sl.Winner)
		}
	}

	run := &preparedRun{
		plans:          map[string]*deploy.Plan{},
		ini:            map[string]map[string]deploy.IniValue{},
		skipped:        map[string]string{},
		modes:          map[string]collect.Mode{},
		roles:          map[string]ForkRole{},
		refs:           map[string]forks.LibraryRef{},
		kinds:          kinds,
		gameIni:        wantGameIni,
		intersection:   intersection,
		collectReports: map[string]*collect.Report{},
		fresh:          map[string]bool{},
		freshIni:       map[string]bool{},
		sel:            sel,
	}

	// §0.4 步骤 2：逐端守卫 + 按角色收集。各端的库、目录与游戏进程互不
	// 相干，端间并行；结果各写各的槽位，全部返回后按 ForkID 序归并
	//（§0-B11：一端失败不拖累其他端）。入 hub 经排序闸门按端序放行——
	// canonical 首见即定且不可改（§0-B2），不能由 goroutine 调度决定。
	type collectOutcome struct {
		skip   string // 守卫/收集失败原因；空 = 成功
		report collect.Report
	}
	outcomes := make([]collectOutcome, len(parts))
	gate := newApplyGate()
	var wg sync.WaitGroup
	for i, p := range parts {
		run.roles[p.ref.ForkID] = p.role
		run.refs[p.ref.ForkID] = p.ref
		run.order = append(run.order, p.ref.ForkID)
		run.modes[p.ref.ForkID] = collectMode(p.role)
		wg.Add(1)
		go func(i int, ref forks.LibraryRef, mode collect.Mode) {
			defer wg.Done()
			// 守卫拦截/收集失败（没走到入 hub）的端也放行后续端。
			defer (applyTicket{gate, i}).Leave()
			if err := s.guardClear(ref.ForkID); err != nil {
				outcomes[i].skip = fmt.Sprintf("游戏运行中：%s", err.Error())
				return
			}
			// 仅目标端也收 ini 快照（v(t) 与基线输入，读侧不改文件）。
			opts := collect.Options{Mode: mode, Kinds: kinds, GameIni: wantGameIni, ApplyGate: applyTicket{gate, i}}
			collectAt := time.Now()
			s.prog(ProgressEvent{Service: "run", Stage: string(collect.StageProject), ForkID: ref.ForkID, At: time.Now(),
				Message: fmt.Sprintf("开始收集 %s", ref.ForkID)})
			cr, err := s.cRunner().CollectWith(ctx, ref, opts, func(stage collect.Stage, current, total int) {
				s.prog(ProgressEvent{Service: "run", Stage: string(stage), ForkID: ref.ForkID, Current: current, Total: total,
					At: time.Now(), Message: fmt.Sprintf("%s · %s：%d/%d", ref.ForkID, stageLabel(stage), current, total)})
			})
			if err != nil {
				outcomes[i].skip = err.Error() // 收集失败的端不写（presence 失真）
				logbuf.Errorf("sync: 收集 %s 失败（%s）：%v", ref.ForkID, time.Since(collectAt).Round(time.Millisecond), err)
				return
			}
			logbuf.Debugf("sync: 收集 %s 完成（%s, mode=%v, entities=%v, skips=%d）",
				ref.ForkID, time.Since(collectAt).Round(time.Millisecond), mode, cr.Entities, len(cr.Skips))
			outcomes[i].report = cr
		}(i, p.ref, collectMode(p.role))
	}
	wg.Wait()
	for i, p := range parts {
		fid, oc := p.ref.ForkID, outcomes[i]
		if oc.skip != "" {
			run.skipped[fid] = oc.skip
			logbuf.Warnf("sync: 跳过 %s（%s）", fid, oc.skip)
			continue
		}
		cr := oc.report
		run.collectReports[fid] = &cr
		run.fresh[fid] = true
		if s.deps.GameIni != nil && wantGameIni {
			run.freshIni[fid] = true
		}
	}
	sort.Strings(run.order)

	// §0.3 三方判定：候选来源 = 全部 Source 端（含被跳过——presence 是
	// 最后已知取值）；目标 = 全部 Target 端（含被跳过——它们仍参与全局
	// 交集与保护判定，只是不出计划）。
	sourceIDs := s.cfg.sourceForkIDs()
	sort.Strings(sourceIDs)
	run.sources = sourceIDs
	live := map[string]bool{}
	for _, p := range parts {
		if p.role.Target && run.skipped[p.ref.ForkID] == "" {
			live[p.ref.ForkID] = true
		}
	}
	outcome, err := runDecisions(ctx, &s.deps, sourceIDs, intersection, live, kinds, wantGameIni, run.freshIni)
	if err != nil {
		logbuf.Errorf("sync: 三方判定失败：%v", err)
		return RunPreview{}, fmt.Errorf("三方判定: %w", err)
	}
	run.units, run.decs, run.pending, run.in = outcome.units, outcome.decs, outcome.pending, outcome.in
	// B3 写入列全局交集（全部目标端列面交集）：装配一次，两轮共用。
	colIxn := s.columnIntersectionFor(run.refs, intersection)

	if sel == nil {
		// §0.4 步骤 3-4（全量轮）：计划与 ini 决定值由三方判定产出，
		// 逐 live 目标端装计划。
		for _, p := range parts {
			if !p.role.Target || !live[p.ref.ForkID] {
				continue
			}
			plan, err := deploy.NewPlan(p.ref.ForkID, outcome.plans[p.ref.ForkID])
			if err != nil {
				run.skipped[p.ref.ForkID] = err.Error()
				continue
			}
			plan.Target = p.ref
			plan.Intersection = intersection
			plan.ColumnIntersection = colIxn
			// R6 gimmick 预演告警（与 BuildPlan 同口径，appsvc 装配面补扫）。
			if err := deploy.MarkGimmickWarnings(ctx, s.deps.Hub, s.deps.Files.Store, plan.Items); err != nil {
				run.skipped[p.ref.ForkID] = err.Error()
				continue
			}
			run.plans[p.ref.ForkID] = &plan
		}
		run.ini = outcome.ini
	} else {
		// 勾选轮（§0.4 手动处置）：勾选项即用户对冲突/恢复/弱键的显式
		// 拍板，按 canonical 变体生成计划（planItemFrom）；判定产物只用于
		// 待处理计数与基线推进面（selUnits 在 CommitRun 计算）。
		// 带 Winner 的勾选项走「以该端为准」处置装配（resolveSel）：胜者
		// 端当前取值作决定值、forced 语义解锁弱键/恢复门。
		var resolved []Selection
		selSet := make(map[string]bool, len(sel))
		for _, sl := range sel {
			if sl.Winner != "" {
				resolved = append(resolved, sl)
			} else {
				selSet[string(sl.Kind)+"\x00"+sl.ContentKey] = true
			}
		}
		resolvedPlans, resolvedIni, forced, rejects, err := s.resolveSel(ctx, resolved, outcome)
		if err != nil {
			logbuf.Errorf("sync: 勾选处置装配失败：%v", err)
			return RunPreview{}, fmt.Errorf("处置装配: %w", err)
		}
		for k, reason := range rejects {
			logbuf.Warnf("sync: 勾选处置被拒 key=%s reason=%s", k, reason)
		}
		resolvedKeys := make(map[string]bool, len(resolved))
		for _, sl := range resolved {
			key := string(sl.Kind) + "\x00" + sl.ContentKey
			if rejects[key] == "" {
				resolvedKeys[key] = true
			}
		}
		for t, m := range resolvedIni {
			if run.ini[t] == nil {
				run.ini[t] = map[string]deploy.IniValue{}
			}
			for k, v := range m {
				run.ini[t][k] = v
			}
		}
		run.forced = forced
		sum := newSummarizer(s.deps.Hub)
		for _, p := range parts {
			if !p.role.Target || !live[p.ref.ForkID] {
				continue
			}
			items, err := s.cmp.allReconcileItems(ctx, p.ref.ForkID)
			if err != nil {
				run.skipped[p.ref.ForkID] = err.Error()
				continue
			}
			// 合并胜者处置项：同键时胜者项胜（显式拍板优先）——resolved
			// 键先占位，canonical 项跳过已占键，防 NewPlan 同键报错。
			seen := map[string]bool{}
			for _, it := range resolvedPlans[p.ref.ForkID] {
				seen[string(it.Kind)+"\x00"+it.ContentKey] = true
			}
			var planItems []deploy.PlanItem
			for _, it := range items {
				key := string(it.Kind) + "\x00" + it.ContentKey
				if !kinds[it.Kind] || !selSet[key] || seen[key] {
					continue
				}
				planItems = append(planItems, planItemFrom(it, sum))
			}
			planItems = append(planItems, resolvedPlans[p.ref.ForkID]...)
			// 勾选轮的计划绕开/半绕开 assemblePlans（planItemFrom 按对账
			// 类目直接出项；Winner 项的装配看不到无 Winner 勾选的同批
			// 谱面集）：执行期写入器的现场复核规则在这里补齐预演对偶，
			// 否则「预演 N / 执行跳过 M」在该入口原样复现。
			planItems = preflightPlanItems(ctx, outcome.in, p.ref.ForkID, planItems)
			// 装配期误判的缺锚成绩（同批无 Winner 谱面集能补锚）升回
			// create；随后把仍被判 skip 的拍板项收回 writable——跳过的项
			// 不落地，基线不能记决定值，否则下一轮静默消失。
			upgradeAnchoredScoreItems(outcome.in, p.ref.ForkID, planItems)
			retractForcedWritable(outcome.in, forced, p.ref.ForkID, planItems)
			// 勾选但不在本端预演中的项：逐端如实记 skip（快照可能已过期）。
			inPlan := seen
			for _, it := range items {
				inPlan[string(it.Kind)+"\x00"+it.ContentKey] = true
			}
			for _, sl := range sel {
				key := string(sl.Kind) + "\x00" + sl.ContentKey
				reason := rejects[key]
				if reason == "" && (inPlan[key] || resolvedKeys[key]) {
					continue
				}
				if reason == "" {
					reason = "预演数据中不存在该键（快照可能已过期，请刷新预览）"
				}
				planItems = append(planItems, deploy.PlanItem{
					Kind: sl.Kind, ContentKey: sl.ContentKey, Action: deploy.ActionSkip,
					Summary:    sum.summary(sl.Kind, sl.ContentKey),
					SkipReason: reason,
				})
			}
			plan, err := deploy.NewPlan(p.ref.ForkID, planItems)
			if err != nil {
				run.skipped[p.ref.ForkID] = err.Error()
				continue
			}
			plan.Target = p.ref
			plan.Intersection = intersection
			plan.ColumnIntersection = colIxn
			// R6 gimmick 预演告警（与 BuildPlan 同口径，appsvc 装配面补扫）。
			if err := deploy.MarkGimmickWarnings(ctx, s.deps.Hub, s.deps.Files.Store, plan.Items); err != nil {
				run.skipped[p.ref.ForkID] = err.Error()
				continue
			}
			run.plans[p.ref.ForkID] = &plan
		}
	}

	// 预览：将写入的动作项数（不含 skip，包含待写入的 game.ini 键数）。
	targets := []RunTargetPreview{}
	for _, fid := range run.order {
		plan, ok := run.plans[fid]
		iniCount := len(run.ini[fid])
		if !ok && iniCount == 0 {
			continue
		}
		n := 0
		bd := map[string]int{}
		var warnings []string
		if ok {
			seenWarn := map[string]bool{}
			for _, it := range plan.Items {
				bd[string(it.Kind)+"|"+string(it.Action)]++
				if it.Action != deploy.ActionSkip {
					n++
				}
				if it.Warning != "" && !seenWarn[it.Warning] {
					seenWarn[it.Warning] = true
					warnings = append(warnings, it.Warning)
				}
			}
		}
		if iniCount > 0 {
			bd[hub.BaselineKindGameIni+"|update"] += iniCount
			n += iniCount
		}
		targets = append(targets, RunTargetPreview{ForkID: fid, Items: n, Breakdown: bd, Warnings: warnings})
	}
	skipped := []RunSkippedFork{}
	for fid, reason := range run.skipped {
		skipped = append(skipped, RunSkippedFork{ForkID: fid, Reason: reason})
	}
	sort.Slice(skipped, func(i, j int) bool { return skipped[i].ForkID < skipped[j].ForkID })

	runID := fmt.Sprintf("run-%d-%d", time.Now().UnixMilli(), runSeq.Add(1))
	s.mu.Lock()
	s.runs = map[string]*preparedRun{runID: run} // 只保留最新一轮
	s.mu.Unlock()
	totalItems := 0
	var targetBriefs []string
	for _, tp := range targets {
		totalItems += tp.Items
		targetBriefs = append(targetBriefs, fmt.Sprintf("%s=%d", tp.ForkID, tp.Items))
		if logbuf.DebugEnabled() {
			logbuf.Debugf("sync: 预览 %s items=%d breakdown=%v", tp.ForkID, tp.Items, tp.Breakdown)
			if plan := run.plans[tp.ForkID]; plan != nil {
				skipReasons := map[string]int{}
				for _, it := range plan.Items {
					if it.Action == deploy.ActionSkip {
						skipReasons[it.SkipReason]++
					}
				}
				if len(skipReasons) > 0 {
					logbuf.Debugf("sync: 预览 %s 跳过原因=%v", tp.ForkID, skipReasons)
				}
			}
		}
	}
	logbuf.Infof("sync: 预演完成 [%s] runID=%s 耗时=%s 可写入=%d [%s] 跳过端=%d 待处理(冲突=%d 待确认=%d 恢复=%d)",
		modeLabel, runID, time.Since(startedAt).Round(time.Millisecond), totalItems,
		strings.Join(targetBriefs, ", "), len(skipped),
		run.pending.Conflicts, run.pending.NeedsConfirm, run.pending.Restore)
	return RunPreview{RunID: runID, Targets: targets, Skipped: skipped, Pending: run.pending}, nil
}

// forkOutcome 是单端投放的产出：各端 goroutine 只写自己的槽位，全部
// 返回后由 CommitRun 按 ForkID 序归并进报告。
type forkOutcome struct {
	fr          ForkRunReport
	fresh       bool      // presence 快照可信（无写入，或写入并重收集成功）
	freshIni    bool      // ini 快照可信
	unsupported int       // 执行期现场新判定的全局交集跳过数（预演已计的不重复）
	recollect   bool      // 待重收集（realm 写入成功）
	reloaded    bool      // 已重收集：取值面须按写后快照重读
	iniReloaded bool      // ini 写入成功且快照已重读
	unwritable  []unitKey // ini 决定值未落盘的单位：该端基线不强写决定值
}

// CommitRun 执行已准备的一轮（§0.4 步骤 6-7）：逐目标端投放（一端失败
// 记 Error 继续下一端）→ game.ini 按交集随后（板块开且有来源快照，源从
// Source 端中挑最新快照）→ 对写入成功的目标端按原 Mode 重收集刷新快照
// → 以写后重读的取值推进基线。投放与重收集各自端间并行，但分两步走
// （先全部投放、再全部重收集）：投放期间 hub 的版本链/快照不因别的端
// 重收集而变动，各端读到的与预演快照一致。未知/过期 runID → 错误「请
// 重新同步」。
func (s *realSync) CommitRun(runID string) (RunReport, error) {
	startedAt := time.Now()
	// 先拿忙锁再消费 runID——busy 时直接报错而非把计划删掉丢掉。
	if err := s.begin("run", ""); err != nil {
		logbuf.Warnf("sync: 执行被拒 runID=%s: %v", runID, err)
		return RunReport{}, err
	}
	defer s.finish()
	defer s.stats.invalidate("")
	s.mu.Lock()
	run, ok := s.runs[runID]
	if ok {
		delete(s.runs, runID) // 一轮计划只消费一次
	}
	s.mu.Unlock()
	if !ok {
		logbuf.Warnf("sync: 执行计划不存在或已过期 runID=%s", runID)
		return RunReport{}, errors.New("appsvc: 本轮同步计划已失效或不存在，请重新同步")
	}
	logbuf.Infof("sync: 开始写入 runID=%s 参与端=%v", runID, run.order)
	ctx, cancel := context.WithCancel(context.Background())
	s.setCancel(cancel)
	defer cancel()

	// 并行投放途中暂挂备份保留清理（清理按源文件名不分端，途中清理会
	// 删掉对端本次写入的还原基准）；投放与重收集全部结束后统一清理。
	if s.deps.Backups != nil {
		s.deps.Backups.HoldPrune()
		defer func() {
			if err := s.deps.Backups.ReleasePrune(); err != nil {
				logbuf.Errorf("sync: 备份保留清理失败：%v", err)
			}
		}()
	}

	report := RunReport{Pending: run.pending, Forks: []ForkRunReport{}}
	// 基线推进的新鲜度面（§0.3「成功快照/写后重读」）：presence 基线要求
	// 本轮收集成功且（有写入 → 投放+重收集成功）；ini 基线要求本轮 ini
	// 快照成功且（有写入 → 写后重读成功）。任一环节失败的端基线整体
	// 不动——陈旧快照推进成基线会吞掉真实改动。
	fresh := map[string]bool{}
	for fid := range run.fresh {
		fresh[fid] = true
	}
	freshIni := map[string]bool{}
	for fid := range run.freshIni {
		freshIni[fid] = true
	}
	// §0.4 步骤 6-7：逐目标端投放 → 重收集。各端写各自的库、做各自的
	// 备份，端间并行（§0-B11：一端失败不影响其他端）；hub 是单连接，
	// 写入与读自然排队。结果各写各的槽位，全部返回后按 ForkID 序归并。
	outcomes := make([]forkOutcome, len(run.order))
	parallel := func(fn func(i int, fid string)) {
		var wg sync.WaitGroup
		for i, fid := range run.order {
			wg.Add(1)
			go func(i int, fid string) {
				defer wg.Done()
				fn(i, fid)
			}(i, fid)
		}
		wg.Wait()
	}
	parallel(func(i int, fid string) { outcomes[i] = s.deployFork(ctx, run, fid) })
	// 写后重收集同样经排序闸门入 hub（与首轮收集同一条不变式）：重收集
	// 读的是写后的整库，投放后新出现的实体也可能在这里首见——闸门保证
	// 这些首见同样按端序确定，不随 goroutine 调度漂移。只有写入成功的端
	// 参与，票号在它们之间连续分配。
	tickets := recollectTickets(run.order, outcomes)
	rerun := newApplyGate()
	parallel(func(i int, fid string) {
		if outcomes[i].recollect {
			s.recollectFork(ctx, run, fid, &outcomes[i], applyTicket{rerun, tickets[fid]})
		}
	})

	var reloaded, iniReloaded []string
	for i, fid := range run.order {
		oc := outcomes[i]
		report.Forks = append(report.Forks, oc.fr)
		report.Pending.Unsupported += oc.unsupported
		fresh[fid], freshIni[fid] = oc.fresh, oc.freshIni
		if oc.reloaded {
			reloaded = append(reloaded, fid)
		}
		if oc.iniReloaded {
			iniReloaded = append(iniReloaded, fid)
		}
		for _, uk := range oc.unwritable {
			if fd := run.forced[uk]; fd != nil {
				fd.writable[fid] = false
			}
		}
	}

	// 弱键版本配对确认：勾选拍板且无目标端报错时，将弱键身份标为已确认并把旧版
	// 链向胜者版本，避免双链尾在后续轮次反复弹出「待确认」。
	anyForkErr := false
	for _, fr := range report.Forks {
		if fr.Error != "" {
			anyForkErr = true
			break
		}
	}
	if !anyForkErr {
		confirmed := map[string]string{} // identityKey → winnerHash
		for uk, fd := range run.forced {
			if uk.kind == string(hub.KindBeatmapSet) && strings.HasPrefix(uk.identity, "meta:") && fd != nil && fd.decided {
				if hs := decodeSetFP(fd.fp); len(hs) == 1 {
					confirmed[uk.identity] = hs[0]
				}
			}
		}
		for _, fr := range report.Forks {
			if fr.Deploy == nil {
				continue
			}
			for _, ap := range fr.Deploy.Applied {
				if ap.Kind == hub.KindBeatmapSet && ap.Action == deploy.ActionVersionReplace {
					if ik, ierr := s.deps.Hub.IdentityOf(ctx, ap.ContentKey); ierr == nil && strings.HasPrefix(ik, "meta:") {
						if _, exists := confirmed[ik]; !exists {
							confirmed[ik] = ap.ContentKey
						}
					}
				}
			}
		}
		for ik, wh := range confirmed {
			if cerr := s.deps.Hub.ConfirmIdentity(ctx, ik, wh); cerr != nil {
				logbuf.Warnf("sync: 确认弱键版本配对失败 ik=%s winner=%s: %v", ik, hashPrefixFor(wh), cerr)
			} else {
				logbuf.Infof("sync: 已确认弱键版本配对 ik=%s winner=%s", ik, hashPrefixFor(wh))
			}
		}
	}

	// §0.3 基线推进：全量轮 = 全部评估单位（冲突/保护冻结）；勾选轮 =
	// 勾选处置覆盖的单位子集（用户拍板即解析，解冻推进）。
	scope := run.units
	var only map[unitKey]bool
	if run.sel != nil {
		su, serr := s.selUnits(ctx, run.sel, run.units)
		if serr != nil {
			report.BaselineError = serr.Error()
			return report, nil
		}
		only = su
		scope = suRows(run.units, su)
	}
	// 先按写后重读的快照重算取值：基线是「本轮结束时的最终值」，沿用
	// 预演时的写前快照会把刚同步进来的值留成「该端已改动」的假象。勾选
	// 轮的拍板可写端同样要这份写后取值——基线只在它确已等于决定值时才
	// 记决定值（baselineRows），没落地的端记实际值。重读失败就不推进
	// （陈旧取值推进成基线会吞掉真实改动）。
	if len(reloaded) > 0 || len(iniReloaded) > 0 {
		if err := reloadUnitValues(ctx, &s.deps, run.in, run.units, reloaded, iniReloaded); err != nil {
			logbuf.Errorf("sync: 写后重读取值失败：%v", err)
			report.BaselineError = err.Error()
			return report, nil
		}
	}
	rows := baselineRows(scope, run.decs, run.forced, func(kind string) map[string]bool {
		if kind == hub.BaselineKindGameIni {
			return freshIni
		}
		return fresh
	}, only != nil, time.Now().UnixMilli())
	if err := s.deps.Hub.AdvanceBaselines(ctx, rows); err != nil {
		logbuf.Errorf("sync: 基线推进失败：%v", err)
		report.BaselineError = err.Error()
	} else {
		// §0.3：当前版本由判定给出——决定值单版本的身份把链尾拨到决定
		// 版本（收集序建链退为登记，链尾推进权归判定）。失败与基线推进
		// 同级上报，不阻断报告。
		for uk := range scope {
			dec := run.decs[uk]
			if dec == nil || !dec.decided || dec.conflict {
				continue
			}
			if uk.kind != string(hub.KindBeatmapSet) || strings.HasPrefix(uk.identity, "set:") {
				continue
			}
			hs := decodeSetFP(dec.fp)
			if len(hs) != 1 {
				continue
			}
			if err := s.deps.Hub.SetDecisionChainTail(ctx, uk.identity, hs[0]); err != nil {
				logbuf.Errorf("sync: 推进版本链链尾失败 ik=%s: %v", uk.identity, err)
				if report.BaselineError == "" {
					report.BaselineError = err.Error()
				}
			}
		}
	}
	appliedTotal, errForks, skipForks := 0, 0, 0
	for _, fr := range report.Forks {
		if fr.Deploy != nil {
			appliedTotal += len(fr.Deploy.Applied)
		}
		if fr.Error != "" {
			errForks++
		}
		if fr.Skipped {
			skipForks++
		}
	}
	logbuf.Infof("sync: 写入结束 runID=%s 耗时=%s 写入=%d 出错端=%d 跳过端=%d baselineErr=%q",
		runID, time.Since(startedAt).Round(time.Millisecond), appliedTotal, errForks, skipForks, report.BaselineError)
	return report, nil
}

// deployFork 对单个端投放（§0.4 步骤 6）：realm 计划 → game.ini → 排行榜
// 身份修复。realm 投放失败 → 本端不做 ini、不重收集、基线不动。
func (s *realSync) deployFork(ctx context.Context, run *preparedRun, fid string) forkOutcome {
	role := run.roles[fid]
	oc := forkOutcome{fresh: run.fresh[fid], freshIni: run.freshIni[fid]}
	fr := &oc.fr
	fr.ForkID, fr.Source, fr.Target = fid, role.Source, role.Target
	if cr, ok := run.collectReports[fid]; ok {
		fr.Collect = cr
	}
	if reason, skip := run.skipped[fid]; skip {
		fr.Skipped, fr.SkipReason = true, reason
		return oc
	}
	plan, hasPlan := run.plans[fid]
	actionable, previewed := 0, 0
	if hasPlan {
		for _, it := range plan.Items {
			if it.Action != deploy.ActionSkip {
				actionable++
				continue
			}
			// 预演复核已判定的交集跳过：Deploy 只会把它们原样汇总进 Skipped，
			// 而所属单位的「不支持」预演里已经计过。
			if strings.HasPrefix(it.SkipReason, deploy.IntersectionRejectPrefix) {
				previewed++
			}
		}
	}
	realmOK := false // realm 投放成功（重收集的唯一触发条件）
	if role.Target && hasPlan {
		// 计划全是预演判定的跳过项时，Deploy 只计数、不开库不备份（报告
		// 里才有这些项的「跳过」）；有要落地的项才受取消点约束。
		if actionable > 0 && ctx.Err() != nil {
			fr.Error = ctx.Err().Error()
			oc.fresh = false
			return oc
		}
		if actionable > 0 {
			s.prog(ProgressEvent{Service: "run", Stage: string(deploy.StageGuard), ForkID: fid, At: time.Now(),
				Message: fmt.Sprintf("开始投放到 %s（%d 项）", fid, actionable)})
		}
		rep, derr := s.dRunner().Deploy(ctx, *plan, func(stage deploy.Stage, batchIndex, batchTotal, current, total int) {
			s.prog(ProgressEvent{Service: "run", Stage: string(stage), ForkID: fid, Current: current, Total: total,
				At: time.Now(), Message: fmt.Sprintf("%s · 批 %d/%d · %s：%d/%d", fid, batchIndex, batchTotal, stageLabel(stage), current, total)})
		})
		fr.Deploy = &rep
		if derr != nil {
			// realm 投放失败 → 本端不做 ini、不重收集、基线不动。
			fr.Error = derr.Error()
			oc.fresh = false
			logbuf.Errorf("sync: 投放到 %s 失败：%v", fid, derr)
			return oc
		}
		if actionable > 0 {
			// 单项级批失败（干净回滚，其他板块已继续）：已提交批照常重收集
			// 与推进基线，失败事实进 ForkRunReport.Error 让主页面可见。
			if partial := rep.PartialFailureSummary(); partial != "" {
				logbuf.Errorf("sync: 投放到 %s 部分批次失败：%s", fid, partial)
				for _, fb := range rep.FailedBatches {
					logbuf.Errorf("sync:   失败批 #%d（%d项）: %s", fb.BatchIndex, len(fb.Items), fb.Reason)
				}
				appendError(&fr.Error, partial)
			}
			logbuf.Infof("sync: 投放到 %s 完成（写入=%d 跳过类=%d 失败批=%d 备份=%s）",
				fid, len(rep.Applied), len(rep.Skipped), len(rep.FailedBatches), rep.BackupPath)
			realmOK = true
		}
		// 只有执行期现场才判定的交集跳过是预演没计过的不支持。
		oc.unsupported = max(0, intersectionSkipCount(rep)-previewed)
	}
	// game.ini 逐键决定值写入（§0.3/G8：板块开 + 未跳过 Target 且
	// 有决定键值即跑——「只有 ini 不同」必须能同步）。
	if role.Target && run.gameIni && len(run.ini[fid]) > 0 {
		if gi, gerr := deploy.SyncGameIniValues(run.refs[fid], run.ini[fid], run.intersection,
			s.deps.Backups, s.deps.Guard); gerr == nil {
			if fr.Deploy != nil {
				fr.Deploy.GameIni = &gi
			} else {
				fr.Deploy = &deploy.Report{GameIni: &gi}
			}
			// 写后重读快照（基线推进的最终值输入；勾选轮未重拍
			// ini 快照，写成功的端补记新鲜度好让处置单位基线推进）。
			if rerr := s.refreshIniSnapshot(run.refs[fid]); rerr != nil {
				oc.freshIni = false
				appendError(&fr.Error, fmt.Sprintf("ini 写入成功但快照重读失败：%s", rerr.Error()))
			} else {
				oc.freshIni = true
				oc.iniReloaded = true
			}
			// 目标端缺 game.ini 或该键被交集/策略跳过而未实际落盘时，不强写
			// 决定值进基线，保留该端实际当前态（避免无 game.ini 的端下轮被误判删除）。
			for uk, fd := range run.forced {
				if uk.kind != hub.BaselineKindGameIni || fd == nil || !fd.decided || !fd.writable[fid] {
					continue
				}
				if _, wrote := gi.Applied[uk.identity]; wrote {
					continue
				}
				if row := run.units[uk]; row == nil || row.cur[fid].fp != fd.fp {
					oc.unwritable = append(oc.unwritable, uk)
				}
			}
		} else {
			logbuf.Errorf("sync: %s 写入 game.ini 失败：%v", fid, gerr)
			appendError(&fr.Error, gerr.Error())
			oc.freshIni = false // ini 写入失败 → 该端 ini 基线不动
		}
	}
	// 没有别的写入时也扫一遍。被清成 -1 的谱面 id 不进差异计划，
	// 只在这里才能被下一次同步补回来。
	if role.Target && !realmOK {
		if ref, ok := run.refs[fid]; ok {
			if n, rerr := s.dRunner().RepairBeatmapLeaderboards(ctx, ref); rerr != nil {
				appendError(&fr.Error, rerr.Error())
			} else if n > 0 {
				realmOK = true
				if fr.Deploy == nil {
					fr.Deploy = &deploy.Report{}
				}
				fr.Deploy.Skipped = append(fr.Deploy.Skipped, hub.SkipStat{
					Reason: deploy.BeatmapIdentityRepairReason,
					Count:  n,
				})
			}
		}
	}
	oc.recollect = realmOK
	return oc
}

// recollectTickets 写后重收集的闸门票号：只有写入成功、要重收集的端
// 参与，票号在它们之间按端序连续分配——闸门里没有空槽，不参与的端无需
// 放行（首轮收集每个端都会放行，重收集不是）。
func recollectTickets(order []string, outcomes []forkOutcome) map[string]int {
	tickets := map[string]int{}
	for i, fid := range order {
		if i < len(outcomes) && outcomes[i].recollect {
			tickets[fid] = len(tickets)
		}
	}
	return tickets
}

// recollectFork 对写入成功的端按原 Mode 重收集，刷新快照与 presence。
// 各端并行投影，入 hub 经闸门按端序放行。
func (s *realSync) recollectFork(ctx context.Context, run *preparedRun, fid string, oc *forkOutcome, gate collect.ApplyGate) {
	opts := collect.Options{
		Mode:      run.modes[fid],
		Kinds:     run.kinds,
		GameIni:   run.gameIni,
		ApplyGate: gate,
	}
	cr, cerr := s.cRunner().CollectWith(ctx, run.refs[fid], opts, nil)
	if cerr != nil {
		oc.fresh = false // 重收集失败 → 最终值不可信，基线不动
		logbuf.Errorf("sync: %s 投放成功但重收集失败：%v", fid, cerr)
		appendError(&oc.fr.Error, fmt.Sprintf("投放成功但重收集失败：%s", cerr.Error()))
		return
	}
	oc.fr.Collect = &cr
	oc.reloaded = true
}

// appendError 记首个错误，后续错误以「；」追加（单项级批失败摘要与
// ini/重收集错误可并存，都是用户需要看到的事实）。
func appendError(dst *string, msg string) {
	if msg == "" {
		return
	}
	if *dst == "" {
		*dst = msg
		return
	}
	*dst += "；" + msg
}

// RejectPairing 「不是同一谱面」（ui-spec §3.5）：解析谱面集所在的弱键
// 身份键并交 hub 标记否决；强键/未注册如实报错。不写任何端库。
func (s *realSync) RejectPairing(kind hub.EntityKind, contentKey string) error {
	if kind != hub.KindBeatmapSet {
		return fmt.Errorf("appsvc: 只有谱面集的配对可以否决，got %s", kind)
	}
	if err := s.begin("keep", ""); err != nil {
		return err
	}
	defer s.finish()
	ik, err := s.deps.Hub.IdentityOf(context.Background(), contentKey)
	if err != nil {
		return err
	}
	if ik == "" {
		return fmt.Errorf("appsvc: 谱面集 %s 未注册身份键（快照可能已过期，请刷新）", hashPrefixFor(contentKey))
	}
	if err := s.deps.Hub.RejectIdentity(context.Background(), ik); err != nil {
		logbuf.Errorf("sync: 否决配对失败 key=%s ik=%s: %v", hashPrefixFor(contentKey), ik, err)
		return err
	}
	logbuf.Infof("sync: 已否决弱键配对 key=%s ik=%s", hashPrefixFor(contentKey), ik)
	return nil
}

// hashPrefixFor 内容键前缀（报告锚点，与 deploy.hashPrefix 同形）。
func hashPrefixFor(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

// KeepDifference 「接受差异」处置（§0-B12/G13）：勾选单位的各端基线推进
// 为各自当前值——保留差异不再计冲突，任一端再改动照常判定。不写任何端
// 库，只动 baseline 表。
//
// 推进面：live = 已收集过的参与端（collect_log 审计行——快照零行也不漏，
// presence 空集的端照样算「收集过」）。从未收集的端不给基线行：缺席哨兵
// BaselineAbsent 会在它首次收集后被误判「端自行改动」（无行 = 无同步史
// 才是正确初态）。ini 单位只对有 ini 快照的端推进。
func (s *realSync) KeepDifference(sel []Selection) error {
	if len(sel) == 0 {
		return errors.New("appsvc: 未选择任何条目")
	}
	if err := s.begin("keep", ""); err != nil {
		return err
	}
	defer s.finish()
	ctx := context.Background()

	// 参与端 = 已注册且 Source||Target（与判定面一致）。
	var parts []string
	for _, ref := range s.reg.all() {
		role, ok := s.cfg.role(ref.ForkID)
		if !ok || (!role.Source && !role.Target) {
			continue
		}
		parts = append(parts, ref.ForkID)
	}
	sort.Strings(parts)

	live := map[string]bool{}
	rows, err := s.deps.Hub.DB().QueryContext(ctx, `SELECT DISTINCT fork_id FROM collect_log`)
	if err != nil {
		return fmt.Errorf("读收集审计: %w", err)
	}
	collected := map[string]bool{}
	for rows.Next() {
		var fid string
		if err := rows.Scan(&fid); err != nil {
			rows.Close()
			return fmt.Errorf("扫收集审计: %w", err)
		}
		collected[fid] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, f := range parts {
		live[f] = collected[f]
	}
	freshIni := map[string]bool{}
	if s.deps.GameIni != nil {
		for _, f := range parts {
			if _, _, ok, err := s.deps.GameIni.Load(f); err == nil && ok {
				freshIni[f] = true
			}
		}
	}

	out, err := runDecisions(ctx, &s.deps, s.cfg.sourceForkIDs(), s.cfg.targetForkIDs(),
		live, scopeKinds(s.cfg), s.cfg.sectionEnabled(SectionGameIni), freshIni)
	if err != nil {
		return fmt.Errorf("三方判定: %w", err)
	}
	uks, err := s.selUnits(ctx, sel, out.units)
	if err != nil {
		return err
	}
	subset := suRows(out.units, uks)
	if len(subset) == 0 {
		return errors.New("appsvc: 勾选未命中任何判定单位（快照可能已过期，请刷新）")
	}
	baseRows := baselineRows(subset, out.decs, nil, func(kind string) map[string]bool {
		if kind == hub.BaselineKindGameIni {
			return freshIni
		}
		return live
	}, true, time.Now().UnixMilli())
	if err := s.deps.Hub.AdvanceBaselines(ctx, baseRows); err != nil {
		logbuf.Errorf("sync: 保留差异失败（%d项）: %v", len(sel), err)
		return err
	}
	logbuf.Infof("sync: 已保留差异（%d项 → %d条基线）", len(sel), len(baseRows))
	return nil
}

// suRows 勾选轮的基线推进面：只含勾选单位（未勾选的冲突保持冻结）。
func suRows(units map[unitKey]*unitRow, only map[unitKey]bool) map[unitKey]*unitRow {
	out := map[unitKey]*unitRow{}
	for uk := range only {
		if row, ok := units[uk]; ok {
			out[uk] = row
		}
	}
	return out
}

// columnIntersectionFor 探测全部目标端列面并取交集（§0.2-B3 写入列全局
// 交集）。探不到列面的端不参与交集计算并记日志（本轮被跳过的端不写，
// 不拖停其他端）；全部探不到返回 nil（不限制）。
func (s *realSync) columnIntersectionFor(refs map[string]forks.LibraryRef, peers []string) map[string]map[string]bool {
	lib, err := realmc.Load()
	if err != nil {
		logbuf.Warnf("sync: 列面交集不可用（native 库加载失败）: %v", err)
		return nil
	}
	var acc map[string]map[string]bool
	for _, fid := range peers {
		ref, ok := refs[fid]
		if !ok || ref.RealmPath == "" {
			continue
		}
		snap, err := forks.Capture(lib, fid, ref.RealmPath)
		if err != nil {
			logbuf.Warnf("sync: 列面探测失败 %s: %v（不参与交集）", fid, err)
			continue
		}
		cur := map[string]map[string]bool{}
		for _, c := range snap.Classes {
			cols := map[string]bool{}
			for _, p := range c.Properties {
				cols[p.Name] = true
			}
			cur[c.Name] = cols
		}
		if acc == nil {
			acc = cur
			continue
		}
		for cls, cols := range acc {
			other, ok := cur[cls]
			if !ok {
				delete(acc, cls)
				continue
			}
			for col := range cols {
				if !other[col] {
					delete(cols, col)
				}
			}
		}
	}
	return acc
}

// intersectionSkipCount 全局交集排除的 skip 计数（Pending.Unsupported 的
// 输入，§0-B3/G6）。
func intersectionSkipCount(rep deploy.Report) int {
	n := 0
	for _, sk := range rep.Skipped {
		if strings.HasPrefix(sk.Reason, deploy.IntersectionRejectPrefix) {
			n += sk.Count
		}
	}
	return n
}

// resolveSel 勾选处置装配（§0.4 手动处置的「以该端为准」路径）：每条带
// Winner 的勾选 → 覆盖单位 → 以胜者端当前值构造 forced 判定（writable
// = 全部目标端——显式覆盖保护/差异态）→ 子集装配复用全套兼容预检与
// 谱面集版本替换语义。tombstone/弱键门由 forced 降级为 Restore/
// NeedsConfirm 项。胜者端不持有（或持多版本）的勾选记拒绝原因。
// 返回 (目标端→计划项, 目标端→ini 决定值, 单位→forced 判定, 勾选键→拒绝原因)。
func (s *realSync) resolveSel(ctx context.Context, sel []Selection,
	outcome *decideOutcome) (map[string][]deploy.PlanItem, map[string]map[string]deploy.IniValue,
	map[unitKey]*unitDecision, map[string]string, error) {
	plans := map[string][]deploy.PlanItem{}
	ini := map[string]map[string]deploy.IniValue{}
	forced := map[unitKey]*unitDecision{}
	rejects := map[string]string{}
	if len(sel) == 0 {
		return plans, ini, forced, rejects, nil
	}
	in := outcome.in
	done := map[unitKey]bool{}
	// 全部勾选的单位收齐后一次性装配：装配内的预演依赖跨单位——成绩的
	// 谱面挂接要看本轮给该端新增的谱面集（须与谱面集勾选同批），收藏
	// 按 (端, 身份) 把成员单位聚合成一条集级项，计划项按 (端, 类, 键)
	// 去重。逐条勾选各自装配会让这些依赖只看到自己的那一半。
	subUnits := map[unitKey]*unitRow{}
	subDecs := map[unitKey]*unitDecision{}
	for _, sl := range sel {
		key := string(sl.Kind) + "\x00" + sl.ContentKey
		uks, err := s.unitsForSelection(ctx, sl, outcome.units)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		// 单位按 member 排序：哨兵（member=""）先评估——收藏的「胜者
		// 端持有」校验在哨兵处定，成员缺席降级为移除语义而非拒绝。
		sorted := make([]unitKey, 0, len(uks))
		for uk := range uks {
			sorted = append(sorted, uk)
		}
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].member < sorted[j].member })
		// 本条勾选的单位先暂存：中途被拒则整条不并入。
		stagedUnits := map[unitKey]*unitRow{}
		stagedDecs := map[unitKey]*unitDecision{}
		reason := ""
		for _, uk := range sorted {
			row, ok := outcome.units[uk]
			if !ok {
				continue // 纯基线残留单位（无 presence）——处置面只认当前单位
			}
			wv, held := row.cur[sl.Winner]
			if !held {
				if uk.kind == string(hub.KindCollection) && uk.member != "" {
					wv = unitVal{fp: "0"} // 胜者端该成员缺席 → 以胜者为准即移除
				} else {
					reason = fmt.Sprintf("%s 端不持有该项，无法以其为准", sl.Winner)
					break
				}
			}
			if uk.kind == string(hub.KindBeatmapSet) {
				if hs := decodeSetFP(wv.fp); len(hs) != 1 {
					latest := s.latestHeldHashes(ctx, hs)
					if len(latest) == 1 {
						wv.fp = encodeSetFP(latest)
					} else {
						reason = fmt.Sprintf("%s 端持有该谱面集 %d 个版本，无法以其为准", sl.Winner, len(hs))
						break
					}
				}
			}
			if done[uk] {
				continue // 同单位已被前序勾选处置（首条生效，确定性）
			}
			done[uk] = true
			stagedUnits[uk] = row
			writable := make(map[string]bool, len(in.targets))
			for _, t := range in.targets {
				writable[t] = true
			}
			stagedDecs[uk] = &unitDecision{
				decided: true, fp: wv.fp, winner: sl.Winner, forced: true,
				writable:  writable,
				protected: map[string]bool{},
				divergent: map[string]bool{},
			}
		}
		if reason != "" {
			rejects[key] = reason
			continue
		}
		for uk, row := range stagedUnits {
			subUnits[uk] = row
		}
		for uk, d := range stagedDecs {
			subDecs[uk] = d
		}
	}
	sub := assemblePlans(in, subUnits, subDecs)
	forced = map[unitKey]*unitDecision{}
	for uk, d := range subDecs {
		forced[uk] = d
	}
	return sub.plans, sub.ini, forced, rejects, nil
}

// latestHeldHashes 从某端持有的多版本哈希中剔除已被集合内其他版本取代（superseded_by）
// 的历史副本；若收敛为唯一最新版，可直接作为拍板决定值。
func (s *realSync) latestHeldHashes(ctx context.Context, hashes []string) []string {
	if len(hashes) <= 1 {
		return hashes
	}
	inSet := make(map[string]bool, len(hashes))
	for _, h := range hashes {
		inSet[h] = true
	}
	superseded := map[string]bool{}
	for _, h := range hashes {
		cur := h
		seen := map[string]bool{cur: true}
		for {
			var next *string
			err := s.deps.Hub.DB().QueryRowContext(ctx,
				`SELECT superseded_by FROM beatmap_set WHERE content_hash=?`, cur).Scan(&next)
			if err != nil || next == nil || *next == "" || seen[*next] {
				break
			}
			if inSet[*next] {
				superseded[h] = true
				break
			}
			seen[*next] = true
			cur = *next
		}
	}
	var out []string
	for _, h := range hashes {
		if !superseded[h] {
			out = append(out, h)
		}
	}
	return out
}
