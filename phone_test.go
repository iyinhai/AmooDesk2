package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPhoneCollector(t *testing.T) {
	const token = "a ?&=+密钥"
	const key = "agent:main:6&x=1+中文"
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != token {
			t.Error("missing or damaged query token")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /gw-tasks":
			fmt.Fprint(w, `{"ok":true,"items":[{"key":"agent:main:6&x=1+中文","title":"视频草稿","updatedAt":1790000000000},{"key":""}]}`)
		case "GET /gw-history":
			if r.URL.Query().Get("key") != key {
				t.Error("invalid session key")
			}
			fmt.Fprint(w, `{"ok":true,"payload":{"messages":[{"role":"user","text":"起个标题"},{"role":"tool","text":"metadata"},{"role":"assistant","thinking":"hidden","text":""},{"role":"assistant","text":"海边的冬天"}]}}`)
		case "POST /gw-send":
			calls.Add(1)
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil ||
				req["key"] != key || req["src"] != "pc" || req["text"] != "继续" || req["newSession"] != nil {
				t.Error("bad send payload")
			}
			fmt.Fprint(w, `{"ok":true,"queued":true,"why":"上一轮还在跑"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	p := Phone{Base: s.URL + "/", Token: token}
	ctx := context.Background()
	list, err := p.Sessions(ctx)
	if err != nil || !reflect.DeepEqual(list, []Conversation{{key, "视频草稿", 1790000000000}}) {
		t.Fatalf("sessions %v, %v", list, err)
	}
	lines, err := p.History(ctx, key)
	if err != nil || !reflect.DeepEqual(lines, []ChatLine{{"user", "起个标题", nil}, {"assistant", "海边的冬天", nil}}) {
		t.Fatalf("history %v, %v", lines, err)
	}
	sent, err := p.Send(ctx, key, "继续")
	if err != nil || sent.Key != key || !sent.Queued || calls.Load() != 1 {
		t.Fatalf("send %v, %v, calls %d", sent, err, calls.Load())
	}
}

func TestPhoneForwardedBridge(t *testing.T) {
	var lastKey string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("token") {
			t.Error("unexpected token")
		}
		switch r.URL.Path {
		case "/gw-tasks":
			fmt.Fprint(w, `{"ok":true,"items":[]}`)
		case "/gw-history":
			fmt.Fprint(w, `{"ok":true,"messages":[{"who":"me","text":"你好"},{"who":"amoo","text":"早上好"}]}`)
		case "/gw-send":
			var req map[string]any
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req["newSession"] != nil {
				t.Error("invalid request")
			}
			key, _ := req["key"].(string)
			if !regexp.MustCompile(`^agent:main:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(key) {
				t.Errorf("invalid generated key %q", key)
			}
			if key == lastKey {
				t.Error("new conversation reused key")
			}
			lastKey = key
			fmt.Fprint(w, `{"ok":true,"key":"agent:main:isolated","runId":"test"}`)
		}
	}))
	defer s.Close()
	p := Phone{Base: s.URL}
	ctx := context.Background()
	list, err := p.Sessions(ctx)
	if err != nil || list == nil || len(list) != 0 {
		t.Fatalf("sessions %v, %v", list, err)
	}
	for i := 0; i < 2; i++ {
		sent, err := p.Send(ctx, "", "你好")
		if err != nil || sent.Queued || sent.Key != "agent:main:isolated" {
			t.Fatalf("send %v, %v", sent, err)
		}
	}
	lines, err := p.History(ctx, "agent:main:isolated")
	if err != nil || !reflect.DeepEqual(lines, []ChatLine{{"user", "你好", nil}, {"assistant", "早上好", nil}}) {
		t.Fatalf("history %v, %v", lines, err)
	}
}

func TestPhoneNoRedirectNoRetryNoTokenLeak(t *testing.T) {
	const secret = "private-pairing-secret"
	for _, code := range []int{200, 307, 401, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/different")
				w.WriteHeader(code)
				fmt.Fprintf(w, `{"ok":false,"error":%q}`, secret)
			}))
			defer s.Close()
			p := Phone{Base: s.URL, Token: secret}
			if _, err := p.Send(context.Background(), "", "一次"); err == nil || strings.Contains(err.Error(), secret) || calls.Load() != 1 {
				t.Fatalf("calls %d, err %v", calls.Load(), err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := p.Sessions(ctx); err == nil || strings.Contains(err.Error(), secret) || calls.Load() != 1 {
				t.Fatalf("unexpected canceled request, err %v", err)
			}
		})
	}
}
