//go:build linux

package datamove

import (
	"os"
	"strconv"
	"strings"
)

// OtherInstances 统计同名进程（按 /proc/<pid>/comm）中除自身外的数量——
// 迁移必须在 LZSync 主程序退出后做（它持有 hub/store 句柄）。
func OtherInstances(name string) (int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, err
	}
	self := os.Getpid()
	n := 0
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == self {
			continue
		}
		b, err := os.ReadFile("/proc/" + e.Name() + "/comm")
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(b)) == name {
			n++
		}
	}
	return n, nil
}
