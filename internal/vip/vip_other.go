//go:build !windows
// +build !windows

package vip

import "errors"

// Manager 是非 Windows 系统的占位实现。
// 说明：你现在的需求是“支持 Windows”，所以这里直接返回不支持即可，避免误用。
type Manager struct{}

func NewWindows(interfaceName, vipIPv4, netmaskIPv4 string, arpRefresh, dryRun bool) (*Manager, error) {
	return nil, errors.New("当前系统不是 Windows：不支持通过 netsh 管理 VIP")
}

func (m *Manager) EnsureAdded() (bool, string, error) {
	return false, "", errors.New("当前系统不是 Windows：不支持添加 VIP")
}

func (m *Manager) EnsureRemoved() (bool, string, error) {
	return false, "", errors.New("当前系统不是 Windows：不支持删除 VIP")
}

