package deploy

// 目标库会话辅助：非阻塞占用探测（S5）、写前备份（S2）、批事务骨架。

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/realmc"
)

// ErrTargetOccupied 目标库被占用（S5 / §3.3 四值枚举的 FileInUse）：
// 拒绝写入并把「请先关闭游戏」作为一等公民提示，不做等待重试写入。
var ErrTargetOccupied = errors.New("deploy: 目标库正被其他进程占用，请先关闭游戏后再同步")

// ErrDriftGuard DriftGuard 失败（写前/写后结构档案不一致）：只可能是
// LZSync 自身缺陷（动态会话不迁移，S3），整批回滚并上报（§3.3）。
var ErrDriftGuard = errors.New("deploy: 写前/写后结构档案漂移（工具缺陷，请报告）")

// ErrRollbackIncomplete 批事务回滚本身失败：目标库可能残留打开的写事务或
// 部分写入，状态未知。报告必须区分「干净回滚的普通失败」与「状态未知」——
// 继续重试或人工恢复前应先从写前备份还原本库（S2 的备份路径在报告中）。
var ErrRollbackIncomplete = errors.New("deploy: 整批回滚未完成，目标库事务状态未知（建议从备份还原后重试）")

// ErrBatchSystem 批级系统性失败（开写事务 / 捕获结构档案 / 提交事务本身
// 出错，而非批内某一项的写入异常）：与目标库事务环境有关、后续批大概率
// 同样失败，Deploy 遇到即整端中止（§3.3）。与之相对的「批内项写入异常
// 且干净回滚」是单项级失败，只停同 kind 后续批，其他 kind 继续。
var ErrBatchSystem = errors.New("deploy: 批事务环境失败")

// CheckTargetAvailable 在目标库写入前执行统一安全预检：先做逐端进程
// 守卫，再做平台占用探测。平台实现见 lock_unix.go / lock_windows.go。
func (r *Runner) CheckTargetAvailable(target forks.LibraryRef) error {
	if target.RealmPath == "" {
		return errors.New("deploy: 目标库路径为空")
	}
	if r.deps.Guard != nil {
		if err := r.deps.Guard.EnsureClearFork(target.ForkID); err != nil {
			return err
		}
	}
	return probeOccupiedPlatform(target.RealmPath)
}

// backupStamp 与 guard 包的备份时间戳格式一致（UTC，毫秒精度）。
const backupStamp = "20060102T150405.000Z"

// backupTarget 写前自动备份（S2）：deps.Backups 非空走 guard 的集中备份
// 目录；未配置（nil）退化为库同目录带时间戳副本——S2 的既定退化语义。
// 已存在同名备份绝不覆盖（撞名时等一毫秒重试，最多三次；S2 语义保留）。
func backupTarget(backups *guard.Backups, realmPath string) (string, error) {
	if backups != nil {
		return backups.BackupFile(realmPath)
	}
	var dst string
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Millisecond)
		}
		dst = filepath.Join(filepath.Dir(realmPath),
			filepath.Base(realmPath)+"."+time.Now().UTC().Format(backupStamp))
		if _, err := os.Stat(dst); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return "", fmt.Errorf("deploy: 检查备份目标 %s: %w", dst, err)
		}
		// 撞名，等下一毫秒重试。
	}
	if _, err := os.Stat(dst); err == nil {
		return "", fmt.Errorf("deploy: 备份 %s 已存在，绝不覆盖（S2）", dst)
	}
	if err := copyFile(dst, realmPath); err != nil {
		return "", fmt.Errorf("deploy: 生成备份 %s: %w", dst, err)
	}
	return dst, nil
}

func copyFile(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := dst + ".lzsync-tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, st.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	// 同目录 rename 原子入位（S12 纪律同源）：中途崩溃不留半份「正式名」备份。
	return os.Rename(tmp, dst)
}

// touchAfterWrite realm 写事务提交后更新库文件 mtime：mmap 写入不更新
// mtime，快照过期判定（presence.collected_at vs 库文件 mtime）会失真
//（ezrealmsync-design §5.6）。guard.TouchAfterWrite 仍为契约桩，此处为
// 其等价实现（os.Chtimes），guard 落地后切换调用。
func touchAfterWrite(path string) error {
	now := time.Now()
	return os.Chtimes(path, now, now)
}

// rollbackOf 回滚函数注入缝（仅供单测模拟回滚失败；生产恒为 realm 自身的
// Rollback 绑定方法）。包级变量：runBatch 内部自建会话，无法逐实例注入。
var rollbackOf = func(r *realmc.Realm) func() error { return r.Rollback }

type driftGuardSession struct {
	r          *realmc.Realm
	pre        *realmc.SchemaSnapshot
	done       bool
	rollbackFn func() error
}

// beginDriftGuard 开写事务并捕获写前结构档案（要求尚未 BeginWrite）。
func beginDriftGuard(r *realmc.Realm) (*driftGuardSession, error) {
	if err := r.BeginWrite(); err != nil {
		return nil, fmt.Errorf("%w: 开写事务: %w", ErrBatchSystem, err)
	}
	pre, err := r.CaptureSchemaSnapshot()
	if err != nil {
		return nil, errors.Join(
			fmt.Errorf("%w: 捕获写前结构档案: %w", ErrBatchSystem, err),
			wrapRollback(r.Rollback()))
	}
	return &driftGuardSession{r: r, pre: pre, rollbackFn: rollbackOf(r)}, nil
}

// wrapRollback 把回滚失败包装为哨兵错误；回滚成功（err==nil）时返回 nil。
func wrapRollback(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrRollbackIncomplete, err)
}

// finish 校验结构零漂移后提交；任何失败都尝试回滚，回滚本身的失败以
// ErrRollbackIncomplete 并入返回错误（调用方据此知道事务状态未知）。
func (d *driftGuardSession) finish() error {
	post, err := d.r.CaptureSchemaSnapshot()
	if err != nil {
		return errors.Join(
			fmt.Errorf("%w: 捕获写后结构档案: %w", ErrBatchSystem, err),
			d.rollback())
	}
	if !d.pre.Equal(post) {
		return errors.Join(ErrDriftGuard, d.rollback())
	}
	if err := d.r.Commit(); err != nil {
		return errors.Join(
			fmt.Errorf("%w: 提交批事务: %w", ErrBatchSystem, err),
			d.rollback())
	}
	d.done = true
	return nil
}

// rollback 回滚整批（批内写入异常 / 执行期中止）。幂等：finish 失败路径
// 已回滚过时不重复执行；回滚失败返回 ErrRollbackIncomplete 而非静默丢弃。
func (d *driftGuardSession) rollback() error {
	if d.done {
		return nil
	}
	d.done = true // 只尝试一次：失败的重复回滚不会改变未知状态
	return wrapRollback(d.rollbackFn())
}
