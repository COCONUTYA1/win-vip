package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"

	"win-vip/internal/cfg"
	"win-vip/internal/core"
	"win-vip/internal/logx"
)

// 这是一个“简化版 keepalived / VRRP”的 VIP 漂移程序（优先支持 Windows）。
// 你可以把它理解成：
// - 两台机器互相“报平安”（心跳）
// - 谁更适合当班长（优先级高）谁就拿着 VIP
// - 班长掉线了，副班长接管 VIP
func main() {
	var configPath string
	flag.StringVar(&configPath, "config", "config.json", "配置文件路径（JSON）")
	flag.Parse()

	// 版本号：用来确认你运行的是不是“最新编译的那个 exe”
	const version = "0.3.0"

	// 当前版本只做 Windows 友好支持：非 Windows 会直接报错更清楚
	if runtime.GOOS != "windows" {
		fmt.Fprintf(os.Stderr, "当前系统是 %s：本程序目前仅支持 Windows（因为 VIP 操作走 netsh）\n", runtime.GOOS)
		os.Exit(2)
	}

	c, err := cfg.LoadFromFile(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取配置失败: %v\n", err)
		os.Exit(2)
	}

	lg := logx.New(c.NodeName)
	lg.Info("启动成功 v%s，监听 %s，VIP=%s，网卡=%s，priority=%d，dry_run=%v（提示：建议用“管理员权限”运行）",
		version, c.ListenAddr, c.VIPIPv4, c.InterfaceName, c.Priority, c.DryRun)

	eng, err := core.New(c, lg)
	if err != nil {
		lg.Error("初始化失败: %v", err)
		os.Exit(2)
	}

	// 一直运行，直到 Ctrl+C 或窗口被关闭
	if err := eng.Run(context.Background()); err != nil {
		lg.Error("运行结束（带错误）: %v", err)
		os.Exit(1)
	}
	lg.Info("运行结束")
}
