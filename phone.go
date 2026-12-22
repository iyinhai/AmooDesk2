package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Phone talks to a StepLink Collector or a locally forwarded Amoo bridge.
// The caller selects and validates the LAN or loopback address.
type Phone struct {
	Base  string
	Token string
}

type Conversation struct {
	Key     string `json:"key"`
	Title   string `json:"title"`
	Updated int64  `json:"updated"`
}

type ChatLine struct {
	Role  string       `json:"role"`
	Text  string       `json:"text"`
	Files []Attachment `json:"files,omitempty"`
}

type Delivery struct {
	Key    string `json:"key"`
	Queued bool   `json:"queued"`
}

// Do not route LAN traffic through environment proxies. The Collector requires
// a query token, so neither a redirect nor a raw net/http error may escape.
var phoneHTTP = &http.Client{
	Transport: &http.Transport{
		DialContext:       (&net.Dialer{Timeout: 4 * time.Second}).DialContext,
		DisableKeepAlives: true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type phoneMessage struct {
	Role               string `json:"role"`
	Who                string `json:"who"`
	Text               string `json:"text"`
	Attachments, Files json.RawMessage
}

type phoneResponse struct {
	OK     bool   `json:"ok"`
	Busy   bool   `json:"busy"`
	Queued bool   `json:"queued"`
	Key    string `json:"key"`
	Items  []struct {
		Key     string `json:"key"`
		Title   string `json:"title"`
		Updated int64  `json:"updatedAt"`
	} `json:"items"`
	Messages []phoneMessage `json:"messages"`
	Payload  struct {
		Messages []phoneMessage `json:"messages"`
	} `json:"payload"`
}

func (p Phone) request(ctx context.Context, path string, q url.Values, body []byte) (phoneResponse, error) {
	var out phoneResponse
	base, err := url.Parse(strings.TrimSpace(p.Base))
	if err != nil || base.Scheme != "http" || base.Hostname() == "" || base.User != nil ||
		base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
		return out, errors.New("请先填写手机端的局域网地址和端口")
	}
	if p.Token != "" {
		q.Set("token", p.Token)
	}
	base.Path, base.RawQuery = path, q.Encode()
	method, timeout := http.MethodGet, 16*time.Second
	if body != nil {
		method, timeout = http.MethodPost, 65*time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, base.String(), bytes.NewReader(body))
	if err != nil {
		return out, errors.New("手机地址格式不正确")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := phoneHTTP.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return out, errors.New("已取消手机请求")
		}
		if body != nil {
			return out, errors.New("未收到手机的发送确认，请先核对 Amoo 会话，避免重复发送")
		}
		return out, errors.New("连接手机失败，请检查同一 Wi-Fi、手机地址和 Amoo 通道")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return out, errors.New("手机拒绝连接，请核对 StepLink 的局域网密钥")
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return out, errors.New("手机正在处理其他请求，请稍后再试")
	default:
		return out, fmt.Errorf("手机服务返回 HTTP %d，请检查 Amoo 通道和端口", resp.StatusCode)
	}
	const maxResponse = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil || len(raw) > maxResponse || json.Unmarshal(raw, &out) != nil {
		return phoneResponse{}, errors.New("手机返回的数据格式不兼容或内容过大")
	}
	if !out.OK {
		if out.Busy {
			return out, errors.New("Amoo 正在处理上一条消息，请等待回复后再发送")
		}
		return out, errors.New("已连接手机，但 Amoo 请求失败，请在手机上检查 Amoo 通道是否已唤醒")
	}
	return out, nil
}

func (p Phone) Sessions(ctx context.Context) ([]Conversation, error) {
	res, err := p.request(ctx, "/gw-tasks", url.Values{"limit": {"500"}}, nil)
	if err != nil {
		return nil, err
	}
	if res.Items == nil {
		return nil, errors.New("手机未返回 Amoo 会话列表")
	}
	list := make([]Conversation, 0, len(res.Items))
	for _, item := range res.Items {
		if strings.TrimSpace(item.Key) == "" {
			continue
		}
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = "未命名会话"
		}
		list = append(list, Conversation{Key: item.Key, Title: title, Updated: item.Updated})
	}
	return list, nil
}

func (p Phone) History(ctx context.Context, key string) ([]ChatLine, error) {
	if strings.TrimSpace(key) == "" {
		return nil, errors.New("请选择 Amoo 会话")
	}
	res, err := p.request(ctx, "/gw-history", url.Values{"key": {key}, "limit": {"100"}}, nil)
	if err != nil {
		return nil, err
	}
	messages := res.Payload.Messages // Collector 8687 wraps the bridge response.
	if messages == nil {
		messages = res.Messages
	}
	if messages == nil {
		return nil, errors.New("手机未返回 Amoo 聊天记录")
	}
	lines := make([]ChatLine, 0, len(messages))
	for i, m := range messages {
		role := m.Role
		if role == "" {
			role = m.Who
		}
		switch role {
		case "me", "user":
			role = "user"
		case "amoo", "assistant":
			role = "assistant"
		default:
			continue
		}
		text, files := extractAttachments(key, fmt.Sprint(i), m.Text, false, m.Attachments, m.Files)
		if strings.TrimSpace(text) != "" || len(files) > 0 {
			lines = append(lines, ChatLine{Role: role, Text: text, Files: files})
		}
	}
	return lines, nil
}

func (p Phone) Send(ctx context.Context, key, text string) (Delivery, error) {
	if strings.TrimSpace(text) == "" {
		return Delivery{}, errors.New("请输入消息内容")
	}
	if strings.TrimSpace(key) == "" {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			return Delivery{}, errors.New("创建会话编号失败")
		}
		id[6] = id[6]&0x0f | 0x40
		id[8] = id[8]&0x3f | 0x80
		key = fmt.Sprintf("agent:main:%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	}
	// A new key creates the conversation. Setting newSession=true on the
	// Collector would hide it from this phone's subsequent /gw-tasks results.
	body, err := json.Marshal(map[string]string{"key": key, "text": text, "src": "pc"})
	if err != nil {
		return Delivery{}, errors.New("消息编码失败")
	}
	res, err := p.request(ctx, "/gw-send", url.Values{}, body)
	if err != nil {
		return Delivery{}, err
	}
	if res.Key != "" {
		key = res.Key // An isolated bridge can explicitly select its own key.
	}
	return Delivery{Key: key, Queued: res.Queued}, nil
}
