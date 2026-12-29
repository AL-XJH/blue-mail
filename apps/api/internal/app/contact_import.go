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
	PreviewRevision  json.RawMessage `json:"previewRevision"`
	VCard            *string         `json:"vCard"`
	CSV              *string         `json:"csv"`
	Items            []contactFields `json:"items"`
	OnDuplicate      string          `json:"onDuplicate"`
	OnConflict       string          `json:"onConflict"`
	DryRun           *bool           `json:"dryRun"`
	SkipMissingEmail *bool           `json:"skipMissingEmail"`
}

// File positions are logical CSV records (header = 1) or vCards (first = 1).
// SourceRecords parallels Actions, including repeated positions for multiple
// addresses. MissingEmailRecords never contributes to the conflict skip count.
type contactImportSource struct {
	SourceRecords       []int `json:"sourceRecords,omitempty"`
	MissingEmailRecords []int `json:"missingEmailRecords,omitempty"`
	skipMissing         bool
}

func (src *contactImportSource) record(number, addresses int) error {
	if addresses == 0 {
		if !src.skipMissing {
			return errors.New("email is required")
		}
		if len(src.MissingEmailRecords) >= maxContactImportItems {
			return errors.New("too many records without an email")
		}
		src.MissingEmailRecords = append(src.MissingEmailRecords, number)
	}
	for range addresses {
		src.SourceRecords = append(src.SourceRecords, number)
	}
	return nil
}

type contactImportResult struct {
	contactImportSource
	PreviewRevision string   `json:"previewRevision,omitempty"`
	Emails          []string `json:"emails,omitempty"`
	DryRun          bool     `json:"dryRun"`
	Created         int      `json:"created"`
	Updated         int      `json:"updated"`
	Skipped         int      `json:"skipped"`
	Merged          int      `json:"merged,omitempty"`
	// One-based action index of the first occurrence, zero for distinct rows.
	MergedInto    []int      `json:"mergedInto,omitempty"`
	Actions       []string   `json:"actions"`
	ChangedFields [][]string `json:"changedFields,omitempty"`
}

// Only bind the affected rows, in input order. Changes to unrelated contacts
// do not invalidate a preview. Include omitted vs explicitly cleared fields,
// the account, and the conflict policy even when all actions are identical.
func contactImportRevision(userID string, req contactImportRequest, source contactImportSource, plan contactImportPlan, existing map[string]Contact) (string, error) {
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
	// A preview that omitted records must confirm the same file layout.
	// Preserve existing revisions for strict imports.
	if source.skipMissing {
		if err := enc.Encode([]any{"skipMissingEmail", req.CSV != nil, source}); err != nil {
			return "", err
		}
	}
	if req.OnDuplicate == "merge" {
		// Keep all original occurrences in the revision, even when the
		// combined contact would be unchanged.
		if err := enc.Encode([]any{"merge", req.Items, req.CSV != nil, req.VCard != nil, source}); err != nil {
			return "", err
		}
	}
	for i, item := range plan.items {
		if err := enc.Encode([]any{plan.fields[i], existing[item.Email]}); err != nil {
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

// Keep one write per normalized email. Positions map the distinct contacts
// back to the input so every occurrence still has a preview action.
type contactImportPlan struct {
	items     []Contact
	fields    []contactFields
	positions []int
}

func (result *contactImportResult) prepare(req contactImportRequest) (contactImportPlan, error) {
	n := len(req.Items)
	plan := contactImportPlan{
		items:     make([]Contact, 0, n),
		fields:    make([]contactFields, 0, n),
		positions: make([]int, 0, n),
	}
	result.Actions = make([]string, n)
	if result.DryRun {
		result.ChangedFields = make([][]string, n)
	}
	if req.VCard != nil || req.CSV != nil {
		result.Emails = make([]string, n)
	}
	position := func(i int) string {
		if result.SourceRecords == nil {
			return fmt.Sprintf("contact %d", i+1)
		}
		label := "vCard"
		if req.CSV != nil {
			label = "CSV record"
		}
		record := result.SourceRecords[i]
		start := i
		for start > 0 && result.SourceRecords[start-1] == record {
			start--
		}
		if i != start || (i+1 < n && result.SourceRecords[i+1] == record) {
			return fmt.Sprintf("%s %d address %d", label, record, i-start+1)
		}
		return fmt.Sprintf("%s %d", label, record)
	}
	// A later occurrence may be the first to supply a specific field.
	// Point conflicting values back to the actual source of that field.
	type origin struct{ index, name, note int }
	seen := make(map[string]origin, n)
	for i, fields := range req.Items {
		item, err := fields.apply(Contact{})
		if err != nil {
			return plan, fmt.Errorf("%s: %w", position(i), err)
		}
		if result.Emails != nil {
			result.Emails[i] = item.Email
		}
		from, duplicate := seen[item.Email]
		if !duplicate {
			seen[item.Email] = origin{index: len(plan.items), name: i, note: i}
			plan.positions = append(plan.positions, i)
			plan.items = append(plan.items, item)
			plan.fields = append(plan.fields, fields)
			continue
		}
		j := from.index
		first := plan.positions[j]
		if req.OnDuplicate != "merge" {
			return plan, fmt.Errorf("%s duplicates %s", position(i), position(first))
		}
		// Only omitted fields may be filled. Explicit clears in JSON must
		// never silently win or lose against another supplied value.
		prior, combined := &plan.fields[j], &plan.items[j]
		if fields.Name != nil {
			if prior.Name == nil {
				from.name = i
			} else if combined.Name != item.Name {
				return plan, fmt.Errorf("%s conflicts with %s on name", position(i), position(from.name))
			}
			prior.Name, combined.Name = fields.Name, item.Name
		}
		if fields.Note != nil {
			if prior.Note == nil {
				from.note = i
			} else if combined.Note != item.Note {
				return plan, fmt.Errorf("%s conflicts with %s on note", position(i), position(from.note))
			}
			prior.Note, combined.Note = fields.Note, item.Note
		}
		seen[item.Email] = from
		if result.MergedInto == nil {
			result.MergedInto = make([]int, n)
		}
		result.MergedInto[i] = first + 1
		result.Merged++
		result.Actions[i] = "merge"
		if result.DryRun {
			result.ChangedFields[i] = []string{}
		}
	}
	return plan, nil
}

// Return field names in action order without echoing note contents.
func contactImportChanges(item, prior Contact) []string {
	fields := []string{}
	if item.Email != prior.Email {
		fields = append(fields, "email")
	}
	if item.Name != prior.Name {
		fields = append(fields, "name")
	}
	if item.Note != prior.Note {
		fields = append(fields, "note")
	}
	return fields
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
	var source contactImportSource
	if req.SkipMissingEmail != nil {
		if req.VCard == nil && req.CSV == nil {
			badRequest(w, errors.New("skipMissingEmail requires csv or vCard"))
			return
		}
		source.skipMissing = *req.SkipMissingEmail
	}
	if req.VCard != nil || req.CSV != nil {
		if req.Items != nil || (req.VCard != nil && req.CSV != nil) {
			badRequest(w, errors.New("use only one of items, vCard or csv"))
			return
		}
		var err error
		if req.CSV != nil {
			req.Items, err = source.parseContactCSV(*req.CSV)
		} else {
			req.Items, err = source.parseContactVCards(*req.VCard)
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
	switch req.OnDuplicate {
	case "", "reject", "merge":
	default:
		badRequest(w, errors.New("onDuplicate must be reject or merge"))
		return
	}
	result := contactImportResult{contactImportSource: source, DryRun: dryRun}
	plan, err := result.prepare(req)
	if err != nil {
		badRequest(w, err)
		return
	}
	items := plan.items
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
	// Compare under the same locks as the write. Clients without a preview
	// keep the original one-step import behavior and pay no hashing cost.
	if dryRun || expected != "" {
		revision, err := contactImportRevision(user.ID, req, source, plan, existing)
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
	var creates, updates []Contact
	for i, item := range items {
		position := plan.positions[i]
		prior, found := existing[item.Email]
		if !found {
			if !dryRun {
				item.ID = newID("ctc")
				items[i] = item
			}
			creates = append(creates, item)
			result.Actions[position] = "create"
			continue
		}
		item = mergeImportedContact(prior, item, plan.fields[i], req.OnConflict)
		items[i] = item
		if item.Name == prior.Name && item.Note == prior.Note {
			result.Skipped++
			result.Actions[position] = "skip"
			continue
		}
		updates = append(updates, item)
		result.Actions[position] = "update"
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
		for i, item := range items {
			result.ChangedFields[plan.positions[i]] = contactImportChanges(item, existing[item.Email])
		}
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
