package main

import (
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/skip2/go-qrcode"
)

//go:embed web/*
var assets embed.FS

type LAN struct {
	server     *http.Server
	lanIP      *net.IPNet
	code, base string
	expiry     time.Time
	devices    map[string]bool
	chats      map[string]*personalChat
	grantChat  bool
}
type request struct {
	Engine string `json:"engine"`
	Prompt string `json:"prompt"`
	Key    string `json:"key"`
	ID     string `json:"id"`
	Action string `json:"action"`
	Write  bool   `json:"write"`
	Code   string `json:"code"`
	Host   string `json:"host"`
	Token  string `json:"token"`
}
type data = map[string]any

func output(w http.ResponseWriter, status int, x any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(x)
}
func problem(w http.ResponseWriter, status int, s string) { output(w, status, data{"error": s}) }
func privateNet() *net.IPNet {
	ifaces, _ := net.Interfaces()
	for _, n := range ifaces {
		if !strings.HasPrefix(n.Name, "en") || n.Flags&net.FlagUp == 0 {
			continue
		}
		ips, _ := n.Addrs()
		for _, a := range ips {
			ip, ok := a.(*net.IPNet)
			if ok && ip.IP.To4() != nil && ip.IP.IsPrivate() {
				return ip
			}
		}
	}
	return nil
}
func server(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 12 * time.Second, WriteTimeout: 95 * time.Second, IdleTimeout: 25 * time.Second, MaxHeaderBytes: 16384}
}
func (d *Desk) pair(allowChat bool) (data, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lan == nil {
		subnet := privateNet()
		if subnet == nil {
			return nil, errors.New("未检测到可用的局域网 IPv4 地址，请连接 Wi-Fi 后重试")
		}
		ln, e := net.Listen("tcp4", net.JoinHostPort(subnet.IP.String(), "0"))
		if e != nil {
			return nil, errors.New("无法开启手机入口，请检查网络权限")
		}
		addr := ln.Addr().String()
		l := &LAN{base: "http://" + addr + "/#", lanIP: subnet, devices: make(map[string]bool)}
		l.server = server(d.handler(addr, "", l))
		d.lan = l
		go l.server.Serve(ln)
	}
	l := d.lan
	l.code = randomID()
	l.grantChat = allowChat
	l.expiry = time.Now().Add(3 * time.Minute)
	expiry := l.expiry
	time.AfterFunc(3*time.Minute, func() {
		d.mu.Lock()
		idle := d.lan == l && l.expiry == expiry && len(l.devices) == 0
		if idle {
			d.lan = nil
		}
		d.mu.Unlock()
		if idle {
			l.server.Close()
		}
	})
	url := l.base + l.code
	qr, e := qrcode.Encode(url, qrcode.Medium, 400)
	if e != nil {
		return nil, errors.New("无法生成二维码")
	}
	return data{"url": url, "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(qr), "expires": l.expiry.UnixMilli()}, nil
}
func (d *Desk) unpair() {
	d.mu.Lock()
	l := d.lan
	d.lan = nil
	d.mu.Unlock()
	if l != nil {
		l.server.Close()
	}
}
func (d *Desk) state(owner string) data {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := data{"machine": d.machine, "engines": d.engines, "jobs": d.jobsFor(owner)}
	if owner == "" {
		_, prefErr := os.Stat(filepath.Join(d.root, ".presentation"))
		out["presentation"] = prefErr == nil
		out["source"] = d.source
		out["watch"] = d.watchKey
		out["watchError"] = d.watchError
		out["lan"] = d.lan != nil
		out["devices"] = 0
		if d.lan != nil {
			out["devices"] = len(d.lan.devices)
			out["chatDevices"] = len(d.lan.chats)
			out["pairing"] = d.lan.code != "" && time.Now().Before(d.lan.expiry)
		}
	} else if d.lan != nil {
		chat := d.lan.chats[owner]
		out["amoo"] = chat != nil
		out["hasChat"] = chat != nil && chat.key != ""
	}
	return out
}
func (d *Desk) use(c request) error {
	var ch Channel = d.bus
	src := "adb"
	if c.Host != "" {
		ip := net.ParseIP(c.Host)
		lan := privateNet()
		if ip == nil || ip.To4() == nil || !ip.IsPrivate() || lan == nil || !lan.Contains(ip) || ip.Equal(lan.IP) {
			return errors.New("请填写同网段手机的 IPv4 地址")
		}
		if strings.TrimSpace(c.Token) == "" {
			return errors.New("请填写 StepLink 局域网配对密钥")
		}
		ch = Phone{Base: "http://" + ip.String() + ":8687", Token: c.Token}
		src = "steplink"
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stop()
	d.source = src
	d.channel = ch
	if d.lan != nil {
		d.lan.chats = nil
		d.lan.code = ""
		d.lan.grantChat = false
	}
	return nil
}
func (d *Desk) handler(addr, admin string, lan *LAN) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; object-src 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		peer, _, _ := net.SplitHostPort(r.RemoteAddr)
		ip := net.ParseIP(peer)
		origin := r.Header.Get("Origin")
		if r.Host != addr || (origin != "" && origin != "http://"+addr) || (lan == nil && !ip.IsLoopback()) || (lan != nil && (!ip.IsPrivate() || !lan.lanIP.Contains(ip))) {
			problem(w, 403, "仅限本机或已配对的局域网设备")
			return
		}
		path := r.URL.Path
		if !strings.HasPrefix(path, "/api/") {
			name := strings.TrimPrefix(path, "/")
			switch {
			case name == "":
				name = "index.html"
				if lan != nil {
					name = "mobile.html"
				}
			case name == "mark.png":
			case lan != nil && (name == "mobile.css" || name == "mobile.js"):
			case lan == nil && (name == "app.css" || name == "app.js" || name == "icons.js" || name == "devices.svg"):
			default:
				http.NotFound(w, r)
				return
			}
			b, e := assets.ReadFile("web/" + name)
			if e != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", map[string]string{".css": "text/css; charset=utf-8", ".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8", ".png": "image/png", ".svg": "image/svg+xml"}[filepath.Ext(name)])
			_, _ = w.Write(b)
			return
		}
		get := path == "/api/state" || path == "/api/inbox" || path == "/api/preview-file"
		if (get && r.Method != "GET") || (!get && r.Method != "POST") {
			problem(w, 405, "请求方式错误")
			return
		}
		var req request
		if r.Method == "POST" && path != "/api/upload" {
			if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
				problem(w, 415, "请使用 JSON 请求")
				return
			}
			raw, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 96<<10))
			if e != nil || json.Unmarshal(raw, &req) != nil {
				problem(w, 400, "请求内容错误或过长")
				return
			}
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		var owner string
		if lan != nil {
			d.mu.Lock()
			if lan != d.lan {
				d.mu.Unlock()
				problem(w, 403, "扫码连接已关闭")
				return
			}
			if path == "/api/pair" {
				if lan.code == "" || req.Code != lan.code || time.Now().After(lan.expiry) {
					d.mu.Unlock()
					problem(w, 403, "二维码已失效，请在 Mac 上重新生成")
					return
				}
				lan.code = ""
				k := randomID()
				lan.devices[k] = true
				if lan.grantChat {
					if lan.chats == nil {
						lan.chats = map[string]*personalChat{}
					}
					lan.chats[k] = &personalChat{}
				}
				d.mu.Unlock()
				output(w, 200, data{"token": k})
				return
			}
			ok := lan.devices[token]
			chatAllowed := lan.chats[token] != nil
			d.mu.Unlock()
			if !ok {
				problem(w, 401, "配对已失效，请重新扫码")
				return
			}
			owner = token
			if path == "/api/upload" {
				d.lanUpload(w, r, lan, token)
				return
			}
			if chatAllowed && (path == "/api/mobile-chat" || path == "/api/mobile-history" || path == "/api/mobile-new") {
				res, e := d.mobileChat(r.Context(), lan, token, path, req)
				if e != nil {
					problem(w, 400, e.Error())
					return
				}
				output(w, 200, res)
				return
			}
			if path != "/api/state" && path != "/api/jobs" {
				problem(w, 403, "此操作只能在 Mac 上完成")
				return
			}
		} else if token == "" || admin != token {
			problem(w, 401, "会话已过期，请重新打开 Amoo Desk")
			return
		}
		d.mu.Lock()
		ch := d.channel
		d.mu.Unlock()
		ctx := r.Context()
		var result any = data{"ok": true}
		var err error
		switch path {
		case "/api/upload":
			problem(w, 403, "请用扫码配对的手机上传文件")
			return
		case "/api/inbox", "/api/reveal-file", "/api/preview-file":
			d.lanInbox(w, r, req)
			return
		case "/api/state":
			result = d.state(owner)
		case "/api/jobs":
			src := "Mac"
			if owner != "" {
				src = "扫码手机"
			}
			result, err = d.submit(req.Engine, req.Prompt, src, owner)
		case "/api/action":
			err = d.action(req.ID, req.Action, req.Write)
		case "/api/lan":
			result, err = d.pair(req.Action == "personal")
		case "/api/stop-lan":
			d.unpair()
		case "/api/presentation":
			pref := filepath.Join(d.root, ".presentation")
			if req.Action == "on" {
				err = os.WriteFile(pref, []byte("1"), 0600)
				if err == nil {
					d.mu.Lock()
					d.stop()
					d.mu.Unlock()
				}
			} else if req.Action == "off" {
				err = os.Remove(pref)
				if os.IsNotExist(err) {
					err = nil
				}
			} else {
				err = errors.New("无效的偏好设置")
			}
			if err != nil {
				err = errors.New("无法保存展示设置")
			}
		case "/api/remote-state", "/api/remote-pair", "/api/remote-stop":
			if d.relay == nil {
				err = errors.New("远程服务未启动")
				break
			}
			if path == "/api/remote-pair" {
				err = d.relay.begin(ctx, req.Action, req.Prompt)
			}
			if path == "/api/remote-stop" {
				err = d.relay.stop(ctx)
			}
			result = d.relay.snapshot()
		case "/api/channel":
			err = d.use(req)
		case "/api/sessions":
			result, err = ch.Sessions(ctx)
		case "/api/receive":
			result, err = d.receive(ctx, ch, req.Key, req.ID)
		case "/api/history":
			if req.Key == "" {
				err = errors.New("请选择会话")
			} else {
				result, err = ch.History(ctx, req.Key)
			}
		case "/api/send":
			if strings.TrimSpace(req.Prompt) == "" || len(req.Prompt) > 48000 {
				err = errors.New("消息为空或过长")
				break
			}
			if !d.sendLock.TryLock() {
				err = errors.New("消息正在发送，请稍后重试")
				break
			}
			defer d.sendLock.Unlock()
			result, err = ch.Send(ctx, req.Key, strings.TrimSpace(req.Prompt))
		case "/api/watch":
			err = d.watch(ctx, req.Key)
		default:
			problem(w, 404, "接口不存在")
			return
		}
		if err != nil {
			problem(w, 400, err.Error())
			return
		}
		output(w, 200, result)
	})
}
func main() {
	standalone := flag.Bool("standalone", false, "以命令行模式运行")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	home, err := os.UserHomeDir()
	if err != nil {
		panic("找不到用户目录")
	}
	root := filepath.Join(home, "Amoo Desk 2")
	if os.MkdirAll(root, 0700) != nil {
		panic("无法创建 Amoo Desk 目录")
	}
	lock, err := os.OpenFile(filepath.Join(root, ".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil || syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		panic("Amoo Desk 正在运行或目录被占用")
	}
	defer lock.Close()
	d := newDesk(ctx, root)
	d.relay = loadRelay(d)
	d.background.Add(1)
	go func() { defer d.background.Done(); d.relay.run(ctx) }()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		panic("无法启动本机服务")
	}
	token := randomID()
	srv := server(d.handler(ln.Addr().String(), token, nil))
	go func() { _ = srv.Serve(ln); stop() }()
	fmt.Println("http://" + ln.Addr().String() + "/#" + token)
	if !*standalone {
		go func() { _, _ = io.Copy(io.Discard, os.Stdin); stop() }()
	}
	<-ctx.Done()
	d.mu.Lock()
	d.stop()
	d.mu.Unlock()
	d.unpair()
	_ = srv.Close()
	d.background.Wait()
}
