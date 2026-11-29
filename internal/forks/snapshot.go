package forks

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"lzsync/internal/realmc"
)

// PropertySnapshot / ClassSnapshot / StructureSnapshot 是结构档案（schema
// 快照）的持久化形态（§4.3 运行时数据源 1）：对每个碰过的 (fork,
// diskVersion) 从真实库采集的 class/列/类型清单。用途：① 写入集 =
// 官方白名单 ∩ 源库实际列 ∩ 目标库实际列；② fork 专有列 = 目标库实际列
// − 同代官方基线档案；③ fork 身份指纹识别。
type PropertySnapshot struct {
	Name       string
	Type       realmc.PropType
	Nullable   bool
	PrimaryKey bool
}

// ClassSnapshot 一个 class（表）的结构档案行。
type ClassSnapshot struct {
	Name       string
	PrimaryKey string
	Properties []PropertySnapshot
}

// StructureSnapshot 一次 (fork, diskVersion) 的完整结构档案。
// SourcePath 记录采集时的来源库绝对路径：IdentifyCached 降级链第 ③ 段
//（开库失败且文件名不可推断时）按它反查档案，取回 (ForkID, DiskVersion)。
type StructureSnapshot struct {
	ForkID      string
	DiskVersion uint64
	SourcePath  string
	TakenAt     time.Time
	Classes     []ClassSnapshot
}

// SnapshotStore 管理结构档案目录（hub 目录布局下的 snapshots/，§3.4）：
// 落盘为 snapshots/{fork}-{diskVersion}.json；同版本只留首份；坏文件按
// 不存在处理（ezrealmsync-design §4.1）。
type SnapshotStore struct {
	Dir string
	mu  sync.Mutex
}

// OpenSnapshotStore 打开（不存在则创建）结构档案目录。
func OpenSnapshotStore(dir string) (*SnapshotStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("forks: 创建结构档案目录 %s: %w", dir, err)
	}
	return &SnapshotStore{Dir: dir}, nil
}

var snapshotForkIDPat = regexp.MustCompile(`^[a-z0-9-]+$`)

func (s *SnapshotStore) fileFor(forkID string, diskVersion uint64) (string, error) {
	if !snapshotForkIDPat.MatchString(forkID) {
		return "", fmt.Errorf("forks: 非法 fork id %q（结构档案文件名受限字符集）", forkID)
	}
	return filepath.Join(s.Dir, fmt.Sprintf("%s-%d.json", forkID, diskVersion)), nil
}

// Load 读取 (fork, diskVersion) 的档案；不存在返回 (nil, nil)；文件损坏
// 按不存在处理（返回 nil, nil——调用方按「无档案」降级并记日志即可，
// ezrealmsync-design §4.1 同款语义：坏 JSON 当没有这份快照）。
func (s *SnapshotStore) Load(forkID string, diskVersion uint64) (*StructureSnapshot, error) {
	path, err := s.fileFor(forkID, diskVersion)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("forks: 读取结构档案: %w", err)
	}
	var snap StructureSnapshot
	if err := json.Unmarshal(b, &snap); err != nil ||
		snap.ForkID != forkID || snap.DiskVersion != diskVersion {
		return nil, nil // 坏文件按不存在处理
	}
	return &snap, nil
}

// SaveIfAbsent 落盘档案；同 (fork, diskVersion) 的有效档案已存在则不覆盖
// 并返回 false（同版本只留首份）。坏档案按不存在处理，使用同目录临时文件
// + rename 原子替换，避免崩溃留下半截正式文件。
func (s *SnapshotStore) SaveIfAbsent(snap *StructureSnapshot) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.fileFor(snap.ForkID, snap.DiskVersion)
	if err != nil {
		return false, err
	}
	release, err := acquireSnapshotLock(path)
	if err != nil {
		return false, err
	}
	defer release()
	if existing, err := os.ReadFile(path); err == nil {
		var current StructureSnapshot
		if json.Unmarshal(existing, &current) == nil &&
			current.ForkID == snap.ForkID && current.DiskVersion == snap.DiskVersion {
			return false, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("forks: 读取已有结构档案 %s: %w", path, err)
	}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return false, fmt.Errorf("forks: 序列化结构档案: %w", err)
	}
	tmp, err := os.CreateTemp(s.Dir, ".lzsync-snapshot-*")
	if err != nil {
		return false, fmt.Errorf("forks: 创建结构档案临时文件: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("forks: 设置结构档案临时文件权限: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return false, fmt.Errorf("forks: 写入结构档案临时文件: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return false, fmt.Errorf("forks: 关闭结构档案临时文件: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return false, fmt.Errorf("forks: 原子替换结构档案 %s: %w", path, err)
	}
	return true, nil
}

// acquireSnapshotLock 用 O_EXCL 锁文件串行化不同 SnapshotStore 实例和
// 进程的首份探测与原子替换。异常退出留下的锁在冷却时间后可回收。
func acquireSnapshotLock(path string) (func(), error) {
	lockPath := path + ".lock"
	for attempt := 0; attempt < 100; attempt++ {
		f, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			if err := f.Close(); err != nil {
				_ = os.Remove(lockPath)
				return nil, fmt.Errorf("forks: 关闭结构档案锁: %w", err)
			}
			return func() { _ = os.Remove(lockPath) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("forks: 创建结构档案锁: %w", err)
		}
		if info, statErr := os.Stat(lockPath); statErr == nil && time.Since(info.ModTime()) > time.Minute {
			_ = os.Remove(lockPath)
			continue
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil, fmt.Errorf("forks: 等待结构档案锁超时")
}

// findBySourcePath 按来源库路径反查档案（IdentifyCached 降级链第 ③ 段）。
// 档案目录内文件数量 = 碰过的 (fork, 版本) 数（个位数级），全量扫描可
// 接受；同路径多份时取采集时间最新。坏文件跳过。
func (s *SnapshotStore) findBySourcePath(realmPath string) *StructureSnapshot {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil
	}
	abs, err := filepath.Abs(realmPath)
	if err != nil {
		abs = realmPath
	}
	var best *StructureSnapshot
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.Dir, e.Name()))
		if err != nil {
			continue
		}
		var snap StructureSnapshot
		if json.Unmarshal(b, &snap) != nil ||
			!snapshotForkIDPat.MatchString(snap.ForkID) || snap.SourcePath != abs {
			continue
		}
		if best == nil || snap.TakenAt.After(best.TakenAt) {
			best = &snap
		}
	}
	return best
}

// Capture 动态只读打开 sourcePath 并采集一份结构档案（collect 的「顺手
// 采集」步骤，§3.2/§4.3）。PrimaryKey 按 class 级主键名推导；Nullable 需
// 属性级 flags，realmc.PropertyInfo 暂未暴露，恒为 false（M2 绑定层补
// flags 后填实，不影响指纹判定与列求交用途）。
func Capture(lib *realmc.Library, forkID, sourcePath string) (*StructureSnapshot, error) {
	r, err := lib.OpenDynamicReadOnly(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("forks: 采集结构档案（打开 %s）: %w", sourcePath, err)
	}
	defer r.Close()
	classes, err := r.Classes()
	if err != nil {
		return nil, fmt.Errorf("forks: 采集结构档案（枚举 class）: %w", err)
	}
	snap := &StructureSnapshot{
		ForkID:      forkID,
		DiskVersion: r.SchemaVersion(),
		TakenAt:     time.Now().UTC(),
		Classes:     make([]ClassSnapshot, 0, len(classes)),
	}
	if snap.SourcePath, err = filepath.Abs(sourcePath); err != nil {
		snap.SourcePath = sourcePath
	}
	for _, c := range classes {
		props, err := r.Properties(c.Key)
		if err != nil {
			return nil, fmt.Errorf("forks: 采集结构档案（枚举 %s 属性）: %w", c.Name, err)
		}
		row := ClassSnapshot{Name: c.Name, PrimaryKey: c.PrimaryKey, Properties: make([]PropertySnapshot, 0, len(props))}
		for _, pr := range props {
			row.Properties = append(row.Properties, PropertySnapshot{
				Name:       pr.Name,
				Type:       pr.Type,
				PrimaryKey: pr.Name == c.PrimaryKey,
			})
		}
		snap.Classes = append(snap.Classes, row)
	}
	return snap, nil
}
