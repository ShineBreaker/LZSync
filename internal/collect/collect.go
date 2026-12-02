// Package collect 是收集方向编排（fork → hub，design.md §3.2/§3.3）：
// 只读投影 → hub 单事务入仓（hub.ApplySnapshot）→ 收仓 + 回链。
// 幂等可重跑；游戏运行时整段被守卫拦截。
package collect

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"lzsync/internal/filestore"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/inisettings"
	"lzsync/internal/realmc"
)

// Deps 是 Runner 的协作依赖。
type Deps struct {
	Hub       *hub.Store
	Files     *filestore.Engine
	Snapshots *forks.SnapshotStore
	Guard     *guard.Guard
	// GameIni 是 game.ini 白名单键快照仓（hub 目录自有文件，§3.1
	// inisettings）。nil = 本次收集不含 ini 面（既有调用方兼容）。
	GameIni *inisettings.Store
}

// Stage 收集进度阶段（§3.2 收集三步）。
type Stage string

const (
	StageProject Stage = "project" // 只读投影（对象计数）
	StageApply   Stage = "apply"   // 投影入 hub（实体/快照/tombstone）
	StageAdopt   Stage = "adopt"   // 收仓 + 回链（文件计数）
)

// ProgressFunc 进度回调（appsvc 层桥接为前端事件，M-2）。
type ProgressFunc func(stage Stage, current, total int)

// Report 收集执行报告。
type Report struct {
	Entities        map[hub.EntityKind]int     // 各类型入仓行数
	Skips           []hub.SkipStat             // 投影跳过（原因 + 计数）
	FilesAdopted    int                        // 收仓成功文件数
	FilesSkipped    int                        // 收仓跳过数（能力探测整体跳过等）
	AdoptModeCounts map[filestore.LinkMode]int // 收仓后各链接形态计数（降级统计）
	// IniKeysCollected 收集的 game.ini 白名单键数（-1 = 源端无 game.ini，
	// 从未启动过客户端的正常态；0 = Deps.GameIni 未配置）。
	IniKeysCollected int
}

// Runner 执行对单个 fork 的完整收集。
type Runner struct {
	deps         Deps
	projectionMu sync.Mutex
	projections  map[string]projectionEntry
}

// Mode 收集模式（§0 角色模型：端的 Source/Target 角色决定收集面深浅）。
type Mode int

const (
	// ModeFull 来源+目标（默认）：投影 → 入 hub → 收仓+回链（既有一轮
	// 同步前的行为：fork 的 files/ 收仓后呈链接形态）。
	ModeFull Mode = iota
	// ModeSourceOnly 仅来源：投影 → 入 hub → 只把非链接实体文件复制进
	// 仓（filestore.IngestDir），绝不改动 fork 的 files/。
	ModeSourceOnly
	// ModeSnapshotOnly 仅目标：投影 → PresenceOnly 快照（实体不插、
	// 版本链不建、文件不碰、game.ini 不收）——目标端取值只刷新该端
	// 自己的 presence.local_values。
	ModeSnapshotOnly
)

// Options 一轮收集的可选范围（§0 板块开关 + 角色）。
type Options struct {
	Mode    Mode
	Kinds   map[hub.EntityKind]bool // nil = 全部实体类；非 nil 时投影出的未选 kind 不放进快照
	GameIni bool                    // 是否收 game.ini（仍需 Deps.GameIni 非 nil）
}

// NewRunner 创建收集编排器。
func NewRunner(deps Deps) *Runner {
	return &Runner{deps: deps}
}

// Collect 以默认 Options 对 target 库执行收集（ModeFull + 全 kind + 收
// game.ini——行为与 §3.2 一轮收集一致）。
func (r *Runner) Collect(ctx context.Context, target forks.LibraryRef, prog ProgressFunc) (Report, error) {
	return r.CollectWith(ctx, target, Options{GameIni: true}, prog)
}

// CollectWith 对 target 端执行收集：
//  1. 逐端守卫拦截（§0-B1/G3：只检测该 fork 的进程名；游戏运行中直接报
//     guard.ErrGameRunning；呈现缓存快照的回退策略属 appsvc，不在本层）——
//     收集只读不惧并发，但 realm 开库在游戏运行时会因进程锁失败
//     （go-realm-options §1.3-7），守卫把这一失败提前为友好提示；
//  2. 动态只读投影（跳过规则 §4.1；跳过项计数入 Report.Skips——不静默吞）；
//     stable 端（StorageLegacy）分派到 legacy.go（目录扫描 + osu!.db）；
//  3. hub.ApplySnapshot 单事务入仓（部分失败不产生 tombstone，HB2；
//     §0-B2 首见即定——insert-if-absent，后到端取值留在 presence）；
//  4. 顺手采集结构档案（同版本只留首份，§4.3；stable 无库，跳过）；
//  5. 文件面按 Mode：ModeFull = 收仓 + 回链（HB4：能力探测 + 首文件试探
//     失败 → 该 fork 整体跳过收仓、文件留原地 + 计数——纯增益操作，
//     跳过只损失磁盘节约）；ModeSourceOnly = 只入仓不回链（fork 的
//     files/ 保持普通文件）；ModeSnapshotOnly = 不碰任何文件。
//
// 幂等：重跑 = 重写快照 + 补收文件，无部分完成风险（§3.3）。
func (r *Runner) CollectWith(ctx context.Context, target forks.LibraryRef, opts Options, prog ProgressFunc) (Report, error) {
	report := Report{}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	if profile, ok := forks.Profile(target.ForkID); ok && profile.Storage == forks.StorageLegacy {
		return r.collectLegacyWith(ctx, target, opts, prog)
	}
	if target.ForkID == "" || target.RealmPath == "" {
		return report, fmt.Errorf("collect: 目标库未解析（ForkID/RealmPath 为空）")
	}
	if r.deps.Guard == nil {
		return report, fmt.Errorf("collect: Deps.Guard 未配置")
	}
	if opts.Mode != ModeSnapshotOnly && r.deps.Files == nil {
		return report, fmt.Errorf("collect: 文件收集模式需要配置 Deps.Files")
	}
	if err := r.deps.Guard.EnsureClearFork(target.ForkID); err != nil {
		return report, err
	}
	lib, err := realmc.Load()
	if err != nil {
		return report, fmt.Errorf("collect: native 库不可用（P-2 降级由上层呈现）: %w", err)
	}

	// ② 只读投影：动态只读打开 + 单读事务内读全表。
	// 开库失败（游戏运行时的进程锁等）如实上抛——上层按「跳过该库 +
	// 提示」呈现（§3.2 收集段）。
	stamp := fingerprintRealm(target.RealmPath)
	ro, err := lib.OpenDynamicReadOnly(target.RealmPath)
	if err != nil {
		return report, fmt.Errorf("collect: 开库失败（游戏可能正在运行，已跳过该库）: %w", err)
	}
	if err := ro.BeginRead(); err != nil {
		ro.Close()
		return report, fmt.Errorf("collect: 开读事务: %w", err)
	}
	snap, err := r.projectRealm(ro, target, prog, stamp)
	// 只读会话（RLM_SCHEMA_MODE_READ_ONLY）的读事务不做显式收尾：
	// commit 与 rollback 都会报 errno=2005「Can't perform transactions on
	// read-only Realms」（实测），Close 即正确结束——fixture 侧同款先例。
	if err != nil {
		ro.Close()
		return report, fmt.Errorf("collect: 投影 %s: %w", target.RealmPath, err)
	}
	if err := ro.Close(); err != nil {
		return report, fmt.Errorf("collect: 关闭只读会话: %w", err)
	}

	// 板块圈定（§0 同步范围）：未选 kind 的投影结果不放进快照，且
	// Snapshot.Kinds 如实设置——presence/tombstone 重写只动圈定 kind，
	// 关掉板块不会把该 kind 既有 presence 误标成删除（HB2 前置条件）。
	filterSnapshotKinds(&snap, opts.Kinds)
	if opts.Kinds != nil {
		snap.Kinds = opts.Kinds
	}
	if opts.Mode == ModeSnapshotOnly {
		snap.PresenceOnly = true
	}

	// ③ 单事务入 hub（HB2：到这步为止的任何失败都不落任何快照/tombstone）。
	if prog != nil {
		prog(StageApply, 0, len(snap.Collections)+len(snap.BeatmapSets)+len(snap.Skins)+
			len(snap.Scores)+len(snap.KeyBindings)+len(snap.RulesetSettings)+len(snap.ModPresets))
	}
	applyRes, err := r.deps.Hub.ApplySnapshot(ctx, snap)
	if err != nil {
		return report, fmt.Errorf("collect: 入 hub: %w", err)
	}
	report.Entities = applyRes.EntitiesWritten
	report.Skips = snap.Skips

	// ③b game.ini 白名单键入快照仓（文件级、投影事务之后：投影失败则
	// ini 快照同样不落）。源端无 game.ini 是从未启动过客户端的正常态，
	// 计数不静默（§1.5-4）。仅目标端也收——§0.3 逐键三方判定需要
	// 目标端 ini 的当前值作 v(t) 与基线输入（快照是 hub 侧文件，读
	// game.ini 不修改目标端任何东西，与「仅目标不改文件」不冲突）。
	if r.deps.GameIni != nil && opts.GameIni {
		n, gerr := collectGameIni(target, r.deps.GameIni)
		if gerr != nil {
			return report, fmt.Errorf("collect: 收 game.ini 白名单键: %w", gerr)
		}
		if n < 0 {
			report.IniKeysCollected = -1
			report.Skips = append(report.Skips, hub.SkipStat{
				Reason: "源端无 game.ini（从未启动过客户端，ini 键未收集）", Count: 1,
			})
		} else {
			report.IniKeysCollected = n
		}
	}

	// ④ 顺手采集结构档案（采集失败只记日志——坏文件按不存在处理，§4.3；
	// 失败不阻断收集主体）。
	if r.deps.Snapshots != nil {
		if structure, cerr := forks.Capture(lib, target.ForkID, target.RealmPath); cerr == nil {
			if _, serr := r.deps.Snapshots.SaveIfAbsent(structure); serr != nil {
				fmt.Fprintf(os.Stderr, "collect: 结构档案落盘失败（忽略）: %v\n", serr)
			}
		} else {
			fmt.Fprintf(os.Stderr, "collect: 结构档案采集失败（忽略）: %v\n", cerr)
		}
	}

	// ⑤ 文件面按 Mode：files/ 不存在视为「无实体文件」（无文件 fork 的
	// 正常态），扫描失败如实上抛。
	if prog != nil {
		prog(StageAdopt, 0, 0)
	}
	if filesDir, ok := resolveFilesDir(target.RealmPath); ok {
		switch opts.Mode {
		case ModeFull:
			stats, aerr := r.deps.Files.AdoptDir(filesDir)
			if aerr != nil {
				return report, fmt.Errorf("collect: 收仓 %s: %w", filesDir, aerr)
			}
			report.FilesAdopted = stats.Adopted
			report.FilesSkipped = stats.Failed + stats.Skipped + stats.Aborted
			report.AdoptModeCounts = stats.Modes
		case ModeSourceOnly:
			// 仅来源端：入仓不回链——fork 的 files/ 保持普通文件、
			// 字节不变（§0 角色模型；IngestDir 不碰 fork 侧任何文件）。
			stats, aerr := r.deps.Files.IngestDir(filesDir)
			if aerr != nil {
				return report, fmt.Errorf("collect: 入仓 %s: %w", filesDir, aerr)
			}
			report.FilesAdopted = stats.Ingested
			report.FilesSkipped = stats.Failed + stats.Skipped
		case ModeSnapshotOnly:
			// 仅目标端：不碰任何文件。
		}
	}
	return report, nil
}

// filterSnapshotKinds 把未圈定 kind 的投影结果从快照中剔除（Options.Kinds
// 非 nil 时；Kinds 如实落到 Snapshot.Kinds 由调用方完成）。
func filterSnapshotKinds(snap *hub.Snapshot, kinds map[hub.EntityKind]bool) {
	if kinds == nil {
		return
	}
	if !kinds[hub.KindCollection] {
		snap.Collections = nil
	}
	if !kinds[hub.KindBeatmapSet] && !kinds[hub.KindBeatmap] {
		snap.BeatmapSets = nil // 难度随父集整集管理（§4.2）
	}
	if !kinds[hub.KindSkin] {
		snap.Skins = nil
	}
	if !kinds[hub.KindScore] {
		snap.Scores = nil
	}
	if !kinds[hub.KindKeyBinding] {
		snap.KeyBindings = nil
	}
	if !kinds[hub.KindRulesetSetting] {
		snap.RulesetSettings = nil
	}
	if !kinds[hub.KindModPreset] {
		snap.ModPresets = nil
	}
}

// resolveFilesDir 解析 fork 的 files/ 目录（§5.3 三级回退）：库所在目录
// files/ → 所在目录名是 data 时取兄弟 files/（与父目录 files/ 同一表达
// 式，合为一条）→ 不存在返回 false（无实体文件，跳过收仓）。
func resolveFilesDir(realmPath string) (string, bool) {
	dir := filepath.Dir(realmPath)
	for _, cand := range []string{
		filepath.Join(dir, "files"),
		filepath.Join(filepath.Dir(dir), "files"),
	} {
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand, true
		}
	}
	return "", false
}
