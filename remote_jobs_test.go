package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testOrder(prompt string) RemoteOrder {
	now := time.Now()
	return RemoteOrder{ID: randomID(), Engine: "codex", Prompt: prompt, Approved: true, Created: now.Add(-time.Minute).UnixMilli(), Expires: now.Add(time.Hour).UnixMilli()}
}

func receiveTestOrder(t *testing.T, d *Desk, link, mode string, r RemoteOrder) Job {
	t.Helper()
	j, err := d.acceptRemote(link, mode, r)
	if err != nil {
		t.Fatal(err)
	}
	if j.RemoteID != r.ID || j.RemoteLink != link || j.ID == r.ID || !safeID.MatchString(j.ID) {
		t.Fatalf("bad order mapping %+v", j)
	}
	return j
}

func restartTestQueue(t *testing.T, old *Desk) *Desk {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	d := newDesk(ctx, old.root)
	d.engines, d.run, d.handoff, d.channel = old.engines, old.run, old.handoff, nil
	t.Cleanup(func() { cancel(); d.background.Wait() })
	if d.queueErr != nil {
		t.Fatal(d.queueErr)
	}
	return d
}

func TestRemoteJobPermissions(t *testing.T) {
	for _, tc := range []struct {
		name, mode, engine               string
		approved, requested, auto, write bool
	}{
		{"Mac confirmation", "local", "codex", true, true, false, true},
		{"Mac chooses write", "local", "dsh", false, false, false, true},
		{"manual read on read pairing", "read", "codex", false, false, false, false},
		{"manual read on write pairing", "write", "dsh", false, false, false, false},
		{"no authorization", "write", "codex", false, true, false, false},
		{"read only", "read", "dsh", true, false, true, false},
		{"read selected", "write", "codex", true, false, true, false},
		{"write selected", "write", "dsh", true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, _ := deskFixture(t)
			link := randomID()
			r := testOrder("临时工作区")
			r.Approved, r.Write, r.Engine = tc.approved, tc.requested, tc.engine
			j := receiveTestOrder(t, d, link, tc.mode, r)
			if j.RemoteApproved != tc.auto || j.Status != "pending" {
				t.Fatal(j)
			}
			wantDir := d.folder(j.ID)
			var calls atomic.Int32
			d.run = func(_ context.Context, engine, prompt, dir string, write bool) (string, error) {
				calls.Add(1)
				if engine != r.Engine || prompt != r.Prompt || write != tc.write || dir != wantDir {
					t.Errorf("unexpected run %s %s %t %s", engine, prompt, write, dir)
				}
				if st, err := os.Lstat(dir); err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
					t.Error("unsafe task folder")
				}
				return "finished", nil
			}
			d = restartTestQueue(t, d)
			if !tc.requested && tc.mode != "local" && d.action(j.ID, "approve", true) == nil {
				t.Fatal("upgraded read-only request")
			}
			d.pumpRemote(link)
			d.background.Wait()
			if !tc.auto {
				if calls.Load() != 0 {
					t.Fatal("started before Mac approval")
				}
				if err := d.action(j.ID, "approve", tc.write); err != nil {
					t.Fatal(err)
				}
				d.background.Wait()
			}
			if calls.Load() != 1 {
				t.Fatal("wrong execution count", calls.Load())
			}
			result := d.remoteJobs(link)
			if len(result) != 1 || result[0].Status != "done" || result[0].Result != "finished" || result[0].Write != tc.write {
				t.Fatal(result)
			}
		})
	}
}

func TestMacWriteChoice(t *testing.T) {
	d, mac, _ := deskFixture(t)
	want := make(map[string]bool)
	for _, engine := range []string{"codex", "dsh", "workbuddy", "doubao"} {
		j, err := d.submit(engine, "本机任务", "Mac", "")
		if err != nil {
			t.Fatal(err)
		}
		want[j.ID] = engine == "codex" || engine == "dsh"
	}
	for _, mode := range []string{"local", "read", "write"} {
		r := testOrder("请在 Mac 确认")
		r.Approved = false
		j := receiveTestOrder(t, d, randomID(), mode, r)
		want[j.ID] = mode == "local"
	}
	r := testOrder("手机已选择写入，Mac 无需再选择")
	r.Write = true
	j := receiveTestOrder(t, d, randomID(), "write", r)
	want[j.ID] = false
	var state struct {
		Jobs []struct {
			ID       string
			CanWrite bool
		}
	}
	mac.expect(t, "state", deskAdmin, nil, 200, &state)
	for _, job := range state.Jobs {
		if v, ok := want[job.ID]; !ok || v != job.CanWrite {
			t.Errorf("unexpected write choice for %s: got %t, want %t", job.ID, job.CanWrite, v)
		}
		delete(want, job.ID)
	}
	if len(want) != 0 {
		t.Errorf("missing jobs %v", want)
	}
}

func TestRemoteJobInvalidOrders(t *testing.T) {
	d, _, _ := deskFixture(t)
	link := randomID()
	r := testOrder("任务")
	for _, mutate := range []func(*RemoteOrder){
		func(r *RemoteOrder) { r.ID = "../other" },
		func(r *RemoteOrder) { r.Expires = time.Now().Add(-time.Second).UnixMilli() },
		func(r *RemoteOrder) { r.Created = r.Expires },
		func(r *RemoteOrder) { r.Prompt = " " },
		func(r *RemoteOrder) { r.Prompt = strings.Repeat("测", 8001) },
		func(r *RemoteOrder) { r.Engine = "workbuddy" },
		func(r *RemoteOrder) { r.Engine = "shell" },
		func(r *RemoteOrder) { r.Write = true },
	} {
		x := r
		mutate(&x)
		if _, err := d.acceptRemote(link, "read", x); err == nil {
			t.Fatal("invalid order accepted")
		}
	}
	if _, err := d.acceptRemote(link, "unknown", r); err == nil {
		t.Fatal("invalid mode")
	}
	if _, err := d.acceptRemote("", "read", r); err == nil {
		t.Fatal("empty pairing")
	}
	if len(d.jobs) != 0 {
		t.Fatal("invalid orders persisted")
	}
	d.engines[0].Available = false
	if _, err := d.acceptRemote(link, "read", r); err == nil {
		t.Fatal("missing tool accepted")
	}
}

func TestRemoteJobFIFOSerializedWithMac(t *testing.T) {
	d, _, _ := deskFixture(t)
	link := randomID()
	local, err := d.submit("codex", "本机", "Mac", "")
	if err != nil {
		t.Fatal(err)
	}
	first := testOrder("先处理")
	second := testOrder("后处理")
	second.Created = first.Created + 1
	receiveTestOrder(t, d, link, "read", second)
	receiveTestOrder(t, d, link, "read", first)
	started, release := make(chan string, 3), make(chan struct{})
	d.run = func(ctx context.Context, _, prompt, _ string, _ bool) (string, error) {
		started <- prompt
		if prompt == "本机" {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return "ok", nil
	}
	if err := d.action(local.ID, "approve", false); err != nil {
		t.Fatal(err)
	}
	d.pumpRemote(link)
	close(release)
	d.background.Wait()
	if len(started) != 1 || <-started != "本机" {
		t.Fatal("ran concurrently with desktop")
	}
	for _, want := range []string{"先处理", "后处理"} {
		d.pumpRemote(link)
		d.background.Wait()
		if len(started) != 1 || <-started != want {
			t.Fatal("wrong queue order")
		}
	}
	if len(d.remoteJobs(link)) != 2 || len(d.remoteJobs("")) != 0 || len(d.remoteJobs(randomID())) != 0 {
		t.Fatal("unrelated jobs exposed")
	}
}

func TestRemoteJobReplayAndRemoval(t *testing.T) {
	d, _, _ := deskFixture(t)
	link := randomID()
	r := testOrder("只运行一次")
	var calls atomic.Int32
	d.run = func(ctx context.Context, _, _, _ string, _ bool) (string, error) { calls.Add(1); return "ok", nil }
	j := receiveTestOrder(t, d, link, "write", r)
	modified := r
	modified.Write = true
	if _, err := d.acceptRemote(link, "write", modified); err == nil {
		t.Fatal("changed permissions accepted")
	}
	modified = r
	modified.Prompt = "改掉已确认的内容"
	if _, err := d.acceptRemote(link, "write", modified); err == nil {
		t.Fatal("changed prompt accepted")
	}
	done := make(chan bool, 8)
	for range 8 {
		go func() {
			got, e := d.acceptRemote(link, "write", r)
			d.pumpRemote(link)
			done <- e == nil && got.ID == j.ID
		}()
	}
	for range 8 {
		if !<-done {
			t.Fatal("delivery was not idempotent")
		}
	}
	d.background.Wait()
	d = restartTestQueue(t, d)
	got := receiveTestOrder(t, d, link, "write", r)
	if got.ID != j.ID || got.Status != "done" {
		t.Fatal(got)
	}
	d.pumpRemote(link)
	d.background.Wait()
	if err := d.action(j.ID, "remove", false); err != nil {
		t.Fatal(err)
	}
	d = restartTestQueue(t, d)
	if _, err := d.acceptRemote(link, "write", r); err == nil {
		t.Fatal("removed task restored")
	}
	if len(d.remoteJobs(link)) > 0 || calls.Load() != 1 {
		t.Fatal("replayed job")
	}
	raw, err := os.ReadFile(filepath.Join(d.root, "tasks.json"))
	if err != nil || !json.Valid(raw) || strings.Contains(string(raw), r.Prompt) {
		t.Fatal("removal retained task text")
	}
}

func TestRemoteJobExpiryAndRevocation(t *testing.T) {
	d, _, _ := deskFixture(t)
	link, other := randomID(), randomID()
	r := testOrder("即将失效")
	j := receiveTestOrder(t, d, link, "read", r)
	// Simulate time elapsing while the Mac was offline.
	key := link + "/" + r.ID
	receipt := d.remoteLog.Receipts[key]
	r.Expires = time.Now().Add(-time.Second).UnixMilli()
	receipt.Expires, receipt.Digest = r.Expires, r.digest()
	d.remoteLog.Receipts[key] = receipt
	d.pumpRemote(link)
	if d.remoteJobs(link)[0].Status != "canceled" || d.action(j.ID, "approve", false) == nil {
		t.Fatal("expired job started")
	}
	live := testOrder("待撤销")
	pending := receiveTestOrder(t, d, link, "read", live)
	another := receiveTestOrder(t, d, other, "read", live)
	if another.ID == pending.ID {
		t.Fatal("two pairings shared a local job")
	}
	if err := d.forgetRemote(link); err != nil {
		t.Fatal(err)
	}
	d = restartTestQueue(t, d)
	d.pumpRemote(link)
	if _, err := d.acceptRemote(link, "write", testOrder("迟到的任务")); err == nil {
		t.Fatal("revoked pairing accepted")
	}
	if d.action(pending.ID, "approve", false) == nil || len(d.remoteJobs(link)) != 0 {
		t.Fatal("revoked pairing usable")
	}
	if len(d.remoteJobs(other)) != 1 || d.remoteJobs(other)[0].Status != "pending" {
		t.Fatal("wrong pairing canceled")
	}
}

func TestRemoteJobNoSymlinkTarget(t *testing.T) {
	d, _, _ := deskFixture(t)
	link := randomID()
	r := testOrder("限定目录")
	r.Write = true
	j := receiveTestOrder(t, d, link, "write", r)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Dir(d.folder(j.ID))); err != nil {
		t.Fatal(err)
	}
	d.pumpRemote(link)
	d.background.Wait()
	if d.remoteJobs(link)[0].Status != "failed" {
		t.Fatal("redirected write accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, j.ID)); !os.IsNotExist(err) {
		t.Fatal("external directory modified")
	}
}
