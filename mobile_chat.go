package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Each personal pairing owns one unguessable, server-selected conversation.
// A phone never supplies a conversation key or sees the desktop chat list.
type personalChat struct {
	mu   sync.Mutex
	key  string // guarded by Desk.mu, send/reset are additionally serialized by mu
	last time.Time
}

func (d *Desk) mobileChat(ctx context.Context, lan *LAN, owner, path string, req request) (any, error) {
	d.mu.Lock()
	c := lan.chats[owner]
	d.mu.Unlock()
	if c == nil || req.Key != "" {
		return nil, errors.New("仅支持当前扫码连接的专属对话")
	}
	if !c.mu.TryLock() {
		return nil, errors.New("上一条请求仍在处理，稍后再试")
	}
	defer c.mu.Unlock()
	d.mu.Lock()
	if d.lan != lan || lan.chats[owner] != c {
		d.mu.Unlock()
		return nil, errors.New("连接已切换，请重新扫码")
	}
	key, ch := c.key, d.channel
	if path == "/api/mobile-new" {
		c.key = ""
		d.mu.Unlock()
		return data{"ok": true}, nil
	}
	d.mu.Unlock()
	if path == "/api/mobile-history" {
		if key == "" {
			return []ChatLine{}, nil
		}
		return mobileHistory(ch.History(ctx, key))
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" || utf8.RuneCountInString(prompt) > 8000 || strings.ContainsRune(prompt, 0) {
		return nil, errors.New("消息需要 1 到 8000 个字")
	}
	if time.Since(c.last) < time.Second {
		return nil, errors.New("请稍等片刻再发送")
	}
	if !d.sendLock.TryLock() {
		return nil, errors.New("正在发送另一条消息，稍后再试")
	}
	defer d.sendLock.Unlock()
	delivery, err := ch.Send(ctx, key, prompt)
	if err != nil {
		return nil, err
	}
	if delivery.Key == "" || key != "" && key != delivery.Key {
		return nil, errors.New("未收到会话确认，请先在 Mac 核对，避免重复发送")
	}
	c.last = time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lan != lan || lan.chats[owner] != c {
		return nil, errors.New("连接已切换，请在 Mac 核对结果")
	}
	c.key = delivery.Key
	return data{"queued": delivery.Queued}, nil
}
