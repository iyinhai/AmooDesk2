package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const extraExample = `<extra>{"attachments":[{"filename":"课件封面.png","devicePath":"/sdcard/Pictures/1.png","size":"3","mimeType":"image/png"},{"name":"仅名称.txt"}]}</extra>`

func TestAmooAttachmentsStructuredAndExtra(t *testing.T) {
	rows := []busMessage{
		{Role: "user", ID: "one", Text: "请读一下 " + extraExample},
		{Role: "assistant", ID: "two", Attachments: json.RawMessage(`[{"path":"/sdcard/Documents/demo.txt","size":999999999},{"devicePath":"/storage/emulated/0/Download/视频 01.MOV","name":"../视频.mov"}]`)},
		{Role: "user", ID: "three", Text: "答复<extra>{bad}</extra>继续<extra>metadata"},
		{Role: "tool", ID: "ignore", Text: extraExample},
	}
	events := busEvents("chat", rows)
	if len(events) != 3 || events[0].Text != "请读一下" || events[2].Text != "答复继续" {
		t.Fatalf("unexpected events %+v", events)
	}
	a := events[0].Files
	if len(a) != 2 || a[0].Name != "课件封面.png" || !a[0].Image || a[0].Size != 3 || !a[0].Available || a[1].Available || !safeID.MatchString(a[0].ID) {
		t.Fatalf("bad inline metadata %+v", a)
	}
	b := events[1].Files
	if len(b) != 2 || b[0].Name != "demo.txt" || b[0].Available || !b[1].Available || b[1].Name != "视频.mov" {
		t.Fatalf("bad structured metadata %+v", b)
	}
	if a[0].ID != busEvents("chat", rows)[0].Files[0].ID || a[0].ID == busEvents("other", rows)[0].Files[0].ID {
		t.Fatal("reference is not bound to conversation")
	}
	lines := []ChatLine{{Role: "user", Files: a}}
	raw, _ := json.Marshal(lines)
	if bytes.Contains(raw, []byte("sdcard")) || bytes.Contains(raw, []byte("storage/emulated")) || bytes.Contains(raw, []byte("1.png")) {
		t.Fatal("leaked path")
	}
	mobile, e := mobileHistory(lines, nil)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ = json.Marshal(mobile)
	if bytes.Contains(raw, []byte(a[0].ID)) || !bytes.Contains(raw, []byte(a[0].Name)) || bytes.Contains(raw, []byte(`"size"`)) || bytes.Contains(raw, []byte(`"available":true`)) {
		t.Fatalf("unsafe mobile shape: %s", raw)
	}
}
func TestAmooAttachmentsStepLinkNamesOnly(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(data{"ok": true, "payload": data{"messages": []data{{"role": "user", "text": extraExample}, {"role": "assistant", "files": []data{{"path": "/sdcard/Download/提纲.docx"}}}}}})
	}))
	defer s.Close()
	lines, e := (Phone{Base: s.URL}).History(context.Background(), "sample")
	if e != nil || len(lines) != 2 || lines[0].Text != "" || len(lines[0].Files) != 2 || lines[0].Files[0].Available || lines[1].Files[0].Name != "提纲.docx" || lines[1].Files[0].Available {
		t.Fatalf("bad history %+v %v", lines, e)
	}
}
func TestAmooAttachmentsDenyInvalidPaths(t *testing.T) {
	for _, p := range []string{"", "/sdcard/Android/data/p/file", "/storage/emulated/1/Pictures/abc", "/sdcard/../file", "/sdcard/Pictures/../x", "/sdcard/Pictures/.cover", "/sdcard/Pictures//a", "/sdcard/Download/x\ny", "/sdcard/Download/o'k", "/sdcard/Pictures/a;echo x", "/sdcard/Pictures/$(id)", "/sdcard/Download/%2e%2e/s", "file:///sdcard/Documents/1", "content://media/external/photos/1", "/etc/hosts", "/sdcard/Download/Android/data/hash"} {
		if x := publicDevicePath(p); x != "" {
			t.Errorf("accepted %q as %q", p, x)
		}
		if _, err := attachmentReadCommand(p); err == nil {
			t.Errorf("generated command for unsafe input %q", p)
		}
	}
	for _, dir := range []string{"/sdcard", "/storage/emulated/0", "/storage/self/primary"} {
		f := publicDevicePath(dir + "/DCIM/Camera/讲课 01.MOV")
		if f != "/storage/emulated/0/DCIM/Camera/讲课 01.MOV" {
			t.Fatalf("bad canonical name %q", f)
		}
		cmd, err := attachmentReadCommand(f)
		if err != nil || !strings.Contains(cmd, "realpath") || !strings.Contains(cmd, "/proc/self/fd/3") || !strings.Contains(cmd, "readlink /proc/self/fd/0 <&3") || !strings.Contains(cmd, "stat -L -c %s /proc/self/fd/0 <&3") || !strings.Contains(cmd, "head -c") {
			t.Fatal("missing open descriptor checks")
		}
	}
}
func TestAmooAttachmentsTruncationAndLimits(t *testing.T) {
	for _, body := range []string{"oops", "AMOO-FILE -1\n", "AMOO-FILE 0\n", "AMOO-FILE 3\n12", "AMOO-FILE 2\n123", "AMOO-FILE 4\n1234", fmt.Sprintf("AMOO-FILE %d\n", maxAttachment+1), strings.Repeat("1", 5000) + "\n"} {
		if copyAttachment(strings.NewReader(body), io.Discard, 3) == nil {
			t.Fatalf("bad stream accepted %.30s", body)
		}
	}
	var buf bytes.Buffer
	if e := copyAttachment(strings.NewReader("AMOO-FILE 3\n\x00\xff\n"), &buf, 3); e != nil || buf.String() != "\x00\xff\n" {
		t.Fatalf("cannot copy binary %q %v", buf.String(), e)
	}
}
func TestAmooAttachmentsPrivateTransfer(t *testing.T) {
	d, mac, phone := deskFixture(t)
	owner := personalPair(t, mac, phone)
	_, files := extractAttachments("s", "e", extraExample, true)
	req := request{Key: "s", ID: files[0].ID}
	mac.expect(t, "receive", "", req, 401, nil)
	phone.expect(t, "receive", owner, req, 403, nil)
	phone.expect(t, "receive", deskPair(t, mac, phone), req, 403, nil)
	d.channel = Phone{}
	mac.expect(t, "receive", deskAdmin, req, 400, nil)
	d.channel = d.bus
	mac.expect(t, "receive", deskAdmin, request{Key: "s", ID: "/sdcard/Pictures/1.png"}, 400, nil)
	// Fake adb supplies a binary stream. No real user device, Finder or model is used.
	stub := filepath.Join(t.TempDir(), "mock-adb")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\n[ \"$1\" = -s ] && [ \"$2\" = serial ] && [ \"$3\" = exec-out ] && [ \"$#\" = 4 ] || exit 2\nprintf 'AMOO-FILE 3\\nabc'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	source := &adbTarget{stub, "serial"}
	lines := []ChatLine{{Files: files}}
	ctx := context.Background()
	for _, invalid := range []string{files[1].ID, "foreign", randomID()} {
		if _, err := saveAttachment(ctx, d.root, lines, invalid, source.readAttachment); err == nil {
			t.Fatal("invalid ID accepted")
		}
	}
	if _, err := saveAttachment(ctx, d.root, lines, req.ID, func(_ context.Context, _ Attachment, out io.Writer) error {
		_, _ = out.Write([]byte("a"))
		return errors.New("truncated")
	}); err == nil {
		t.Fatal("partial transfer accepted")
	}
	if items, e := os.ReadDir(filepath.Join(d.root, lanInboxName)); e != nil || len(items) > 0 {
		t.Fatal("partial transfer retained", e)
	}
	for i := 0; i < 2; i++ {
		got, e := saveAttachment(ctx, d.root, lines, req.ID, source.readAttachment)
		if e != nil {
			t.Fatal(e)
		}
		folder := got["folder"].(string)
		if filepath.Dir(folder) != lanInboxName || !safeID.MatchString(filepath.Base(folder)) || got["name"] != files[0].Name {
			t.Fatalf("bad local result %+v", got)
		}
		file := filepath.Join(d.root, folder, files[0].Name)
		if data, e := os.ReadFile(file); e != nil || string(data) != "abc" {
			t.Fatalf("missing file %q %v", data, e)
		}
		if st, e := os.Stat(file); e != nil || st.Mode().Perm() != 0600 {
			t.Fatal("invalid file permissions", e)
		}
	}
	var box struct{ Files []lanFile }
	mac.expect(t, "inbox", deskAdmin, nil, 200, &box)
	if len(box.Files) != 2 {
		t.Fatal("inbox not updated")
	}
	root := t.TempDir()
	if e := os.Symlink(t.TempDir(), filepath.Join(root, lanInboxName)); e != nil {
		t.Fatal(e)
	}
	if _, e := saveAttachment(ctx, root, lines, req.ID, source.readAttachment); e == nil {
		t.Fatal("symlinked storage accepted")
	}
}
