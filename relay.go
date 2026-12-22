package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/skip2/go-qrcode"
)

var b64 = base64.RawURLEncoding

func randomBytes(size int) []byte { b := make([]byte, size); rand.Read(b); return b }
func channelKey(shared []byte, link string) ([]byte, error) {
	return hkdf.Key(sha256.New, shared, []byte(link), "AmooDesk2/pair", 32)
}
func relayBox(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
func sealJSON(key []byte, label string, v any) (string, error) {
	g, err := relayBox(key)
	if err != nil {
		return "", err
	}
	p, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	nonce := randomBytes(g.NonceSize())
	return b64.EncodeToString(g.Seal(nonce, nonce, p, []byte(label))), nil
}
func openJSON(key []byte, label, raw string, out any) error {
	g, err := relayBox(key)
	if err != nil {
		return err
	}
	c, err := b64.DecodeString(raw)
	if err != nil || len(c) < g.NonceSize()+g.Overhead() {
		return errors.New("无效的远程消息")
	}
	p, err := g.Open(nil, c[:g.NonceSize()], c[g.NonceSize():], []byte(label))
	if err != nil {
		return errors.New("配对密钥验证失败")
	}
	return json.Unmarshal(p, out)
}

// The provisioner creates a dedicated device identity. The client never needs
// a platform session, database URI, cloud account password or administrator key.
type endpoint struct {
	URL     string `json:"url"`
	App     string `json:"app"`
	Session string `json:"session"`
}
type serviceFile struct {
	endpoint
	Site string `json:"site"`
}
type linkState struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mode string `json:"mode"`
	Key  []byte `json:"key"`
}
type relayRow struct {
	Link   string `json:"link"`
	Hello  string `json:"hello"`
	Order  string `json:"order"`
	Screen string `json:"screen"`
	Answer string `json:"answer"`
}
type relay struct {
	mu              sync.Mutex
	desk            *Desk
	cfg             serviceFile
	client          *http.Client
	link            linkState
	priv            *ecdh.PrivateKey
	ticket          []byte
	qr, problem     string
	expires, syncAt int64
	lastPush        time.Time
	lastSig         [32]byte
}

func (r *relay) file() string { return filepath.Join(r.desk.root, ".pair.json") }
func loadRelay(d *Desk) *relay {
	r := &relay{desk: d, client: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	b, err := os.ReadFile(filepath.Join(d.root, ".service.json"))
	if err != nil || json.Unmarshal(b, &r.cfg) != nil || !r.cfg.valid() {
		r.cfg = serviceFile{}
		return r
	}
	b, err = os.ReadFile(r.file())
	if err == nil && json.Unmarshal(b, &r.link) == nil && safeID.MatchString(r.link.ID) && len(r.link.Key) == 32 && validMode(r.link.Mode) {
		return r
	}
	r.link = linkState{}
	return r
}
func validMode(m string) bool { return m == "read" || m == "write" || m == "local" }
func (s serviceFile) valid() bool {
	api, err := url.Parse(s.URL)
	if err != nil || api.Scheme != "https" || api.User != nil || api.RawQuery != "" || api.Fragment != "" || !regexp.MustCompile(`/classes/AmooDesk2Inbox[A-Za-z0-9_]*/[A-Za-z0-9_-]+$`).MatchString(api.Path) {
		return false
	}
	site, err := url.Parse(s.Site)
	if err != nil || site.Scheme != "https" || site.User != nil || site.Fragment != "" || site.RawQuery != "" || !strings.HasSuffix(s.Site, "/") {
		return false
	}
	// Only an administrator-provisioned HTTPS site and a sibling API are accepted.
	domain := strings.TrimPrefix(site.Hostname(), "app.")
	return strings.Contains(domain, ".") && strings.HasSuffix(api.Hostname(), "."+domain) && s.Session != "" && s.App != ""
}
func (r *relay) call(ctx context.Context, body any) (relayRow, error) {
	var row relayRow
	var buf bytes.Buffer
	method := "GET"
	if body != nil {
		method = "PUT"
		if e := json.NewEncoder(&buf).Encode(body); e != nil {
			return row, e
		}
	}
	req, e := http.NewRequestWithContext(ctx, method, r.cfg.URL, &buf)
	if e != nil {
		return row, errors.New("远程服务地址无效")
	}
	req.Header.Set("X-Parse-Application-Id", r.cfg.App)
	req.Header.Set("X-Parse-Session-Token", r.cfg.Session)
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Content-Type", "application/json")
	resp, e := r.client.Do(req)
	if e != nil {
		return row, errors.New("连不上云端，正在重试")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return row, fmt.Errorf("云端连接失败（%d），请检查网络和设备授权", resp.StatusCode)
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 3<<20)).Decode(&row) != nil {
		return row, errors.New("未能读取云端消息")
	}
	return row, nil
}
func (r *relay) snapshot() data {
	r.mu.Lock()
	defer r.mu.Unlock()
	l := r.link
	now := time.Now().UnixMilli()
	paired := len(l.Key) == 32
	active := paired || r.priv != nil && r.expires > now
	mode, name := l.Mode, l.Name
	if mode == "" {
		mode = "local"
	}
	if name == "" {
		name = r.desk.machine
	}
	state := data{"configured": r.cfg.URL != "", "name": name, "mode": mode, "active": active, "paired": paired, "online": active && now-r.syncAt < 45000, "lastSync": r.syncAt, "error": r.problem}
	if active && !paired {
		state["qr"] = r.qr
		state["expires"] = r.expires
	}
	return state
}
func (r *relay) begin(ctx context.Context, mode, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cfg.URL == "" {
		return errors.New("这台电脑还未配置远程服务")
	}
	if len(r.link.Key) > 0 {
		return errors.New("请先撤销旧设备")
	}
	name = strings.TrimSpace(name)
	if !validMode(mode) || name == "" || utf8.RuneCountInString(name) > 32 {
		return errors.New("请填写有效的设备名并选择权限")
	}
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	l := linkState{ID: randomID(), Name: name, Mode: mode}
	secret := randomBytes(32)
	expires := time.Now().Add(3 * time.Minute).UnixMilli()
	ticket := data{"endpoint": r.cfg.endpoint, "id": l.ID, "expires": expires, "pub": b64.EncodeToString(key.PublicKey().Bytes()), "secret": b64.EncodeToString(secret)}
	raw, _ := json.Marshal(ticket)
	png, err := qrcode.Encode(r.cfg.Site+"#"+b64.EncodeToString(raw), qrcode.Medium, 720)
	if err != nil {
		return errors.New("未能生成配对码")
	}
	if _, err = r.call(ctx, relayRow{Link: l.ID}); err != nil {
		return err
	}
	r.link = l
	r.priv = key
	r.ticket = secret
	r.expires = expires
	r.syncAt = time.Now().UnixMilli()
	r.qr = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	r.problem = ""
	r.lastPush = time.Time{}
	return nil
}
func (r *relay) stop(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.link.ID == "" {
		return nil
	}
	if err := r.desk.forgetRemote(r.link.ID); err != nil {
		return err
	}
	if err := os.Remove(r.file()); err != nil && !os.IsNotExist(err) {
		return errors.New("撤销记录已保留，无法删除配对文件")
	}
	r.link = linkState{}
	r.qr = ""
	r.priv = nil
	r.ticket = nil
	r.expires = 0
	r.syncAt = 0
	r.problem = ""
	if _, err := r.call(ctx, relayRow{}); err != nil {
		r.problem = "已在本机撤销，未能清除云端密文。联网后重新配对将覆盖旧记录。"
	}
	return nil
}
func (r *relay) finish(raw string) error {
	var p struct {
		Pub string `json:"pub"`
	}
	if r.priv == nil || time.Now().UnixMilli() >= r.expires || openJSON(r.ticket, r.link.ID+"/hello", raw, &p) != nil {
		return errors.New("配对已过期或校验失败")
	}
	b, e := b64.DecodeString(p.Pub)
	if e != nil {
		return errors.New("手机密钥格式错误")
	}
	peer, e := ecdh.P256().NewPublicKey(b)
	if e != nil {
		return errors.New("手机公钥不可用")
	}
	shared, e := r.priv.ECDH(peer)
	if e != nil {
		return errors.New("配对失败")
	}
	l := r.link
	l.Key, e = channelKey(shared, l.ID)
	if e != nil {
		return e
	}
	buf, _ := json.Marshal(l)
	temp := r.file() + ".tmp"
	defer os.Remove(temp)
	if os.WriteFile(temp, buf, 0600) != nil || os.Rename(temp, r.file()) != nil {
		return errors.New("无法保存配对")
	}
	r.link = l
	r.priv = nil
	r.ticket = nil
	r.qr = ""
	r.expires = 0
	return nil
}
func (r *relay) syncOnce(ctx context.Context) error {
	row, e := r.call(ctx, nil)
	if e != nil {
		return e
	}
	if row.Link != r.link.ID {
		return errors.New("云端配对已变更，请关闭后重新配对")
	}
	if r.priv != nil {
		if row.Hello == "" {
			return nil
		}
		if e = r.finish(row.Hello); e != nil {
			return e
		}
	}
	l := r.link
	if len(l.Key) != 32 {
		return nil
	}
	now := time.Now().UnixMilli()
	var queue []RemoteOrder
	if row.Order != "" {
		if openJSON(l.Key, l.ID+"/orders", row.Order, &queue) != nil || len(queue) > 12 {
			return errors.New("手机消息校验失败，未执行")
		}
	}
	var jobs []data
	for _, q := range queue {
		if q.Created > now+120000 || q.Expires-q.Created > 24*3600000 || q.Expires <= q.Created || !safeID.MatchString(q.ID) {
			continue
		}
		if q.Expires <= now {
			continue
		}
		if _, err := r.desk.acceptRemote(l.ID, l.Mode, q); err != nil {
			if storeErr := r.desk.recordRejection(l.ID, l.Mode, q, err.Error()); storeErr != nil {
				return storeErr
			}
			jobs = append(jobs, data{"id": q.ID, "engine": q.Engine, "prompt": q.Prompt, "created": q.Created, "status": "failed", "result": err.Error()})
		}
	}
	r.desk.pumpRemote(l.ID)
	size := 0
	for _, j := range r.desk.remoteJobs(l.ID) {
		if j.Created < now-24*3600000 {
			continue
		}
		if len(jobs) >= 24 || size > 480000 {
			break
		}
		size += len(j.Result) + len(j.Prompt)
		jobs = append(jobs, data{"id": j.RemoteID, "created": j.Created, "status": j.Status, "engine": j.Engine, "prompt": j.Prompt, "result": j.Result, "write": j.Write, "approved": j.RemoteApproved})
	}
	engines := []string{}
	for _, eng := range r.desk.engines {
		if eng.Available && (eng.ID == "codex" || eng.ID == "dsh") {
			engines = append(engines, eng.ID)
		}
	}
	raw, _ := json.Marshal(jobs)
	sig := sha256.Sum256(raw)
	changed := sig != r.lastSig || row.Screen == "" || row.Hello != "" || r.lastPush.IsZero()
	if !changed && time.Since(r.lastPush) < 18*time.Second {
		return nil
	}
	screen, err := sealJSON(l.Key, l.ID+"/status", data{"id": l.ID, "name": l.Name, "mode": l.Mode, "lastSeen": now, "engines": engines})
	if err != nil {
		return err
	}
	update := data{"screen": screen, "hello": ""}
	if changed || row.Answer == "" {
		if jobs == nil {
			jobs = []data{}
		}
		answer, err := sealJSON(l.Key, l.ID+"/answer", jobs)
		if err != nil {
			return err
		}
		update["answer"] = answer
	}
	if _, err = r.call(ctx, update); err != nil {
		return err
	}
	r.lastPush = time.Now()
	r.lastSig = sig
	return nil
}
func (r *relay) step(ctx context.Context) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.link.ID == "" {
		return time.Second
	}
	if r.priv != nil && time.Now().UnixMilli() >= r.expires {
		r.link = linkState{}
		r.priv = nil
		r.ticket = nil
		r.qr = ""
		r.problem = "二维码已过期，请重新生成"
		return time.Second
	}
	if err := r.syncOnce(ctx); err != nil {
		r.problem = err.Error()
		return 7 * time.Second
	}
	r.syncAt = time.Now().UnixMilli()
	r.problem = ""
	if r.priv != nil {
		return 2 * time.Second
	}
	return 6 * time.Second
}
func (r *relay) run(ctx context.Context) {
	for ctx.Err() == nil {
		wait := r.step(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
