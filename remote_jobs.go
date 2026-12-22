package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// linkID and mode are supplied by the authenticated Mac-side pairing, never
// by the order body. Created and Expires are Unix milliseconds.
type RemoteOrder struct {
	ID       string `json:"id"`
	Engine   string `json:"engine"`
	Prompt   string `json:"prompt"`
	Approved bool   `json:"approved"`
	Write    bool   `json:"write"`
	Created  int64  `json:"created"`
	Expires  int64  `json:"expires"`
}

// The receipt survives removal of the visible job. It contains no prompt,
// result or pairing secret. Store it in the same atomic snapshot as the job.
type remoteReceipt struct {
	Rejected string `json:"rejected,omitempty"`
	JobID    string `json:"jobId"`
	Mode     string `json:"mode"`
	Expires  int64  `json:"expires"`
	Approved bool   `json:"approved"`
	Write    bool   `json:"write"`
	Digest   string `json:"digest"`
}
type remoteJournal struct {
	Receipts map[string]remoteReceipt `json:"receipts"`
	Revoked  map[string]bool          `json:"revoked"`
}
type queueSnapshot struct {
	Jobs []*Job `json:"jobs"`
	remoteJournal
}

func (d *Desk) loadQueue(raw []byte) error {
	// Local-only installations use the original job array.
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return json.Unmarshal(raw, &d.jobs)
	}
	var s queueSnapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if s.Receipts == nil && len(s.Revoked) == 0 {
		return errors.New("缺少远程任务记录")
	}
	d.jobs, d.remoteLog = s.Jobs, s.remoteJournal
	return nil
}

func (r RemoteOrder) digest() string {
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (d *Desk) remoteEngineReady(engine string) bool {
	if engine != "codex" && engine != "dsh" {
		return false
	}
	for _, e := range d.engines {
		if e.ID == engine && e.Available && !e.Handoff {
			return true
		}
	}
	return false
}

func (d *Desk) acceptRemote(linkID, mode string, req RemoteOrder) (Job, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.queueErr != nil {
		return Job{}, d.queueErr
	}
	if !safeID.MatchString(linkID) || !safeID.MatchString(req.ID) || d.remoteLog.Revoked[linkID] {
		return Job{}, errors.New("远程配对或任务编号无效")
	}
	if mode != "local" && mode != "read" && mode != "write" {
		return Job{}, errors.New("未知的远程权限")
	}
	if mode == "read" && req.Write {
		return Job{}, errors.New("该配对只允许只读任务")
	}
	now := time.Now().UnixMilli()
	d.expireRemoteLocked(now)
	req.Prompt = strings.TrimSpace(req.Prompt)
	key := linkID + "/" + req.ID
	if old, ok := d.remoteLog.Receipts[key]; ok {
		if old.Rejected != "" {
			return Job{}, errors.New(old.Rejected)
		}
		if old.Digest != req.digest() || old.Mode != mode {
			return Job{}, errors.New("同一远程任务不可更换内容或权限")
		}
		for _, j := range d.jobs {
			if j.ID == old.JobID && j.RemoteLink == linkID && j.RemoteID == req.ID {
				return publicRemoteJob(j), nil
			}
		}
		return Job{}, errors.New("任务已从 Mac 移除，不能重复发送")
	}
	if req.Created <= 0 || req.Expires <= req.Created || req.Expires <= now {
		return Job{}, errors.New("远程任务已过期或时间无效")
	}
	if !d.remoteEngineReady(req.Engine) {
		return Job{}, errors.New("远程任务仅支持本机可用的 Codex 和 DSH")
	}
	auto := req.Approved && mode != "local"
	j := &Job{ID: randomID(), RemoteID: req.ID, RemoteLink: linkID, RemoteApproved: auto,
		Engine: req.Engine, Prompt: req.Prompt, Created: req.Created, Write: auto && req.Write,
		Status: "pending", Source: "远程手机"}
	if d.remoteLog.Receipts == nil {
		d.remoteLog.Receipts = make(map[string]remoteReceipt)
	}
	d.remoteLog.Receipts[key] = remoteReceipt{JobID: j.ID, Mode: mode, Expires: req.Expires, Approved: req.Approved, Write: req.Write, Digest: req.digest()}
	out, err := d.enqueueLocked(j)
	if err != nil {
		delete(d.remoteLog.Receipts, key)
	}
	return out, err
}

func publicRemoteJob(j *Job) Job {
	out := *j
	out.cancel = nil
	return out
}

func (d *Desk) remoteJobs(linkID string) []Job {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := []Job{}
	if !safeID.MatchString(linkID) || d.remoteLog.Revoked[linkID] {
		return out
	}
	d.expireRemoteLocked(time.Now().UnixMilli())
	for _, j := range d.jobs {
		if j.RemoteLink == linkID && safeID.MatchString(j.RemoteID) {
			out = append(out, publicRemoteJob(j))
		}
	}
	return out
}

// A pending order must retain exactly the approval and payload accepted at
// first delivery. In particular, a new envelope cannot upgrade a pending read.
func (d *Desk) remotePermit(j *Job, now int64) (remoteReceipt, error) {
	r, ok := d.remoteLog.Receipts[j.RemoteLink+"/"+j.RemoteID]
	if !ok || r.JobID != j.ID || !safeID.MatchString(j.RemoteLink) || !safeID.MatchString(j.RemoteID) ||
		d.remoteLog.Revoked[j.RemoteLink] || (r.Mode != "local" && r.Mode != "read" && r.Mode != "write") {
		return r, errors.New("远程授权已失效")
	}
	if r.Expires <= now {
		return r, errors.New("远程任务已过期")
	}
	order := RemoteOrder{ID: j.RemoteID, Engine: j.Engine, Prompt: j.Prompt, Created: j.Created, Expires: r.Expires, Write: r.Write, Approved: r.Approved}
	if r.Digest != order.digest() || j.RemoteApproved != (r.Mode != "local" && r.Approved) || j.Write != (j.RemoteApproved && r.Write) {
		return r, errors.New("远程任务内容与确认记录不一致")
	}
	return r, nil
}

func (d *Desk) allowRemoteStartLocked(j *Job, write bool) error {
	r, err := d.remotePermit(j, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	if !d.remoteEngineReady(j.Engine) {
		return errors.New("该工具暂不可用于远程任务")
	}
	if write && r.Mode != "local" && (r.Mode != "write" || !r.Write) {
		return errors.New("这项远程任务仅允许只读执行")
	}
	return nil
}

func (d *Desk) expireRemoteLocked(now int64) {
	changed := false
	for _, j := range d.jobs {
		if j.Status != "pending" || (j.RemoteLink == "" && j.RemoteID == "" && !j.RemoteApproved) {
			continue
		}
		if _, err := d.remotePermit(j, now); err != nil {
			j.Status, j.Result = "canceled", err.Error()
			changed = true
		}
	}
	if changed {
		_ = d.save()
	}
}

// Called only by the authenticated link's poller. Skips manual orders and
// starts at most one eligible job; ties preserve local arrival order.
func (d *Desk) pumpRemote(linkID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !safeID.MatchString(linkID) || d.remoteLog.Revoked[linkID] || d.ctx.Err() != nil || d.queueErr != nil {
		return
	}
	d.expireRemoteLocked(time.Now().UnixMilli())
	if d.busy {
		return
	}
	var next *Job
	for i := len(d.jobs) - 1; i >= 0; i-- {
		j := d.jobs[i]
		if j.Status == "running" {
			return
		}
		if j.RemoteLink == linkID && j.Status == "pending" && j.RemoteApproved && (next == nil || j.Created < next.Created) {
			next = j
		}
	}
	if next != nil {
		if err := d.startJobLocked(next, next.Write); err != nil {
			next.Status, next.Result = "failed", err.Error()
			_ = d.save()
		}
	}
}

// Revocation and queue cancellation share the same commit. An in-flight
// delivery or a late timer for this link cannot start another job.
func (d *Desk) forgetRemote(linkID string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !safeID.MatchString(linkID) {
		return errors.New("无效的配对编号")
	}
	if d.remoteLog.Revoked == nil {
		d.remoteLog.Revoked = make(map[string]bool)
	}
	d.remoteLog.Revoked[linkID] = true
	for _, j := range d.jobs {
		if j.RemoteLink == linkID && j.Status == "pending" {
			j.Status, j.Result = "canceled", "已撤销手机配对"
		}
	}
	return d.save()
}

// Do not advertise a final failure until a retry of this envelope is permanently
// blocked. An I/O failure leaves the order unacknowledged on the phone instead.
func (d *Desk) recordRejection(linkID, mode string, q RemoteOrder, reason string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	key := linkID + "/" + q.ID
	if _, found := d.remoteLog.Receipts[key]; found || d.remoteLog.Revoked[linkID] {
		return nil
	}
	if d.remoteLog.Receipts == nil {
		d.remoteLog.Receipts = make(map[string]remoteReceipt)
	}
	d.remoteLog.Receipts[key] = remoteReceipt{Mode: mode, Expires: q.Expires, Digest: q.digest(), Rejected: reason}
	if err := d.save(); err != nil {
		delete(d.remoteLog.Receipts, key)
		return errors.New("暂时无法保存任务回执，稍后重试")
	}
	return nil
}
