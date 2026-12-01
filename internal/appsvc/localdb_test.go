//go:build localdb

package appsvc

// 真实库可选集成（design.md §8.2-8）：以 build tag `localdb` 保护，默认不在
// CI 运行——它读开发者本机真实游戏库，结果依赖本机数据。
//
//	go test -tags localdb ./internal/appsvc -run TestLocalRealmReadOnly -v
//
// 只读冒烟：发现 → 身份识别 → 收集进临时 hub → 对账预演，全程不写任何
// 游戏库（收集是只读投影；hub 落在 t.TempDir()）。开发机上演进 fork 版本
// 后跑一次，能立刻看出「新 schema 是否还认得、结构档案是否可采」。

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"lzsync/internal/collect"
	"lzsync/internal/filestore"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/realmc"
)

// newLocalBackend 装配真实后端（hub / 仓 / 备份 / 结构档案全落临时目录，
// 守卫不扫宿主机进程），数据根指向本机真实游戏数据目录。
// localCollector 与后端共用同一 hub/仓/档案目录的收集器（ModeSourceOnly 用）。
var localCollector *collect.Runner

func newLocalBackend(t *testing.T, dataRoot string) (*Backend, *hub.Store, *collect.Runner) {
	t.Helper()
	if _, err := realmc.Load(); err != nil {
		t.Skipf("native 库不可用: %v", err)
	}
	dir := t.TempDir()
	h, err := hub.Open(filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatalf("打开 hub: %v", err)
	}
	t.Cleanup(func() { h.Close() })
	store, err := filestore.Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatalf("打开仓: %v", err)
	}
	snaps, err := forks.OpenSnapshotStore(filepath.Join(dir, "snapshots"))
	if err != nil {
		t.Fatalf("打开结构档案目录: %v", err)
	}
	engine := filestore.NewEngine(store)
	guardNoScan := guard.NewNoScanGuard()
	b, err := NewRealBackend(Deps{
		Hub: h, Files: engine, Snapshots: snaps,
		Backups:  &guard.Backups{Dir: filepath.Join(dir, "backups")},
		Guard:    guardNoScan,
		DataRoot: dataRoot, DataDir: dir,
	}, nil)
	if err != nil {
		t.Fatalf("NewRealBackend: %v", err)
	}
	cr := collect.NewRunner(collect.Deps{Hub: h, Files: engine, Snapshots: snaps, Guard: guardNoScan})
	return b, h, cr
}

func TestLocalRealmReadOnly(t *testing.T) {
	root := os.Getenv("LZSYNC_LOCAL_DATA_ROOT")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Skipf("无法定位家目录: %v", err)
		}
		root = filepath.Join(home, ".local", "share")
	}
	if _, err := os.Stat(root); err != nil {
		t.Skipf("数据根 %s 不存在: %v", root, err)
	}
	b, h, collector := newLocalBackend(t, root)
	ctx := context.Background()
	localCollector = collector

	refs, err := b.Library.Scan()
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(refs) == 0 {
		t.Skipf("数据根 %s 下没有任何可识别的 fork 库", root)
	}
	for _, ref := range refs {
		ref := ref
		t.Run(ref.ForkID, func(t *testing.T) {
			if ref.ForkID == "" {
				t.Skipf("未识别的库（需用户指认）: %s", ref.RealmPath)
			}
			card := buildCard(ref, map[string]bool{})
			if !card.Readable {
				t.Fatalf("库不可读: %s", ref.RealmPath)
			}
			// 收集：**ModeSourceOnly**——只把非链接实体文件复制进仓，绝不
			// 改动游戏侧 files/。绝不能在这里用 Sync.Collect（按角色选
			// ModeFull，会把真实游戏文件收进临时仓并回链成指向 /tmp 的
			// 符号链接；临时目录一清，用户库就满目断链）。
			rep, err := localCollector.CollectWith(ctx, ref, collect.Options{
				Mode:  collect.ModeSourceOnly,
				Kinds: allKinds(),
			}, nil)
			if err != nil {
				t.Fatalf("收集 %s: %v", ref.ForkID, err)
			}
			t.Logf("%s v%d：入仓 %v 文件 %d（跳过 %d）；投影跳过 %d 类；ini 键 %d",
				ref.ForkID, ref.DiskVersion, rep.Entities, rep.FilesAdopted,
				rep.FilesSkipped, len(rep.Skips), rep.IniKeysCollected)
			// 对账预演（hub 内纯查询，不碰库）。
			rows, err := b.Compare.PreviewDeploy(ref.ForkID)
			if err != nil {
				t.Fatalf("PreviewDeploy %s: %v", ref.ForkID, err)
			}
			t.Logf("%s：预演 %d 行", ref.ForkID, len(rows))
		})
	}
	_ = h
}

// allKinds 全部实体类（收集面诊断用；nil 会让 collect 当「全部」处理，
// 这里显式给全便于阅读）。
func allKinds() map[hub.EntityKind]bool {
	out := map[hub.EntityKind]bool{}
	for _, k := range []hub.EntityKind{
		hub.KindBeatmapSet, hub.KindBeatmap, hub.KindCollection, hub.KindSkin, hub.KindScore,
		hub.KindKeyBinding, hub.KindRulesetSetting, hub.KindModPreset,
	} {
		out[k] = true
	}
	return out
}
