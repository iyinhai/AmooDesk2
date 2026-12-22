package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxAttachment = lanMaxBytes

type Attachment struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	Image      bool   `json:"image"`
	Available  bool   `json:"available"`
	devicePath string // never accepted from or returned to a web client
}

// A personal phone can see a file label in its own chat, never a desktop
// download handle, internal path, MIME hint or size.
func mobileHistory(lines []ChatLine, err error) (any, error) {
	if err != nil {
		return nil, err
	}
	type label struct {
		Name      string `json:"name"`
		Available bool   `json:"available"`
	}
	type mobileLine struct {
		Role  string  `json:"role"`
		Text  string  `json:"text"`
		Files []label `json:"files,omitempty"`
	}
	out := make([]mobileLine, 0, len(lines))
	for _, line := range lines {
		m := mobileLine{Role: line.Role, Text: line.Text}
		for _, f := range line.Files {
			m.Files = append(m.Files, label{Name: f.Name})
		}
		out = append(out, m)
	}
	return out, nil
}

// Canonical public storage roots only. Nothing is URL-decoded or expanded.
func publicDevicePath(p string) string {
	if !utf8.ValidString(p) || len(p) > 2048 || strings.ContainsAny(p, "\\'\"$;&|<>*?\x60%") || strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return ""
	}
	for _, prefix := range []string{"/sdcard/", "/storage/emulated/0/", "/storage/self/primary/"} {
		tail, ok := strings.CutPrefix(p, prefix)
		if !ok {
			continue
		}
		parts := strings.Split(tail, "/")
		if len(parts) < 2 {
			return ""
		}
		switch parts[0] {
		case "Download", "Downloads", "Documents", "DCIM", "Pictures", "Movies", "Music", "Podcasts", "Audiobooks", "Recordings", "Ringtones", "Alarms", "Notifications", "Amoo", "StepLink":
		default:
			return ""
		}
		for _, piece := range parts {
			if piece == "" || strings.HasPrefix(piece, ".") || piece != strings.TrimSpace(piece) || len(piece) > 255 || strings.EqualFold(piece, "Android") {
				return ""
			}
		}
		return "/storage/emulated/0/" + tail
	}
	return ""
}

func attachmentName(raw string) string {
	name := path.Base(strings.ReplaceAll(raw, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ':' || r == '/' {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(name), "."))
	if len(name) > 180 {
		ext := path.Ext(name)
		if len(ext) > 24 {
			ext = ""
		}
		name = strings.ToValidUTF8(name[:155], "") + ext
	}
	return name
}

func imageName(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".heic", ".heif", ".webp", ".avif", ".gif", ".bmp", ".tif", ".tiff":
		return true
	}
	return false
}

// Decode both native attachment arrays and Amoo's inline <extra> envelopes.
// Metadata is never copied into the visible text or into a dispatched prompt.
func extractAttachments(key, id, text string, canRead bool, arrays ...json.RawMessage) (string, []Attachment) {
	var files []Attachment
	seen := make(map[string]bool)
	collect := func(raw json.RawMessage) {
		if len(raw) == 0 || len(files) >= 64 {
			return
		}
		var rows []json.RawMessage
		if json.Unmarshal(raw, &rows) != nil {
			return
		}
		for _, row := range rows {
			if len(files) >= 64 {
				break
			}
			var a struct {
				DevicePath, Path, Filename, Name, Kind, MimeType string
				Size                                             json.RawMessage
			}
			if json.Unmarshal(row, &a) != nil {
				continue
			}
			source := a.DevicePath
			if source == "" {
				source = a.Path
			}
			rawName := a.Filename
			if rawName == "" {
				rawName = a.Name
			}
			if rawName == "" {
				rawName, _, _ = strings.Cut(source, "?")
			}
			name := attachmentName(rawName)
			if name == "" {
				continue
			}
			p := publicDevicePath(source)
			ref := p
			if ref == "" {
				ref = source
			}
			if ref == "" {
				ref = name
			}
			if seen[ref] {
				continue
			}
			seen[ref] = true
			size, err := strconv.ParseInt(strings.Trim(string(a.Size), "\""), 10, 64)
			if err != nil || size < 0 {
				size = 0
			}
			hash := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d", key, id, ref, name, size)))
			files = append(files, Attachment{
				ID: base64.RawURLEncoding.EncodeToString(hash[:24]), Name: name, Size: size,
				Image:     imageName(name) || strings.HasPrefix(strings.ToLower(a.MimeType), "image/") || a.Kind == "image",
				Available: canRead && p != "" && size <= maxAttachment, devicePath: p,
			})
		}
	}
	for _, raw := range arrays {
		collect(raw)
	}
	if !strings.Contains(text, "<extra>") {
		return text, files
	}
	var clean strings.Builder
	for {
		prefix, rest, found := strings.Cut(text, "<extra>")
		clean.WriteString(prefix)
		if !found {
			break
		}
		block, tail, closed := strings.Cut(rest, "</extra>")
		var meta struct{ Attachments, Files json.RawMessage }
		if json.Unmarshal([]byte(block), &meta) == nil {
			collect(meta.Attachments)
			collect(meta.Files)
		}
		if !closed {
			break
		}
		text = tail
	}
	return strings.TrimSpace(clean.String()), files
}

func (d *Desk) receive(ctx context.Context, ch Channel, key, id string) (data, error) {
	bus, ok := ch.(*Bus)
	if !ok || bus != d.bus || bus == nil {
		return nil, errors.New("接收文件需要切换到已授权的 ADB 直连")
	}
	if strings.TrimSpace(key) == "" || !safeID.MatchString(id) {
		return nil, errors.New("请在原会话选择附件")
	}
	ctx, cancel := context.WithTimeout(ctx, 85*time.Second)
	defer cancel()
	stop := context.AfterFunc(d.ctx, cancel)
	defer stop()
	target, err := currentTarget(ctx)
	if err != nil {
		return nil, err
	}
	pinned := &Bus{target: target}
	lines, err := pinned.History(ctx, key)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	same := d.channel == bus
	d.mu.Unlock()
	if !same {
		return nil, errors.New("手机连接已切换，请刷新对话")
	}
	result, err := saveAttachment(ctx, d.root, lines, id, target.readAttachment)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "darwin" {
		file := filepath.Join(d.root, result["folder"].(string), result["name"].(string))
		if cmd := exec.Command("/usr/bin/open", "-R", file); cmd.Start() == nil {
			go cmd.Wait()
		}
	}
	return result, nil
}

func saveAttachment(ctx context.Context, base string, lines []ChatLine, id string, read func(context.Context, Attachment, io.Writer) error) (data, error) {
	var file Attachment
	for _, line := range lines {
		for _, item := range line.Files {
			if item.ID == id {
				file = item
			}
		}
	}
	if !safeID.MatchString(id) || !file.Available || file.devicePath == "" || publicDevicePath(file.devicePath) != file.devicePath || file.Size > maxAttachment || !lanValidName(file.Name) {
		return nil, errors.New("附件已过期、无法从手机读取或超过 25 MB，请重新选择")
	}
	fail := errors.New("无法保存附件，请检查收到的文件目录与磁盘空间")
	if !lanUploadLock.TryLock() {
		return nil, errors.New("正在接收其他文件，请稍后再试")
	}
	defer lanUploadLock.Unlock()
	dir, err := openLanInbox(base, true)
	if err != nil {
		return nil, fail
	}
	defer dir.Close()
	_, count, used, err := lanInventory(dir, false)
	if err != nil {
		return nil, fail
	}
	full := errors.New("收件箱容量不足，请先移走部分文件")
	if count >= lanInboxCount || used+file.Size > lanInboxBytes {
		return nil, full
	}
	sub := randomID()
	stage := ".incoming-" + sub
	if dir.Mkdir(stage, 0700) != nil {
		return nil, fail
	}
	defer dir.RemoveAll(stage)
	folder, err := lanChild(dir, stage)
	if err != nil {
		return nil, fail
	}
	defer folder.Close()
	out, err := folder.OpenFile(file.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, fail
	}
	err = read(ctx, file, out)
	info, statErr := out.Stat()
	closeErr := out.Close()
	if ctx.Err() != nil {
		return nil, errors.New("接收超时或已取消，请检查手机连接")
	}
	if err != nil {
		return nil, err
	}
	if closeErr != nil || statErr != nil || info.Size() <= 0 || info.Size() > maxAttachment {
		return nil, fail
	}
	if used+info.Size() > lanInboxBytes {
		return nil, full
	}
	if dir.Rename(stage, sub) != nil {
		return nil, fail
	}
	return data{"name": file.Name, "folder": filepath.Join(lanInboxName, sub)}, nil
}

// adb exec-out takes one command string. The path must pass the public storage
// allowlist (including rejection of quotes) before embedding as a single
// literal. Android utilities can close nonstandard file descriptors on exec.
// Duplicate the pinned fd to stdin for readlink and stat before reading bytes.
// Nothing is executed from the attachment; only the pinned descriptor is read.
func attachmentReadCommand(p string) (string, error) {
	if p == "" || publicDevicePath(p) != p {
		return "", errors.New("附件不在允许的公共目录中")
	}
	return "p='" + p + "'\n" + `
[ -f "$p" ] && [ ! -L "$p" ] && [ "$(realpath "$p")" = "$p" ] || exit 1
exec 3< "$p" || exit 1
[ -f /proc/self/fd/3 ] && [ "$(readlink /proc/self/fd/0 <&3)" = "$p" ] || exit 1
n=$(stat -L -c %s /proc/self/fd/0 <&3) || exit 1
printf 'AMOO-FILE %s\n' "$n"
[ "$n" -le ` + strconv.FormatInt(maxAttachment, 10) + ` ] || exit 1
head -c "$n" <&3
`, nil
}
func (t *adbTarget) readAttachment(ctx context.Context, f Attachment, out io.Writer) error {
	script, err := attachmentReadCommand(f.devicePath)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, t.adb, "-s", t.serial, "exec-out", script)
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return errors.New("无法建立手机文件连接")
	}
	err = copyAttachment(stdout, out, f.Size)
	if err != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return err
	}
	if waitErr != nil {
		return errors.New("接收中断，请检查手机连接后重试")
	}
	return nil
}

func copyAttachment(src io.Reader, dst io.Writer, expected int64) error {
	in := bufio.NewReaderSize(src, 128)
	header, err := in.ReadSlice('\n')
	if err != nil || !strings.HasPrefix(string(header), "AMOO-FILE ") {
		return errors.New("无法读取原件，请检查文件是否仍在手机公共目录中")
	}
	n, err := strconv.ParseInt(string(header[len("AMOO-FILE "):len(header)-1]), 10, 64)
	if err != nil || n <= 0 || n > maxAttachment {
		return errors.New("无法确认文件大小，或附件超过 25 MB")
	}
	if expected != 0 && n != expected {
		return errors.New("文件大小已变化，请重新确认附件")
	}
	count, err := io.Copy(dst, io.LimitReader(in, n+1))
	if err != nil || count != n {
		return errors.New("文件不完整，请检查连接与磁盘空间后重试")
	}
	return nil
}
