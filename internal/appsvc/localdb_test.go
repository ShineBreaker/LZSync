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
	"os"
	"path/filepath"
	"testing"

	"lzsync/internal/filestore"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/realmc"
)

// newLocalBackend 装配真实后端（hub / 仓 / 备份 / 结构档案全落临时目录，
// 守卫不扫宿主机进程），数据根指向本机真实游戏数据目录。
func newLocalBackend(t *testing.T, dataRoot string) (*Backend, *hub.Store) {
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
	b, err := NewRealBackend(Deps{
		Hub: h, Files: filestore.NewEngine(store), Snapshots: snaps,
		Backups:  &guard.Backups{Dir: filepath.Join(dir, "backups")},
		Guard:    guard.NewNoScanGuard(),
		DataRoot: dataRoot, DataDir: dir,
	}, nil)
	if err != nil {
		t.Fatalf("NewRealBackend: %v", err)
	}
	return b, h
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
	b, h := newLocalBackend(t, root)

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
			// 收集（只读投影 + 收仓到临时目录；stable 端不走 realm）。
			rep, err := b.Sync.Collect(ref.ForkID)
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
