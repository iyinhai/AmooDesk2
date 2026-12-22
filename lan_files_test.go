package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testAttachment struct{ name, content string }
type testInbox struct {
	Files []lanFile `json:"files"`
}

func uploadForm(t *testing.T, api deskAPI, token string, items ...testAttachment) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	m := multipart.NewWriter(&body)
	for _, a := range items {
		w, err := m.CreateFormFile("files", a.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(w, a.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "http://"+api.addr+"/api/upload", &body)
	req.RemoteAddr = api.peer
	req.Header.Set("Content-Type", m.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	api.handler.ServeHTTP(w, req)
	return w
}

func TestLANFilesScopesAndSniffing(t *testing.T) {
	d, mac, phone := deskFixture(t)
	token := deskPair(t, mac, phone)
	var inbox testInbox
	mac.expect(t, "inbox", deskAdmin, nil, 200, &inbox)
	if inbox.Files == nil || len(inbox.Files) != 0 {
		t.Fatal("empty inbox expected")
	}
	files := []testAttachment{
		{"你好.txt", "普通文件"},
		{"你好.txt", "\x89PNG\r\n\x1a\nimage-data"},
		{"伪装.jpg", "<svg xmlns='http://www.w3.org/2000/svg'></svg>"},
		{"试试.SVG", "GIF89a012345678"},
	}
	if w := uploadForm(t, phone, "not-paired", files...); w.Code != 401 {
		t.Fatal("unpaired upload accepted")
	}
	if w := uploadForm(t, mac, deskAdmin, files...); w.Code != 403 {
		t.Fatal("upload should be phone-only")
	}
	if _, err := os.Stat(filepath.Join(d.root, lanInboxName)); !os.IsNotExist(err) {
		t.Fatal("unapproved upload touched inbox")
	}
	w := uploadForm(t, phone, token, files...)
	if w.Code != 200 {
		t.Fatalf("upload: %d %s", w.Code, w.Body)
	}
	var saved testInbox
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil || len(saved.Files) != len(files) {
		t.Fatalf("unexpected upload response: %s", w.Body)
	}
	if strings.Contains(w.Body.String(), d.root) || strings.Contains(w.Body.String(), "created") {
		t.Fatal("unexpected metadata returned to phone")
	}
	for i, f := range saved.Files {
		if !safeID.MatchString(f.ID) || f.Image != (i == 1) || f.Name != files[i].name || int64(len(files[i].content)) != f.Size {
			t.Fatalf("unexpected metadata %+v", f)
		}
		path := filepath.Join(d.root, lanInboxName, f.ID, f.Name)
		raw, err := os.ReadFile(path)
		if err != nil || string(raw) != files[i].content {
			t.Fatal("file missing or overwritten", err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("unsafe file permissions")
		}
	}
	mac.expect(t, "inbox", "", nil, 401, nil)
	phone.expect(t, "inbox", token, nil, 403, nil)
	phone.expect(t, "reveal-file", token, request{ID: saved.Files[1].ID}, 403, nil)
	mac.expect(t, "inbox", deskAdmin, nil, 200, &inbox)
	if len(inbox.Files) != len(files) || inbox.Files[0].Created == 0 {
		t.Fatal(inbox)
	}
	url := "preview-file?id=" + saved.Files[1].ID
	phone.expect(t, url, token, nil, 403, nil)
	mac.expect(t, url, token, nil, 401, nil)
	preview := mac.call(url, deskAdmin, nil)
	if preview.Code != 200 || preview.Header().Get("Content-Type") != "image/png" || preview.Body.String() != files[1].content {
		t.Fatal("missing PNG or incorrect response headers")
	}
	for _, i := range []int{0, 2, 3} {
		mac.expect(t, "preview-file?id="+saved.Files[i].ID, deskAdmin, nil, 415, nil)
	}
	mac.expect(t, "reveal-file", deskAdmin, request{ID: "../not-an-id"}, 404, nil)
	mac.expect(t, "stop-lan", deskAdmin, request{}, 200, nil)
	if w := uploadForm(t, phone, token, files...); w.Code != 403 {
		t.Fatal("revoked pairing accepted")
	}
}

func TestLANFilesLimitsAndRollback(t *testing.T) {
	d, mac, phone := deskFixture(t)
	token := personalPair(t, mac, phone)
	good := testAttachment{"ok.txt", "ordinary data"}
	for _, name := range []string{"../outside.txt", "..\\outside.txt", ".hidden", "a/b", "a:b", "abc\u202eexe.txt"} {
		if w := uploadForm(t, phone, token, good, testAttachment{name, "end"}); w.Code != 400 {
			t.Errorf("unsafe filename %q: %d", name, w.Code)
		}
	}
	if w := uploadForm(t, phone, token, good, good, good, good, good, good); w.Code != 413 {
		t.Fatal("six files accepted")
	}
	if w := uploadForm(t, phone, token, testAttachment{"empty.txt", ""}); w.Code != 400 {
		t.Fatal("empty file accepted")
	}
	// Use a streamed, synthetic multi-part body; do not allocate 25 MB in memory.
	body := io.MultiReader(strings.NewReader("--bound\r\nContent-Disposition: form-data; name=\"files\"; filename=\"large.txt\"\r\n\r\n"), io.LimitReader(lanTestZeros{}, lanMaxBytes+1), strings.NewReader("\r\n--bound--\r\n"))
	req := httptest.NewRequest(http.MethodPost, "http://"+phone.addr+"/api/upload", body)
	req.RemoteAddr = phone.peer
	req.Header.Set("Content-Type", "multipart/form-data; boundary=bound")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	phone.handler.ServeHTTP(w, req)
	if w.Code != 413 {
		t.Fatalf("file size limit: %d %s", w.Code, w.Body)
	}
	left, err := os.ReadDir(filepath.Join(d.root, lanInboxName))
	if err != nil || len(left) != 0 {
		t.Fatal("partial files left after failed requests", left, err)
	}
	if w := uploadForm(t, phone, token, good, good, good, good, good); w.Code != 200 {
		t.Fatal("max count should be accepted", w.Code)
	}
}

type lanTestZeros struct{}

func (lanTestZeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestLANFilesSymlinks(t *testing.T) {
	d, mac, phone := deskFixture(t)
	token := deskPair(t, mac, phone)
	external := t.TempDir()
	base := filepath.Join(d.root, lanInboxName)
	if err := os.Symlink(external, base); err != nil {
		t.Fatal(err)
	}
	if w := uploadForm(t, phone, token, testAttachment{"ignore.txt", "test"}); w.Code == 200 {
		t.Fatal("followed a symlinked inbox")
	}
	if entries, err := os.ReadDir(external); err != nil || len(entries) != 0 {
		t.Fatal("external directory modified")
	}
	if err := os.Remove(base); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(external, "sample.gif")
	if err := os.WriteFile(target, []byte("GIF89aFromOutside"), 0600); err != nil {
		t.Fatal(err)
	}
	id := randomID()
	dir := filepath.Join(base, id)
	if err := os.Symlink(external, dir); err != nil {
		t.Fatal(err)
	}
	mac.expect(t, "preview-file?id="+id, deskAdmin, nil, 404, nil)
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "file.gif")); err != nil {
		t.Fatal(err)
	}
	mac.expect(t, "preview-file?id="+id, deskAdmin, nil, 404, nil)
	var inbox testInbox
	mac.expect(t, "inbox", deskAdmin, nil, 200, &inbox)
	if len(inbox.Files) != 0 {
		t.Fatal("listed symlink")
	}
}

func TestLANFilesNewestAndQuota(t *testing.T) {
	d, mac, phone := deskFixture(t)
	token := deskPair(t, mac, phone)
	base := filepath.Join(d.root, lanInboxName)
	var file string
	for i := 0; i < 53; i++ {
		file = filepath.Join(base, randomID(), fmt.Sprintf("%d.jpg", i))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte{255, 216, 255, 224, 1, 2, 3}, 0600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(1730000000+int64(i), 0)
		if err := os.Chtimes(file, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	var inbox testInbox
	mac.expect(t, "inbox", deskAdmin, nil, 200, &inbox)
	if len(inbox.Files) != 50 || inbox.Files[0].Name != "52.jpg" || inbox.Files[49].Name != "3.jpg" || !inbox.Files[0].Image {
		t.Fatal("wrong newest 50")
	}
	// Sparse fixture: account for a full inbox without allocating its contents.
	if err := os.Truncate(file, lanInboxBytes); err != nil {
		t.Fatal(err)
	}
	if w := uploadForm(t, phone, token, testAttachment{"rejected.txt", "x"}); w.Code != 413 {
		t.Fatal("missing total quota")
	}
}
