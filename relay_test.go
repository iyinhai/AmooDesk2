package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Parse-style GET and partial PUT, entirely in memory. No socket, DNS,
// machine configuration, real credentials, account or CLI are used.
type testRelayTransport struct {
	row     relayRow
	offline bool
	calls   int
}

const fakeRelayURL = "https://test-only.example.test/classes/AmooDesk2InboxUnit/fixture-1"

func (s *testRelayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s.calls++
	w := httptest.NewRecorder()
	if req.Body != nil {
		defer req.Body.Close()
	}
	switch {
	case req.URL.String() != fakeRelayURL || req.Header.Get("X-Parse-Application-Id") != "unit-app" || req.Header.Get("X-Parse-Session-Token") != "unit-session":
		w.WriteHeader(http.StatusUnauthorized)
	case s.offline:
		w.WriteHeader(http.StatusServiceUnavailable)
	case req.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(s.row)
	case req.Method == http.MethodPut:
		if err := json.NewDecoder(req.Body).Decode(&s.row); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			break
		}
		_ = json.NewEncoder(w).Encode(data{"updatedAt": "test"})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
	return w.Result(), nil
}

func newTestRelay(t *testing.T, mode string) (*relay, *testRelayTransport) {
	t.Helper()
	d := &Desk{ctx: t.Context(), root: t.TempDir(), machine: "测试 Mac", engines: []Engine{{ID: "dsh", Available: true}, {ID: "codex", Available: true}, {ID: "workbuddy", Available: true, Handoff: true}}}
	d.run = func(context.Context, string, string, string, bool) (string, error) {
		t.Error("unexpected execution")
		return "", context.Canceled
	}
	d.handoff = func(context.Context, string, string, string) (string, error) {
		t.Error("unexpected handoff")
		return "", context.Canceled
	}
	t.Cleanup(d.background.Wait)
	fake := serviceFile{endpoint: endpoint{URL: fakeRelayURL, App: "unit-app", Session: "unit-session"}, Site: "https://app.example.test/"}
	raw, err := json.Marshal(fake)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(d.root, ".service.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	r := loadRelay(d)
	s := &testRelayTransport{}
	r.client.Transport = s
	if err := r.begin(t.Context(), mode, "测试 Mac"); err != nil {
		t.Fatal(err)
	}
	view := r.snapshot()
	if view["active"] != true || view["paired"] != false || !strings.HasPrefix(r.qr, "data:image/png;base64,") || !safeID.MatchString(s.row.Link) || s.row.Link != r.link.ID {
		t.Fatal("missing initial pairing")
	}
	return r, s
}

func testSeal(t *testing.T, key []byte, label string, body any) string {
	t.Helper()
	v, err := sealJSON(key, label, body)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Simulate the phone's P-256 key agreement using the same wire labels
// and HKDF parameters used by remote-site/api.js.
func testPhonePair(t *testing.T, r *relay, s *testRelayTransport) []byte {
	t.Helper()
	id := r.link.ID
	phone, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := phone.ECDH(r.priv.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	key, err := hkdf.Key(sha256.New, shared, []byte(id), "AmooDesk2/pair", 32)
	if err != nil {
		t.Fatal(err)
	}
	s.row.Hello = testSeal(t, r.ticket, id+"/hello", data{"pub": b64.EncodeToString(phone.PublicKey().Bytes())})
	r.step(t.Context())
	status := r.snapshot()
	if status["paired"] != true || status["online"] != true || status["qr"] != nil || r.ticket != nil || r.priv != nil || s.row.Hello != "" || !bytes.Equal(key, r.link.Key) {
		t.Fatal("pairing did not finish", r.problem)
	}
	var screen struct {
		ID, Name, Mode string
		Engines        []string
		LastSeen       int64
	}
	if err := openJSON(key, id+"/status", s.row.Screen, &screen); err != nil {
		t.Fatal(err)
	}
	if screen.ID != id || screen.Name != "测试 Mac" || screen.Mode != r.link.Mode || strings.Join(screen.Engines, ",") != "dsh,codex" || screen.LastSeen <= 0 {
		t.Fatal("wrong phone status")
	}
	if st, err := os.Stat(r.file()); err != nil || st.Mode().Perm()&0077 != 0 {
		t.Fatal("pairing file not private")
	}
	return key
}

func TestRelayPairingRecoveryAndExpiry(t *testing.T) {
	r, s := newTestRelay(t, "read")
	s.row.Hello = testSeal(t, randomBytes(32), r.link.ID+"/hello", data{"pub": "wrong"})
	r.step(t.Context())
	if r.problem == "" || r.snapshot()["paired"] != false {
		t.Fatal("wrong ticket accepted")
	}
	if _, err := os.Stat(r.file()); !os.IsNotExist(err) {
		t.Fatal("invalid pairing persisted")
	}
	r.expires = time.Now().Add(-time.Second).UnixMilli()
	before := s.calls
	r.step(t.Context())
	if s.calls != before || r.snapshot()["active"] != false || r.ticket != nil || r.qr != "" || r.link.ID != "" {
		t.Fatal("expired QR still active")
	}
	if err := r.begin(t.Context(), "write", "测试 Mac"); err != nil {
		t.Fatal(err)
	}
	key := testPhonePair(t, r, s)
	if err := r.begin(t.Context(), "read", "other"); err == nil {
		t.Fatal("silently replaced active pairing")
	}
	reopened := loadRelay(r.desk)
	reopened.client.Transport = s
	if !bytes.Equal(reopened.link.Key, key) || reopened.link.Mode != "write" || reopened.link.ID != r.link.ID || reopened.snapshot()["paired"] != true {
		t.Fatal("pairing lost on restart")
	}
	reopened.step(t.Context())
	if reopened.snapshot()["online"] != true {
		t.Fatal("reopened relay not online")
	}
}

func TestRelayPhoneOrderRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		mode, engine string
		write        bool
	}{{"read", "codex", false}, {"write", "dsh", true}, {"write", "codex", false}} {
		t.Run(tc.mode+"-"+tc.engine, func(t *testing.T) {
			r, s := newTestRelay(t, tc.mode)
			key := testPhonePair(t, r, s)
			link := r.link.ID
			order := testOrder("仅模拟执行的手机任务")
			order.Write, order.Engine = tc.write, tc.engine
			order.Expires = order.Created + 24*time.Hour.Milliseconds()
			var runs atomic.Int32
			r.desk.run = func(_ context.Context, engine, prompt, dir string, write bool) (string, error) {
				runs.Add(1)
				if engine != tc.engine || write != tc.write || prompt != order.Prompt || filepath.Dir(dir) != filepath.Join(r.desk.root, "工作文件") || filepath.Base(dir) == order.ID {
					t.Error("incorrect local invocation")
				}
				if write {
					if err := os.WriteFile(filepath.Join(dir, "result.txt"), []byte("test output"), 0600); err != nil {
						return "", err
					}
				}
				return "手机回执测试", nil
			}
			s.row.Order = testSeal(t, key, link+"/orders", []RemoteOrder{order})
			r.step(t.Context())
			r.desk.background.Wait()
			r.step(t.Context())
			r.desk.background.Wait()
			if runs.Load() != 1 || r.problem != "" {
				t.Fatal("expected exactly one run", runs.Load(), r.problem)
			}
			var replies []struct {
				ID, Status, Prompt, Result, Engine string
				Approved, Write                    bool
			}
			if err := openJSON(key, link+"/answer", s.row.Answer, &replies); err != nil {
				t.Fatal(err)
			}
			if len(replies) != 1 || replies[0].ID != order.ID || replies[0].Engine != tc.engine || replies[0].Status != "done" || replies[0].Result != "手机回执测试" || replies[0].Prompt != order.Prompt || replies[0].Write != tc.write || !replies[0].Approved {
				t.Fatal("unexpected phone result", replies)
			}
			jobs := r.desk.remoteJobs(link)
			if len(jobs) != 1 {
				t.Fatal("unexpected local jobs")
			}
			_, err := os.Stat(filepath.Join(r.desk.folder(jobs[0].ID), "result.txt"))
			if tc.write != (err == nil) {
				t.Fatal("write setting ignored")
			}
			raw, _ := json.Marshal(s.row)
			if bytes.Contains(raw, []byte(order.Prompt)) || bytes.Contains(raw, []byte(replies[0].Result)) {
				t.Fatal("plaintext relay payload")
			}
		})
	}
}

func TestRelayRejectsInvalidAndExpiredOrders(t *testing.T) {
	r, s := newTestRelay(t, "read")
	link := r.link.ID
	key := testPhonePair(t, r, s)
	good := testOrder("模拟投递")
	s.row.Order = testSeal(t, randomBytes(32), link+"/orders", []RemoteOrder{good})
	r.step(t.Context())
	if r.problem == "" || len(r.desk.jobs) != 0 {
		t.Fatal("accepted an order under a different key")
	}
	s.row.Order = testSeal(t, key, link+"/orders", make([]RemoteOrder, 13))
	r.step(t.Context())
	if r.problem == "" || len(r.desk.jobs) != 0 {
		t.Fatal("accepted oversized queue")
	}
	stale, future, long, wrong := testOrder("已过期"), testOrder("来自未来"), testOrder("过长"), testOrder("只读禁止写入")
	stale.Expires = time.Now().Add(-time.Second).UnixMilli()
	future.Created = time.Now().Add(5 * time.Minute).UnixMilli()
	long.Expires = long.Created + 25*time.Hour.Milliseconds()
	wrong.Write = true
	s.row.Order = testSeal(t, key, link+"/orders", []RemoteOrder{stale, future, long, wrong})
	r.step(t.Context())
	if r.problem != "" || len(r.desk.jobs) != 0 {
		t.Fatal("invalid order reached local queue")
	}
	var replies []struct{ ID, Status string }
	if err := openJSON(key, link+"/answer", s.row.Answer, &replies); err != nil {
		t.Fatal(err)
	}
	if len(replies) != 1 || replies[0].ID != wrong.ID || replies[0].Status != "failed" {
		t.Fatal("missing permission rejection")
	}
	s.row.Order = testSeal(t, key, link+"/orders", []RemoteOrder{good})
	s.row.Link = randomID()
	r.step(t.Context())
	if r.problem == "" || len(r.desk.jobs) != 0 {
		t.Fatal("accepted orders for a different pairing")
	}
}

func TestRelayRevocationWithPendingMacApproval(t *testing.T) {
	for _, offline := range []bool{false, true} {
		r, s := newTestRelay(t, "local")
		key := testPhonePair(t, r, s)
		link := r.link.ID
		q := testOrder("等待本机批准")
		q.Approved = false
		s.row.Order = testSeal(t, key, link+"/orders", []RemoteOrder{q})
		r.step(t.Context())
		jobs := r.desk.remoteJobs(link)
		if len(jobs) != 1 || jobs[0].Status != "pending" || jobs[0].RemoteApproved {
			t.Fatal("expected Mac approval")
		}
		s.offline = offline
		if err := r.stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if r.snapshot()["active"] != false || r.desk.jobs[0].Status != "canceled" || r.desk.action(jobs[0].ID, "approve", false) == nil {
			t.Fatal("failed to revoke locally")
		}
		if !offline && s.row != (relayRow{}) {
			t.Fatal("cloud data not cleared")
		}
		if offline && r.problem == "" {
			t.Fatal("offline cleanup failure missing")
		}
		if _, err := os.Stat(r.file()); !os.IsNotExist(err) {
			t.Fatal("pairing file not removed")
		}
		if loadRelay(r.desk).snapshot()["paired"] != false {
			t.Fatal("stale pairing reloaded")
		}
	}
}

func TestRelayRejectedOrderRemainsRejectedAfterRestart(t *testing.T) {
	r, s := newTestRelay(t, "write")
	key := testPhonePair(t, r, s)
	link := r.link.ID
	q := testOrder("工具不可用时拒收，恢复后不可自动运行")
	r.desk.engines[1].Available = false
	s.row.Order = testSeal(t, key, link+"/orders", []RemoteOrder{q})
	for i := 0; i < 2; i++ {
		r.step(t.Context())
		r.desk.background.Wait()
		var replies []struct{ ID, Status string }
		if err := openJSON(key, link+"/answer", s.row.Answer, &replies); err != nil {
			t.Fatal(err)
		}
		if len(replies) != 1 || replies[0].ID != q.ID || replies[0].Status != "failed" || len(r.desk.jobs) != 0 {
			t.Fatal("rejected order entered queue or changed status", i)
		}
		r.desk = restartTestQueue(t, r.desk)
		r.desk.engines[1].Available = true
	}
}
