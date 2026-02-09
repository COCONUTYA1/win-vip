# Windows VIP 漂移（简化版 keepalived）

## 这是什么？

这是一个用 Go 写的“小班长交接”程序，目标是在 **Windows** 上实现类似 keepalived 的 **VIP 漂移**：

- 两台机器互相发“我还活着”的小消息（心跳）
- **优先级更高**的那台当 **MASTER（主机）**，把 VIP 挂到网卡上
- MASTER 挂了/断网了，另一台超时后当 MASTER，接管 VIP

> 你可以把 VIP 理解成“班级对外的公共电话号码”。谁当班长，谁就负责接电话。

## 你需要准备什么？

- 两台在同一局域网的 Windows 机器（或两台 Windows 虚拟机）
- 两台机器都能互相 ping 通
- 你要漂移的 VIP（比如 `192.168.10.250`）必须和两台机器在同一网段
- **管理员权限运行**（因为要修改网卡 IP）

## 快速开始（两台机器都要做）

### 1）编译

在项目目录里运行：

```bash
go build -o win-vip.exe .
```

### 2）准备配置文件

复制一份配置：

- 把 `config.example.json` 复制成 `config.json`
- 两台机器的 `auth_key` 必须一样
- 两台机器的 `priority` 建议不一样（高的那台更容易当 MASTER）

机器 A 示例（优先级更高）：

```json
{
  "node_name": "node-a",
  "interface_name": "Ethernet",
  "vip_ipv4": "192.168.10.250",
  "vip_netmask_ipv4": "255.255.255.0",
  "listen_addr": "0.0.0.0:9999",
  "peers": ["192.168.10.12:9999"],
  "priority": 120,
  "advert_interval_ms": 1000,
  "master_down_interval_ms": 3500,
  "preempt": true,
  "auth_key": "change-me-please",
  "arp_refresh": true,
  "dry_run": false
}
```

机器 B 示例（优先级更低）：

把 `node_name` 改成 `node-b`，把 `peers` 改成指向 A：

- `peers`: `["192.168.10.11:9999"]`
- `priority`: `100`

### 3）运行（管理员权限）

用“管理员身份”打开 PowerShell 或 CMD，然后运行：

```bash
.\win-vip.exe -config .\config.json
```

### 4）验证效果

- 正常情况下：优先级高的机器日志会出现 `BACKUP -> MASTER`，并尝试添加 VIP
- 你可以在 MASTER 上执行：
  - `ipconfig` 看网卡是否多了一个 IP（VIP）
- 关掉 MASTER（或断网）：
  - 备用机会在几秒内接管 VIP

## 参数说明（像说明书一样）

- **node_name**：本机名字，只用于日志显示
- **interface_name**：网卡名字（建议用 PowerShell 执行 `Get-NetAdapter` 看到的 `Name`，必须完全一致）
- **vip_ipv4**：要漂移的 VIP
- **vip_netmask_ipv4**：VIP 的子网掩码
- **listen_addr**：本机监听心跳的 UDP 地址
- **peers**：对端机器地址列表（真实 IP + 端口）
- **priority**：优先级，越大越容易当 MASTER
- **advert_interval_ms**：心跳间隔（毫秒）
- **master_down_interval_ms**：多久没收到对方心跳就认为对方“掉线”
- **preempt**：
  - `true`：我优先级更高就会“抢班长”
  - `false`：只要当前班长还活着，我就不抢（更稳定）
- **auth_key**：两台机器必须一致的“暗号”，防止别人伪造心跳
- **arp_refresh**：切换为 MASTER 后尝试刷新 ARP，减少切换抖动
- **dry_run**：
  - `true`：演练模式，只打日志不真的改网卡
  - `false`：真的加/删 VIP
- **track_processes**：要“守护”的进程名列表（Windows 下通常是 `xxx.exe`）。如果列表里的进程**一个都没在运行**，就会触发“自动降权”
- **process_check_interval_ms**：多久检查一次进程是否存活（毫秒）
- **priority_penalty_on_process_down**：进程不存活时，要从 priority 里扣多少分（扣完最低为 1）

## 已知限制（先说清楚，避免踩坑）

- 这是“简化版 VRRP”，不是完全兼容 keepalived 的 VRRP 协议。
- 如果两台机器之间网络完全不通（互相收不到心跳），两边都可能认为自己该当 MASTER（分裂脑）。
  - 解决办法通常需要第三方仲裁/更多节点/更复杂策略，这里先不做。

## 下次你想加功能，我建议这样做

- **做成 Windows 服务**：开机自启、自动重启
- **支持 3 台或更多节点**：降低分裂脑概率
- **更严格的选主规则**：比如增加“虚拟路由器 ID（VRID）”、更完整的优先级比较与缓存
- **更强的健康检查**：除了“进程是否存在”，还可以检测端口、HTTP 健康接口等

