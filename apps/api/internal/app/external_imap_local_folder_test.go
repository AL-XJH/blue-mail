package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

type imapFolderLookupConnector struct {
	adminCountingConnector
	lookupFault string
}

func (c *imapFolderLookupConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.adminCountingConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &imapFolderLookupConn{Conn: conn, connector: c}, nil
}

type imapFolderLookupConn struct {
	driver.Conn
	connector *imapFolderLookupConnector
}

func (c *imapFolderLookupConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.HasPrefix(query, "SELECT local_folder_id FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?") {
		switch c.connector.lookupFault {
		case "query":
			c.connector.counts.reads++
			return nil, errors.New("simulated folder lookup failure")
		case "scan":
			// Retain the matching row and simulate a value that cannot scan into a string.
			query = strings.Replace(query, "SELECT local_folder_id", "SELECT NULL", 1)
		}
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func TestExternalIMAPLocalFolderListLookupFailure(t *testing.T) {
	a, accountID, mailbox, now := newExternalCountTestApp(t)
	const folder = "Projects"
	ctx := t.Context()
	localID, err := a.ensureFolder(ctx, mailbox.ID, "External Projects")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.saveExternalIMAPFolderState(ctx, accountID, folder, localID, 1, 1, now); err != nil {
		t.Fatal(err)
	}
	if err := a.saveExternalIMAPFolderState(ctx, accountID, "Waiting", "", 1, 0, now); err != nil {
		t.Fatal(err)
	}
	messageID := insertExternalMappedMessage(t, a, mailbox.ID, localID, accountID, folder, "project-update")
	counts := &adminSQLCounts{}
	connector := &imapFolderLookupConnector{adminCountingConnector: adminCountingConnector{a.db.Driver(), sqliteDSN(a.config().DBPath), counts}}
	instance := cloneTestApp(a)
	instance.db = sql.OpenDB(connector)
	t.Cleanup(func() { instance.db.Close() })
	instance.db.SetMaxOpenConns(1)
	router := chi.NewRouter()
	router.Get("/api/mail/external-accounts/{id}/messages", instance.handleExternalIMAPMessages)

	for _, tc := range []struct {
		name, folder, fault, message string
		status                       int
	}{
		{"mapped", folder, "", messageID, http.StatusOK},
		{"missing", "Missing", "", "", http.StatusOK},
		{"not yet mirrored", "Waiting", "", "", http.StatusOK},
		{"query failure", folder, "query", "", http.StatusInternalServerError},
		{"scan failure", folder, "scan", "", http.StatusInternalServerError},
		{"recovered", folder, "", messageID, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			connector.lookupFault = tc.fault
			before := counts.reads
			req := httptest.NewRequest(http.MethodGet, "/api/mail/external-accounts/"+accountID+"/messages?folder="+tc.folder, nil)
			req = req.WithContext(context.WithValue(req.Context(), userContextKey, &User{ID: mailbox.UserID}))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			t.Logf("SQLite reads: %d", counts.reads-before)
			if rec.Code != tc.status {
				t.Fatalf("status=%d, want %d, body=%s", rec.Code, tc.status, rec.Body.String())
			}
			var result struct {
				Items      []MailMessage `json:"items"`
				NextCursor string        `json:"nextCursor"`
				TotalCount *int          `json:"totalCount"`
				Error      string        `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.fault != "":
				if result.Error != "failed to list external messages" || result.Items != nil || result.TotalCount != nil {
					t.Fatalf("expected list error without items or count, body=%s", rec.Body.String())
				}
			case tc.message == "":
				if result.Items == nil || len(result.Items) != 0 || result.TotalCount == nil || *result.TotalCount != 0 || result.NextCursor != "" {
					t.Fatalf("expected empty list, body=%s", rec.Body.String())
				}
			default:
				if len(result.Items) != 1 || result.Items[0].ID != tc.message || result.TotalCount == nil || *result.TotalCount != 1 {
					t.Fatalf("expected original message in list, body=%s", rec.Body.String())
				}
			}
		})
	}
}
