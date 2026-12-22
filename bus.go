package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// No discovery scans, pairing, or permanent port mappings. A receive operation
// pins the selected device across its history lookup and read-only transfer.
type Bus struct{ target *adbTarget }
type adbTarget struct{ adb, serial string }

type BusEvent struct {
	ID, Role, Text string
	Millis         int64
	Files          []Attachment
}

func stepXDevice(devices string) (string, error) {
	var device string
	for _, line := range strings.Split(devices, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[1] != "device" {
			continue
		}
		for _, f := range fields[2:] {
			if f != "model:PZ261A" {
				continue
			}
			if device != "" {
				return "", errors.New("检测到多个 StepX 连接，请只保留一台手机和一种连接方式")
			}
			device = fields[0]
			break
		}
	}
	if device == "" {
		return "", errors.New("未找到已授权的 StepX 手机，请解锁手机并检查无线调试或 USB 连接")
	}
	return device, nil
}

func locateADB() (string, error) {
	const path = "/opt/homebrew/bin/adb"
	if stat, err := os.Stat(path); err == nil && stat.Mode().IsRegular() && stat.Mode()&0111 != 0 {
		return path, nil
	}
	if adb, err := exec.LookPath("adb"); err == nil {
		return adb, nil
	}
	return "", errors.New("Mac 未找到 adb，请先安装 Android Platform Tools")
}

func currentTarget(ctx context.Context) (*adbTarget, error) {
	adb, err := locateADB()
	if err != nil {
		return nil, err
	}
	list, err := exec.CommandContext(ctx, adb, "devices", "-l").Output()
	if err != nil {
		return nil, errors.New("无法读取 adb 设备列表")
	}
	device, err := stepXDevice(string(list))
	if err != nil {
		return nil, err
	}
	return &adbTarget{adb, device}, nil
}

func (b *Bus) busConnect(ctx context.Context) (net.Conn, func(), error) {
	target := b.target
	if target == nil {
		var err error
		target, err = currentTarget(ctx)
		if err != nil {
			return nil, nil, err
		}
	}
	adb, device := target.adb, target.serial
	if ctx.Err() != nil {
		return nil, nil, errors.New("已取消连接")
	}
	// A UI refresh can be cancelled while adb is allocating the port. Keep
	// that short operation separate so we still get the port for cleanup.
	forwardCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(forwardCtx, adb, "-s", device, "forward", "tcp:0", "localabstract:agentbus").Output()
	port, parseErr := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 16)
	if err != nil || parseErr != nil || port == 0 {
		return nil, nil, errors.New("无法建立 Amoo 临时连接，请检查手机授权")
	}
	p := strconv.Itoa(int(port))
	remove := func() {
		cleanupCtx, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		_ = exec.CommandContext(cleanupCtx, adb, "-s", device, "forward", "--remove", "tcp:"+p).Run()
	}
	dialer := net.Dialer{Timeout: 4 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp4", "127.0.0.1:"+p)
	if err != nil {
		remove()
		return nil, nil, errors.New("无法连接手机上的 Amoo 通道")
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	return conn, func() { stop(); conn.Close(); remove() }, nil
}

const busMaxFrame = 16 << 20

func busID() string {
	var id [16]byte
	rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

var phoneSleeping = errors.New("请点亮手机并打开 Amoo，连接会自动恢复")

type busFrame struct {
	Failure json.RawMessage `json:"error"`
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	OK      bool            `json:"ok"`
	Payload json.RawMessage `json:"payload"`
}

func busWrite(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil || len(data) > busMaxFrame {
		return errors.New("Amoo 请求格式不兼容或内容过长")
	}
	wire := make([]byte, 4+len(data))
	binary.BigEndian.PutUint32(wire, uint32(len(data)))
	copy(wire[4:], data)
	_, err = w.Write(wire)
	return err
}

func busRead(r io.Reader, dest any) error {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size == 0 || size > busMaxFrame {
		return errors.New("手机返回的消息长度无效")
	}
	raw := make([]byte, size)
	if _, err := io.ReadFull(r, raw); err != nil {
		return err
	}
	return json.Unmarshal(raw, dest)
}

func busCall(conn net.Conn, method string, params any, result any) error {
	id := "amd-" + busID()
	req := map[string]any{"type": "req", "id": id, "method": method, "params": params}
	if err := busWrite(conn, req); err != nil {
		return errors.New("无法将请求发给 Amoo")
	}
	for {
		var msg busFrame
		if err := busRead(conn, &msg); err != nil {
			if method == "chat.send" {
				return errors.New("未收到发送确认，请先核对 Amoo 会话，避免重复发送")
			}
			return errors.New("Amoo 没有响应，请解锁手机并检查 Amoo 是否在线")
		}
		// Unsolicited node.event, unrelated results from earlier requests,
		// and inbound requests never trigger any action on the Mac.
		if msg.ID != id || (msg.Type != "res" && msg.Type != "hello-ok" && msg.Type != "error") {
			continue
		}
		if msg.Type == "error" || !msg.OK {
			failure := strings.ToLower(string(msg.Failure))
			if strings.Contains(failure, "screen off") || strings.Contains(failure, "link parked") {
				return phoneSleeping
			}
			return errors.New("手机上的 Amoo 拒绝了请求，请检查账号与会话状态")
		}
		if result != nil && json.Unmarshal(msg.Payload, result) != nil {
			return errors.New("Amoo 返回的数据格式不兼容")
		}
		return nil
	}
}

func (b *Bus) withAgentBus(ctx context.Context, fn func(net.Conn) error) error {
	ctx, cancel := context.WithTimeout(ctx, 28*time.Second)
	defer cancel()
	conn, closeConn, err := b.busConnect(ctx)
	if err != nil {
		return err
	}
	defer closeConn()
	hello := map[string]any{
		"minProtocol": 3, "maxProtocol": 3, "role": "channel",
		"client": map[string]string{"id": "amoodesk-" + busID()[:12], "displayName": "Amoo Desk 2", "version": "2.0.0", "platform": "macos"},
	}
	var protocol struct{ Protocol int }
	if err := busCall(conn, "connect", hello, &protocol); err != nil {
		return err
	}
	if protocol.Protocol != 3 {
		return errors.New("手机 Amoo 协议版本暂不兼容")
	}
	return fn(conn)
}

func (b *Bus) Sessions(ctx context.Context) ([]Conversation, error) {
	var result struct {
		Sessions []struct {
			Key, Title, DisplayName, Name string
			UpdatedAt, UpdatedAtMs        int64
		}
	}
	err := b.withAgentBus(ctx, func(conn net.Conn) error {
		return busCall(conn, "sessions.list", map[string]int{"limit": 500}, &result)
	})
	if err != nil {
		return nil, err
	}
	if result.Sessions == nil {
		return nil, errors.New("手机没有返回会话列表")
	}
	out := make([]Conversation, 0, len(result.Sessions))
	for _, s := range result.Sessions {
		if s.Key == "" {
			continue
		}
		title := "未命名会话"
		for _, candidate := range []string{s.Title, s.DisplayName, s.Name} {
			if strings.TrimSpace(candidate) != "" {
				title = candidate
				break
			}
		}
		out = append(out, Conversation{Key: s.Key, Title: title, Updated: max(s.UpdatedAtMs, s.UpdatedAt)})
	}
	return out, nil
}

type busMessage struct {
	ID, Role, Text, RunID string
	Timestamp             int64
	Attachments, Files    json.RawMessage
	Metadata              struct {
		ID                 string
		Timestamp          int64
		Attachments, Files json.RawMessage
	}
}

func busEvents(key string, messages []busMessage) []BusEvent {
	out := make([]BusEvent, 0, len(messages))
	seen := make(map[string]bool)
	for _, m := range messages {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		id := m.ID
		if id == "" {
			id = m.Metadata.ID
		}
		ms := m.Timestamp
		if ms == 0 {
			ms = m.Metadata.Timestamp
		}
		if id == "" {
			hash := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%s%s%s%s%s", key, m.Role, ms, m.RunID, m.Text, m.Attachments, m.Files, m.Metadata.Attachments, m.Metadata.Files)))
			id = hex.EncodeToString(hash[:16])
		}
		if !seen[id] {
			text, files := extractAttachments(key, id, m.Text, true, m.Attachments, m.Files, m.Metadata.Attachments, m.Metadata.Files)
			if strings.TrimSpace(text) == "" && len(files) == 0 {
				continue
			}
			out = append(out, BusEvent{ID: id, Role: m.Role, Text: text, Millis: ms, Files: files})
			seen[id] = true
		}
	}
	return out
}

func (b *Bus) Events(ctx context.Context, key string) ([]BusEvent, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("请选择 Amoo 会话")
	}
	var result struct{ Messages []busMessage }
	err := b.withAgentBus(ctx, func(conn net.Conn) error {
		return busCall(conn, "chat.history", map[string]any{"sessionKey": key, "sessionId": key, "limit": 100}, &result)
	})
	if err != nil {
		return nil, err
	}
	if result.Messages == nil {
		return nil, errors.New("手机未返回会话记录")
	}
	return busEvents(key, result.Messages), nil
}

func (b *Bus) History(ctx context.Context, key string) ([]ChatLine, error) {
	events, err := b.Events(ctx, key)
	if err != nil {
		return nil, err
	}
	out := make([]ChatLine, 0, len(events))
	for _, event := range events {
		out = append(out, ChatLine{Role: event.Role, Text: event.Text, Files: event.Files})
	}
	return out, nil
}

func (b *Bus) Send(ctx context.Context, key, text string) (Delivery, error) {
	if strings.TrimSpace(text) == "" {
		return Delivery{}, errors.New("请输入消息内容")
	}
	var acknowledgement struct {
		Status string
		Queued bool
	}
	err := b.withAgentBus(ctx, func(conn net.Conn) error {
		if strings.TrimSpace(key) == "" {
			// Never reset an existing session. Use a fresh, random key only.
			key = "agent:main:desktop-" + busID()
			var created struct{ Key string }
			if err := busCall(conn, "sessions.reset", map[string]string{"key": key, "reason": "new"}, &created); err != nil {
				return err
			}
			if created.Key != "" {
				key = created.Key
			}
		}
		return busCall(conn, "chat.send", map[string]any{
			"sessionId": key, "text": text, "stepclaw": struct{}{}, "attachments": []any{},
			"idempotencyKey": "amoodesk-" + busID(),
		}, &acknowledgement)
	})
	if err != nil {
		return Delivery{}, err
	}
	return Delivery{Key: key, Queued: acknowledgement.Queued || acknowledgement.Status == "queued"}, nil
}
