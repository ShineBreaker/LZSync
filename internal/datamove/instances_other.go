//go:build !linux

package datamove

// OtherInstances 非 Linux 平台不做进程枚举（返回 0）；调用方仍会做游戏
// 进程守卫，主程序是否退出由用户保证（文档写明）。
func OtherInstances(string) (int, error) { return 0, nil }
