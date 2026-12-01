//go:build !windows

package appsvc

import "golang.org/x/sys/unix"

// diskFree 返回 dir 所在卷的剩余可用字节（§6.1 健康检查）；查询失败返回 0
// （「未知」，不误报空间不足）。
func diskFree(dir string) int64 {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
