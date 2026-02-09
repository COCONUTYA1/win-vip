package cfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// Config 是程序的配置文件结构（用 JSON，避免引入额外依赖）。
// 你可以理解成“一张表”，告诉程序：VIP 是啥、网卡叫啥、对面是谁、多久发一次心跳。
type Config struct {
	// NodeName 是本机的名字，只用于日志显示，方便你分辨哪台机器在说话。
	NodeName string `json:"node_name"`

	// InterfaceName 是网卡名字（Windows 里常见是 "Ethernet" / "以太网" / "WLAN"）。
	InterfaceName string `json:"interface_name"`

	// VIPIPv4 是你想漂移的虚拟 IP（同一时刻只应该在一台机器上生效）。
	VIPIPv4 string `json:"vip_ipv4"`

	// VIPNetmaskIPv4 是 VIP 的子网掩码，比如 255.255.255.0。
	VIPNetmaskIPv4 string `json:"vip_netmask_ipv4"`

	// ListenAddr 是本机监听心跳的地址，比如 "0.0.0.0:9999"。
	ListenAddr string `json:"listen_addr"`

	// Peers 是对端节点的地址列表（一般填两台机器的真实 IP + 端口）。
	Peers []string `json:"peers"`

	// Priority 是优先级，数字越大越容易当主机（MASTER）。
	Priority int `json:"priority"`

	// AdvertIntervalMs 是心跳间隔（毫秒）。
	AdvertIntervalMs int `json:"advert_interval_ms"`

	// MasterDownIntervalMs 是判断主机“挂了”的超时（毫秒）。
	// 经验值：大约 3~5 个心跳周期。
	MasterDownIntervalMs int `json:"master_down_interval_ms"`

	// Preempt 表示：如果我优先级更高，是否允许我把对方挤下去自己当主机。
	Preempt bool `json:"preempt"`

	// AuthKey 是一个共享密钥（两台机器必须一致），用于防止陌生机器伪造心跳。
	AuthKey string `json:"auth_key"`

	// ArpRefresh 表示切换为 MASTER 后是否尝试刷新 ARP 缓存（减少“切换后连不上的时间”）。
	ArpRefresh bool `json:"arp_refresh"`

	// DryRun 表示演练模式：不真的加/删 VIP，只打印日志。
	DryRun bool `json:"dry_run"`

	// TrackProcesses 是你想“守护”的进程名列表（Windows 下通常是 xxx.exe）。
	// 作用：如果这些进程没有在运行，就自动降低 priority，让另一台更容易接管 VIP。
	// 例子：["nginx.exe","myapp.exe"]。
	TrackProcesses []string `json:"track_processes"`

	// ProcessCheckIntervalMs 是检测进程是否存活的间隔（毫秒）。
	ProcessCheckIntervalMs int `json:"process_check_interval_ms"`

	// PriorityPenaltyOnProcessDown 表示：当进程不存活时，priority 要扣多少分。
	// 例如 base priority=120，penalty=80，则有效 priority=40。
	PriorityPenaltyOnProcessDown int `json:"priority_penalty_on_process_down"`
}

// LoadFromFile 从文件读取配置。
func LoadFromFile(path string) (Config, error) {
	// 读取配置文件内容
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("读取配置文件失败: %w", err)
	}

	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("解析 JSON 配置失败: %w", err)
	}

	// 自动填一些默认值，尽量让配置“少填也能跑”
	if c.NodeName == "" {
		c.NodeName = "node"
	}
	if c.ListenAddr == "" {
		c.ListenAddr = "0.0.0.0:9999"
	}
	if c.Priority <= 0 {
		c.Priority = 100
	}
	if c.AdvertIntervalMs <= 0 {
		c.AdvertIntervalMs = 1000
	}
	if c.MasterDownIntervalMs <= 0 {
		// 默认用 3.5 个周期，稍微给网络抖动留点余地
		c.MasterDownIntervalMs = int(float64(c.AdvertIntervalMs) * 3.5)
	}
	if c.ProcessCheckIntervalMs <= 0 {
		c.ProcessCheckIntervalMs = 1000
	}
	if c.PriorityPenaltyOnProcessDown < 0 {
		return Config{}, errors.New("priority_penalty_on_process_down 不能是负数")
	}

	// 基本校验：缺关键字段就直接报错，避免你“跑起来但没效果”
	if c.InterfaceName == "" {
		return Config{}, errors.New("interface_name 不能为空（请填网卡名字）")
	}
	if c.VIPIPv4 == "" {
		return Config{}, errors.New("vip_ipv4 不能为空（请填你要漂移的 VIP）")
	}
	if c.VIPNetmaskIPv4 == "" {
		return Config{}, errors.New("vip_netmask_ipv4 不能为空（请填 VIP 的子网掩码）")
	}
	if len(c.Peers) == 0 {
		return Config{}, errors.New("peers 不能为空（请至少填对端一台机器的地址）")
	}
	if c.AuthKey == "" {
		return Config{}, errors.New("auth_key 不能为空（两台机器要填一样的密钥）")
	}

	return c, nil
}

// AdvertInterval 返回心跳间隔（time.Duration 版本）。
func (c Config) AdvertInterval() time.Duration {
	return time.Duration(c.AdvertIntervalMs) * time.Millisecond
}

// MasterDownInterval 返回主机超时（time.Duration 版本）。
func (c Config) MasterDownInterval() time.Duration {
	return time.Duration(c.MasterDownIntervalMs) * time.Millisecond
}

// ProcessCheckInterval 返回进程检测间隔（time.Duration 版本）。
func (c Config) ProcessCheckInterval() time.Duration {
	return time.Duration(c.ProcessCheckIntervalMs) * time.Millisecond
}

