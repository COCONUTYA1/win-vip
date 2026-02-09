package hb

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

// 这里实现一个“非常轻量”的心跳包协议。
// 目标：足够简单、跨平台、容易调试（不追求 keepalived 的完整 VRRP 协议细节）。

const (
	// Magic 用来快速判断“这是不是我们的包”，避免误解析其它 UDP 数据。
	Magic uint32 = 0x56525250 // 'VRRP'

	// Version 是协议版本，方便以后升级。
	Version uint8 = 1
)

// State 表示节点当前认为自己是什么身份。
type State uint8

const (
	// StateBackup 表示备用机（没有持有 VIP）。
	StateBackup State = 1
	// StateMaster 表示主机（持有 VIP）。
	StateMaster State = 2
)

// Packet 是一个心跳包的字段集合。
type Packet struct {
	NodeName string
	Priority uint16
	State    State
	UnixMs   int64
	Nonce    uint64
}

// Encode 把心跳包编码为二进制，并带上签名。
func Encode(p Packet, authKey string) ([]byte, error) {
	if authKey == "" {
		return nil, errors.New("authKey 不能为空")
	}
	if len(p.NodeName) == 0 || len(p.NodeName) > 255 {
		return nil, errors.New("nodeName 长度必须在 1~255 之间")
	}

	// 数据格式（大端）：
	// magic(4) version(1) nameLen(1) name(n) priority(2) state(1) unixMs(8) nonce(8) hmac(32)
	nameLen := uint8(len(p.NodeName))
	baseLen := 4 + 1 + 1 + int(nameLen) + 2 + 1 + 8 + 8
	out := make([]byte, baseLen+32)

	binary.BigEndian.PutUint32(out[0:4], Magic)
	out[4] = Version
	out[5] = nameLen
	copy(out[6:6+nameLen], []byte(p.NodeName))

	off := 6 + int(nameLen)
	binary.BigEndian.PutUint16(out[off:off+2], p.Priority)
	off += 2
	out[off] = byte(p.State)
	off++
	binary.BigEndian.PutUint64(out[off:off+8], uint64(p.UnixMs))
	off += 8
	binary.BigEndian.PutUint64(out[off:off+8], p.Nonce)
	off += 8

	// 计算 HMAC（对前面的所有字段签名）
	mac := hmac.New(sha256.New, []byte(authKey))
	_, _ = mac.Write(out[:off])
	sum := mac.Sum(nil)
	copy(out[off:off+32], sum)

	return out, nil
}

// Decode 校验并解析心跳包。
func Decode(b []byte, authKey string) (Packet, error) {
	if len(b) < 4+1+1+2+1+8+8+32 {
		return Packet{}, errors.New("包太短")
	}
	if binary.BigEndian.Uint32(b[0:4]) != Magic {
		return Packet{}, errors.New("magic 不匹配")
	}
	if b[4] != Version {
		return Packet{}, fmt.Errorf("version 不支持: %d", b[4])
	}

	nameLen := int(b[5])
	minLen := 4 + 1 + 1 + nameLen + 2 + 1 + 8 + 8 + 32
	if len(b) < minLen {
		return Packet{}, errors.New("包长度不够（nameLen 不合理）")
	}
	if authKey == "" {
		return Packet{}, errors.New("authKey 不能为空")
	}

	// 先验证 HMAC，防止被伪造
	sigOff := 4 + 1 + 1 + nameLen + 2 + 1 + 8 + 8
	wantSig := b[sigOff : sigOff+32]
	mac := hmac.New(sha256.New, []byte(authKey))
	_, _ = mac.Write(b[:sigOff])
	gotSig := mac.Sum(nil)
	if !hmac.Equal(wantSig, gotSig) {
		return Packet{}, errors.New("签名校验失败（auth_key 不匹配或数据被篡改）")
	}

	p := Packet{
		NodeName: string(b[6 : 6+nameLen]),
	}

	off := 6 + nameLen
	p.Priority = binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	p.State = State(b[off])
	off++
	p.UnixMs = int64(binary.BigEndian.Uint64(b[off : off+8]))
	off += 8
	p.Nonce = binary.BigEndian.Uint64(b[off : off+8])

	return p, nil
}

