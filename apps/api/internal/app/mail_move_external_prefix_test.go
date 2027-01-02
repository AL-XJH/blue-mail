package app

import (
	"fmt"
	"net/http"
	"testing"
)

func TestMoveLocalMailToOrdinaryExternalPrefixFolder(t *testing.T) {
	a := newTestApp(t)
	stopTestWorkers(a)
	client := audit118Client(t, a)
	_, mailbox := defaultAdminUserAndMailbox(t, a)
	inbox := reconcileTestFolder(t, a, mailbox.ID, "Inbox", "inbox")
	for i, name := range []string{"外部 · 项目", "外部 · Work · Notes"} {
		t.Run(name, func(t *testing.T) {
			var target struct{ ID, Name string }
			if code := client.do(http.MethodPost, "/api/mail/folders?mailboxId="+mailbox.ID, map[string]string{
				"name": name,
			}, &target); code != http.StatusCreated || target.ID == "" || target.Name != name {
				t.Fatalf("create folder: status=%d target=%+v", code, target)
			}
			single := insertSearchProbeMessage(t, a, mailbox.ID, inbox, fmt.Sprintf("<prefix-%d-single@example.test>", i), "Single move", nil, nil)
			bulk := insertSearchProbeMessage(t, a, mailbox.ID, inbox, fmt.Sprintf("<prefix-%d-bulk@example.test>", i), "Bulk move", nil, nil)
			if code := client.do(http.MethodPost, "/api/mail/messages/"+single+"/move", map[string]string{"folder": name}, nil); code != http.StatusOK {
				t.Errorf("single move status=%d; want 200", code)
			} else if code := client.do(http.MethodPost, "/api/mail/messages/"+single+"/move", map[string]string{"folder": name}, nil); code != http.StatusConflict {
				t.Errorf("same-folder retry status=%d; want 409", code)
			}
			var result struct {
				Updated        int
				FailureDetails []bulkFailureDetail
			}
			if code := client.do(http.MethodPost, "/api/mail/messages/bulk", map[string]any{
				"action": "move", "ids": []string{bulk}, "folder": name,
			}, &result); code != http.StatusOK || result.Updated != 1 || len(result.FailureDetails) != 0 {
				t.Errorf("bulk move: status=%d result=%+v", code, result)
			}
			for _, id := range []string{single, bulk} {
				if got := messageFolderID(t, a, id); got != target.ID {
					t.Errorf("message %s folder=%s; want %s", id, got, target.ID)
				}
			}
		})
	}
}
