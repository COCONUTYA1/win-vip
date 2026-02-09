package core

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"win-vip/internal/cfg"
	"win-vip/internal/hb"
	"win-vip/internal/logx"
	"win-vip/internal/proc"
	"win-vip/internal/vip"
)

// Engine 是程序的“发动机”：
// - 定时向对端发心跳
// - 接收对端心跳
// - 根据规则决定谁当 MASTER（持有 VIP）
// - 状态切换时调用 VIP 管理器
type Engine struct {
	c  cfg.Config
	lg *logx.Logger

	pc net.PacketConn

	vipMgr *vip.Manager

	mu sync.Mutex
	// lastSeen 记录每个节点最近一次出现的时间（用 nodeName 当 key）。
	lastSeen map[string]time.Time
	// lastPriority 记录每个节点最近一次上报的 priority（用 nodeName 当 key）。
	// 目的：选主时能比较所有节点的优先级，而不是只认 MASTER 的优先级。
	lastPriority map[string]uint16
	// lastMasterSeen 记录最近一次看到的“对端 MASTER”的信息，用于 non-preempt 模式。
	lastMasterSeen *masterRecord

	// state 是我当前状态。
	state hb.State

	// effectivePriority 是“当前实际参与竞选的 priority”。
	// 场景：如果你配置了 track_processes，当进程不存活时就会降低这个值。
	effectivePriority uint16

	// procDown 表示 track_processes 是否“当前不满足”（即：一个都没活着）
	procDown bool
}

type masterRecord struct {
	nodeName string
	priority uint16
	seenAt   time.Time
}

// New 创建一个 Engine。
func New(c cfg.Config, lg *logx.Logger) (*Engine, error) {
	// 准备 UDP 监听（同时用于接收与发送）
	pc, err := net.ListenPacket("udp", c.ListenAddr)
	if err != nil {
		return nil, fmt.Errorf("监听 UDP 失败（%s）: %w", c.ListenAddr, err)
	}

	// 准备 VIP 管理器（Windows 上会走 netsh）
	vipMgr, err := vip.NewWindows(c.InterfaceName, c.VIPIPv4, c.VIPNetmaskIPv4, c.ArpRefresh, c.DryRun)
	if err != nil {
		_ = pc.Close()
		return nil, err
	}

	basePrio := clampPriority(c.Priority)
	return &Engine{
		c:      c,
		lg:     lg,
		pc:     pc,
		vipMgr: vipMgr,
		lastSeen: map[string]time.Time{
			// 先把自己放进去：自己肯定“活着”
			c.NodeName: time.Now(),
		},
		lastPriority: map[string]uint16{
			c.NodeName: basePrio,
		},
		state: hb.StateBackup,
		effectivePriority: basePrio,
	}, nil
}

// Run 启动引擎，直到收到退出信号或 ctx 结束。
func (e *Engine) Run(ctx context.Context) error {
	// 退出时一定要清理 VIP，避免“程序退出但 VIP 还挂着”
	defer func() {
		if e.state == hb.StateMaster {
			_, _, _ = e.vipMgr.EnsureRemoved()
		}
		_ = e.pc.Close()
	}()

	// 启动时先确保自己不是“意外带着 VIP”，避免两台机器同时带 VIP
	if _, out, err := e.vipMgr.EnsureRemoved(); err != nil {
		e.lg.Warn("启动时尝试移除 VIP 失败（可能需要管理员权限）: %v | 输出: %s", err, trimOut(out))
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// 捕获 Ctrl+C / 关闭窗口等信号
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-ctx.Done():
			return
		case s := <-sigCh:
			e.lg.Warn("收到退出信号: %v，准备退出", s)
			cancel()
		}
	}()

	// 启动接收循环
	// 注意：这里协程数会随着配置变化，因此 channel 给大一点，避免极端情况下阻塞
	errCh := make(chan error, 4)
	go func() { errCh <- e.recvLoop(ctx) }()
	go func() { errCh <- e.sendLoop(ctx) }()
	// 如果配置了进程守护，先同步计算一次有效 priority（避免一开始发错 priority）
	if len(e.c.TrackProcesses) > 0 {
		e.lg.Info("进程守护已开启: track_processes=%v, check_interval_ms=%d, penalty=%d",
			e.c.TrackProcesses, e.c.ProcessCheckIntervalMs, e.c.PriorityPenaltyOnProcessDown)
		e.updateEffectivePriority()
	}

	go func() { errCh <- e.electionLoop(ctx) }()
	if len(e.c.TrackProcesses) > 0 {
		go func() { errCh <- e.processWatchLoop(ctx) }()
	}

	// 等待任何一个协程报错或退出
	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		if err == nil || errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}
}

// recvLoop 一直接收心跳并更新 lastSeen。
func (e *Engine) recvLoop(ctx context.Context) error {
	buf := make([]byte, 2048)
	for {
		_ = e.pc.SetReadDeadline(time.Now().Add(800 * time.Millisecond))
		n, addr, err := e.pc.ReadFrom(buf)
		if err != nil {
			// 超时属于正常情况：用来让我们定期检查 ctx 是否结束
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				select {
				case <-ctx.Done():
					return ctx.Err()
				default:
					continue
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			return fmt.Errorf("UDP 接收失败: %w", err)
		}

		p, err := hb.Decode(buf[:n], e.c.AuthKey)
		if err != nil {
			// 收到不合法数据：忽略即可
			e.lg.Warn("收到无效心跳（来自 %s）: %v", addr.String(), err)
			continue
		}
		if p.NodeName == e.c.NodeName {
			// 可能是环回/误配置导致自己发给自己：忽略
			continue
		}

		now := time.Now()
		e.mu.Lock()
		e.lastSeen[p.NodeName] = now
		e.lastPriority[p.NodeName] = p.Priority
		if p.State == hb.StateMaster {
			e.lastMasterSeen = &masterRecord{
				nodeName: p.NodeName,
				priority: p.Priority,
				seenAt:   now,
			}
		}
		e.mu.Unlock()
	}
}

// sendLoop 定时向 peers 发心跳。
func (e *Engine) sendLoop(ctx context.Context) error {
	ticker := time.NewTicker(e.c.AdvertInterval())
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			nonce := randomU64()

			e.mu.Lock()
			state := e.state
			e.lastSeen[e.c.NodeName] = time.Now()
			e.lastPriority[e.c.NodeName] = e.effectivePriority
			myPrio := e.effectivePriority
			e.mu.Unlock()

			p := hb.Packet{
				NodeName: e.c.NodeName,
				Priority: myPrio,
				State:    state,
				UnixMs:   time.Now().UnixMilli(),
				Nonce:    nonce,
			}
			b, err := hb.Encode(p, e.c.AuthKey)
			if err != nil {
				return err
			}

			for _, peer := range e.c.Peers {
				ra, err := net.ResolveUDPAddr("udp", peer)
				if err != nil {
					e.lg.Warn("解析 peer 地址失败（%s）: %v", peer, err)
					continue
				}
				_, err = e.pc.WriteTo(b, ra)
				if err != nil {
					e.lg.Warn("发送心跳失败（到 %s）: %v", peer, err)
					continue
				}
			}
		}
	}
}

// electionLoop 周期性判断：我应该是 MASTER 还是 BACKUP。
func (e *Engine) electionLoop(ctx context.Context) error {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			want := e.decideState()
			e.applyState(want)
		}
	}
}

// processWatchLoop 定期检查“守护进程”是否存活，并动态调整 effectivePriority。
func (e *Engine) processWatchLoop(ctx context.Context) error {
	ticker := time.NewTicker(e.c.ProcessCheckInterval())
	defer ticker.Stop()

	// 启动时先跑一次，避免等一个周期
	e.updateEffectivePriority()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			e.updateEffectivePriority()
		}
	}
}

// updateEffectivePriority 会根据 track_processes 存活情况更新有效 priority。
// 规则：如果 track_processes 里“一个都没活着”，就把 priority 扣掉 penalty。
func (e *Engine) updateEffectivePriority() {
	alive, _, err := proc.AnyRunning(e.c.TrackProcesses)
	if err != nil {
		e.lg.Warn("检测守护进程失败（将暂时保持当前 priority）: %v", err)
		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	base := clampPriority(e.c.Priority)
	wantDown := !alive

	var next uint16
	if wantDown {
		pen := e.c.PriorityPenaltyOnProcessDown
		if pen <= 0 {
			// 用户开了守护进程但 penalty=0，这种情况“不会降权”，直接提示清楚
			next = base
		} else {
		ep := int(base) - pen
		if ep < 1 {
			ep = 1
		}
		next = uint16(ep)
		}
	} else {
		next = base
	}

	// 只在变化时记录，避免刷屏
	changed := next != e.effectivePriority
	prevProcDown := e.procDown

	e.effectivePriority = next
	e.lastPriority[e.c.NodeName] = next
	e.procDown = wantDown

	if changed || prevProcDown != wantDown {
		if wantDown {
			if e.c.PriorityPenaltyOnProcessDown <= 0 {
				e.lg.Warn("守护进程未检测到运行，但 penalty=0，因此 priority 不会降低（base=%d）。请在配置里设置 priority_penalty_on_process_down",
					base)
				return
			}
			e.lg.Warn("守护进程未检测到运行，priority 已降低: base=%d -> effective=%d（track_processes=%v）",
				base, e.effectivePriority, e.c.TrackProcesses)
		} else {
			e.lg.Info("守护进程恢复运行，priority 已恢复: effective=%d -> base=%d（track_processes=%v）",
				e.effectivePriority, base, e.c.TrackProcesses)
		}
	}
}

// decideState 根据 lastSeen 和规则，决定我应该处于哪个状态。
func (e *Engine) decideState() hb.State {
	now := time.Now()
	down := e.c.MasterDownInterval()

	e.mu.Lock()
	defer e.mu.Unlock()

	// non-preempt 模式：只要当前看到的 MASTER 还活着，我就不要去抢（即便我优先级更高）
	if !e.c.Preempt && e.lastMasterSeen != nil {
		if now.Sub(e.lastMasterSeen.seenAt) <= down {
			if e.lastMasterSeen.nodeName == e.c.NodeName {
				return hb.StateMaster
			}
			return hb.StateBackup
		}
	}

	// 选出“活着的节点里”，优先级最高的那个
	bestName := e.c.NodeName
	bestPrio := e.effectivePriority
	for name, seenAt := range e.lastSeen {
		if now.Sub(seenAt) > down {
			continue
		}
		// 比大小规则：优先级大者胜；优先级相同用名字做稳定排序（字典序更大者胜）
		// 说明：这是一个“简单但稳定”的平局规则，保证两边算出来一致。
		pr := e.lastPriority[name]

		if pr > bestPrio || (pr == bestPrio && name > bestName) {
			bestPrio = pr
			bestName = name
		}
	}

	if bestName == e.c.NodeName {
		return hb.StateMaster
	}
	return hb.StateBackup
}

// applyState 把状态切换落地（并执行 VIP 加/删）。
func (e *Engine) applyState(want hb.State) {
	e.mu.Lock()
	cur := e.state
	if cur == want {
		e.mu.Unlock()
		return
	}
	e.state = want
	e.mu.Unlock()

	if want == hb.StateMaster {
		e.lg.Warn("状态切换: BACKUP -> MASTER，准备持有 VIP %s", e.c.VIPIPv4)
		changed, out, err := e.vipMgr.EnsureAdded()
		if err != nil {
			e.lg.Error("添加 VIP 失败: %v | 输出: %s", err, trimOut(out))
			return
		}
		if changed {
			e.lg.Info("VIP 已添加成功")
		} else {
			e.lg.Info("VIP 已存在，无需重复添加")
		}
		return
	}

	e.lg.Warn("状态切换: MASTER -> BACKUP，准备释放 VIP %s", e.c.VIPIPv4)
	changed, out, err := e.vipMgr.EnsureRemoved()
	if err != nil {
		e.lg.Error("删除 VIP 失败: %v | 输出: %s", err, trimOut(out))
		return
	}
	if changed {
		e.lg.Info("VIP 已删除成功")
	} else {
		e.lg.Info("VIP 不存在，无需删除")
	}
}

func randomU64() uint64 {
	var b [8]byte
	_, err := rand.Read(b[:])
	if err != nil {
		// 极端情况：随机数失败就用时间凑一个
		return uint64(time.Now().UnixNano())
	}
	return binary.BigEndian.Uint64(b[:])
}

func trimOut(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " | ")
	s = strings.ReplaceAll(s, "\n", " | ")
	s = strings.ReplaceAll(s, "\r", " | ")
	if len(s) > 300 {
		return s[:300] + "...(truncated)"
	}
	return s
}

func clampPriority(p int) uint16 {
	// priority 过小会导致“大家都一样”，过大也没意义；这里做一个安全夹逼。
	if p < 1 {
		return 1
	}
	if p > 65535 {
		return 65535
	}
	return uint16(p)
}

