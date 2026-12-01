//go:build windows

package appsvc

import "golang.org/x/sys/windows"

// diskFree 返回 dir 所在卷的剩余可用字节（§6.1 健康检查）；查询失败返回 0
// （「未知」，不误报空间不足）。
func diskFree(dir string) int64 {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &free, &total, &totalFree); err != nil {
		return 0
	}
	return int64(free)
}
