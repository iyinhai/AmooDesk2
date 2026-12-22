package main

import (
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	lanInboxName        = "收到的文件"
	lanMaxBytes   int64 = 25 << 20
	lanMaxFiles         = 5
	lanMaxRequest       = lanMaxFiles*lanMaxBytes + (1 << 20)
	lanInboxBytes int64 = 1 << 30
	lanInboxCount       = 500
)

// Files are kept independently from the job workspace. The ID names a
// server-created directory, not a path chosen by the uploader.
type lanFile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	Image   bool   `json:"image"`
	Created int64  `json:"created,omitempty"`
	mime    string
}

var lanUploadLock sync.Mutex

func lanValidName(name string) bool {
	return name != "" && len(name) <= 240 && utf8.ValidString(name) && !strings.HasPrefix(name, ".") &&
		strings.TrimSpace(name) == name && !strings.ContainsAny(name, "/\\:") &&
		strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
}

func openLanInbox(root string, create bool) (*os.Root, error) {
	base, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	if create {
		if err = base.Mkdir(lanInboxName, 0700); err != nil && !os.IsExist(err) {
			return nil, err
		}
	}
	return lanChild(base, lanInboxName)
}

func lanChild(root *os.Root, name string) (*os.Root, error) {
	st, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() { // Lstat rejects symlinks even if they target another directory.
		return nil, os.ErrInvalid
	}
	return root.OpenRoot(name)
}

// Inspect the original bytes on each read; names and client-supplied MIME
// headers are never sufficient to enable an inline preview.
func lanImageType(f *os.File, name string) string {
	if ext := strings.ToLower(filepath.Ext(name)); ext == ".svg" || ext == ".svgz" {
		return ""
	}
	var head [512]byte
	n, err := f.ReadAt(head[:], 0)
	if err != nil && err != io.EOF {
		return ""
	}
	switch kind := http.DetectContentType(head[:n]); kind {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return kind
	}
	return ""
}

func lanReadFile(box *os.Root, id string) (lanFile, *os.File, error) {
	var meta lanFile
	if !safeID.MatchString(id) {
		return meta, nil, os.ErrInvalid
	}
	dir, err := lanChild(box, id)
	if err != nil {
		return meta, nil, err
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return meta, nil, err
	}
	name := ""
	for _, item := range entries {
		if strings.HasPrefix(item.Name(), ".") {
			continue
		}
		if name != "" || !lanValidName(item.Name()) || !item.Type().IsRegular() {
			return meta, nil, os.ErrInvalid
		}
		name = item.Name()
	}
	if name == "" {
		return meta, nil, os.ErrNotExist
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return meta, nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > lanMaxBytes || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		f.Close()
		return meta, nil, os.ErrInvalid
	}
	kind := lanImageType(f, name)
	return lanFile{ID: id, Name: name, Size: st.Size(), Created: st.ModTime().UnixMilli(), Image: kind != "", mime: kind}, f, nil
}

// Include any unfinished, hidden upload directories when counting usage.
// Only the authenticated Mac can list the latest 50 completed items.
func lanInventory(box *os.Root, listing bool) ([]lanFile, int, int64, error) {
	entries, err := fs.ReadDir(box.FS(), ".")
	if err != nil {
		return nil, 0, 0, err
	}
	list := []lanFile{}
	count := 0
	var used int64
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !safeID.MatchString(strings.TrimPrefix(id, ".incoming-")) {
			continue
		}
		if listing {
			if item, f, err := lanReadFile(box, id); err == nil {
				f.Close()
				list = append(list, item)
			}
			continue
		}
		dir, e := lanChild(box, id)
		if e != nil {
			return nil, 0, 0, e
		}
		sub, e := fs.ReadDir(dir.FS(), ".")
		if e != nil {
			dir.Close()
			return nil, 0, 0, e
		}
		for _, item := range sub {
			st, e := dir.Lstat(item.Name())
			if e == nil && st.Mode().IsRegular() && !strings.HasPrefix(item.Name(), ".") {
				count++
				used += st.Size()
			}
		}
		dir.Close()
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Created > list[j].Created })
	if len(list) > 50 {
		list = list[:50]
	}
	return list, count, used, nil
}

func (d *Desk) lanUpload(w http.ResponseWriter, r *http.Request, lan *LAN, token string) {
	if r.ContentLength > lanMaxRequest {
		problem(w, 413, "附件总量过大")
		return
	}
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "multipart/form-data" {
		problem(w, 415, "请选择文件上传")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, lanMaxRequest)
	reader, e := r.MultipartReader()
	if e != nil {
		problem(w, 400, "上传格式不正确")
		return
	}
	if !lanUploadLock.TryLock() {
		problem(w, 409, "正在接收其他文件，请稍后再试")
		return
	}
	defer lanUploadLock.Unlock()
	// The ordinary JSON endpoint has a 12-second deadline. Give only an
	// authenticated upload the mobile client's longer transfer window.
	rc := http.NewResponseController(w)
	deadline := time.Now().Add(230 * time.Second)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline.Add(5 * time.Second))
	box, e := openLanInbox(d.root, true)
	if e != nil {
		problem(w, 500, "无法打开 Mac 收件箱")
		return
	}
	defer box.Close()
	_, count, used, e := lanInventory(box, false)
	if e != nil {
		problem(w, 500, "无法核对收件箱容量")
		return
	}

	// Hide partial transfers and roll back the whole request if any part fails.
	files := []lanFile{}
	var pending []string
	defer func() {
		for _, stage := range pending {
			_ = box.RemoveAll(stage)
		}
	}()
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			problem(w, 400, "文件传输中断或超过总量限制")
			return
		}
		if len(files) >= lanMaxFiles {
			problem(w, 413, "每次最多接收 5 个文件")
			return
		}
		disposition, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		name := params["filename"]
		if err != nil || disposition != "form-data" || params["name"] != "files" || !lanValidName(name) {
			problem(w, 400, "文件名或上传字段不正确")
			return
		}
		if count+len(files) >= lanInboxCount || used >= lanInboxBytes {
			problem(w, 413, "Mac 收件箱已满，请先移走部分文件")
			return
		}
		id := randomID()
		stage := ".incoming-" + id
		if err := box.Mkdir(stage, 0700); err != nil {
			problem(w, 500, "无法创建收件目录")
			return
		}
		pending = append(pending, stage)
		f, err := box.OpenFile(filepath.Join(stage, name), os.O_CREATE|os.O_EXCL|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			problem(w, 500, "无法保存文件，请检查 Mac 存储空间")
			return
		}
		limit := min(lanMaxBytes, lanInboxBytes-used)
		size, copyErr := io.Copy(f, io.LimitReader(part, limit+1))
		kind := lanImageType(f, name)
		closeErr := f.Close()
		if size > limit {
			if limit < lanMaxBytes {
				problem(w, 413, "收件箱容量不足，请先移走部分文件")
			} else {
				problem(w, 413, "单个文件不能超过 25 MB")
			}
			return
		}
		if copyErr != nil || closeErr != nil {
			problem(w, 400, "文件接收失败，请重新上传")
			return
		}
		if size == 0 {
			problem(w, 400, "不能上传空文件")
			return
		}
		used += size
		files = append(files, lanFile{ID: id, Name: name, Size: size, Image: kind != ""})
	}
	if len(files) == 0 {
		problem(w, 400, "请选择文件")
		return
	}
	d.mu.Lock()
	if r.Context().Err() != nil || d.lan != lan || !lan.devices[token] {
		d.mu.Unlock()
		problem(w, 403, "扫码连接已关闭")
		return
	}
	for i, f := range files {
		if err := box.Rename(pending[i], f.ID); err != nil {
			d.mu.Unlock()
			problem(w, 500, "无法完成收件")
			return
		}
		pending[i] = f.ID
	}
	pending = nil
	d.mu.Unlock()
	output(w, 200, data{"files": files})
}

func (d *Desk) lanInbox(w http.ResponseWriter, r *http.Request, req request) {
	box, err := openLanInbox(d.root, false)
	if err != nil {
		if os.IsNotExist(err) && r.URL.Path == "/api/inbox" {
			output(w, 200, data{"files": []lanFile{}})
			return
		}
		problem(w, 404, "收件目录不存在或不可访问")
		return
	}
	defer box.Close()
	if r.URL.Path == "/api/inbox" {
		files, _, _, e := lanInventory(box, true)
		if e != nil {
			problem(w, 500, "无法读取收件箱")
			return
		}
		output(w, 200, data{"files": files})
		return
	}
	id := req.ID
	if r.URL.Path == "/api/preview-file" {
		id = r.URL.Query().Get("id")
	}
	item, f, err := lanReadFile(box, id)
	if err != nil {
		problem(w, 404, "找不到这份文件，可能已经移走")
		return
	}
	defer f.Close()
	if r.URL.Path == "/api/reveal-file" {
		target := filepath.Join(box.Name(), item.ID, item.Name)
		if err := exec.CommandContext(r.Context(), "/usr/bin/open", "-R", target).Run(); err != nil {
			problem(w, 500, "无法在访达显示该文件")
			return
		}
		output(w, 200, data{"ok": true})
		return
	}
	if !item.Image {
		problem(w, 415, "只可预览 PNG、JPEG、GIF 或 WebP 图片")
		return
	}
	w.Header().Set("Content-Type", item.mime)
	w.Header().Set("Content-Length", strconv.FormatInt(item.Size, 10))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	_, _ = io.CopyN(w, f, item.Size)
}
