package app

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"zalupa228local/internal/store"
)

func TestUploadLimitByRole(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	user := &session{id: "one", nickname: "Зритель", mediaToken: "media-token", accountVerified: true}
	h := &Hub{opts: Options{UploadDir: t.TempDir(), Store: st, MaxUploadBytes: 32}, sessions: map[string]*session{user.id: user}}
	upload := func(size int, token string, want int) {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("file", "test.jpg")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(make([]byte, size)); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/upload", &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("X-Session", user.id)
		req.Header.Set("X-Media-Token", token)
		out := httptest.NewRecorder()
		h.HandleUpload(out, req)
		if out.Code != want {
			t.Fatalf("upload %d: got %d want %d", size, out.Code, want)
		}
	}
	upload(33, user.mediaToken, http.StatusRequestEntityTooLarge)
	if files, err := os.ReadDir(h.opts.UploadDir); err != nil || len(files) != 0 {
		t.Fatal("failed upload left files", err)
	}
	upload(32, user.mediaToken, http.StatusOK)
	if err := st.CreateRole(ctx, "Автор", "#ffaa11", validPerms([]string{PermUnlimitedUpload})); err != nil {
		t.Fatal(err)
	}
	roles, _, err := st.Roles(ctx)
	if err != nil || len(roles) != 1 {
		t.Fatal("role unavailable", err)
	}
	if err := st.AssignRole(ctx, user.nickname, roles[0].ID); err != nil {
		t.Fatal(err)
	}
	upload(128, "", http.StatusUnauthorized)
	upload(128, user.mediaToken, http.StatusOK)
	if err := st.AssignRole(ctx, user.nickname, 0); err != nil {
		t.Fatal(err)
	}
	upload(128, user.mediaToken, http.StatusRequestEntityTooLarge)
}
