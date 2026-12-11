package appsvc

// 一轮同步编排（§0.4 / G1-G6）端到端测试：两端 fixture（真实 realm 文件，
// native 库不可用时 SKIP）、配置角色、冲突/板块/仅目标端语义。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lzsync/internal/deploy"
	"lzsync/internal/filestore"
	"lzsync/internal/fixture"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/inisettings"
	"lzsync/internal/realmc"
)

// newRunBackend 装配带 Files/Snapshots 的真实后端并注册两端 fixture。
// aSeed/bSeed 各自播入 lazer / delta 库；角色随后由调用方调整。守卫不
// 扫描进程（hermetic：不吃宿主机进程现场）。
func newRunBackend(t testing.TB, aSeed, bSeed fixture.Seed) (*Backend, *hub.Store, forks.LibraryRef, forks.LibraryRef) {
	t.Helper()
	return newRunBackendWithGuard(t, aSeed, bSeed, guard.NewNoScanGuard())
}

// newRunBackendWithGuard 同 newRunBackend，进程守卫由调用方提供。
func newRunBackendWithGuard(t testing.TB, aSeed, bSeed fixture.Seed, g *guard.Guard) (*Backend, *hub.Store, forks.LibraryRef, forks.LibraryRef) {
	t.Helper()
	return newRunBackendPair(t, g,
		fixture.ForkLazer, fixture.VersionLazer, aSeed,
		fixture.ForkDelta, fixture.VersionDelta, bSeed)
}

// newRunBackendPair newRunBackendWithGuard 的通用形态：两端各指定 fork 与
// schema 版本，aSeed / bSeed 各自播入 forkA / forkB 库。
func newRunBackendPair(t testing.TB, g *guard.Guard,
	forkA string, verA uint64, aSeed fixture.Seed,
	forkB string, verB uint64, bSeed fixture.Seed) (*Backend, *hub.Store, forks.LibraryRef, forks.LibraryRef) {
	t.Helper()
	if _, err := realmc.Load(); err != nil {
		t.Skipf("native 库不可用，跳过编排集成测试: %v", err)
	}
	ctx := context.Background()
	dataRoot := t.TempDir()
	refA, err := fixture.Build(ctx, fixture.Spec{
		ForkID: forkA, SchemaVersion: verA,
		DataDir: t.TempDir(), Seed: aSeed,
	})
	if err != nil {
		t.Fatalf("fixture.Build(A): %v", err)
	}
	refB, err := fixture.Build(ctx, fixture.Spec{
		ForkID: forkB, SchemaVersion: verB,
		DataDir: t.TempDir(), Seed: bSeed,
	})
	if err != nil {
		t.Fatalf("fixture.Build(B): %v", err)
	}
	dir := t.TempDir()
	h, err := hub.Open(filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatalf("hub.Open: %v", err)
	}
	t.Cleanup(func() { h.Close() })
	store, err := filestore.Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatalf("filestore.Open: %v", err)
	}
	snaps, err := forks.OpenSnapshotStore(filepath.Join(dir, "snapshots"))
	if err != nil {
		t.Fatalf("OpenSnapshotStore: %v", err)
	}
	iniStore, err := inisettings.OpenStore(filepath.Join(dir, "gameini"))
	if err != nil {
		t.Fatalf("inisettings.OpenStore: %v", err)
	}
	b, err := NewRealBackend(Deps{
		Hub: h, Files: filestore.NewEngine(store), Snapshots: snaps,
		Backups:  mustBackups(t, filepath.Join(dir, "backups")),
		Guard:    g,
		GameIni:  iniStore,
		DataRoot: dataRoot, DataDir: dir,
	}, nil)
	if err != nil {
		t.Fatalf("NewRealBackend: %v", err)
	}
	// fixture 库无 fork 指纹结构差异（版本 51/52 与指纹不能唯一指认
	// delta/lazer）→ 走用户指认路径 AssignFork。
	if _, err := b.Library.AssignFork(refA.RealmPath, forkA); err != nil {
		t.Fatalf("AssignFork(A): %v", err)
	}
	if _, err := b.Library.AssignFork(refB.RealmPath, forkB); err != nil {
		t.Fatalf("AssignFork(B): %v", err)
	}
	return b, h, refA, refB
}

// setForkRole 调整 sync scope 中一端的 Source/Target 角色。
func setForkRole(t *testing.T, b *Backend, forkID string, source, target bool) {
	t.Helper()
	scope, err := b.Settings.GetSyncScope()
	if err != nil {
		t.Fatalf("GetSyncScope: %v", err)
	}
	found := false
	for i := range scope.Forks {
		if scope.Forks[i].ForkID == forkID {
			scope.Forks[i].Source, scope.Forks[i].Target = source, target
			found = true
		}
	}
	if !found {
		t.Fatalf("scope 缺端 %s", forkID)
	}
	if err := b.Settings.SetSyncScope(scope); err != nil {
		t.Fatalf("SetSyncScope: %v", err)
	}
}

// TestRunAOnlyCollectionDeploysToB A 独有收藏（A=来源+目标、B=仅目标）：
// PrepareRun 给 B 计划 create；CommitRun 后 B 的 realm 中可读回（重收集
// presence 佐证），A 不落项。
func TestRunAOnlyCollectionDeploysToB(t *testing.T) {
	aSeed := fixture.Seed{Collections: []hub.Collection{
		{Name: "夹A", BeatmapMD5Hashes: []string{"md5-1"}},
	}}
	b, h, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	setForkRole(t, b, "delta", false, true) // B 仅目标

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	var bItems, aItems int
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			bItems = tp.Items
		}
		if tp.ForkID == "lazer" {
			aItems = tp.Items
		}
	}
	if bItems != 1 {
		t.Fatalf("B 计划项 = %d，期望 1（夹A create），preview=%+v", bItems, preview)
	}
	if aItems != 0 {
		t.Errorf("A 计划项 = %d，期望 0（A 已有夹A）", aItems)
	}
	if len(preview.Skipped) != 0 {
		t.Errorf("Skipped = %+v，期望无", preview.Skipped)
	}

	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	var bRep *ForkRunReport
	for i := range report.Forks {
		if report.Forks[i].ForkID == "delta" {
			bRep = &report.Forks[i]
		}
	}
	if bRep == nil || bRep.Deploy == nil || len(bRep.Deploy.Applied) != 1 {
		t.Fatalf("B 端投放报告 = %+v，期望 1 项 applied", bRep)
	}
	if bRep.Deploy.Applied[0].Action != deploy.ActionCreate {
		t.Errorf("B 投放动作 = %s，期望 create", bRep.Deploy.Applied[0].Action)
	}
	// CommitRun 重收集 B → presence 含夹A（读回佐证 realm 已写入）。
	var n int
	if err := h.DB().QueryRow(
		`SELECT COUNT(*) FROM presence WHERE fork_id='delta' AND kind='collection' AND content_key='夹A'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("B presence(夹A) = %d（err %v），期望 1", n, err)
	}
	second, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(补齐后): %v", err)
	}
	for _, tp := range second.Targets {
		if tp.Items != 0 {
			t.Fatalf("补齐后端 %s 仍有写计划 = %d", tp.ForkID, tp.Items)
		}
	}
}

func TestRunTargetEnabledAfterBaselineAbsentAutoFills(t *testing.T) {
	aSeed := fixture.Seed{Collections: []hub.Collection{
		{Name: "后开夹", BeatmapMD5Hashes: []string{"md5-later"}},
	}}
	b, _, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	setForkRole(t, b, "delta", true, false)
	if _, err := b.Sync.PrepareRun(); err != nil {
		t.Fatalf("PrepareRun(Source-only): %v", err)
	}
	setForkRole(t, b, "delta", true, true)
	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(Target enabled): %v", err)
	}
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" && tp.Items == 0 {
			t.Fatalf("后开启 Target 应自动补齐，preview=%+v", preview)
		}
	}
}

func TestRunCanonicalFallbackFillsAfterSourceDisabled(t *testing.T) {
	aSeed := fixture.Seed{Collections: []hub.Collection{
		{Name: "中枢兜底夹", BeatmapMD5Hashes: []string{"md5-canonical"}},
	}}
	b, h, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	setForkRole(t, b, "lazer", true, false)
	setForkRole(t, b, "delta", false, false)
	first, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(建立 canonical): %v", err)
	}
	if _, err := b.Sync.CommitRun(first.RunID); err != nil {
		t.Fatalf("CommitRun(建立 canonical): %v", err)
	}
	setForkRole(t, b, "lazer", false, false)
	setForkRole(t, b, "delta", false, true)
	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(canonical fallback): %v", err)
	}
	var deltaItems int
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			deltaItems = tp.Items
		}
	}
	if deltaItems != 1 {
		t.Fatalf("Source 全部关闭后 canonical fallback 应补齐 1 项，preview=%+v", preview)
	}
	if _, err := b.Sync.CommitRun(preview.RunID); err != nil {
		t.Fatalf("CommitRun(canonical fallback): %v", err)
	}
	var n int
	if err := h.DB().QueryRow(`SELECT COUNT(*) FROM presence WHERE fork_id='delta' AND kind='collection' AND content_key='中枢兜底夹'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("canonical fallback 后 delta presence = %d（err %v），期望 1", n, err)
	}
}

func TestRunBusyTargetSkipsPlanAndFreezesBaseline(t *testing.T) {
	aSeed := fixture.Seed{}
	bSeed := fixture.Seed{Collections: []hub.Collection{
		{Name: "守卫夹", BeatmapMD5Hashes: []string{"md5-guarded"}},
	}}
	b, h, _, _ := newRunBackend(t, aSeed, bSeed)
	// 先让两端都作为来源收集一次，建立 lazer 对该身份的缺席基线。
	setForkRole(t, b, "lazer", true, false)
	setForkRole(t, b, "delta", true, false)
	initial, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(建立基线): %v", err)
	}
	if _, err := b.Sync.CommitRun(initial.RunID); err != nil {
		t.Fatalf("CommitRun(建立基线): %v", err)
	}
	var beforeValue string
	var beforeAt int64
	if err := h.DB().QueryRow(`SELECT value, synced_at FROM baseline WHERE fork_id='lazer' AND kind='collection' AND identity='守卫夹' AND member=''`).Scan(&beforeValue, &beforeAt); err != nil {
		t.Fatalf("读取 lazer 缺席基线: %v", err)
	}
	if beforeValue != hub.BaselineAbsent {
		t.Fatalf("lazer 初始基线 = %q，期望 BaselineAbsent", beforeValue)
	}

	setForkRole(t, b, "lazer", false, true)
	setForkRole(t, b, "delta", true, false)
	rs, ok := b.Sync.(*realSync)
	if !ok {
		t.Fatal("真实后端 Sync 类型异常")
	}
	rs.deps.Guard = &guard.Guard{Enumerate: func() map[string]bool {
		return map[string]bool{"osu!": true}
	}}
	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(目标端运行中): %v", err)
	}
	var skipped bool
	for _, sk := range preview.Skipped {
		if sk.ForkID == "lazer" && strings.Contains(sk.Reason, "游戏运行中") {
			skipped = true
		}
	}
	if !skipped {
		t.Fatalf("运行中的 lazer 应被跳过: %+v", preview.Skipped)
	}
	var sawTarget bool
	for _, tp := range preview.Targets {
		if tp.ForkID == "lazer" && tp.Items != 0 {
			t.Fatalf("运行中的 lazer 不应出写计划: %+v", tp)
		}
		if tp.ForkID == "lazer" {
			sawTarget = true
		}
	}
	if sawTarget {
		t.Fatalf("运行中的 lazer 不应出现在目标计划摘要: %+v", preview.Targets)
	}
	var afterValue string
	var afterAt int64
	if err := h.DB().QueryRow(`SELECT value, synced_at FROM baseline WHERE fork_id='lazer' AND kind='collection' AND identity='守卫夹' AND member=''`).Scan(&afterValue, &afterAt); err != nil {
		t.Fatalf("读取跳过后的 lazer 基线: %v", err)
	}
	if afterValue != beforeValue || afterAt != beforeAt {
		t.Fatalf("运行中目标推进了基线: before=(%q,%d) after=(%q,%d)", beforeValue, beforeAt, afterValue, afterAt)
	}
}

func TestRunTombstoneWithBaselineRemainsRestorePending(t *testing.T) {
	aSeed := fixture.Seed{Collections: []hub.Collection{
		{Name: "基线删除夹", BeatmapMD5Hashes: []string{"md5-deleted"}},
	}}
	b, h, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	setForkRole(t, b, "lazer", true, false)
	setForkRole(t, b, "delta", false, false)
	first, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(基线): %v", err)
	}
	if _, err := b.Sync.CommitRun(first.RunID); err != nil {
		t.Fatalf("CommitRun(基线): %v", err)
	}
	// 以真实 hub 表面构造「目标端曾同步后删除」的持久状态：delta 当前快照为空，
	// baseline 保留持有值，tombstone 标记显式删除。下一轮仍走完整收集/判定流程。
	now := time.Now().UnixMilli()
	if _, err := h.DB().Exec(`INSERT INTO baseline(fork_id,kind,identity,member,value,synced_at) VALUES(?,?,?,?,?,?)`,
		"delta", string(hub.KindCollection), "基线删除夹", "", "held", now); err != nil {
		t.Fatalf("写 collection sentinel baseline: %v", err)
	}
	if _, err := h.DB().Exec(`INSERT INTO baseline(fork_id,kind,identity,member,value,synced_at) VALUES(?,?,?,?,?,?)`,
		"delta", string(hub.KindCollection), "基线删除夹", "md5-deleted", "1", now); err != nil {
		t.Fatalf("写 collection member baseline: %v", err)
	}
	if _, err := h.DB().Exec(`INSERT INTO tombstone(fork_id,kind,content_key,deleted_at) VALUES(?,?,?,?)`,
		"delta", string(hub.KindCollection), "基线删除夹", now); err != nil {
		t.Fatalf("写 collection tombstone: %v", err)
	}
	setForkRole(t, b, "delta", false, true)
	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(tombstone): %v", err)
	}
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" && tp.Items != 0 {
			t.Fatalf("命中 tombstone 的 delta 不应有写计划 = %d", tp.Items)
		}
	}
	if preview.Pending.Restore == 0 {
		t.Fatalf("有基线 tombstone 的目标应进入 Restore pending: %+v", preview.Pending)
	}
}

// TestRunSameHashSetConflictStaysPending 同一谱面身份（OnlineID 相同）
// 两端各持不同版本且无基线 → 候选多值 = 冲突：两端都不写、冲突入
// Pending（§0.3 规则 5/B4）。StatusInt 等端本地字段不参与取值指纹。
func TestRunSameHashSetConflictStaysPending(t *testing.T) {
	aSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "hash-v1", OnlineID: 9001, StatusInt: 1},
	}}
	bSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "hash-v2", OnlineID: 9001, StatusInt: 3},
	}}
	b, _, _, _ := newRunBackend(t, aSeed, bSeed)
	setForkRole(t, b, "delta", false, true)

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if preview.Pending.Conflicts < 1 {
		t.Errorf("Pending.Conflicts = %d，期望 ≥1", preview.Pending.Conflicts)
	}
	for _, tp := range preview.Targets {
		if tp.Items != 0 {
			t.Errorf("目标端 %s 计划项 = %d，期望 0（冲突不写）", tp.ForkID, tp.Items)
		}
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	for _, fr := range report.Forks {
		if fr.Deploy != nil && len(fr.Deploy.Applied) != 0 {
			t.Errorf("端 %s 冲突仍落 write: %+v", fr.ForkID, fr.Deploy.Applied)
		}
	}
}

// TestPreviewDeployReflectsDecisions 数据页行态来自三方判定（G12）：同
// 谱面身份两端各持异版本 → 单位全局冲突/本端异值 → delta 侧该键的行
// 从「版本更新（可自动执行）」降格为「冲突、默认不勾选」。
func TestPreviewDeployReflectsDecisions(t *testing.T) {
	aSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "hash-v1", OnlineID: 9001, StatusInt: 1},
	}}
	bSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "hash-v2", OnlineID: 9001, StatusInt: 1},
	}}
	b, _, _, _ := newRunBackend(t, aSeed, bSeed)
	setForkRole(t, b, "delta", false, true)

	// 先跑一轮准备收集填 presence（PreviewDeploy 的数据面是最后已知值）。
	if _, err := b.Sync.PrepareRun(); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	rows, err := b.Compare.PreviewDeploy("delta")
	if err != nil {
		t.Fatalf("PreviewDeploy: %v", err)
	}
	var hit *DiffRow
	for i := range rows {
		if rows[i].Kind == hub.KindBeatmapSet && rows[i].ContentKey == "hash-v1" {
			hit = &rows[i]
		}
	}
	if hit == nil {
		t.Fatalf("delta 预览缺谱面行: %+v", rows)
	}
	if hit.Category != CategoryConflict || hit.DefaultChecked {
		t.Errorf("行态 = {Category:%s DefaultChecked:%v}，期望 {conflict,false}"+
			"（判定面异值/分歧时不得按版本更新自动执行）", hit.Category, hit.DefaultChecked)
	}
	if hit.SkipReason == "" {
		t.Error("冲突行应带判定原因（SkipReason）")
	}
}

// TestRunCollectionsSectionOff 收藏板块关闭 → 不收集也不投放收藏数据。
func TestRunCollectionsSectionOff(t *testing.T) {
	aSeed := fixture.Seed{Collections: []hub.Collection{
		{Name: "夹A", BeatmapMD5Hashes: []string{"md5-1"}},
	}}
	bSeed := fixture.Seed{Collections: []hub.Collection{
		{Name: "B独有夹", BeatmapMD5Hashes: []string{"md5-b"}},
	}}
	b, h, _, _ := newRunBackend(t, aSeed, bSeed)
	setForkRole(t, b, "delta", false, true)
	scope, err := b.Settings.GetSyncScope()
	if err != nil {
		t.Fatalf("GetSyncScope: %v", err)
	}
	for i := range scope.Sections {
		if scope.Sections[i].Section == SectionCollections {
			scope.Sections[i].Enabled = false
		}
	}
	if err := b.Settings.SetSyncScope(scope); err != nil {
		t.Fatalf("SetSyncScope: %v", err)
	}

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	for _, tp := range preview.Targets {
		if tp.Items != 0 {
			t.Errorf("目标端 %s 计划项 = %d，期望 0（板块关）", tp.ForkID, tp.Items)
		}
	}
	if preview.Pending.Conflicts != 0 {
		t.Errorf("Pending.Conflicts = %d，期望 0（板块关不参与冲突判）", preview.Pending.Conflicts)
	}
	// 不收：B 的收藏 presence 不存在。
	var n int
	if err := h.DB().QueryRow(
		`SELECT COUNT(*) FROM presence WHERE fork_id='delta' AND kind='collection'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("B collection presence = %d（err %v），期望 0（板块关不收集）", n, err)
	}
	if report, err := b.Sync.CommitRun(preview.RunID); err != nil {
		t.Fatalf("CommitRun: %v", err)
	} else {
		for _, fr := range report.Forks {
			if fr.Deploy != nil && len(fr.Deploy.Applied) != 0 {
				t.Errorf("板块关闭仍写端 %s: %+v", fr.ForkID, fr.Deploy.Applied)
			}
		}
	}
}

// TestRunTargetOnlyForkNeverBecomesCanonical B 仅目标：B 独有的收藏不
// 进 hub 实体、也不会投给 A（首见即定 + 仅目标端不做 canonical 来源）。
func TestRunTargetOnlyForkNeverBecomesCanonical(t *testing.T) {
	bSeed := fixture.Seed{Collections: []hub.Collection{
		{Name: "B独有夹", BeatmapMD5Hashes: []string{"md5-b"}},
	}}
	b, h, _, _ := newRunBackend(t, fixture.Seed{}, bSeed)
	setForkRole(t, b, "delta", false, true)

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	for _, tp := range preview.Targets {
		if tp.Items != 0 {
			t.Errorf("目标端 %s 计划项 = %d，期望 0（B 独有数据不回投）", tp.ForkID, tp.Items)
		}
	}
	var n int
	if err := h.DB().QueryRow(
		`SELECT COUNT(*) FROM collection WHERE content_key='B独有夹'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("canonical 收藏 B独有夹 = %d（err %v），期望 0（仅目标端不入实体）", n, err)
	}
	if err := h.DB().QueryRow(
		`SELECT COUNT(*) FROM presence WHERE fork_id='delta' AND kind='collection' AND content_key='B独有夹'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("B presence(B独有夹) = %d（err %v），期望 1（快照照写）", n, err)
	}
}

// TestCommitRunUnknownRunID 未知/过期 runID → 「请重新同步」错误。
func TestCommitRunUnknownRunID(t *testing.T) {
	b, _, _, _ := newRunBackend(t, fixture.Seed{}, fixture.Seed{})
	if _, err := b.Sync.CommitRun("nonexistent"); err == nil ||
		!errors.Is(err, ErrNoPlan) && !strings.Contains(err.Error(), "重新同步") {
		t.Fatalf("未知 runID CommitRun = %v，期望「请重新同步」类错误", err)
	}
}

// TestPrepareSelectedExplicitDisposition 数据页显式勾选：冲突项以 update
// 入计划（手动处置路径）。冲突用谱面集同 Hash 异 DateSubmitted——B7 后
// StatusInt 是端本地字段不构成冲突；收藏成员列在 fixture 形态下不落库，
// 成员冲突不可构造（见 decide 测试面）。
func TestPrepareSelectedExplicitDisposition(t *testing.T) {
	subA := time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC)
	subB := time.Date(2024, 3, 4, 0, 0, 0, 0, time.UTC)
	aSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "hash-cx", OnlineID: 9002, StatusInt: 1, DateSubmitted: &subA},
	}}
	bSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "hash-cx", OnlineID: 9002, StatusInt: 1, DateSubmitted: &subB},
	}}
	b, _, _, _ := newRunBackend(t, aSeed, bSeed)
	setForkRole(t, b, "delta", false, true)
	preview, err := b.Sync.PrepareSelected([]Selection{
		{Kind: hub.KindBeatmapSet, ContentKey: "hash-cx"},
	})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	var bItems int
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			bItems = tp.Items
		}
	}
	if bItems != 1 {
		t.Fatalf("B 计划项 = %d，期望 1（显式勾选的冲突→update）", bItems)
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	var sawUpdate bool
	for _, fr := range report.Forks {
		if fr.Deploy == nil {
			continue
		}
		for _, a := range fr.Deploy.Applied {
			if a.Action == deploy.ActionUpdate {
				sawUpdate = true
			}
		}
	}
	if !sawUpdate {
		t.Error("显式勾选的冲突项应以 update 落 B")
	}
}

// TestPrepareSelectedWinnerOverrides 胜者拍板（§0.3 手动处置）：规则集
// 设置两端异值、无基线 → 单位冲突（正常轮不写）。显式 Winner=delta →
// lazer 计划 delta 取值的就地更新；胜者端自身不落项；CommitRun 后
// lazer presence 收为 delta 值，下一轮收敛（基线已推进无冲突）。
func TestPrepareSelectedWinnerOverrides(t *testing.T) {
	aSeed := fixture.Seed{RulesetSettings: []fixture.SeedRulesetSetting{
		{RulesetName: "osu", Variant: 0, Key: "hud_position", Value: `"topright"`},
	}}
	bSeed := fixture.Seed{RulesetSettings: []fixture.SeedRulesetSetting{
		{RulesetName: "osu", Variant: 0, Key: "hud_position", Value: `"bottomleft"`},
	}}
	b, h, _, _ := newRunBackend(t, aSeed, bSeed)
	ck := hub.RulesetSettingContentKey("osu", 0, "hud_position")
	preview, err := b.Sync.PrepareSelected([]Selection{
		{Kind: hub.KindRulesetSetting, ContentKey: ck, Winner: "delta"},
	})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	got := map[string]int{}
	for _, tp := range preview.Targets {
		got[tp.ForkID] = tp.Items
	}
	if got["lazer"] != 1 {
		t.Fatalf("lazer 计划项 = %d，期望 1（以 delta 为准的就地更新）targets=%+v", got["lazer"], preview.Targets)
	}
	if got["delta"] != 0 {
		t.Fatalf("delta 计划项 = %d，期望 0（胜者端自身不落项）", got["delta"])
	}
	if _, err := b.Sync.CommitRun(preview.RunID); err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	var lv string
	if err := h.DB().QueryRow(
		`SELECT local_values FROM presence WHERE fork_id='lazer' AND kind='ruleset_setting' AND content_key=?`, ck).Scan(&lv); err != nil {
		t.Fatalf("读 lazer presence: %v", err)
	}
	if !strings.Contains(lv, "bottomleft") {
		t.Errorf("lazer presence 未收为 delta 值：%s", lv)
	}
	// 收敛验证：拍板值经基线推进后下一轮应零项零冲突。
	p2, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(2): %v", err)
	}
	for _, tp := range p2.Targets {
		if tp.Items != 0 {
			t.Errorf("收敛后轮次 %s 计划项 = %d，期望 0", tp.ForkID, tp.Items)
		}
	}
	if p2.Pending.Conflicts != 0 {
		t.Errorf("收敛后冲突 = %d，期望 0", p2.Pending.Conflicts)
	}
}

// TestPrepareSelectedWinnerBeatmapVersion 谱面集版本拍板：同一身份
// （OnlineID）两端各持不同版本冲突 → Winner=delta → lazer 计划
// version-replace 到 delta 的版本；delta 不落项。
func TestPrepareSelectedWinnerBeatmapVersion(t *testing.T) {
	aSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "hash-win-a", OnlineID: 9010, StatusInt: 1},
	}}
	bSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "hash-win-b", OnlineID: 9010, StatusInt: 1},
	}}
	b, _, _, _ := newRunBackend(t, aSeed, bSeed)
	preview, err := b.Sync.PrepareSelected([]Selection{
		{Kind: hub.KindBeatmapSet, ContentKey: "hash-win-a", Winner: "delta"},
	})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	got := map[string]int{}
	for _, tp := range preview.Targets {
		got[tp.ForkID] = tp.Items
	}
	if got["lazer"] != 1 {
		t.Fatalf("lazer 计划项 = %d，期望 1（version-replace → delta 版本）targets=%+v", got["lazer"], preview.Targets)
	}
	if got["delta"] != 0 {
		t.Fatalf("delta 计划项 = %d，期望 0", got["delta"])
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	var sawReplace bool
	for _, fr := range report.Forks {
		if fr.Deploy == nil {
			continue
		}
		for _, a := range fr.Deploy.Applied {
			if a.Action == deploy.ActionVersionReplace {
				sawReplace = true
			}
		}
	}
	if !sawReplace {
		t.Errorf("拍板应以 version-replace 落 lazer，applied=%+v", report.Forks)
	}
}

// TestListConflictsEnumeratesAllKinds 全类冲突枚举：数据页未展示的设置
// 类（ruleset_setting）与 game.ini 冲突也入清单，ContentKey 可直接回填
// PrepareSelected+Winner 处置。
func TestListConflictsEnumeratesAllKinds(t *testing.T) {
	aSeed := fixture.Seed{RulesetSettings: []fixture.SeedRulesetSetting{
		{RulesetName: "osu", Variant: 0, Key: "hud_position", Value: `"topright"`},
	}}
	bSeed := fixture.Seed{RulesetSettings: []fixture.SeedRulesetSetting{
		{RulesetName: "osu", Variant: 0, Key: "hud_position", Value: `"bottomleft"`},
	}}
	b, _, refA, refB := newRunBackend(t, aSeed, bSeed)
	// ini 分歧：两端同一白名单键异值（无基线 → 冲突）。
	if _, err := fixture.WriteGameIni(refA.DataDir, map[string]string{"ShowFpsDisplay": "true"}); err != nil {
		t.Fatalf("WriteGameIni(A): %v", err)
	}
	if _, err := fixture.WriteGameIni(refB.DataDir, map[string]string{"ShowFpsDisplay": "false"}); err != nil {
		t.Fatalf("WriteGameIni(B): %v", err)
	}
	// 先跑一轮收集把 presence/ini 快照落 hub（ListConflicts 读快照态）。
	if _, err := b.Sync.PrepareRun(); err != nil {
		t.Fatalf("PrepareRun(收集): %v", err)
	}

	rows, err := b.Compare.ListConflicts()
	if err != nil {
		t.Fatalf("ListConflicts: %v", err)
	}
	byKey := map[string]ConflictRow{}
	for _, r := range rows {
		byKey[r.Kind+"\x00"+r.ContentKey] = r
	}
	rsKey := hub.RulesetSettingContentKey("osu", 0, "hud_position")
	if r, ok := byKey[string(hub.KindRulesetSetting)+"\x00"+rsKey]; !ok {
		t.Errorf("ruleset_setting 冲突未枚举（keys=%v）", keysOf(byKey))
	} else {
		if !r.CanPickHub || r.Values < 2 || len(r.Forks) != 2 {
			t.Errorf("ruleset_setting 行面 = %+v", r)
		}
	}
	if r, ok := byKey["game_ini\x00ShowFpsDisplay"]; !ok {
		t.Errorf("game_ini 冲突未枚举（keys=%v）", keysOf(byKey))
	} else if r.CanPickHub {
		t.Errorf("game_ini 行不应允许「以中枢为准」: %+v", r)
	}
}

func keysOf(m map[string]ConflictRow) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestPrepareSelectedWinnerGameIni ini 键拍板：两端白名单键异值冲突 →
// Winner=delta → 两端 ini 决定值=delta 值；CommitRun 后 lazer 的
// game.ini 实写为 delta 取值，下一轮该键不再冲突。
func TestPrepareSelectedWinnerGameIni(t *testing.T) {
	b, _, refA, refB := newRunBackend(t, fixture.Seed{}, fixture.Seed{})
	if _, err := fixture.WriteGameIni(refA.DataDir, map[string]string{"ShowFpsDisplay": "true"}); err != nil {
		t.Fatalf("WriteGameIni(A): %v", err)
	}
	if _, err := fixture.WriteGameIni(refB.DataDir, map[string]string{"ShowFpsDisplay": "false"}); err != nil {
		t.Fatalf("WriteGameIni(B): %v", err)
	}
	preview, err := b.Sync.PrepareSelected([]Selection{
		{Kind: hub.EntityKind(hub.BaselineKindGameIni), ContentKey: "ShowFpsDisplay", Winner: "delta"},
	})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	if _, err := b.Sync.CommitRun(preview.RunID); err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(refA.DataDir, "game.ini"))
	if err != nil {
		t.Fatalf("读 lazer game.ini: %v", err)
	}
	if got, _ := inisettings.Parse(after).Value("ShowFpsDisplay"); got != "false" {
		t.Errorf("lazer game.ini ShowFpsDisplay = %q，期望 false（以 delta 为准）", got)
	}
	// 收敛：下一轮该键不再报冲突。
	p2, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(2): %v", err)
	}
	if p2.Pending.ByKind["game_ini"] != 0 {
		t.Errorf("收敛后 game_ini 冲突 = %d，期望 0（pending=%+v）", p2.Pending.ByKind["game_ini"], p2.Pending)
	}
}

func mustBackups(t testing.TB, dir string) *guard.Backups {
	t.Helper()
	b, err := guard.OpenBackups(dir)
	if err != nil {
		t.Fatalf("OpenBackups: %v", err)
	}
	return b
}

// TestMockRunFlow mock 一轮同步冒烟（§0.4 + M-4 前端演示面）：
// scope 读写、PrepareRun 计数与 g0v0 守卫跳过、CommitRun 逐端报告、
// 未知 runID 报错。
func TestMockRunFlow(t *testing.T) {
	b := NewMockBackend("mock", "测试", nil)
	scope, err := b.Settings.GetSyncScope()
	if err != nil || len(scope.Forks) == 0 || len(scope.Sections) != len(AllSections) {
		t.Fatalf("GetSyncScope = (%+v,%v)", scope, err)
	}
	if err := b.Settings.SetSyncScope(scope); err != nil {
		t.Fatalf("SetSyncScope(不变更): %v", err)
	}
	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if preview.RunID == "" || len(preview.Targets) == 0 {
		t.Fatalf("预览 = %+v，期望有 runID 与目标端", preview)
	}
	var sawSkip bool
	for _, sk := range preview.Skipped {
		if sk.ForkID == "g0v0" {
			sawSkip = true
		}
	}
	if !sawSkip {
		t.Errorf("mock 应演示 g0v0 守卫跳过: %+v", preview.Skipped)
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	var applied, sawSkipped int
	for _, fr := range report.Forks {
		if fr.Skipped {
			sawSkipped++
		}
		if fr.Deploy != nil {
			applied += len(fr.Deploy.Applied)
		}
	}
	if sawSkipped == 0 {
		t.Error("报告缺跳过端")
	}
	if applied == 0 {
		t.Error("报告缺投放项")
	}
	// runID 单次消费：二次提交报错。
	if _, err := b.Sync.CommitRun(preview.RunID); err == nil {
		t.Fatal("重复 CommitRun 应报错（计划单次性）")
	}
	// PrepareSelected：预览计数 = 勾选数。
	preview2, err := b.Sync.PrepareSelected([]Selection{{Kind: hub.KindCollection, ContentKey: "x"}})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	for _, tp := range preview2.Targets {
		if tp.Items != 1 {
			t.Errorf("PrepareSelected 目标 %s 项数 = %d，期望 1", tp.ForkID, tp.Items)
		}
	}
}

// TestCommitRunGameIniOnlyWrites realm 无差异、目标端 game.ini 缺白名单
// 键行时 CommitRun 仍把决定值补缺写入（§0.4 步骤 7 独立于 realm 计划；
// 键缺席 = 无基线缺席 → 可补缺，非冲突）。
func TestCommitRunGameIniOnlyWrites(t *testing.T) {
	b, _, refA, refB := newRunBackend(t, fixture.Seed{}, fixture.Seed{})
	// A(lazer, 源+目标) 写白名单键真值；B(delta, 仅目标) 只留一行红灯键——
	// 白名单键在 B 文件里缺席 → 逐键判定为「可补缺」而非异值冲突。
	if _, err := fixture.WriteGameIni(refA.DataDir, map[string]string{"ShowFpsDisplay": "true"}); err != nil {
		t.Fatalf("WriteGameIni(A): %v", err)
	}
	if err := os.WriteFile(filepath.Join(refB.DataDir, "game.ini"),
		[]byte("Token = delta-own-token\n"), 0o644); err != nil {
		t.Fatalf("写 delta 极简 game.ini: %v", err)
	}

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	for _, tg := range preview.Targets {
		if tg.ForkID == "delta" && (tg.Items == 0 || tg.Breakdown[hub.BaselineKindGameIni+"|update"] != tg.Items) {
			t.Fatalf("delta 计划项 = %d breakdown=%v，期望计入待写入 game.ini 键数", tg.Items, tg.Breakdown)
		}
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	var got string
	var ok bool
	for _, fr := range report.Forks {
		if fr.ForkID != "delta" {
			continue
		}
		if fr.Error != "" {
			t.Fatalf("delta 报告错误: %s", fr.Error)
		}
		if fr.Deploy == nil || fr.Deploy.GameIni == nil {
			t.Fatalf("delta 报告缺 game.ini 结果: %+v", fr)
		}
		if fr.Deploy.GameIni.Applied["ShowFpsDisplay"] != "true" {
			t.Fatalf("game.ini applied = %+v，期望 ShowFpsDisplay=true", fr.Deploy.GameIni.Applied)
		}
	}
	after, err := os.ReadFile(filepath.Join(refB.DataDir, "game.ini"))
	if err != nil {
		t.Fatalf("读 delta game.ini: %v", err)
	}
	if got, ok = inisettings.Parse(after).Value("ShowFpsDisplay"); !ok || got != "true" {
		t.Errorf("delta game.ini ShowFpsDisplay = %q，期望 true", got)
	}
	if got, _ := inisettings.Parse(after).Value("Token"); got != "delta-own-token" {
		t.Errorf("delta 红灯键 Token 被触碰: %q", got)
	}
}

// TestRunGameIniDivergenceStaysPending 两端同一白名单键取值不同且无
// 基线 → 逐键冲突（§0.3 规则 5：无基线异值 = 冲突，保留差异不写）。
func TestRunGameIniDivergenceStaysPending(t *testing.T) {
	b, _, refA, refB := newRunBackend(t, fixture.Seed{}, fixture.Seed{})
	if _, err := fixture.WriteGameIni(refA.DataDir, map[string]string{"ShowFpsDisplay": "true"}); err != nil {
		t.Fatalf("WriteGameIni(A): %v", err)
	}
	if _, err := fixture.WriteGameIni(refB.DataDir, map[string]string{"ShowFpsDisplay": "false"}); err != nil {
		t.Fatalf("WriteGameIni(B): %v", err)
	}
	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if preview.Pending.Conflicts < 1 {
		t.Errorf("Pending.Conflicts = %d，期望 ≥1（ini 异值冲突）", preview.Pending.Conflicts)
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	for _, fr := range report.Forks {
		if fr.Deploy != nil && fr.Deploy.GameIni != nil &&
			len(fr.Deploy.GameIni.Applied) != 0 {
			t.Errorf("ini 冲突端 %s 仍落写: %+v", fr.ForkID, fr.Deploy.GameIni.Applied)
		}
	}
	after, err := os.ReadFile(filepath.Join(refB.DataDir, "game.ini"))
	if err != nil {
		t.Fatalf("读 delta game.ini: %v", err)
	}
	if got, _ := inisettings.Parse(after).Value("ShowFpsDisplay"); got != "false" {
		t.Errorf("冲突键 delta ShowFpsDisplay = %q，期望保持 false", got)
	}
}

// TestRealKeepDifference 「接受差异」（§0-B12/G13）：双端 game.ini 异值无
// 基线 → 冲突枚举；KeepDifference 把各端基线推进为各自当前值后——冲突
// 不再枚举、判定面收敛；一端再改动照常传播（A→「maybe」决定值写入 B 的
// game.ini）。
func TestRealKeepDifference(t *testing.T) {
	b, _, refA, refB := newRunBackend(t, fixture.Seed{}, fixture.Seed{})
	if _, err := fixture.WriteGameIni(refA.DataDir, map[string]string{"ShowFpsDisplay": "true"}); err != nil {
		t.Fatalf("WriteGameIni(A): %v", err)
	}
	if _, err := fixture.WriteGameIni(refB.DataDir, map[string]string{"ShowFpsDisplay": "false"}); err != nil {
		t.Fatalf("WriteGameIni(B): %v", err)
	}
	sel := []Selection{{Kind: hub.EntityKind(hub.BaselineKindGameIni), ContentKey: "ShowFpsDisplay"}}

	// 空勾选与未命中键都如实报错，不静默成功。
	if err := b.Sync.KeepDifference(nil); err == nil {
		t.Fatalf("空勾选应报错")
	}
	if err := b.Sync.KeepDifference([]Selection{
		{Kind: hub.EntityKind(hub.BaselineKindGameIni), ContentKey: "NotWhitelisted"}},
	); err == nil {
		t.Fatalf("未命中判定单位的勾选应报错")
	}

	if _, err := b.Sync.PrepareRun(); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	rows, err := b.Compare.ListConflicts()
	if err != nil {
		t.Fatalf("ListConflicts: %v", err)
	}
	var found bool
	for _, r := range rows {
		if r.Kind == hub.BaselineKindGameIni && r.ContentKey == "ShowFpsDisplay" {
			found = true
		}
	}
	if !found {
		t.Fatalf("两端异值应枚举为冲突: %+v", rows)
	}

	if err := b.Sync.KeepDifference(sel); err != nil {
		t.Fatalf("KeepDifference: %v", err)
	}
	rows, err = b.Compare.ListConflicts()
	if err != nil {
		t.Fatalf("ListConflicts(after): %v", err)
	}
	for _, r := range rows {
		if r.Kind == hub.BaselineKindGameIni && r.ContentKey == "ShowFpsDisplay" {
			t.Fatalf("保留差异后冲突不应再枚举: %+v", r)
		}
	}
	p, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(after): %v", err)
	}
	for _, tp := range p.Targets {
		if tp.Items > 0 {
			t.Fatalf("收敛后不应有写计划: %+v", p.Targets)
		}
	}

	// A 再改动 → 照常传播：决定值「maybe」写入 B 的 game.ini。
	if _, err := fixture.WriteGameIni(refA.DataDir, map[string]string{"ShowFpsDisplay": "maybe"}); err != nil {
		t.Fatalf("改 A ini: %v", err)
	}
	p2, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun(again): %v", err)
	}
	if _, err := b.Sync.CommitRun(p2.RunID); err != nil {
		t.Fatalf("CommitRun(again): %v", err)
	}
	after, err := os.ReadFile(filepath.Join(refB.DataDir, "game.ini"))
	if err != nil {
		t.Fatalf("读 delta game.ini: %v", err)
	}
	if got, _ := inisettings.Parse(after).Value("ShowFpsDisplay"); got != "maybe" {
		t.Errorf("保留差异后的新改动应传播到 B: ShowFpsDisplay = %q，期望 maybe", got)
	}
}

// TestPrepareRunDecideInputErrorFails 判定输入装载 fail-closed：presence
// 读不出 → PrepareRun 整体报错（判不准不动升级为不跑——半个判定面产出
// 的计划比没有计划更危险）。注入方式：收集用缓存 runner 的原 hub 指针，
// 判定面读的是 deps.Hub——换成已关闭的 store。
func TestPrepareRunDecideInputErrorFails(t *testing.T) {
	aSeed, err := fixture.StandardSeed()
	if err != nil {
		t.Fatalf("StandardSeed: %v", err)
	}
	b, _, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	rs := b.Sync.(*realSync)
	rs.cRunner() // 预热缓存：收集器持原 hub
	bad, err := hub.Open(filepath.Join(t.TempDir(), "bad.db"))
	if err != nil {
		t.Fatalf("hub.Open(bad): %v", err)
	}
	bad.Close()
	rs.deps.Hub = bad

	if _, err := b.Sync.PrepareRun(); err == nil ||
		!strings.Contains(err.Error(), "三方判定") {
		t.Fatalf("PrepareRun = %v，期望判定面报错", err)
	}
}

// TestRunBaselineAdvancesToWrittenValue 写入成功的目标端，基线推进为
// 写后重读的值（§0.4 步骤 7），而不是预演时的写前快照（缺席）。
func TestRunBaselineAdvancesToWrittenValue(t *testing.T) {
	aSeed := fixture.Seed{RulesetSettings: []fixture.SeedRulesetSetting{
		{RulesetName: "osu", Variant: 0, Key: "hud_position", Value: `"topright"`},
	}}
	b, h, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	setForkRole(t, b, "delta", true, true) // B 也是来源端：写前基线会让它把自己刚收到的值当成改动

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if _, err := b.Sync.CommitRun(preview.RunID); err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	ck := hub.RulesetSettingContentKey("osu", 0, "hud_position")
	rows, err := h.Baselines(context.Background())
	if err != nil {
		t.Fatalf("Baselines: %v", err)
	}
	var got string
	for _, r := range rows {
		if r.ForkID == "delta" && r.Kind == string(hub.KindRulesetSetting) && r.Identity == ck {
			got = r.Value
		}
	}
	if got != `"topright"` {
		t.Errorf("delta 对 %s 的基线 = %q，期望写后重读的值", ck, got)
	}
}

// TestCommitRunReportsPreviewedSkips 预演判定的跳过项不计入可写入；投放
// 后原样进报告的「跳过」——计划全是跳过项的端不写库、不备份，但报告
// 里要能看到这些项（不静默吞，§1.5-4）。
func TestCommitRunReportsPreviewedSkips(t *testing.T) {
	b, _, _, _ := newRunBackend(t, fixture.Seed{}, fixture.Seed{})
	preview, err := b.Sync.PrepareSelected([]Selection{{Kind: hub.KindSkin, ContentKey: "ghost"}})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	if total := previewTotalFor(preview); total != 0 {
		t.Fatalf("可写入 = %d，期望 0（勾选项不在任何端的预演里）", total)
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	if len(report.Forks) == 0 {
		t.Fatal("报告无端")
	}
	for _, fr := range report.Forks {
		if fr.Error != "" || fr.Deploy == nil {
			t.Errorf("%s 报告 = %+v，期望无错误且有投放报告", fr.ForkID, fr)
			continue
		}
		if len(fr.Deploy.Applied) != 0 || fr.Deploy.BackupPath != "" {
			t.Errorf("%s 不该写入或备份：%+v", fr.ForkID, fr.Deploy)
		}
		var skipped int
		for _, st := range fr.Deploy.Skipped {
			if strings.Contains(st.Reason, "预演数据中不存在该键") {
				skipped += st.Count
			}
		}
		if skipped != 1 {
			t.Errorf("%s 报告的跳过 = %+v，期望 1 项「预演数据中不存在该键」", fr.ForkID, fr.Deploy.Skipped)
		}
	}
}

func previewTotalFor(p RunPreview) int {
	n := 0
	for _, t := range p.Targets {
		n += t.Items
	}
	return n
}

// TestPrepareSelectedScoreAnchoredOnSelectedBeatmapSet 勾选轮同批处置
// 谱面集与其成绩：成绩的谱面挂接预演必须能看到同批给目标端新增的谱面
// 集——逐条勾选各自装配时，成绩的那批看不到谱面集的项，会被误判为缺
// 难度跳过（写入器现场复核却可以挂接，预演与结果对不上）。
func TestPrepareSelectedScoreAnchoredOnSelectedBeatmapSet(t *testing.T) {
	diffHash := "diff-anchor-1"
	aSeed := fixture.Seed{
		BeatmapSets: []hub.BeatmapSet{
			{Hash: "set-anchor", OnlineID: 9701, StatusInt: 1,
				Beatmaps: []hub.Beatmap{{ID: "11111111-2222-3333-4444-555555555555", Hash: diffHash, RulesetShortName: "osu", StatusInt: 1}}},
		},
		Scores: []fixture.SeedScore{
			{BeatmapHash: diffHash, Hash: "score-anchor", RulesetShortName: "osu", RankInt: 3},
		},
	}
	b, _, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	preview, err := b.Sync.PrepareSelected([]Selection{
		{Kind: hub.KindBeatmapSet, ContentKey: "set-anchor", Winner: "lazer"},
		{Kind: hub.KindScore, ContentKey: hub.ScoreContentKey(diffHash, "score-anchor"), Winner: "lazer"},
	})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	var delta RunTargetPreview
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			delta = tp
		}
	}
	if delta.Items != 2 {
		t.Fatalf("delta 可写入 = %d，期望 2（谱面集 create + 成绩 create，成绩不得因缺难度跳过）breakdown=%v",
			delta.Items, delta.Breakdown)
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	for _, fr := range report.Forks {
		if fr.ForkID != "delta" || fr.Deploy == nil {
			continue
		}
		var creates, skips int
		for _, a := range fr.Deploy.Applied {
			if a.Action == deploy.ActionCreate {
				creates++
			}
		}
		for _, sk := range fr.Deploy.Skipped {
			skips += sk.Count
		}
		if creates != 2 || skips != 0 {
			t.Errorf("delta 投放 = %d 写入 / %d 跳过，期望 2 / 0（预演与结果一致）", creates, skips)
		}
	}
}

// TestPrepareSelectedScoreMissingDifficultyPreviewed 无 Winner 勾选（资料库
// 处置路径）也跑预演复核：锚在缺失难度上的成绩在预览期就判 skip、不计入
// 可写入——该路径走 planItemFrom 而非 assemblePlans，不接复核则「预演
// 1 / 执行跳过 1」原样复现。
func TestPrepareSelectedScoreMissingDifficultyPreviewed(t *testing.T) {
	diffHash := "diff-missing-anchor"
	aSeed := fixture.Seed{
		BeatmapSets: []hub.BeatmapSet{
			{Hash: "set-carrier", OnlineID: 9702, StatusInt: 1,
				Beatmaps: []hub.Beatmap{{ID: "22222222-3333-4444-5555-666666666666", Hash: diffHash, RulesetShortName: "osu", StatusInt: 1}}},
		},
		Scores: []fixture.SeedScore{
			{BeatmapHash: diffHash, Hash: "score-missing", RulesetShortName: "osu", RankInt: 3},
		},
	}
	b, _, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	preview, err := b.Sync.PrepareSelected([]Selection{
		{Kind: hub.KindScore, ContentKey: hub.ScoreContentKey(diffHash, "score-missing")},
	})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	var delta RunTargetPreview
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			delta = tp
		}
	}
	// delta 不持有该谱面集：成绩的锚点缺失——预演期即判 skip，可写入为 0。
	if delta.Items != 0 {
		t.Fatalf("delta 可写入 = %d，期望 0（缺难度成绩应在预览期判 skip）breakdown=%v", delta.Items, delta.Breakdown)
	}
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	for _, fr := range report.Forks {
		if fr.ForkID != "delta" || fr.Deploy == nil {
			continue
		}
		var skipped int
		for _, sk := range fr.Deploy.Skipped {
			skipped += sk.Count
		}
		if len(fr.Deploy.Applied) != 0 || skipped == 0 {
			t.Errorf("delta 投放 = %d 写入 / %d 跳过，期望 0 写入且有跳过计数（预演与执行一致）",
				len(fr.Deploy.Applied), skipped)
		}
	}
}

// TestPrepareSelectedWinnerScoreAnchoredOnNonWinnerSet 混合批次：Winner
// 成绩走 assemble 装配，无 Winner 谱面集走 planItemFrom 出项，两者同批
// 勾选时装配看不到那条谱面集——锚点其实齐活的成绩会被误判缺锚 skip。
// 预演复核后的升级通道按终态批次把它升回 create（reviewer 实测修复前
// delta 预演 beatmap_set|create:1 score|skip:1，期望 2 项全可写）。
func TestPrepareSelectedWinnerScoreAnchoredOnNonWinnerSet(t *testing.T) {
	diffHash := "diff-mixed-anchor"
	aSeed := fixture.Seed{
		BeatmapSets: []hub.BeatmapSet{
			{Hash: "set-mixed", OnlineID: 9704, StatusInt: 1,
				Beatmaps: []hub.Beatmap{{ID: "44444444-5555-6666-7777-888888888888", Hash: diffHash, RulesetShortName: "osu", StatusInt: 1}}},
		},
		Scores: []fixture.SeedScore{
			{BeatmapHash: diffHash, Hash: "score-mixed", RulesetShortName: "osu", RankInt: 3},
		},
	}
	b, _, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	preview, err := b.Sync.PrepareSelected([]Selection{
		{Kind: hub.KindBeatmapSet, ContentKey: "set-mixed"}, // 无 Winner：planItemFrom 出项
		{Kind: hub.KindScore, ContentKey: hub.ScoreContentKey(diffHash, "score-mixed"), Winner: "lazer"},
	})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	var delta RunTargetPreview
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			delta = tp
		}
	}
	if delta.Items != 2 {
		t.Fatalf("delta 可写入 = %d，期望 2（谱面集 create + 成绩 create：同批集应作锚）breakdown=%v",
			delta.Items, delta.Breakdown)
	}
	// 执行期同口径：谱面集批先于成绩批，成绩落地时锚已在——2 写入 / 0 跳过。
	report, err := b.Sync.CommitRun(preview.RunID)
	if err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	for _, fr := range report.Forks {
		if fr.ForkID != "delta" || fr.Deploy == nil {
			continue
		}
		var skipped int
		for _, sk := range fr.Deploy.Skipped {
			skipped += sk.Count
		}
		if len(fr.Deploy.Applied) != 2 || skipped != 0 {
			t.Errorf("delta 投放 = %d 写入 / %d 跳过，期望 2 / 0（预演与结果一致）",
				len(fr.Deploy.Applied), skipped)
		}
	}
}

// TestPrepareSelectedVersionReplaceScoreAnchor 同批勾选「谱面集版本替换 +
// 锚在旧版本难度上的成绩」：成绩能否落地取决于版本替换的写入器分支——
// 同 Guid 走就地刷新，旧难度行被物理删除，成绩批在其后跑、缺锚必 skip；
// 不同 Guid 走新建新集 + 软删旧集，旧难度行保留，成绩可落地。挂接索引
// 必须按写后状态算：否则同 Guid 下「预览 2 项 / 执行 1 写 1 跳」原样复现
// （五审实测），不同 Guid 下则不能反过来误判 skip。两种勾选组合分别走到
// 装配的挂接预演（集与成绩同批装配）与勾选预演复核（成绩无 Winner 时
// 逐条装配，看不到同批的集项），升级通道在其后按同一份索引不升回。
func TestPrepareSelectedVersionReplaceScoreAnchor(t *testing.T) {
	cases := []struct {
		name      string
		sameGuid  bool
		scoreSnap bool // 成绩无 Winner：planItemFrom 出项，不经装配的挂接预演
		wantItems int
	}{
		{"同 Guid：集与成绩都拍板", true, false, 1},
		{"同 Guid：仅集拍板", true, true, 1},
		{"不同 Guid：集与成绩都拍板", false, false, 2},
		{"不同 Guid：仅集拍板", false, true, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			seedV1, seedV2, err := fixture.VersionChangeSeeds()
			if err != nil {
				t.Fatalf("VersionChangeSeeds: %v", err)
			}
			v1, v2 := seedV1.BeatmapSets[0], seedV2.BeatmapSets[0]
			v1.ID = "79111111-2222-4333-8444-555555555558"
			v2.ID = "79222222-3333-4333-8444-555555555558"
			if tc.sameGuid {
				v2.ID = v1.ID // 同一集对象：写入器就地刷新
			}
			for i := range v2.Beatmaps {
				v2.Beatmaps[i].ID = fmt.Sprintf("79333333-3333-4333-8333-3333333333%02d", i)
			}
			oldDiff := v1.Beatmaps[0].Hash
			// 来源端持两个版本 + 锚在旧版本难度上的成绩；目标端持旧版本、
			// 没有这条成绩。新版本不含该难度。
			files := map[string][]byte{}
			for k, v := range seedV1.Files {
				files[k] = v
			}
			for k, v := range seedV2.Files {
				files[k] = v
			}
			lazerSeed := fixture.Seed{
				BeatmapSets: []hub.BeatmapSet{v1, v2},
				Scores: []fixture.SeedScore{{
					BeatmapHash: oldDiff, Hash: "score-old-anchor", RulesetShortName: "osu", RankInt: 3,
				}},
				Files: files,
			}
			b, _, _, _ := newRunBackend(t, lazerSeed,
				fixture.Seed{BeatmapSets: []hub.BeatmapSet{v1}, Files: seedV1.Files})

			setSel := Selection{Kind: hub.KindBeatmapSet, ContentKey: v2.Hash, Winner: "lazer"}
			scoreSel := Selection{Kind: hub.KindScore, ContentKey: hub.ScoreContentKey(oldDiff, "score-old-anchor")}
			if !tc.scoreSnap {
				scoreSel.Winner = "lazer"
			}
			preview, err := b.Sync.PrepareSelected([]Selection{setSel, scoreSel})
			if err != nil {
				t.Fatalf("PrepareSelected: %v", err)
			}
			var delta RunTargetPreview
			for _, tp := range preview.Targets {
				if tp.ForkID == "delta" {
					delta = tp
				}
			}
			if delta.Items != tc.wantItems {
				t.Fatalf("delta 可写入 = %d，期望 %d breakdown=%v", delta.Items, tc.wantItems, delta.Breakdown)
			}
			skipKey := string(hub.KindScore) + "|skip"
			if wantSkip := 2 - tc.wantItems; delta.Breakdown[skipKey] != wantSkip {
				t.Fatalf("delta 成绩 skip 计数 = %v，期望 %d breakdown=%v",
					delta.Breakdown[skipKey], wantSkip, delta.Breakdown)
			}

			report, err := b.Sync.CommitRun(preview.RunID)
			if err != nil {
				t.Fatalf("CommitRun: %v", err)
			}
			for _, fr := range report.Forks {
				if fr.ForkID != "delta" || fr.Deploy == nil {
					continue
				}
				if len(fr.Deploy.Applied) != tc.wantItems {
					t.Errorf("delta 执行写入 = %d，期望 %d（预演可写入数须等于执行写入数）breakdown=%v",
						len(fr.Deploy.Applied), tc.wantItems, delta.Breakdown)
				}
			}
		})
	}
}

// TestPrepareRunScoreHiddenOnTargetIsSkipped 端到端验证按端可见难度口径，
// hub v8，全量轮——走 assemblePlans 主路径，不经勾选预演复核兜底：同一
// 谱面集两端都持有，lazer 端难度可见、delta 端 Hidden=true。成绩的锚在
// delta 不可见——写入器的难度索引剔除 Hidden，装配预演必须用 delta 自己
// 的可见清单判 skip（canonical 载荷里该难度可见不构成赦免）。
func TestPrepareRunScoreHiddenOnTargetIsSkipped(t *testing.T) {
	diffHash := "diff-hidden-anchor"
	mkSet := func(hidden bool) hub.BeatmapSet {
		return hub.BeatmapSet{Hash: "set-shared", OnlineID: 9703, StatusInt: 1,
			Beatmaps: []hub.Beatmap{{ID: "33333333-4444-5555-6666-777777777777", Hash: diffHash, RulesetShortName: "osu", StatusInt: 1, Hidden: hidden}}}
	}
	aSeed := fixture.Seed{
		BeatmapSets: []hub.BeatmapSet{mkSet(false)},
		Scores:      []fixture.SeedScore{{BeatmapHash: diffHash, Hash: "score-hidden", RulesetShortName: "osu", RankInt: 3}},
	}
	bSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{mkSet(true)}}
	b, _, _, _ := newRunBackend(t, aSeed, bSeed)
	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	var delta RunTargetPreview
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			delta = tp
		}
	}
	// delta 的唯一候选写入是这条成绩（谱面集两端等价不出项）；锚在 delta
	// 被隐藏 → 预演期即判 skip，可写入为 0。
	if delta.Items != 0 {
		t.Fatalf("delta 可写入 = %d，期望 0（难度在 delta 端被隐藏，装配预演即判 skip）breakdown=%v", delta.Items, delta.Breakdown)
	}
	if delta.Breakdown[string(hub.KindScore)+"|skip"] != 1 {
		t.Fatalf("delta 成绩 skip 计数 = %v，期望 1（预演期可见跳过原因）breakdown=%v",
			delta.Breakdown[string(hub.KindScore)+"|skip"], delta.Breakdown)
	}
}

// TestParallelCollectCanonicalIsDeterministic 并行收集下 canonical 的「首见
// 即定」必须是确定的（§0-B2）：同一谱面集两端都持有且载荷有别（Hidden
// 各端不同），入 hub 的顺序若随 goroutine 调度漂移，每轮的 canonical 来源
// 端与载荷都可能不同——legacy 交集判定、S8 域判定、隐藏难度口径随之
// 翻转，且首见后不可改。排序闸门让入 hub 恒按 ForkID 序（delta 先于
// lazer，与顺序收集时一致）。每轮新建后端复跑（修复前三审实测 12 轮
// 出现 delta:2 / lazer:10 两种结果）。
func TestParallelCollectCanonicalIsDeterministic(t *testing.T) {
	const rounds = 16
	const setHash = "set-race"
	mkSeed := func(hidden bool) fixture.Seed {
		return fixture.Seed{BeatmapSets: []hub.BeatmapSet{
			{Hash: setHash, OnlineID: 9705, StatusInt: 1,
				Beatmaps: []hub.Beatmap{{ID: "55555555-6666-7777-8888-999999999999", Hash: "diff-race", RulesetShortName: "osu", StatusInt: 1, Hidden: hidden}}},
		}}
	}
	firstPayload := ""
	for round := 0; round < rounds; round++ {
		b, h, _, _ := newRunBackend(t, mkSeed(true), mkSeed(false))
		if _, err := b.Sync.PrepareRun(); err != nil {
			t.Fatalf("第 %d 轮 PrepareRun: %v", round, err)
		}
		var origin, payload string
		if err := h.DB().QueryRow(`SELECT origin_fork, payload FROM beatmap_set WHERE content_hash=?`, setHash).
			Scan(&origin, &payload); err != nil {
			t.Fatalf("第 %d 轮读 canonical: %v", round, err)
		}
		if origin != "delta" {
			t.Fatalf("第 %d 轮 canonical 来源端 = %q，期望 delta（ForkID 序首个入 hub 的端）", round, origin)
		}
		if round == 0 {
			firstPayload = payload
		} else if payload != firstPayload {
			t.Fatalf("第 %d 轮 canonical 载荷与首轮不同：%q vs %q", round, payload, firstPayload)
		}
	}
}

// TestPrepareSelectedDowngradedForcedCreateStaysRetryable 拍板的补缺项被
// 预演复核降级为 skip 后，目标端基线必须仍是「缺席」——跳过的项没落地，
// 基线若记决定值，该项下一轮既无计划也不进待处理（静默消失）。场景取
// 「来源声明是 realm 端、载荷却缺难度 Guid」：装配只做来源级检查放行，
// 载荷级检查在预演复核才降级，故只有勾选轮终态的 writable 收回生效。
func TestPrepareSelectedDowngradedForcedCreateStaysRetryable(t *testing.T) {
	const setHash = "set-no-guid"
	diffHash := "diff-no-guid"
	aSeed := fixture.Seed{
		BeatmapSets: []hub.BeatmapSet{
			{Hash: setHash, OnlineID: 9706, StatusInt: 1,
				Beatmaps: []hub.Beatmap{{ID: "66666666-7777-8888-9999-000000000000", Hash: diffHash, RulesetShortName: "osu", StatusInt: 1}}},
		},
	}
	b, h, _, _ := newRunBackend(t, aSeed, fixture.Seed{})
	// 先收集一次让 canonical 行入库（收集只增不改，之后的篡改不会被
	// 重收集覆盖回去）。
	if _, err := b.Sync.PrepareRun(); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if _, err := h.DB().Exec(`UPDATE beatmap_set SET payload=? WHERE content_hash=?`,
		fmt.Sprintf(`{"Hash":%q,"Beatmaps":[{"ID":"","Hash":%q,"RulesetShortName":"osu"}]}`, setHash, diffHash), setHash); err != nil {
		t.Fatalf("篡改 canonical 载荷: %v", err)
	}
	preview, err := b.Sync.PrepareSelected([]Selection{
		{Kind: hub.KindBeatmapSet, ContentKey: setHash, Winner: "lazer"},
	})
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	var delta RunTargetPreview
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			delta = tp
		}
	}
	if delta.Items != 0 {
		t.Fatalf("delta 可写入 = %d，期望 0（载荷缺 Guid 的拍板补缺项在预演期即判 skip）breakdown=%v",
			delta.Items, delta.Breakdown)
	}
	if _, err := b.Sync.CommitRun(preview.RunID); err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	rows, err := h.Baselines(context.Background())
	if err != nil {
		t.Fatalf("Baselines: %v", err)
	}
	var deltaValue, found string = "", ""
	for _, r := range rows {
		if r.ForkID == "delta" && r.Kind == string(hub.KindBeatmapSet) {
			found, deltaValue = r.Identity, r.Value
		}
	}
	if found == "" {
		t.Fatalf("delta 无谱面集基线行： %+v", rows)
	}
	if deltaValue != hub.BaselineAbsent {
		t.Fatalf("delta 基线 = %q，期望 %q（跳过的拍板项不得把决定值推进成基线，否则下一轮静默消失）",
			deltaValue, hub.BaselineAbsent)
	}
}

// TestPrepareSelectedWinnerOverwritesHeldScore 拍板「以某端为准」对目标端
// 已持有的成绩真正生效：写入器按胜者端载荷就地改写，不再恒写 canonical
// ——胜者不是 canonical 首见端时原为空写。目标端已在写面上等于胜者值时，
// 预演不出空转项（否则「预演更新 1 / 执行跳过 1」）。canonical 首见端是
// delta，端名序在前；胜者取 lazer。
func TestPrepareSelectedWinnerOverwritesHeldScore(t *testing.T) {
	diffHash := "diff-winner-held"
	set := hub.BeatmapSet{Hash: "set-winner-held", OnlineID: 9707, StatusInt: 1,
		Beatmaps: []hub.Beatmap{{ID: "77777777-8888-9999-0000-111111111111", Hash: diffHash, RulesetShortName: "osu", StatusInt: 1}}}
	mk := func(total int64) fixture.Seed {
		return fixture.Seed{
			BeatmapSets: []hub.BeatmapSet{set},
			Scores: []fixture.SeedScore{
				{BeatmapHash: diffHash, Hash: "score-held", RulesetShortName: "osu", RankInt: 3, TotalScore: total},
			},
		}
	}
	const deltaOld, lazerNew int64 = 111000, 999000
	b, h, _, _ := newRunBackend(t, mk(lazerNew), mk(deltaOld))
	key := hub.ScoreContentKey(diffHash, "score-held")
	sel := []Selection{{Kind: hub.KindScore, ContentKey: key, Winner: "lazer"}}
	deltaTotal := func() int64 {
		t.Helper()
		var lv string
		if err := h.DB().QueryRow(
			`SELECT local_values FROM presence WHERE fork_id='delta' AND kind='score' AND content_key=?`, key).Scan(&lv); err != nil {
			t.Fatalf("读 delta 成绩投影: %v", err)
		}
		var sc hub.Score
		if err := json.Unmarshal([]byte(lv), &sc); err != nil {
			t.Fatalf("解码 delta 成绩投影: %v", err)
		}
		return sc.TotalScore
	}

	preview, err := b.Sync.PrepareSelected(sel)
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	var delta RunTargetPreview
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			delta = tp
		}
	}
	if delta.Items != 1 || delta.Breakdown[string(hub.KindScore)+"|update"] != 1 {
		t.Fatalf("delta 预演 = %d 项 %v，期望 1 个成绩更新（目标值 ≠ 胜者值）", delta.Items, delta.Breakdown)
	}
	if _, err := b.Sync.CommitRun(preview.RunID); err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	if got := deltaTotal(); got != lazerNew {
		t.Fatalf("拍板后 delta 的 TotalScore = %d，期望 %d（写入器应按胜者端载荷改写，而非 canonical 的 %d）",
			got, lazerNew, deltaOld)
	}

	// 目标已是胜者值：同样的拍板不再出空转项。
	preview, err = b.Sync.PrepareSelected(sel)
	if err != nil {
		t.Fatalf("二次 PrepareSelected: %v", err)
	}
	for _, tp := range preview.Targets {
		if tp.ForkID == "delta" {
			delta = tp
		}
	}
	if delta.Items != 0 {
		t.Fatalf("目标已是胜者值，delta 可写入 = %d，期望 0（就地更新为空转，写入器只会按重续判定跳过）breakdown=%v",
			delta.Items, delta.Breakdown)
	}
}

// TestPrepareSelectedRelinksUnlinkedScore 目标端成绩的 BeatmapInfo 关系
// 为空（断链，如版本替换解绑后的历史成绩），其余列与胜者端一致：写入器
// 因关系为空不重续、就地更新会补链，预演必须同样出 1 个更新项。只比
// BeatmapHash 列时预演把它判成空转（0 项）——「以某端为准」点了没反应，
// 链也补不上。夹具播种的成绩不建 BeatmapInfo 关系，天然是断链形态；
// canonical 首见端是 delta，胜者取 lazer。
func TestPrepareSelectedRelinksUnlinkedScore(t *testing.T) {
	const diffHash, scoreHash = "diff-relink", "score-relink"
	seed := fixture.Seed{
		BeatmapSets: []hub.BeatmapSet{{Hash: "set-relink", OnlineID: 9709, StatusInt: 1,
			Beatmaps: []hub.Beatmap{{ID: "99999999-8888-7777-0000-111111111111", Hash: diffHash, RulesetShortName: "osu", StatusInt: 1}}}},
		Scores: []fixture.SeedScore{
			{BeatmapHash: diffHash, Hash: scoreHash, RulesetShortName: "osu", RankInt: 3, TotalScore: 222000},
		},
	}
	b, h, _, _ := newRunBackend(t, seed, seed)
	key := hub.ScoreContentKey(diffHash, scoreHash)
	sel := []Selection{{Kind: hub.KindScore, ContentKey: key, Winner: "lazer"}}
	deltaScore := func() hub.Score {
		t.Helper()
		var lv string
		if err := h.DB().QueryRow(
			`SELECT local_values FROM presence WHERE fork_id='delta' AND kind='score' AND content_key=?`, key).Scan(&lv); err != nil {
			t.Fatalf("读 delta 成绩投影: %v", err)
		}
		var sc hub.Score
		if err := json.Unmarshal([]byte(lv), &sc); err != nil {
			t.Fatalf("解码 delta 成绩投影: %v", err)
		}
		return sc
	}
	deltaOf := func(preview RunPreview) RunTargetPreview {
		t.Helper()
		for _, tp := range preview.Targets {
			if tp.ForkID == "delta" {
				return tp
			}
		}
		t.Fatalf("预演缺 delta 目标：%+v", preview.Targets)
		return RunTargetPreview{}
	}
	// 首轮收集：两端各自入 hub，presence 才有成绩投影。
	if _, err := b.Sync.PrepareRun(); err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	if sc := deltaScore(); sc.BeatmapInfoHash == nil || *sc.BeatmapInfoHash != "" {
		t.Fatalf("夹具前提不成立：delta 成绩关系目标 = %v，期望空串（断链）", sc.BeatmapInfoHash)
	}

	preview, err := b.Sync.PrepareSelected(sel)
	if err != nil {
		t.Fatalf("PrepareSelected: %v", err)
	}
	if delta := deltaOf(preview); delta.Items != 1 || delta.Breakdown[string(hub.KindScore)+"|update"] != 1 {
		t.Fatalf("断链成绩拍板后 delta 可写入 = %d（%v），期望 1 个成绩更新（就地更新补链，不是空转）",
			delta.Items, delta.Breakdown)
	}
	if _, err := b.Sync.CommitRun(preview.RunID); err != nil {
		t.Fatalf("CommitRun: %v", err)
	}
	if got := deltaScore().BeatmapInfoHash; got == nil || *got != diffHash {
		t.Fatalf("拍板后 delta 成绩关系目标 = %v，期望挂到难度 %s", got, diffHash)
	}
	// 链已补上：同样的拍板收敛为 0 项，不再反复出现在可写入清单里。
	preview, err = b.Sync.PrepareSelected(sel)
	if err != nil {
		t.Fatalf("二次 PrepareSelected: %v", err)
	}
	if got := deltaOf(preview).Items; got != 0 {
		t.Fatalf("补链后 delta 可写入 = %d，期望 0（写面已一致）", got)
	}
}

// TestPrepareRunGuardBlockedForkReleasesCollectGate 排序在前的端被守卫
// 拦截（没走到入 hub）也必须放行后续端——否则后序端在入 hub 闸门上永久
// 等待，整轮预演卡死（「留着一个 fork 的游戏没关」是现实场景）。delta
// 按端名排在 lazer 之前，给 delta 补一个「正在运行」的进程名使其被拦。
func TestPrepareRunGuardBlockedForkReleasesCollectGate(t *testing.T) {
	const blocked = "lzsync-test-blocked-process"
	g := &guard.Guard{Enumerate: func() map[string]bool { return map[string]bool{blocked: true} }}
	// lazer 播一个谱面集：它的收集是否照常发生，用 presence 行数观察。
	lazerSeed := fixture.Seed{BeatmapSets: []hub.BeatmapSet{
		{Hash: "set-gate-lazer", OnlineID: 9708, StatusInt: 1,
			Beatmaps: []hub.Beatmap{{ID: "88888888-9999-0000-1111-222222222222", Hash: "diff-gate", RulesetShortName: "osu", StatusInt: 1}}},
	}}
	b, h, _, _ := newRunBackendWithGuard(t, lazerSeed, fixture.Seed{}, g)
	// 补充名单须经设置落盘：每轮预演开始时都会从配置重新套用守卫名单，
	// 直接改守卫实例会被覆盖。
	adv, err := b.Settings.GetAdvanced()
	if err != nil {
		t.Fatalf("GetAdvanced: %v", err)
	}
	adv.GuardExtra = map[string][]string{"delta": {blocked}}
	if adv.LinkMode == "" {
		adv.LinkMode = "auto" // SetAdvanced 要求显式合法值
	}
	if err := b.Settings.SetAdvanced(adv); err != nil {
		t.Fatalf("SetAdvanced: %v", err)
	}

	type outcome struct {
		preview RunPreview
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		preview, err := b.Sync.PrepareRun()
		done <- outcome{preview, err}
	}()
	var res outcome
	select {
	case <-time.After(10 * time.Second):
		t.Fatal("PrepareRun 10 秒未返回：守卫拦截端未放行后续端（入 hub 闸门死锁）")
	case res = <-done:
	}
	if res.err != nil {
		t.Fatalf("PrepareRun: %v", res.err)
	}
	blockedFork := false
	for _, sk := range res.preview.Skipped {
		if sk.ForkID == "delta" {
			blockedFork = true
		}
	}
	if !blockedFork {
		t.Fatalf("delta 应被守卫跳过，Skipped = %+v", res.preview.Skipped)
	}
	presence := func(fork string) int {
		t.Helper()
		var n int
		if err := h.DB().QueryRow(`SELECT COUNT(*) FROM presence WHERE fork_id=?`, fork).Scan(&n); err != nil {
			t.Fatalf("数 %s presence: %v", fork, err)
		}
		return n
	}
	if presence("lazer") == 0 {
		t.Error("后序端 lazer 未被收集（被拦截端拖住了后续端的入 hub）")
	}
	if n := presence("delta"); n != 0 {
		t.Errorf("被拦截的 delta 不应留下 presence，实际 %d 行", n)
	}
}

// TestCommitRunRecollectGateSkipsForksWithoutWrites 写后重收集经排序闸门：
// 没有写入、不重收集的端不占闸门槽位，否则按端名排在它后面的端会在
// 闸门上永久等待，整轮写入卡死。delta 按端名排在 lazer 之前且本轮无
// 写入；lazer 补缺一条收藏夹后要重收集。
func TestCommitRunRecollectGateSkipsForksWithoutWrites(t *testing.T) {
	b, h, _, _ := newRunBackend(t, fixture.Seed{},
		fixture.Seed{Collections: []hub.Collection{{Name: "仅 delta 持有"}}})
	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	for _, tp := range preview.Targets {
		want := 1
		if tp.ForkID == "delta" {
			want = 0
		}
		if tp.Items != want {
			t.Fatalf("%s 可写入 = %d，期望 %d（夹具前提不成立）breakdown=%v", tp.ForkID, tp.Items, want, tp.Breakdown)
		}
	}
	type outcome struct {
		report RunReport
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		report, err := b.Sync.CommitRun(preview.RunID)
		done <- outcome{report, err}
	}()
	var res outcome
	select {
	case <-time.After(10 * time.Second):
		t.Fatal("CommitRun 10 秒未返回：无写入的端占了重收集闸门槽位（死锁）")
	case res = <-done:
	}
	if res.err != nil {
		t.Fatalf("CommitRun: %v", res.err)
	}
	for _, fr := range res.report.Forks {
		if fr.ForkID != "lazer" || fr.Deploy == nil {
			continue
		}
		if len(fr.Deploy.Applied) != 1 {
			t.Errorf("lazer 写入 = %d，期望 1", len(fr.Deploy.Applied))
		}
	}
	// lazer 的重收集确实发生：首轮它是空库，这条收藏夹只可能由写后重
	// 收集带回 presence。
	var n int
	if err := h.DB().QueryRow(
		`SELECT COUNT(*) FROM presence WHERE fork_id='lazer' AND kind='collection' AND content_key='仅 delta 持有'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("lazer presence(仅 delta 持有) = %d（err %v），期望 1——写后重收集未发生", n, err)
	}
}
