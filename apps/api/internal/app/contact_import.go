package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

const maxContactImportItems = 500

// POST /api/me/contacts with items, vCard or csv previews or applies one atomic batch.
// Results correspond to input order. Updating existing rows is opt-in and
// preserves omitted fields, including notes from the local address book.
type contactImportRequest struct {
	PreviewRevision json.RawMessage `json:"previewRevision"`
	VCard           *string         `json:"vCard"`
	CSV             *string         `json:"csv"`
	Items           []contactFields `json:"items"`
	OnConflict      string          `json:"onConflict"`
	DryRun          *bool           `json:"dryRun"`
}

type contactImportResult struct {
	PreviewRevision string     `json:"previewRevision,omitempty"`
	Emails          []string   `json:"emails,omitempty"`
	DryRun          bool       `json:"dryRun"`
	Created         int        `json:"created"`
	Updated         int        `json:"updated"`
	Skipped         int        `json:"skipped"`
	Actions         []string   `json:"actions"`
	ChangedFields   [][]string `json:"changedFields,omitempty"`
}

// Only bind the affected rows, in input order. Changes to unrelated contacts
// do not invalidate a preview. Include omitted vs explicitly cleared fields,
// the account, and the conflict policy even when all actions are identical.
func contactImportRevision(userID string, req contactImportRequest, items []Contact, existing map[string]Contact) (string, error) {
	digest := sha256.New()
	enc := json.NewEncoder(digest)
	// Preserve outstanding skip/update revisions issued before fill existed.
	version := "contact-import-v1"
	if req.OnConflict == "fill" {
		version = "contact-import-fill-v1"
	}
	if err := enc.Encode([]any{version, userID, req.OnConflict == "update"}); err != nil {
		return "", err
	}
	for i, item := range items {
		if err := enc.Encode([]any{req.Items[i], existing[item.Email]}); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// Fill treats the email fallback as an unnamed contact. A real name and a
// local note are protected independently, even from explicit empty strings.
func mergeImportedContact(prior, incoming Contact, fields contactFields, mode string) Contact {
	switch mode {
	case "update":
		if fields.Name != nil {
			prior.Name = incoming.Name
		}
		if fields.Note != nil {
			prior.Note = incoming.Note
		}
	case "fill":
		if (prior.Name == "" || prior.Name == prior.Email) && incoming.Name != incoming.Email {
			prior.Name = incoming.Name
		}
		if prior.Note == "" {
			prior.Note = incoming.Note
		}
	}
	return prior
}

// Return field names in action order without echoing note contents.
func contactImportChanges(items []Contact, existing map[string]Contact) [][]string {
	changes := make([][]string, len(items))
	for i, item := range items {
		prior, found := existing[item.Email]
		fields := []string{}
		if !found {
			fields = append(fields, "email")
		}
		if item.Name != prior.Name {
			fields = append(fields, "name")
		}
		if item.Note != prior.Note {
			fields = append(fields, "note")
		}
		changes[i] = fields
	}
	return changes
}

func (a *App) importContacts(w http.ResponseWriter, r *http.Request, req contactImportRequest) {
	dryRun := req.DryRun != nil && *req.DryRun
	var expected string
	if req.PreviewRevision != nil {
		if dryRun || json.Unmarshal(req.PreviewRevision, &expected) != nil || len(expected) != sha256.Size*2 {
			badRequest(w, errors.New("invalid previewRevision for contact import"))
			return
		}
		if _, err := hex.DecodeString(expected); err != nil {
			badRequest(w, errors.New("invalid previewRevision for contact import"))
			return
		}
	}
	if req.VCard != nil || req.CSV != nil {
		if req.Items != nil || (req.VCard != nil && req.CSV != nil) {
			badRequest(w, errors.New("use only one of items, vCard or csv"))
			return
		}
		var err error
		if req.CSV != nil {
			req.Items, err = parseContactCSV(*req.CSV)
		} else {
			req.Items, err = parseContactVCards(*req.VCard)
		}
		if err != nil {
			badRequest(w, err)
			return
		}
	}
	if len(req.Items) == 0 || len(req.Items) > maxContactImportItems {
		badRequest(w, errors.New("import requires 1 to 500 contacts"))
		return
	}
	switch req.OnConflict {
	case "", "skip", "update", "fill":
	default:
		badRequest(w, errors.New("onConflict must be skip, update or fill"))
		return
	}
	seen := make(map[string]int, len(req.Items))
	items := make([]Contact, len(req.Items))
	for i, fields := range req.Items {
		item, err := fields.apply(Contact{})
		if err != nil {
			badRequest(w, fmt.Errorf("contact %d: %w", i+1, err))
			return
		}
		if prev := seen[item.Email]; prev != 0 {
			badRequest(w, fmt.Errorf("contact %d duplicates contact %d", i+1, prev))
			return
		}
		seen[item.Email] = i + 1
		items[i] = item
	}
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailContacts)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	ctx := r.Context()
	existing, err := a.contactsForImport(ctx, tx, user.ID, items)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load contacts")
		return
	}
	result := contactImportResult{DryRun: dryRun, Actions: make([]string, len(items))}
	// Compare under the same locks as the write. Clients without a preview
	// keep the original one-step import behavior and pay no hashing cost.
	if dryRun || expected != "" {
		revision, err := contactImportRevision(user.ID, req, items, existing)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to prepare contact import")
			return
		}
		if dryRun {
			result.PreviewRevision = revision
		} else if expected != revision {
			respondError(w, http.StatusConflict, "contact import changed, preview again")
			return
		}
	}
	// A card or CSV row can contain several addresses. Map each action to its
	// normalized recipient without returning private notes.
	if req.VCard != nil || req.CSV != nil {
		result.Emails = make([]string, len(items))
		for i, item := range items {
			result.Emails[i] = item.Email
		}
	}
	var creates, updates []Contact
	for i, item := range items {
		prior, found := existing[item.Email]
		if !found {
			if !dryRun {
				item.ID = newID("ctc")
				items[i] = item
			}
			creates = append(creates, item)
			result.Actions[i] = "create"
			continue
		}
		item = mergeImportedContact(prior, item, req.Items[i], req.OnConflict)
		items[i] = item
		if item.Name == prior.Name && item.Note == prior.Note {
			result.Skipped++
			result.Actions[i] = "skip"
			continue
		}
		updates = append(updates, item)
		result.Actions[i] = "update"
	}
	result.Created = len(creates)
	result.Updated = len(updates)
	if !result.DryRun {
		err := writeContactImport(ctx, tx, user.ID, a.now().UTC().Format(time.RFC3339Nano), creates, updates)
		if isUniqueViolation(err) {
			respondError(w, http.StatusConflict, "contact email already in use")
			return
		}
		if err == nil && len(creates)+len(updates) > 0 {
			err = a.verifyContactImport(ctx, tx, user.ID, items)
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to import contacts")
			return
		}
		if !a.commitSessionWrite(w, tx, session, "failed to import contacts") {
			return
		}
	} else {
		tx.Rollback()
		result.ChangedFields = contactImportChanges(items, existing)
	}
	respondJSON(w, http.StatusOK, result)
}

// Triggers can rewrite a row (even a skipped one) after a successful batch.
// Check the full plan with one owner-scoped read before committing.
func (a *App) verifyContactImport(ctx context.Context, tx *sql.Tx, userID string, items []Contact) error {
	saved, err := a.contactsForImport(ctx, tx, userID, items)
	if err != nil {
		return err
	}
	for _, want := range items {
		got, ok := saved[want.Email]
		if !ok || got.ID != want.ID || got.Name != want.Name || got.Note != want.Note {
			return errors.New("stored contact differs from import plan")
		}
	}
	return nil
}

func (a *App) contactsForImport(ctx context.Context, tx *sql.Tx, userID string, items []Contact) (map[string]Contact, error) {
	args := []any{userID}
	for _, item := range items {
		args = append(args, item.Email)
	}
	query := contactSelect + " AND email IN (?" + strings.Repeat(",?", len(items)-1) + ")" + a.permissionGroupWriteLock()
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	existing := make(map[string]Contact)
	for rows.Next() {
		item, err := scanContact(rows)
		if err != nil {
			return nil, err
		}
		existing[item.Email] = item
	}
	return existing, rows.Err()
}

func writeContactImport(ctx context.Context, tx *sql.Tx, userID, now string, creates, updates []Contact) error {
	// Every update changes at least one field. A short write would make
	// the per-item actions inaccurate and must roll back earlier batches.
	writeBatch := func(query string, args []any, want int) error {
		result, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != int64(want) {
			return fmt.Errorf("contact import affected %d rows, expected %d", n, want)
		}
		return nil
	}
	// Keep each insert below 999 SQL parameters even on older SQLite builds.
	for batch := range slices.Chunk(creates, 100) {
		args := make([]any, 0, len(batch)*7)
		for _, item := range batch {
			args = append(args, item.ID, userID, item.Name, item.Email, item.Note, now, now)
		}
		query := contactInsert + contactValues + strings.Repeat(","+contactValues, len(batch)-1)
		if err := writeBatch(query, args, len(batch)); err != nil {
			return err
		}
	}
	// Keep updates owner-scoped and separate from inserts. An address
	// collision must never turn a planned create into an overwrite.
	for batch := range slices.Chunk(updates, 100) {
		cases := "CASE id" + strings.Repeat(" WHEN ? THEN ?", len(batch)) + " END"
		query := "UPDATE contacts SET name=" + cases + ",note=" + cases + ",updated_at=? WHERE user_id=? AND id IN (?" + strings.Repeat(",?", len(batch)-1) + ")"
		args := make([]any, 0, 5*len(batch)+2)
		for _, item := range batch {
			args = append(args, item.ID, item.Name)
		}
		for _, item := range batch {
			args = append(args, item.ID, item.Note)
		}
		args = append(args, now, userID)
		for _, item := range batch {
			args = append(args, item.ID)
		}
		if err := writeBatch(query, args, len(batch)); err != nil {
			return err
		}
	}
	return nil
}
