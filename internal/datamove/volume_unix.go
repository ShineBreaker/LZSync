//go:build !windows

package datamove

import "golang.org/x/sys/unix"

// sameVolume 判定两个路径是否在同一文件系统（同卷可 rename：原子、瞬时、
// 不额外占空间）。
func sameVolume(a, b string) bool {
	sa, err := osStatDevice(a)
	if err != nil {
		return false
	}
	sb, err := osStatDevice(b)
	if err != nil {
		return false
	}
	return sa == sb
}

func osStatDevice(p string) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Stat(p, &st); err != nil {
		return 0, err
	}
	return uint64(st.Dev), nil
}

// freeBytes 返回 path 所在卷剩余可用字节（查询失败返回 0 = 未知）。
func freeBytes(path string) int64 {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}
