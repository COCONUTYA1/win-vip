//go:build windows
// +build windows

package vip

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"net"
	"os/exec"
	"strings"
	"time"
)

// Manager 负责在 Windows 上添加/删除 VIP。
// 说明：这一步需要管理员权限；否则 netsh 会失败。
type Manager struct {
	ifName     string
	vip        string
	netmask    string
	prefixLen  int
	arpRefresh bool
	dryRun     bool

	// runTimeout 是每次调用系统命令的超时时间，防止卡死。
	runTimeout time.Duration
}

// NewWindows 创建一个 Windows VIP 管理器。
func NewWindows(interfaceName, vipIPv4, netmaskIPv4 string, arpRefresh, dryRun bool) (*Manager, error) {
	if interfaceName == "" {
		return nil, errors.New("interfaceName 不能为空")
	}
	if vipIPv4 == "" {
		return nil, errors.New("vipIPv4 不能为空")
	}
	if netmaskIPv4 == "" {
		return nil, errors.New("netmaskIPv4 不能为空")
	}

	// 把类似 255.255.255.0 转成 24 这样的前缀长度（PowerShell 需要这个参数）
	prefix, err := netmaskToPrefixLen(netmaskIPv4)
	if err != nil {
		return nil, err
	}
	return &Manager{
		ifName:     interfaceName,
		vip:        vipIPv4,
		netmask:    netmaskIPv4,
		prefixLen:  prefix,
		arpRefresh: arpRefresh,
		dryRun:     dryRun,
		runTimeout: 8 * time.Second,
	}, nil
}

// EnsureAdded 确保 VIP 在网卡上存在。
func (m *Manager) EnsureAdded() (changed bool, stdout string, err error) {
	// 先检查网卡名是否存在，避免 netsh/PowerShell 报一堆看不懂的信息
	if err := m.ensureInterfaceExists(); err != nil {
		return false, "", err
	}

	// 如果已经有 VIP，就不重复添加
	has, out, err := m.hasVIP()
	if err != nil {
		return false, out, err
	}
	if has {
		return false, out, nil
	}

	if m.dryRun {
		return true, out + "\n[dry_run] would add VIP", nil
	}

	// 方法 1：PowerShell 的 NetTCPIP（Win10/11 通常都支持）
	// 用 InterfaceIndex（数字）而不是 InterfaceAlias（名字），兼容性更强。
	psOut, psErr := m.runPowerShell(fmt.Sprintf(
		`$ad = Get-NetAdapter -Name %s -ErrorAction Stop; `+
			`$idx = $ad.ifIndex; `+
			`$x = Get-NetIPAddress -InterfaceIndex $idx -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object { $_.IPAddress -eq %s }; `+
			`if (-not $x) { `+
			`  New-NetIPAddress -InterfaceIndex $idx -IPAddress %s -PrefixLength %d -AddressFamily IPv4 -ErrorAction Stop | Out-Null; `+
			`  "OK" `+
			`} else { `+
			`  "EXISTS" `+
			`}`,
		psQuote(m.ifName),
		psQuote(m.vip),
		psQuote(m.vip),
		m.prefixLen,
	))
	if psErr == nil {
		// OK / EXISTS 都算成功
		if m.arpRefresh {
			_, _ = m.refreshARP()
		}
		return true, psOut, nil
	}

	// 方法 2：netsh（Win10 上有时比 PowerShell 更靠谱）
	// 注意：优先用 ipv4 上下文 + address=... 的写法（比 addr=... 更兼容）
	nsOut, nsErr := m.netshIPv4Add()
	if nsErr == nil {
		if m.arpRefresh {
			_, _ = m.refreshARP()
		}
		return true, psOut + "\n---fallback(netsh-ipv4)---\n" + nsOut, nil
	}

	// 方法 3：老写法 netsh interface ip add address（最后兜底）
	ns2Out, ns2Err := m.run("netsh",
		"interface", "ip", "add", "address",
		fmt.Sprintf("name=%s", m.quoteIfNeeded(m.ifName)),
		fmt.Sprintf("addr=%s", m.vip),
		fmt.Sprintf("mask=%s", m.netmask),
	)
	if ns2Err == nil {
		if m.arpRefresh {
			_, _ = m.refreshARP()
		}
		return true, psOut + "\n---fallback(netsh-ipv4)---\n" + nsOut + "\n---fallback(netsh-ip-legacy)---\n" + ns2Out, nil
	}

	diag, _ := m.diagnose()
	return false, psOut + "\n---fallback(netsh-ipv4)---\n" + nsOut + "\n---fallback(netsh-ip-legacy)---\n" + ns2Out + "\n---diagnose---\n" + diag,
		fmt.Errorf("添加 VIP 失败（PowerShell 与 netsh 都失败）: ps=%v; netsh-ipv4=%v; netsh-legacy=%v", psErr, nsErr, ns2Err)
}

// EnsureRemoved 确保 VIP 从网卡上移除。
func (m *Manager) EnsureRemoved() (changed bool, stdout string, err error) {
	if err := m.ensureInterfaceExists(); err != nil {
		return false, "", err
	}

	// 如果本来就没有，就不做
	has, out, err := m.hasVIP()
	if err != nil {
		return false, out, err
	}
	if !has {
		return false, out, nil
	}

	if m.dryRun {
		return true, out + "\n[dry_run] would remove VIP", nil
	}

	// Remove-NetIPAddress 没有时会报错，所以这里先 Get 再 Remove
	psOut, psErr := m.runPowerShell(fmt.Sprintf(
		`$ad = Get-NetAdapter -Name %s -ErrorAction Stop; `+
			`$idx = $ad.ifIndex; `+
			`$x = Get-NetIPAddress -InterfaceIndex $idx -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object { $_.IPAddress -eq %s }; `+
			`if ($x) { `+
			`  $x | Remove-NetIPAddress -Confirm:$false -ErrorAction Stop | Out-Null; `+
			`  "OK" `+
			`} else { `+
			`  "NOOP" `+
			`}`,
		psQuote(m.ifName),
		psQuote(m.vip),
	))
	if psErr == nil {
		return true, psOut, nil
	}

	// 回退 netsh ipv4
	nsOut, nsErr := m.netshIPv4Delete()
	if nsErr == nil {
		return true, psOut + "\n---fallback(netsh-ipv4)---\n" + nsOut, nil
	}

	// 最后回退老写法
	ns2Out, ns2Err := m.run("netsh",
		"interface", "ip", "delete", "address",
		fmt.Sprintf("name=%s", m.quoteIfNeeded(m.ifName)),
		fmt.Sprintf("addr=%s", m.vip),
	)
	if ns2Err == nil {
		return true, psOut + "\n---fallback(netsh-ipv4)---\n" + nsOut + "\n---fallback(netsh-ip-legacy)---\n" + ns2Out, nil
	}

	diag, _ := m.diagnose()
	return false, psOut + "\n---fallback(netsh-ipv4)---\n" + nsOut + "\n---fallback(netsh-ip-legacy)---\n" + ns2Out + "\n---diagnose---\n" + diag,
		fmt.Errorf("删除 VIP 失败（PowerShell 与 netsh 都失败）: ps=%v; netsh-ipv4=%v; netsh-legacy=%v", psErr, nsErr, ns2Err)
}

// hasVIP 判断 VIP 是否已经存在。
func (m *Manager) hasVIP() (bool, string, error) {
	out, err := m.runPowerShell(fmt.Sprintf(
		`$ad = Get-NetAdapter -Name %s -ErrorAction Stop; `+
			`$idx = $ad.ifIndex; `+
			`$x = Get-NetIPAddress -InterfaceIndex $idx -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object { $_.IPAddress -eq %s }; `+
			`if ($x) { "YES" } else { "NO" }`,
		psQuote(m.ifName),
		psQuote(m.vip),
	))
	if err != nil {
		// 回退 netsh：简单包含判断
		fallbackOut, fbErr := m.netshIPv4ShowAddresses()
		if fbErr != nil {
			legacyOut, legacyErr := m.run("netsh",
				"interface", "ip", "show", "addresses",
				fmt.Sprintf("name=%s", m.quoteIfNeeded(m.ifName)),
			)
			if legacyErr != nil {
				return false, out + "\n---fallback(netsh-ipv4)---\n" + fallbackOut + "\n---fallback(netsh-legacy)---\n" + legacyOut, err
			}
			return strings.Contains(legacyOut, m.vip), out + "\n---fallback(netsh-ipv4)---\n" + fallbackOut + "\n---fallback(netsh-legacy)---\n" + legacyOut, nil
		}
		return strings.Contains(fallbackOut, m.vip), out + "\n---fallback(netsh-ipv4)---\n" + fallbackOut, nil
	}
	return strings.Contains(out, "YES"), out, nil
}

// refreshARP 刷新本机 ARP 缓存（尽量降低切换后访问抖动）。
func (m *Manager) refreshARP() (string, error) {
	// 优先用 NetTCPIP 的清邻居缓存命令；失败再回退 arp/netsh
	out, err := m.runPowerShell(fmt.Sprintf(
		`Clear-NetNeighborCache -InterfaceAlias %s -ErrorAction SilentlyContinue | Out-Null; "OK"`,
		psQuote(m.ifName),
	))
	if err == nil {
		return out, nil
	}

	// 回退方案 1：arp -d *
	fb1, fbErr1 := m.run("arp", "-d", "*")
	if fbErr1 == nil {
		return out + "\n---fallback(arp)---\n" + fb1, nil
	}

	// 回退方案 2：netsh delete arpcache
	fb2, fbErr2 := m.run("netsh", "interface", "ip", "delete", "arpcache")
	if fbErr2 == nil {
		return out + "\n---fallback(netsh)---\n" + fb2, nil
	}
	return out + "\n---fallback(arp)---\n" + fb1 + "\n---fallback(netsh)---\n" + fb2, err
}

// run 执行一个系统命令，并返回合并后的输出（stdout+stderr）。
func (m *Manager) run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), m.runTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	err := cmd.Run()
	out := buf.String()
	if ctx.Err() != nil {
		return out, fmt.Errorf("命令超时: %s %s", name, strings.Join(args, " "))
	}
	if err != nil {
		// 把输出一起返回，方便你看“为什么失败”
		return out, fmt.Errorf("命令执行失败（%s %s）: %w", name, strings.Join(args, " "), err)
	}
	return out, nil
}

// runPowerShell 执行一段 PowerShell 脚本（单行命令），并返回输出。
func (m *Manager) runPowerShell(script string) (string, error) {
	// -NoProfile/-NonInteractive：更稳定；-ExecutionPolicy Bypass：避免策略拦截（仅对本次进程生效）
	// 说明：不要强制 OutputEncoding（不同 Win10/Win11/控制台宿主编码差异很大），
	// 强制 UTF-8 反而可能让用户在控制台看到乱码。我们只依赖 ASCII 的 "YES/NO/OK" 结果，不依赖中文输出解析。
	return m.run("powershell.exe",
		"-NoProfile",
		"-NonInteractive",
		"-NoLogo",
		"-ExecutionPolicy", "Bypass",
		"-Command", script,
	)
}

func (m *Manager) quoteIfNeeded(s string) string {
	// netsh 的参数格式很怪：name=xxx，如果包含空格需要用引号。
	if strings.ContainsAny(s, " \t") && !(strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"")) {
		return `"` + s + `"`
	}
	return s
}

// ensureInterfaceExists 确保 interface_name 在本机存在，否则返回“带可选列表”的错误信息。
func (m *Manager) ensureInterfaceExists() error {
	// 直接查：如果返回空，说明找不到
	out, err := m.runPowerShell(fmt.Sprintf(
		`$x = Get-NetAdapter -Name %s -ErrorAction SilentlyContinue; if ($x) { $x.Name }`,
		psQuote(m.ifName),
	))
	if err == nil && strings.TrimSpace(out) != "" {
		return nil
	}

	// 列出可用网卡名称（你可以直接复制其中一个填到 config.json 的 interface_name）
	listOut, _ := m.runPowerShell(`Get-NetAdapter | Select-Object -ExpandProperty Name`)
	listOut = strings.TrimSpace(listOut)
	if listOut == "" {
		return fmt.Errorf("找不到网卡: %s（并且无法列出网卡列表）。请确认你用管理员权限运行，并检查 interface_name 是否正确", m.ifName)
	}
	return fmt.Errorf("找不到网卡: %s。请把 config.json 的 interface_name 改成下面列表里的一个（完全照抄）:\n%s", m.ifName, listOut)
}

// psQuote 把字符串安全地包进 PowerShell 的单引号字符串里。
func psQuote(s string) string {
	// PowerShell 单引号字符串里，单引号需要写成两个单引号
	return `'` + strings.ReplaceAll(s, `'`, `''`) + `'`
}

// netmaskToPrefixLen 把 255.255.255.0 这样的掩码转成 24。
func netmaskToPrefixLen(mask string) (int, error) {
	ip := net.ParseIP(mask).To4()
	if ip == nil {
		return 0, fmt.Errorf("vip_netmask_ipv4 非法: %s", mask)
	}
	v := binary.BigEndian.Uint32(ip)
	ones := bits.OnesCount32(v)

	// 必须是连续的 1 + 连续的 0，才是合法子网掩码
	var want uint32
	if ones == 0 {
		want = 0
	} else {
		want = ^uint32(0) << (32 - ones)
	}
	if v != want {
		return 0, fmt.Errorf("vip_netmask_ipv4 不是合法的连续子网掩码: %s", mask)
	}
	return ones, nil
}

// netshIPv4Add 使用更兼容的 netsh ipv4 写法添加地址。
func (m *Manager) netshIPv4Add() (string, error) {
	// netsh interface ipv4 add address name="以太网 2" address=10.0.0.254 mask=255.255.255.0
	return m.run("netsh",
		"interface", "ipv4", "add", "address",
		fmt.Sprintf("name=%s", m.quoteIfNeeded(m.ifName)),
		fmt.Sprintf("address=%s", m.vip),
		fmt.Sprintf("mask=%s", m.netmask),
	)
}

func (m *Manager) netshIPv4Delete() (string, error) {
	// netsh interface ipv4 delete address name="以太网 2" address=10.0.0.254
	return m.run("netsh",
		"interface", "ipv4", "delete", "address",
		fmt.Sprintf("name=%s", m.quoteIfNeeded(m.ifName)),
		fmt.Sprintf("address=%s", m.vip),
	)
}

func (m *Manager) netshIPv4ShowAddresses() (string, error) {
	return m.run("netsh",
		"interface", "ipv4", "show", "addresses",
		fmt.Sprintf("name=%s", m.quoteIfNeeded(m.ifName)),
	)
}

// diagnose 收集一段“能直接看出问题”的信息，专门用于 Win10/Win11 差异排查。
func (m *Manager) diagnose() (string, error) {
	return m.runPowerShell(fmt.Sprintf(
		`"PSVersion=" + $PSVersionTable.PSVersion.ToString(); `+
			`"OS=" + (Get-CimInstance Win32_OperatingSystem | Select-Object -ExpandProperty Caption); `+
			`"InterfaceName=%s"; `+
			`Get-NetAdapter | Select-Object Name, ifIndex, Status, MacAddress | Format-Table -AutoSize | Out-String; `+
			`$ad = Get-NetAdapter -Name %s -ErrorAction SilentlyContinue; `+
			`if ($ad) { `+
			`  "ChosenIfIndex=" + $ad.ifIndex; `+
			`  Get-NetIPAddress -InterfaceIndex $ad.ifIndex -AddressFamily IPv4 | Select-Object IPAddress, PrefixLength, AddressState | Format-Table -AutoSize | Out-String `+
			`} else { `+
			`  "ChosenAdapterNotFound" `+
			`}`,
		psQuote(m.ifName),
		psQuote(m.ifName),
	))
}

