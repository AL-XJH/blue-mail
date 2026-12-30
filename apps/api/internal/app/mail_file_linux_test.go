package app

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestStoredAttachmentRequiresRegularFile(t *testing.T) {
	a, ctx, mailbox := invariantFixture(t)
	stopTestWorkers(a)
	id, _, _ := insertInboxMessage(t, a, ctx, mailbox, "<file@example.test>", true)
	path, err := a.storeAttachmentWithDB(ctx, a.db, id, AttachmentInput{Filename: "part.txt", ContentType: "text/plain", ContentBase64: "ZGF0YQ=="})
	if err != nil {
		t.Fatal(err)
	}
	var part string
	if err := a.db.QueryRowContext(ctx, "SELECT id FROM attachments WHERE message_id=?", id).Scan(&part); err != nil {
		t.Fatal(err)
	}
	fetch := func() *httptest.ResponseRecorder {
		req := withChiParam(httptest.NewRequest(http.MethodGet, "/api/admin/attachments/"+part, nil), "id", part)
		res := httptest.NewRecorder()
		a.handleAdminAttachment(res, req)
		return res
	}
	if res := fetch(); res.Code != http.StatusOK || res.Body.String() != "data" {
		t.Fatalf("regular attachment download returned %d", res.Code)
	}
	if files, err := a.attachmentInputsForMessageRaw(ctx, id); err != nil || len(files) != 1 || string(files[0].decodedContent) != "data" {
		t.Fatalf("regular attachment rebuild: count=%d, error=%v", len(files), err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(filepath.Dir(path), "test-directory")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(filepath.Dir(path), "test-pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	// Keep a peer for the download check so a regression fails promptly.
	for _, p := range []string{directory, fifo} {
		if _, err := a.db.ExecContext(ctx, "UPDATE attachments SET storage_path=? WHERE id=?", p, part); err != nil {
			t.Fatal(err)
		}
		var res *httptest.ResponseRecorder
		if p == fifo {
			peer, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0)
			if err != nil {
				t.Fatal(err)
			}
			res = fetch()
			peer.Close()
		} else {
			res = fetch()
		}
		if res.Code != http.StatusNotFound {
			t.Errorf("non-regular attachment download returned %d", res.Code)
			continue
		}
		if _, err := a.attachmentInputsForMessageRaw(ctx, id); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("non-regular attachment rebuild returned %v", err)
		}
		if same, err := a.attachmentFileMatchesBytes(p, []byte("data")); same || !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("non-regular attachment comparison returned %t, %v", same, err)
		}
	}
}
