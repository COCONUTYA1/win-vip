//go:build !windows
// +build !windows

package proc

import "errors"

// AnyRunning 是非 Windows 的占位实现。
func AnyRunning(names []string) (bool, string, error) {
	return false, "", errors.New("当前系统不是 Windows：不支持进程检测")
}

