//go:build windows

package datamove

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// sameVolume 判定两个路径是否在同一卷（同卷可 rename：原子、瞬时）。
func sameVolume(a, b string) bool {
	va, err := osVolume(a)
	if err != nil {
		return false
	}
	vb, err := osVolume(b)
	if err != nil {
		return false
	}
	return va == vb
}

func osVolume(p string) (uint32, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return 0, err
	}
	ptr, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return 0, err
	}
	return windows.GetDriveType(ptr), nil
}

// freeBytes 返回 path 所在卷剩余可用字节（查询失败返回 0 = 未知）。
func freeBytes(p string) int64 {
	abs, err := filepath.Abs(p)
	if err != nil {
		return 0
	}
	ptr, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return 0
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &free, &total, &totalFree); err != nil {
		return 0
	}
	return int64(free)
}
