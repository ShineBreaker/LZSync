package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"

	"lzsync/internal/filestore"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/realmc"
)

// Deps 是 Runner 的协作依赖。
type Deps struct {
	// BatchSizes 每批上限按实体类覆盖（§3.3 / §6.4 高级项）；nil = 全部
	// 内置默认。并发安全：设置页 Set 与投放中的切批读取可重叠（端间
	// 并行投放后，裸 map 的就地改值与遍历会触发 fatal map 竞争崩溃）。
	BatchSizes *BatchSizes
	Hub        *hub.Store
	Files      *filestore.Engine // M1 收藏夹无 files 依赖，可为 nil；M2 起必填
	Backups    *guard.Backups    // nil 时备份退化为库同目录时间戳副本（S2 退化语义）
	Guard      *guard.Guard      // nil 时跳过进程名扫描——占用探测以 .lock 非阻塞
	// 探测 + 写会话打开为最终防线（S5：写会话打开本身是最强占用探测）
}

// BatchSizes 投放批大小覆盖表（§3.3/§6.4 高级项）：并发安全的按类覆盖。
// 设置页运行期 Set 即时生效（Runner 每次切批时读取快照）。
type BatchSizes struct {
	mu sync.RWMutex
	m  map[hub.EntityKind]int
}

// NewBatchSizes 构造空覆盖表（未覆盖的类走内置默认）。
func NewBatchSizes() *BatchSizes {
	return &BatchSizes{m: map[hub.EntityKind]int{}}
}

// Set 整体替换覆盖表（nil/≤0 的项不落表 = 内置默认）。拷贝入参。
func (b *BatchSizes) Set(sizes map[hub.EntityKind]int) {
	m := make(map[hub.EntityKind]int, len(sizes))
	for kind, n := range sizes {
		if n > 0 {
			m[kind] = n
		}
	}
	b.mu.Lock()
	b.m = m
	b.mu.Unlock()
}

// snapshot 当前覆盖表的拷贝（调用方自由遍历/修改，不影响后续 Set）。
func (b *BatchSizes) snapshot() map[hub.EntityKind]int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make(map[hub.EntityKind]int, len(b.m))
	for kind, n := range b.m {
		out[kind] = n
	}
	return out
}

// Stage 投放进度阶段（§3.3 批内顺序 + 两个一次性阶段）。
type Stage string

const (
	StageGuard  Stage = "guard"  // 守卫复查（投放启动时一次通过）
	StageBackup Stage = "backup" // 自动备份（首批前一次性生成，全计划共用，S2）
	StageLink   Stage = "link"   // 批内：建链接先行（文件计数，S6）
	StageWrite  Stage = "write"  // 批内：单事务写 realm 行（对象计数，File 表行与模型行同事务）
	StageVerify Stage = "verify" // 批内：DriftGuard 写前/写后结构快照比对
)

// ProgressFunc 批级进度回调；批事务进行中不回调（批内不可打断，§3.3）。
type ProgressFunc func(stage Stage, batchIndex, batchTotal, current, total int)

// ItemResult 单个已提交项结果。
type ItemResult struct {
	Kind       hub.EntityKind
	ContentKey string
	Action     Action
}

// BatchFailure 失败批：整批回滚 + 原因（§3.3 部分失败语义）。
type BatchFailure struct {
	BatchIndex int
	Reason     string
	Items      []PlanItem
}

// batchItemFailureSkip 单项级批失败在 Report.Skipped 里的原因前缀（失败批
// 的整批项数按此计数，让只看跳过统计的界面也能察觉「有批被回滚」）。
const batchItemFailureSkip = "批内项写入失败，整批回滚（同板块后续批未执行，其他板块已继续）"

// batchFailureSystematic 判定批失败是否为系统性失败（§3.3：整端中止）：
// 用户取消、DriftGuard 漂移、回滚未完成、事务环境本身出错。与之相对的
// 批内项写入异常（干净回滚）是单项级失败——只放弃同 kind 后续批。
func batchFailureSystematic(ctx context.Context, err error) bool {
	return ctx.Err() != nil ||
		errors.Is(err, ErrDriftGuard) ||
		errors.Is(err, ErrRollbackIncomplete) ||
		errors.Is(err, ErrBatchSystem)
}

// PartialFailureSummary 单项级批失败的人话摘要（空串 = 无失败批）。供只
// 以 error 字符串呈现失败的调用方（主页面一轮同步的 ForkRunReport.Error）
// 使用：Deploy 对单项级失败不返回 error（已提交批照常重收集、推进基线），
// 失败事实由此进入报告。
func (r Report) PartialFailureSummary() string {
	if len(r.FailedBatches) == 0 {
		return ""
	}
	n := 0
	for _, fb := range r.FailedBatches {
		n += len(fb.Items)
	}
	return fmt.Sprintf("%d 批（%d 项）写入失败已回滚，同板块后续批未执行、其他板块已继续；首个原因: %s",
		len(r.FailedBatches), n, r.FailedBatches[0].Reason)
}

// RepointedItem 执行期改判：现场复核与计划不符的项（§3.3——预览与执行
// 之间目标库可能漂移，绝不按计划快照盲目写入）。
type RepointedItem struct {
	Item   PlanItem
	Reason string // 如「目标已出现同键行：新建 → 就地更新」
}

// Report 投放执行报告（三段式 + 改判 + 备份，§3.3/§6.3）。
type Report struct {
	Applied         []ItemResult    // 已提交批的 applied 计数明细
	Skipped         []hub.SkipStat  // 跳过计数（原因分组：列缺失 / 重续已一致 / 目标无表等）
	FailedBatches   []BatchFailure  // 失败批（整批回滚 + 原因）
	NotRun          []PlanItem      // 未执行批清单（「从失败处重续」入口的输入）
	Repointed       []RepointedItem // 执行期改判
	GimmickWarnings []PlanItem      // 已提交的告警项（R6：delta gimmick 谱面流出告警，与预演一致呈现）
	GameIni         *GameIniResult  // 组合投放的 game.ini 白名单键结果（appsvc DeployCurrentPlan 组合 SyncGameIni；nil = 本次未含 ini 段）
	BackupPath      string          // 本次共用的写前备份路径
}

// batchCollectionSize 收藏夹批大小上限（§3.3：收藏 ≤ 500 行/批）。
const batchCollectionSize = 500

// batchSkinSize 皮肤批大小上限（§3.3：皮肤 ≤ 500 行/批）。
const batchSkinSize = 500

// batchScoreSize 成绩批大小上限（§3.3：成绩 ≤ 500 行/批）。
const batchScoreSize = 500

// batchKeyBindingSize 键位批大小上限（§3.3：键位 ≤ 500 行/批）。
const batchKeyBindingSize = 500

// batchRulesetSettingSize 规则集设置批大小上限（§3.3：≤ 500 行/批）。
const batchRulesetSettingSize = 500

// batchModPresetSize 模组预设批大小上限（§3.3：ModPreset ≤ 500 行/批）。
const batchModPresetSize = 500

// batchBeatmapSetSize 谱面集批大小上限（§3.3：谱面集 ≤ 50 集/批——含
// 难度、Metadata、RealmNamedFileUsage 与对应 RealmFile 行的事务内存预算）。
const batchBeatmapSetSize = 50

// Runner 执行投放。
type Runner struct {
	deps Deps
}

// NewRunner 创建投放编排器。
func NewRunner(deps Deps) *Runner {
	return &Runner{deps: deps}
}

// Deploy 执行计划（§3.3 执行模型）：
// 守卫复查（进程扫描 + 非阻塞占用探测）→ 首批前一次性备份 → files
// CopyMissing 先行（S6 链接形态的 M1 复制形态；收藏夹无文件时 no-op）→
// 按对象类型切批（批 = 事务）→ 每批「单事务写 realm 行 → DriftGuard
// （任何结构漂移整批回滚并上报工具缺陷）」→ 每计划项以目标库现场状态
// 重跑身份匹配与判定（改判入报告）。
// 批间是取消点（ctx 取消 → 停止后续批，已提交批保留）；批失败 → 整批回滚
// 并停止，报告部分完成（合法终态，不强制整体撤销）。
// 写入面：收藏夹（M1）+ 谱面集（M2 create/update + 版本更新整集原子替换
// §5.4 三步——RealmFile 行与模型引用同批事务，§5.3 顺序铁律）+ 皮肤
// （M2，§5.1：Set 行白名单列 + Files usage，链接先行）+ 成绩（M2，§5.2
// 按 BeatmapHash 挂载，全部跳过分支计数）。
//
// 目标库取 plan.Target（投放执行需要 RealmPath；字符串 forkID 不足以定位
// 库文件——计划构建方 BuildPlan 已填，手工构造计划的调用方须自填）。
func (r *Runner) Deploy(ctx context.Context, plan Plan, prog ProgressFunc) (report Report, err error) {
	if r.deps.Hub == nil {
		return report, fmt.Errorf("deploy: Deps.Hub 未配置")
	}
	// stable 端（StorageLegacy）分派到文件系统后端（legacy.go）——无
	// realm 库可开，RealmPath 校验与其后的会话/事务链均不适用。
	if profile, ok := forks.Profile(plan.TargetFork); ok && profile.Storage == forks.StorageLegacy {
		return r.deployLegacy(ctx, plan, prog)
	}
	target := plan.Target
	if target.RealmPath == "" {
		return report, fmt.Errorf("deploy: 计划缺目标库引用（plan.Target 未解析，RealmPath 为空）")
	}
	if plan.TargetFork != target.ForkID {
		return report, fmt.Errorf("deploy: 计划目标 fork %q 与目标库 %q 不符", plan.TargetFork, target.ForkID)
	}
	for _, it := range plan.Items {
		switch it.Kind {
		case hub.KindCollection, hub.KindBeatmapSet, hub.KindSkin, hub.KindScore,
			hub.KindKeyBinding, hub.KindRulesetSetting, hub.KindModPreset:
		default:
			return report, fmt.Errorf("deploy: 写入面覆盖收藏夹/谱面集/皮肤/成绩/键位/规则集设置/ModPreset 七类，计划含 %q（未知实体类型，属工具缺陷请报告）", it.Kind)
		}
	}
	// 预演即判定的跳过项不进批：只计数，不开写会话、不备份。
	skipped := map[string]int{}
	actionable := make([]PlanItem, 0, len(plan.Items))
	for _, it := range plan.Items {
		if it.Action == ActionSkip {
			skipped[it.SkipReason]++
			continue
		}
		actionable = append(actionable, it)
	}
	if len(actionable) == 0 {
		report.Skipped = sortedSkips(skipped)
		return report, nil
	}
	batches := r.splitBatches(actionable)
	total := len(batches)
	emit := func(stage Stage, b, cur, n int) {
		if prog != nil {
			prog(stage, b, total, cur, n)
		}
	}

	// 阶段 1：守卫复查与占用探测（逐端进程名扫描——只检测目标 fork
	// 的进程，§0-B1/G3；平台占用探测随后）。
	emit(StageGuard, 0, 0, 1)
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if err := r.CheckTargetAvailable(target); err != nil {
		return report, err
	}

	lib, err := realmc.Load()
	if err != nil {
		return report, fmt.Errorf("deploy: native 库不可用（NativeLibMissing，P-2 降级由 UI 呈现）: %w", err)
	}

	// 阶段 2：写会话打开（S5：打开本身就是最强占用探测）+ 首批前一次性备份。
	realm, err := lib.OpenDynamicReadWrite(target.RealmPath)
	if err != nil {
		return report, fmt.Errorf("deploy: 打开目标库 %s: %w", target.RealmPath, err)
	}
	defer func() {
		if closeErr := realm.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("deploy: 关闭目标库: %w", closeErr)
		}
	}()
	emit(StageBackup, 0, 0, 1)
	backupPath, err := backupTarget(r.deps.Backups, target.RealmPath)
	if err != nil {
		return report, err // S2：备份不可绕过，失败即中止
	}
	report.BackupPath = backupPath

	// 阶段 3：files CopyMissing 先行（S6 链接铁律；无文件面 = no-op）。
	// 哈希取自 hub payload 的 NamedFile（谱面集/皮肤 Files、成绩回放 .osr）。
	hashes, err := planFileHashes(ctx, r.deps.Hub, plan)
	if err != nil {
		return report, err
	}
	emit(StageLink, 0, 0, len(hashes))
	if len(hashes) > 0 {
		if r.deps.Files == nil {
			return report, fmt.Errorf("deploy: 计划涉及 %d 个文件哈希但 Deps.Files 未配置（M2 起必填）", len(hashes))
		}
		if _, err := filestore.CopyMissing(
			r.deps.Files.Store.Root,
			filestore.ResolveFilesDir(target.RealmPath),
			hashes,
		); err != nil {
			return report, fmt.Errorf("deploy: files 先行搬运失败（本计划与后续全部中止）: %w", err)
		}
	}

	// 阶段 4：逐批执行。批失败 → 整批回滚；已提交批保留（§3.3）。
	// peers = 全局交集面（§0-B3/G6）：写入形态须满足全部目标端。
	peers := intersectionPeers(plan)
	// abandoned：已因单项级失败放弃的 kind（同 kind 后续批不再执行；其他
	// kind 继续——谱面集某批坏掉不该让皮肤/成绩/键位整轮 NotRun）。
	abandoned := map[hub.EntityKind]bool{}
	for bi, batch := range batches {
		if abandoned[batch[0].Kind] {
			continue // 同 kind 已失败并回滚：剩余批计入 NotRun（已批量登记）
		}
		if err := ctx.Err(); err != nil { // 批间取消点
			report.NotRun = flatten(batches[bi:])
			report.GimmickWarnings = appliedGimmickWarnings(plan, report.Applied)
			return report, err
		}
		applied, repointed, batchSkips, err := r.runBatch(ctx, realm, plan.TargetFork, peers, plan.ColumnIntersection, batch, func(cur, n int) {
			emit(StageWrite, bi, cur, n)
		})
		if err == nil {
			emit(StageVerify, bi, 1, 1)
		}
		for reason, n := range batchSkips {
			skipped[reason] += n
		}
		if err != nil {
			report.FailedBatches = append(report.FailedBatches, BatchFailure{
				BatchIndex: bi, Reason: err.Error(), Items: batch,
			})
			report.Skipped = sortedSkips(skipped)
			report.GimmickWarnings = appliedGimmickWarnings(plan, report.Applied)
			if batchFailureSystematic(ctx, err) {
				// 系统性失败（取消 / DriftGuard / 回滚未完成 / 事务环境）：
				// 后续全部批 NotRun，整端中止，错误上抛（§3.3 原语义）。
				report.NotRun = flatten(batches[bi+1:])
				return report, err
			}
			// 单项级失败且干净回滚：只放弃同 kind 的后续批，其他 kind 照跑。
			kind := batch[0].Kind
			abandoned[kind] = true
			for _, rest := range batches[bi+1:] {
				if rest[0].Kind == kind {
					report.NotRun = append(report.NotRun, rest...)
				}
			}
			skipped[batchItemFailureSkip] += len(batch)
			continue
		}
		report.Applied = append(report.Applied, applied...)
		for it, reason := range repointed {
			report.Repointed = append(report.Repointed, RepointedItem{Item: batch[it], Reason: reason})
		}
	}
	// 已经同步坏掉的谱面（OnlineID=-1，或版本替换把能开排行榜的状态
	// 盖掉）不进差异计划。每次投放顺手修，下一次同步即使没有别的写入
	// 也会再走这里（空计划由 CommitRun 单独调用）。
	if n, err := r.repairBeatmapLeaderboards(ctx, realm, plan.TargetFork); err != nil {
		return report, err
	} else if n > 0 {
		skipped[BeatmapIdentityRepairReason] += n
	}
	report.Skipped = sortedSkips(skipped)
	report.GimmickWarnings = appliedGimmickWarnings(plan, report.Applied)

	// 恢复项投放成功 → 清除对应 tombstone（§5.4 删除不复活：确认动作即
	// 清除）。清失败不回滚 realm（已提交批保留）；下次收集的「同键重现」
	// 第三道闸会自然清掉（hub.reconcile），此处仅计数说明。
	if err := r.clearRestoredTombstones(ctx, plan); err != nil {
		report.Skipped = append(report.Skipped, hub.SkipStat{
			Reason: "投放成功但清除恢复项 tombstone 失败（下次收集会自动清除）: " + err.Error(),
			Count:  1,
		})
	}

	// 写后 mtime 戳（mmap 写入不更新 mtime，ezrealmsync-design §5.6）。
	if err := touchAfterWrite(target.RealmPath); err != nil {
		return report, fmt.Errorf("deploy: 写后 mtime 戳: %w", err)
	}
	return report, nil
}

// runBatch 执行一个同 kind 批（§3.3 批 = 事务）：DriftGuard 骨架内逐项
// 现场复核 + 写入；任何写入异常整批回滚。skip 计数不触发回滚（合法落地
// 形态）。targetFork 用于 S8 判定（谱面集 OnlineID 携带面）；peers 是全局
// 交集端清单（§0-B3/G6：成绩/mod/键位的静态兼容性逐端判定）。
func (r *Runner) runBatch(ctx context.Context, realm *realmc.Realm, targetFork string, peers []string, colIxn map[string]map[string]bool, batch []PlanItem,
	emit func(cur, total int)) (appl []ItemResult, rep map[int]string, sk map[string]int, retErr error) {
	dg, err := beginDriftGuard(realm)
	if err != nil {
		return nil, nil, nil, err
	}
	// 批失败路径统一回滚；回滚本身失败以 ErrRollbackIncomplete 并入返回
	// 错误——「干净回滚的普通失败」与「事务状态未知」必须可区分（§3.3）。
	defer func() {
		if rbErr := dg.rollback(); rbErr != nil {
			retErr = errors.Join(retErr, rbErr)
		}
	}()

	var (
		colW   *collectionWriter
		setW   *beatmapSetWriter
		skinW  *skinWriter
		scoreW *scoreWriter
		kbW    *keyBindingWriter
		rsW    *rulesetSettingWriter
		mpW    *modPresetWriter
	)
	// 白名单 ∩ 目标实际列的缺列预演（人话原因，§1.5-4：不静默吞）。
	var colMissing, setMissing, skinMissing, scoreMissing, settingsMissing []string
	switch batch[0].Kind {
	case hub.KindCollection:
		if colW, err = prepareCollectionWriter(realm, colIxn); err != nil {
			return nil, nil, nil, err
		}
		colMissing = colW.missingColumns()
	case hub.KindBeatmapSet:
		if setW, err = prepareBeatmapSetWriter(realm, targetFork, colIxn); err != nil {
			return nil, nil, nil, err
		}
		setMissing = setW.missingColumns()
	case hub.KindSkin:
		if skinW, err = prepareSkinWriter(realm, colIxn); err != nil {
			return nil, nil, nil, err
		}
		skinMissing = skinW.missingColumns()
	case hub.KindScore:
		if scoreW, err = prepareScoreWriter(realm, colIxn); err != nil {
			return nil, nil, nil, err
		}
		scoreMissing = scoreW.missingColumns()
	case hub.KindKeyBinding:
		if kbW, err = prepareKeyBindingWriter(realm, colIxn); err != nil {
			return nil, nil, nil, err
		}
		settingsMissing = kbW.missingColumns()
	case hub.KindRulesetSetting:
		if rsW, err = prepareRulesetSettingWriter(realm, colIxn); err != nil {
			return nil, nil, nil, err
		}
		settingsMissing = rsW.missingColumns()
	case hub.KindModPreset:
		if mpW, err = prepareModPresetWriter(realm, colIxn); err != nil {
			return nil, nil, nil, err
		}
		settingsMissing = mpW.missingColumns()
	}

	var applied []ItemResult
	repointed := map[int]string{}
	skips := map[string]int{}
	for i, item := range batch {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		switch item.Kind {
		case hub.KindCollection:
			var c hub.Collection
			colSrc := item.SourceFork
			if item.PayloadJSON != "" {
				// 三方判定决定值载荷（§0.3：逐成员合并后的目标端应有
				// 成员集，与 canonical 首见成员集可能不同）。
				if err := json.Unmarshal([]byte(item.PayloadJSON), &c); err != nil {
					return nil, nil, nil, fmt.Errorf("批内项 %s: 决定值载荷解码: %w", item.ContentKey, err)
				}
			} else {
				var origin hub.Origin
				var ok bool
				var err error
				c, origin, ok, err = r.deps.Hub.LoadCollection(ctx, item.ContentKey)
				if err != nil {
					return nil, nil, nil, err
				}
				if !ok {
					// hub 不删实体（§4.4）；缺行只可能是并发清除类操作，按跳过计。
					skips["hub 实体表中无此收藏（计划与真相源不符，跳过）"]++
					continue
				}
				if colSrc == "" {
					colSrc = origin.Fork
				}
			}
			// B7：异域新建时 LastModified 取同域端值（无则默认）。
			if item.Action == ActionCreate {
				if err := r.applyCollectionLocalFields(ctx, &c, colSrc, targetFork); err != nil {
					return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
				}
			}
			ap, skip, rep, err := colW.exec(c, item.Action)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
			}
			if skip.count > 0 {
				skips[skip.reason] += skip.count
			} else {
				applied = append(applied, ItemResult{Kind: item.Kind, ContentKey: item.ContentKey, Action: ap.action})
				// 落地项的缺列逐列计数（每项 × 每缺列一条人话原因）。
				for _, col := range colMissing {
					skips["目标库缺列 "+col+"（该列值未写入）"]++
				}
			}
			if rep != "" {
				repointed[i] = rep
			}
		case hub.KindBeatmapSet:
			bs, origin, ok, err := r.loadBeatmapSet(ctx, item.ContentKey)
			if err != nil {
				return nil, nil, nil, err
			}
			if !ok {
				skips["hub 实体表中无此谱面集当前版本（计划与真相源不符，跳过）"]++
				continue
			}
			// §0.3-G9：S8 同域判定取决定值来源端（SourceFork），无则退回
			// canonical origin_fork（首见出处，B2 后不再代表服务器域）。
			src := origin.Fork
			if item.SourceFork != "" {
				src = item.SourceFork
			}
			// B7：异域新建/版本替换时本地字段取同域端值（无则默认）。
			if item.Action == ActionCreate || item.Action == ActionVersionReplace {
				if err := r.applySetLocalFields(ctx, &bs, src, targetFork); err != nil {
					return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
				}
			}
			ap, skip, rep, err := setW.exec(bs, item.OldContentKey, idScope{
				beatmap: s8SameBeatmapRealm(src, targetFork),
				account: s8SameRealm(src, targetFork),
			}, item.Action, item.Restore)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
			}
			if skip.count > 0 {
				skips[skip.reason] += skip.count
			} else {
				applied = append(applied, ItemResult{Kind: item.Kind, ContentKey: item.ContentKey, Action: ap.action})
				for _, col := range setMissing {
					skips["目标库缺列 "+col+"（该列值未写入）"]++
				}
			}
			if rep != "" {
				repointed[i] = rep
			}
		case hub.KindSkin:
			// 载荷口径：PayloadJSON（拍板轮的决定值——以胜者端为准）优先，
			// 其余按内容键读 canonical 行。皮肤无 OnlineID 面，origin 不参与
			// S8 判定。
			sk, ok, err := r.planSkin(ctx, &item)
			if err != nil {
				return nil, nil, nil, err
			}
			if !ok {
				skips["hub 实体表中无此皮肤（计划与真相源不符，跳过）"]++
				continue
			}
			ap, skip, rep, err := skinW.exec(sk, item.Action, item.Restore)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
			}
			if skip.count > 0 {
				skips[skip.reason] += skip.count
			} else {
				applied = append(applied, ItemResult{Kind: item.Kind, ContentKey: item.ContentKey, Action: ap.action})
				for _, col := range skinMissing {
					skips["目标库缺列 "+col+"（该列值未写入）"]++
				}
			}
			if rep != "" {
				repointed[i] = rep
			}
		case hub.KindScore:
			// 载荷口径同皮肤：PayloadJSON 优先，回退 canonical（ContentKey 是
			// 组合内容键 (BeatmapHash, Hash) 的 ScoreContentKey 编码，§4.2
			// 第一层）。
			sc, originFork, ok, err := r.planScore(ctx, &item)
			if err != nil {
				return nil, nil, nil, err
			}
			if !ok {
				skips["hub 实体表中无此成绩（计划与真相源不符，跳过）"]++
				continue
			}
			src := originFork
			if item.SourceFork != "" {
				src = item.SourceFork // §0.3 决定值来源端优先于 canonical origin
			}
			// B7：异域新建时 PP 取同域端值（无则默认）。
			if item.Action == ActionCreate {
				if err := r.applyScoreLocalFields(ctx, &sc, src, targetFork); err != nil {
					return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
				}
			}
			ap, skip, rep, err := scoreW.exec(sc, s8SameRealm(src, targetFork), targetFork, peers, item.Action, item.Restore)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
			}
			if skip.count > 0 {
				skips[skip.reason] += skip.count
			} else {
				applied = append(applied, ItemResult{Kind: item.Kind, ContentKey: item.ContentKey, Action: ap.action})
				for _, col := range scoreMissing {
					skips["目标库缺列 "+col+"（该列值未写入）"]++
				}
			}
			if rep != "" {
				repointed[i] = rep
			}
		case hub.KindKeyBinding:
			if item.Action == ActionDelete {
				// §0.3 集合判定移除决定组合集之外的行——按内容键定位删除。
				ap, skip, rep, derr := kbW.execDelete(item.ContentKey)
				if derr != nil {
					return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, derr)
				}
				if skip.count > 0 {
					skips[skip.reason] += skip.count
				} else {
					applied = append(applied, ItemResult{Kind: item.Kind, ContentKey: item.ContentKey, Action: ap.action})
				}
				if rep != "" {
					repointed[i] = rep
				}
				continue
			}
			var kb hub.KeyBinding
			srcFork := item.SourceFork
			if item.PayloadJSON != "" {
				// 三方判定决定值载荷（§0.3：裁决的组合行，Guid 已换新）。
				if err := json.Unmarshal([]byte(item.PayloadJSON), &kb); err != nil {
					return nil, nil, nil, fmt.Errorf("批内项 %s: 决定值载荷解码: %w", item.ContentKey, err)
				}
			} else {
				// D20 动作号判定需要源端身份：origin_fork 随 Load 返回。
				var origin hub.Origin
				var ok bool
				var err error
				kb, origin, ok, err = r.deps.Hub.LoadKeyBinding(ctx, item.ContentKey)
				if err != nil {
					return nil, nil, nil, err
				}
				if !ok {
					skips["hub 实体表中无此键位（计划与真相源不符，跳过）"]++
					continue
				}
				if srcFork == "" {
					srcFork = origin.Fork
				}
			}
			ap, skip, rep, err := kbW.exec(kb, srcFork, targetFork, peers, item.Action)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
			}
			if skip.count > 0 {
				skips[skip.reason] += skip.count
			} else {
				applied = append(applied, ItemResult{Kind: item.Kind, ContentKey: item.ContentKey, Action: ap.action})
				for _, col := range settingsMissing {
					skips["目标库缺列 "+col+"（该列值未写入）"]++
				}
			}
			if rep != "" {
				repointed[i] = rep
			}
		case hub.KindRulesetSetting:
			var rs hub.RulesetSetting
			if item.PayloadJSON != "" {
				if err := json.Unmarshal([]byte(item.PayloadJSON), &rs); err != nil {
					return nil, nil, nil, fmt.Errorf("批内项 %s: 决定值载荷解码: %w", item.ContentKey, err)
				}
			} else {
				var ok bool
				var err error
				rs, _, ok, err = r.deps.Hub.LoadRulesetSetting(ctx, item.ContentKey)
				if err != nil {
					return nil, nil, nil, err
				}
				if !ok {
					skips["hub 实体表中无此规则集设置（计划与真相源不符，跳过）"]++
					continue
				}
			}
			ap, skip, rep, err := rsW.exec(rs, item.Action)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
			}
			if skip.count > 0 {
				skips[skip.reason] += skip.count
			} else {
				applied = append(applied, ItemResult{Kind: item.Kind, ContentKey: item.ContentKey, Action: ap.action})
				for _, col := range settingsMissing {
					skips["目标库缺列 "+col+"（该列值未写入）"]++
				}
			}
			if rep != "" {
				repointed[i] = rep
			}
		case hub.KindModPreset:
			var mp hub.ModPreset
			if item.PayloadJSON != "" {
				if err := json.Unmarshal([]byte(item.PayloadJSON), &mp); err != nil {
					return nil, nil, nil, fmt.Errorf("批内项 %s: 决定值载荷解码: %w", item.ContentKey, err)
				}
			} else {
				var ok bool
				var err error
				mp, _, ok, err = r.deps.Hub.LoadModPreset(ctx, item.ContentKey)
				if err != nil {
					return nil, nil, nil, err
				}
				if !ok {
					skips["hub 实体表中无此模组预设（计划与真相源不符，跳过）"]++
					continue
				}
			}
			ap, skip, rep, err := mpW.exec(mp, targetFork, peers, item.Action, item.Restore)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
			}
			if skip.count > 0 {
				skips[skip.reason] += skip.count
			} else {
				applied = append(applied, ItemResult{Kind: item.Kind, ContentKey: item.ContentKey, Action: ap.action})
				for _, col := range settingsMissing {
					skips["目标库缺列 "+col+"（该列值未写入）"]++
				}
			}
			if rep != "" {
				repointed[i] = rep
			}
		}
		emit(i+1, len(batch))
	}
	// 难度级跳过聚合（集落地但个别难度被拒：fork 专有规则集等）。
	if setW != nil {
		for reason, n := range setW.diffSkips {
			skips[reason] += n
		}
	}
	// 成绩键级过滤聚合（行落地但 Statistics 未知键被滤，D7）。
	if scoreW != nil {
		for reason, n := range scoreW.statKeyDrops {
			skips[reason] += n
		}
	}
	if err := dg.finish(); err != nil {
		return nil, nil, nil, err
	}
	return applied, repointed, skips, nil // dg.done 已置位，defer 不再回滚
}

// loadBeatmapSet 谱面集 canonical 单键读取的 Runner 侧薄封装（hub 已有
// LoadBeatmapSet 领域方法——链上任意版本都可被读取，§0.3 基线判定决定
// 投放的版本不必是链尾；保留封装只因批内调用点历史形态）。
func (r *Runner) loadBeatmapSet(ctx context.Context, contentHash string) (hub.BeatmapSet, hub.Origin, bool, error) {
	return r.deps.Hub.LoadBeatmapSet(ctx, contentHash)
}

// planSkin / planScore 计划项的写入载荷：PayloadJSON（拍板轮的决定值——
// 以胜者端为准，写入器按它写）优先，回退 hub canonical 行（同键位/规则集
// 设置/模组预设的口径）。决定值载荷必须与计划项的内容键一致——create
// 路径会把载荷里的键面写进主键，错位的载荷不能进写入器。
func (r *Runner) planSkin(ctx context.Context, item *PlanItem) (hub.Skin, bool, error) {
	if item.PayloadJSON != "" {
		var sk hub.Skin
		if err := json.Unmarshal([]byte(item.PayloadJSON), &sk); err != nil {
			return sk, false, fmt.Errorf("批内项 %s: 决定值载荷解码: %w", item.ContentKey, err)
		}
		if sk.Hash != item.ContentKey {
			return sk, false, fmt.Errorf("批内项 %s: 决定值载荷的内容键 %q 与计划项不符", item.ContentKey, sk.Hash)
		}
		return sk, true, nil
	}
	sk, _, ok, err := r.deps.Hub.LoadSkin(ctx, item.ContentKey)
	return sk, ok, err
}

func (r *Runner) planScore(ctx context.Context, item *PlanItem) (hub.Score, string, bool, error) {
	if item.PayloadJSON != "" {
		var sc hub.Score
		if err := json.Unmarshal([]byte(item.PayloadJSON), &sc); err != nil {
			return sc, "", false, fmt.Errorf("批内项 %s: 决定值载荷解码: %w", item.ContentKey, err)
		}
		if key := hub.ScoreContentKey(sc.BeatmapHash, sc.Hash); key != item.ContentKey {
			return sc, "", false, fmt.Errorf("批内项 %s: 决定值载荷的内容键 %q 与计划项不符", item.ContentKey, key)
		}
		// 无 canonical 来源可取：S8 域由计划项的 SourceFork 给出。
		return sc, "", true, nil
	}
	bh, replay, err := SplitScoreContentKey(item.ContentKey)
	if err != nil {
		return hub.Score{}, "", false, fmt.Errorf("批内项 %s: %w", item.ContentKey, err)
	}
	sc, origin, ok, err := r.deps.Hub.LoadScore(ctx, bh, replay)
	return sc, origin.Fork, ok, err
}

// s8SameRealm 判定来源与目标的账号/成绩命名空间是否相同（S8：
// Score.OnlineID 与 RealmUser.OnlineID）。任一 fork 不在注册表时保守
// 视为异域（宁少勿错，§5.4「能少不能错」）。
func s8SameRealm(originFork, targetFork string) bool {
	op, ok1 := forks.Profile(originFork)
	tp, ok2 := forks.Profile(targetFork)
	if !ok1 || !ok2 {
		return false
	}
	return op.ServerRealm == tp.ServerRealm
}

// s8SameBeatmapRealm 判定谱面 OnlineID 是否同一命名空间。g0v0 的账号域
// 是 g0v0.top，谱面域却是 ppy（服务端镜像官方谱面 id）。排行榜和成绩
// 提交读的是难度 OnlineID，这个域判错会把私服排行榜打成不可用。
func s8SameBeatmapRealm(originFork, targetFork string) bool {
	op, ok1 := forks.Profile(originFork)
	tp, ok2 := forks.Profile(targetFork)
	if !ok1 || !ok2 {
		return false
	}
	return op.BeatmapRealm() == tp.BeatmapRealm()
}

// clearRestoredTombstones 投放成功后清除恢复项的 tombstone（§6.2：勾选
// 投放即同时清除）。hub 侧尚无对应的领域写方法（ApplySnapshot 的「同键
// 重现」闸是其只读对偶），此处以单句幂等 DELETE 经 DB() 执行——该写入
// 无多表原子性诉求，不破坏 hub 的事务纪律；hub 增补领域方法后应切换。
func (r *Runner) clearRestoredTombstones(ctx context.Context, plan Plan) error {
	grouped := make(map[hub.EntityKind][]string)
	for _, item := range plan.Items {
		if item.Restore {
			grouped[item.Kind] = append(grouped[item.Kind], item.ContentKey)
		}
	}
	if len(grouped) == 0 {
		return nil
	}
	if r.deps.Hub == nil {
		return fmt.Errorf("deploy: 清 tombstone 缺少 hub")
	}
	return r.deps.Hub.ClearTombstones(ctx, plan.TargetFork, grouped)
}

// SplitScoreContentKey 拆解成绩组合内容键（hub.ScoreContentKey 的解析侧：
// 按首个 "|" 拆分；beatmapHash 允许空串——空锚成绩正是 §5.2-2 跳过分支
// 的输入，replayHash 段必须非空）。投放批内与勾选预演复核共用同一实现。
func SplitScoreContentKey(key string) (beatmapHash, replayHash string, err error) {
	for i := 0; i < len(key); i++ {
		if key[i] != '|' {
			continue
		}
		bh, rh := key[:i], key[i+1:]
		if rh == "" {
			break
		}
		return bh, rh, nil
	}
	return "", "", fmt.Errorf("deploy: 非法的成绩组合内容键 %q（期望 BeatmapHash|Hash）", key)
}

// planFileHashes 从 hub payload 收集计划涉及的实体文件哈希（§5.3 链接
// 先行的输入）：谱面集/皮肤取 Files、成绩取回放 .osr 的 Files。缺行不
// 报错（批内现场按「计划与真相源不符」计数）。
func planFileHashes(ctx context.Context, h *hub.Store, plan Plan) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	addFiles := func(files []hub.NamedFile) {
		for _, f := range files {
			if !seen[f.Hash] {
				seen[f.Hash] = true
				out = append(out, f.Hash)
			}
		}
	}
	var setKeys, skinKeys, scoreKeys []string
	for _, it := range plan.Items {
		if it.Action == ActionSkip {
			continue
		}
		switch it.Kind {
		case hub.KindBeatmapSet:
			setKeys = append(setKeys, it.ContentKey)
		case hub.KindSkin:
			skinKeys = append(skinKeys, it.ContentKey)
		case hub.KindScore:
			scoreKeys = append(scoreKeys, it.ContentKey)
		}
	}
	for _, k := range setKeys {
		var payload string
		err := h.DB().QueryRowContext(ctx,
			`SELECT payload FROM beatmap_set WHERE content_hash=?`, k).Scan(&payload)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("deploy: 读谱面集 %s payload（链接先行）: %w", k, err)
		}
		var bs hub.BeatmapSet
		if err := json.Unmarshal([]byte(payload), &bs); err != nil {
			return nil, fmt.Errorf("deploy: 解码谱面集 %s payload（链接先行）: %w", k, err)
		}
		addFiles(bs.Files)
	}
	for _, k := range skinKeys {
		var payload string
		err := h.DB().QueryRowContext(ctx,
			`SELECT payload FROM skin WHERE content_hash=?`, k).Scan(&payload)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("deploy: 读皮肤 %s payload（链接先行）: %w", k, err)
		}
		var sk hub.Skin
		if err := json.Unmarshal([]byte(payload), &sk); err != nil {
			return nil, fmt.Errorf("deploy: 解码皮肤 %s payload（链接先行）: %w", k, err)
		}
		addFiles(sk.Files)
	}
	for _, k := range scoreKeys {
		bh, replay, err := SplitScoreContentKey(k)
		if err != nil {
			return nil, err
		}
		var payload string
		err = h.DB().QueryRowContext(ctx,
			`SELECT payload FROM score WHERE beatmap_hash=? AND content_hash=?`, bh, replay).Scan(&payload)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("deploy: 读成绩 %s payload（链接先行）: %w", k, err)
		}
		var sc hub.Score
		if err := json.Unmarshal([]byte(payload), &sc); err != nil {
			return nil, fmt.Errorf("deploy: 解码成绩 %s payload（链接先行）: %w", k, err)
		}
		addFiles(sc.Files)
	}
	sort.Strings(out)
	return out, nil
}

// splitKindBatches 按对象类型分组切批（§3.3 批切分策略：收藏 ≤500 行/批、
// 谱面集 ≤50 集/批、皮肤/成绩/键位/规则集设置/模组预设 ≤500 行/批）；批内
// kind 单一（runBatch 按首项 kind 准备写入器）。批序 = 收藏 → 谱面集 →
// 皮肤 → 成绩 → 设置类三类（键位 → 规则集设置 → 模组预设）：成绩挂接
// 的难度索引惰性构建于谱面写入之后（§5.2-3 ??= 语义，本次刚同步进来的
// 难度也能挂上）；设置类三类间无顺序依赖，恒定序便于报告断言。
// splitBatches 按 Runner 的批大小配置切批（§3.3 默认值可由设置页高级项
// 覆盖：Deps.BatchSizes 按 kind 取值，缺省/≤0 用内置默认）。
func (r *Runner) splitBatches(items []PlanItem) [][]PlanItem {
	sizes := map[hub.EntityKind]int{
		hub.KindCollection:     batchCollectionSize,
		hub.KindBeatmapSet:     batchBeatmapSetSize,
		hub.KindSkin:           batchSkinSize,
		hub.KindScore:          batchScoreSize,
		hub.KindKeyBinding:     batchKeyBindingSize,
		hub.KindRulesetSetting: batchRulesetSettingSize,
		hub.KindModPreset:      batchModPresetSize,
	}
	if r.deps.BatchSizes != nil {
		for kind, n := range r.deps.BatchSizes.snapshot() {
			sizes[kind] = n
		}
	}
	return splitKindBatchesWith(items, func(k hub.EntityKind) int { return sizes[k] })
}

// splitKindBatches 内置默认批大小切批（测试与无配置路径）。
func splitKindBatches(items []PlanItem) [][]PlanItem {
	return splitKindBatchesWith(items, func(k hub.EntityKind) int {
		switch k {
		case hub.KindCollection:
			return batchCollectionSize
		case hub.KindBeatmapSet:
			return batchBeatmapSetSize
		case hub.KindSkin:
			return batchSkinSize
		case hub.KindScore:
			return batchScoreSize
		case hub.KindKeyBinding:
			return batchKeyBindingSize
		case hub.KindRulesetSetting:
			return batchRulesetSettingSize
		default:
			return batchModPresetSize
		}
	})
}

// splitKindBatchesWith 按给定的每批上限切批：同 kind 连续成段。
func splitKindBatchesWith(items []PlanItem, sizeOf func(hub.EntityKind) int) [][]PlanItem {
	var cols, sets, skins, scores, kbs, rsettings, presets []PlanItem
	for _, it := range items {
		switch it.Kind {
		case hub.KindBeatmapSet:
			sets = append(sets, it)
		case hub.KindSkin:
			skins = append(skins, it)
		case hub.KindScore:
			scores = append(scores, it)
		case hub.KindKeyBinding:
			kbs = append(kbs, it)
		case hub.KindRulesetSetting:
			rsettings = append(rsettings, it)
		case hub.KindModPreset:
			presets = append(presets, it)
		default:
			cols = append(cols, it)
		}
	}
	return append(append(append(append(splitBatches(cols, sizeOf(hub.KindCollection)),
		splitBatches(sets, sizeOf(hub.KindBeatmapSet))...),
		splitBatches(skins, sizeOf(hub.KindSkin))...),
		splitBatches(scores, sizeOf(hub.KindScore))...),
		append(append(splitBatches(kbs, sizeOf(hub.KindKeyBinding)),
			splitBatches(rsettings, sizeOf(hub.KindRulesetSetting))...),
			splitBatches(presets, sizeOf(hub.KindModPreset))...)...)
}

func splitBatches(items []PlanItem, size int) [][]PlanItem {
	if len(items) == 0 {
		return nil
	}
	var out [][]PlanItem
	for start := 0; start < len(items); start += size {
		end := start + size
		if end > len(items) {
			end = len(items)
		}
		out = append(out, items[start:end])
	}
	return out
}

func flatten(batches [][]PlanItem) []PlanItem {
	var out []PlanItem
	for _, b := range batches {
		out = append(out, b...)
	}
	return out
}

func sortedSkips(m map[string]int) []hub.SkipStat {
	reasons := make([]string, 0, len(m))
	for r := range m {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	out := make([]hub.SkipStat, 0, len(reasons))
	for _, r := range reasons {
		out = append(out, hub.SkipStat{Reason: r, Count: m[r]})
	}
	return out
}
