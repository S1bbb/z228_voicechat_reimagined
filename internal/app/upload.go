package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"zalupa228local/internal/store"
)

// Типы, которые безопасно показывать в браузере прямо со своего домена.
// Всё остальное (html, svg, js, ...) отдаётся как скачиваемый файл.
var inlineMime = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".avif": "image/avif",
	".mp4":  "video/mp4",
	".webm": "video/webm",
	".mov":  "video/quicktime",
	".mp3":  "audio/mpeg",
	".ogg":  "audio/ogg",
	".opus": "audio/ogg",
	".wav":  "audio/wav",
	".m4a":  "audio/mp4",
	".txt":  "text/plain; charset=utf-8",
	".md":   "text/plain; charset=utf-8",
	".csv":  "text/plain; charset=utf-8",
	".json": "text/plain; charset=utf-8",
	".log":  "text/plain; charset=utf-8",
}

func mimeForExt(ext string) string {
	if m, ok := inlineMime[strings.ToLower(ext)]; ok {
		return m
	}
	return "application/octet-stream"
}

var safeExt = regexp.MustCompile(`^\.[a-z0-9]{1,8}$`)

// HandleUpload — POST /api/upload, multipart с полем "file", заголовки X-Session и X-Media-Token.
func (h *Hub) HandleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	h.mu.Lock()
	session := h.sessions[r.Header.Get("X-Session")]
	h.mu.Unlock()
	if session == nil || session.mediaToken == "" || r.Header.Get("X-Media-Token") != session.mediaToken {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var room int64
	if raw := r.Header.Get("X-Channel"); raw != "" {
		var err error
		room, err = strconv.ParseInt(raw, 10, 64)
		if _, ok := h.channelAccess(r.Context(), session, room); err != nil || !ok {
			http.Error(w, "channel unavailable", http.StatusForbidden)
			return
		}
	}
	limit := h.opts.MaxUploadBytes
	if h.can(session, PermUnlimitedUpload) {
		limit = -1
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, limit+(64<<10))
	}
	mr, err := r.MultipartReader()
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			http.Error(w, "file field missing", http.StatusBadRequest)
			return
		}
		if part.FormName() != "file" {
			part.Close()
			continue
		}
		att, err := h.saveUpload(part.FileName(), part, limit)
		part.Close()
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				http.Error(w, "file too large", http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, "upload failed", http.StatusInternalServerError)
			return
		}
		if room != 0 {
			if err := h.opts.Store.BindAttachment(r.Context(), att.URL, room, session.clientID); err != nil {
				_ = os.Remove(filepath.Join(h.opts.UploadDir, filepath.Base(att.URL)))
				http.Error(w, "upload failed", http.StatusInternalServerError)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(att)
		return
	}
}

func (h *Hub) saveUpload(origName string, src io.Reader, limit int64) (store.Attachment, error) {
	ext := strings.ToLower(filepath.Ext(origName))
	if !safeExt.MatchString(ext) {
		ext = ""
	}
	if err := os.MkdirAll(h.opts.UploadDir, 0o755); err != nil {
		return store.Attachment{}, err
	}
	name := randomHex(12) + ext
	tmp, err := os.CreateTemp(h.opts.UploadDir, ".up-*")
	if err != nil {
		return store.Attachment{}, err
	}
	if limit >= 0 {
		src = io.LimitReader(src, limit+1)
	}
	n, err := io.Copy(tmp, src)
	cerr := tmp.Close()
	if err == nil {
		err = cerr
	}
	if err == nil && limit >= 0 && n > limit {
		err = &http.MaxBytesError{Limit: limit}
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return store.Attachment{}, err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(h.opts.UploadDir, name)); err != nil {
		_ = os.Remove(tmp.Name())
		return store.Attachment{}, err
	}
	return store.Attachment{
		URL:  "/uploads/" + name,
		Name: filepath.Base(strings.ReplaceAll(origName, "\\", "/")),
		Mime: mimeForExt(ext),
		Size: n,
	}, nil
}

// UploadsHandler раздаёт загруженные файлы с безопасными заголовками.
func (h *Hub) UploadsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := filepath.Base(r.URL.Path)
		url := "/uploads/" + name
		if !uploadURL.MatchString(url) || !h.canDownload(r.Context(), url, r.URL.Query().Get("media")) {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(filepath.Join(h.opts.UploadDir, name))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		mime := mimeForExt(filepath.Ext(name))
		w.Header().Set("Content-Type", mime)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if mime == "application/octet-stream" || r.URL.Query().Get("download") != "" {
			dl := r.URL.Query().Get("name")
			if dl == "" {
				dl = name
			}
			w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+urlPathEscape(dl))
		}
		http.ServeContent(w, r, "", fi.ModTime(), f)
	})
}

func (h *Hub) canAttach(ctx context.Context, s *session, url string, room int64) bool {
	bindings, err := h.opts.Store.AttachmentBindings(ctx, url)
	if err != nil {
		return false
	}
	if len(bindings) == 0 {
		return room == 0 || h.opts.Store.BindAttachment(ctx, url, room, s.clientID) == nil
	}
	for _, binding := range bindings {
		if binding.ChannelID == room && (binding.Uploader == "" || binding.Uploader == s.clientID) {
			return true
		}
	}
	return false
}

func (h *Hub) canDownload(ctx context.Context, url, token string) bool {
	bindings, err := h.opts.Store.AttachmentBindings(ctx, url)
	if err != nil || len(bindings) == 0 {
		return err == nil
	}
	var viewer *session
	if len(token) == 48 {
		h.mu.Lock()
		for _, s := range h.sessions {
			if s.mediaToken == token {
				viewer = s
				break
			}
		}
		h.mu.Unlock()
	}
	for _, binding := range bindings {
		ch, err := h.opts.Store.Channel(ctx, binding.ChannelID)
		if err == nil && (ch.Kind == "text" && ch.Access == nil && ch.FolderAccess == nil || viewer != nil && h.canSee(ctx, viewer, ch)) {
			return true
		}
	}
	return false
}

func urlPathEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteString("%" + strings.ToUpper(hexByte(c)))
		}
	}
	return b.String()
}

func hexByte(c byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[c>>4], digits[c&15]})
}
