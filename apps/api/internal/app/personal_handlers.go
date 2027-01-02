package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

type MailboxApplyOptions struct {
	Enabled          bool     `json:"enabled"`
	Domains          []Domain `json:"domains"`
	ReservedPrefixes []string `json:"reservedPrefixes,omitempty"`
}

func (a *App) handleMailboxApplyOptions(w http.ResponseWriter, r *http.Request) {
	cfg := a.config()
	domains, err := a.mailboxApplyDomains(r.Context(), cfg)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load domains")
		return
	}
	respondJSON(w, http.StatusOK, MailboxApplyOptions{
		Enabled:          cfg.UserMailboxApplyEnabled,
		Domains:          domains,
		ReservedPrefixes: parseReservedPrefixes(cfg.ReservedMailboxPrefixes),
	})
}

func (a *App) handleApplyMailbox(w http.ResponseWriter, r *http.Request) {
	if !a.config().UserMailboxApplyEnabled {
		respondError(w, http.StatusForbidden, "当前未开放邮箱申请")
		return
	}
	user := currentUser(r)
	var req struct {
		DomainID    string `json:"domainId"`
		LocalPart   string `json:"localPart"`
		DisplayName string `json:"displayName"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	domainID := strings.TrimSpace(req.DomainID)
	if domainID == "" {
		badRequest(w, errors.New("请选择域名"))
		return
	}
	localPart, err := requireCleanLocalPart(req.LocalPart)
	if err != nil {
		badRequest(w, err)
		return
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if err := validateDisplayText(displayName, 0, false); err != nil {
		badRequest(w, errors.New("displayName contains disallowed characters"))
		return
	}
	if len([]rune(displayName)) > 80 {
		badRequest(w, errors.New("displayName must be at most 80 characters"))
		return
	}
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	cfg := a.config()
	if !cfg.UserMailboxApplyEnabled || !slices.Contains(cleanIDList(strings.Split(cfg.UserMailboxDomainIDs, ",")), domainID) {
		respondError(w, http.StatusForbidden, "该域名不可用")
		return
	}
	if slices.Contains(parseReservedPrefixes(cfg.ReservedMailboxPrefixes), localPart) {
		respondError(w, http.StatusForbidden, "localPart is reserved")
		return
	}
	// Take the same user lock as password changes before reading grants or
	// counting mailboxes. A reset must include this mailbox or precede it.
	query := "SELECT password_hash,role,mailbox_quota_bonus FROM users WHERE id=? AND disabled=0"
	switch cfg.DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	fresh := &User{ID: user.ID}
	var passwordHash string
	err = tx.QueryRowContext(ctx, query, user.ID).Scan(&passwordHash, &fresh.Role, &fresh.MailboxQuotaBonus)
	if errors.Is(err, sql.ErrNoRows) {
		w.Header().Set("X-BlueMail-Session", "expired")
		respondError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	if _, ok := a.requireSessionTx(w, r, tx, user.ID); !ok {
		return
	}
	if err := a.attachUserGrants(ctx, tx, fresh); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load permissions")
		return
	}
	if !userHasPermission(fresh, PermissionMailboxApply) {
		respondError(w, http.StatusForbidden, "permission required")
		return
	}
	// Preserve the duplicate-address response even when today's quota is full.
	var existing int
	err = tx.QueryRowContext(ctx, "SELECT 1 FROM mailboxes WHERE domain_id=? AND local_part=?", domainID, localPart).Scan(&existing)
	if err == nil {
		respondError(w, http.StatusConflict, "该邮箱地址已被占用")
		return
	}
	if !errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusInternalServerError, "failed to check mailbox")
		return
	}
	mailboxID, err := a.createMailboxWithPasswordHashTx(ctx, tx, user.ID, domainID, localPart, displayName, passwordHash, 1024, "active", fresh)
	if err != nil {
		if errors.Is(err, errInactiveDomain) {
			respondError(w, http.StatusForbidden, "该域名不可用")
			return
		}
		if errors.Is(err, errInvalidMailboxLocalPart) || errors.Is(err, errReservedMailboxLocalPart) {
			badRequest(w, err)
			return
		}
		if errors.Is(err, errMailboxAddressIsLogin) || errors.Is(err, errMailboxAddressIsAlias) {
			respondError(w, http.StatusConflict, err.Error())
			return
		}
		if errors.Is(err, errMailboxCountLimitReached) {
			respondError(w, http.StatusConflict, mailboxCountLimitMessage())
			return
		}
		if errors.Is(err, errMailboxDailyLimitReached) {
			respondError(w, http.StatusTooManyRequests, mailboxDailyLimitMessage(fresh))
			return
		}
		if isUniqueViolation(err) {
			respondError(w, http.StatusConflict, "该邮箱地址已被占用")
			return
		}
		a.log.Error("failed to create applied mailbox", "user", user.ID, "domain", domainID, "local_part", localPart, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create mailbox")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create mailbox")
		return
	}
	mailbox, err := a.mailboxByID(r.Context(), mailboxID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load mailbox")
		return
	}
	respondJSON(w, http.StatusCreated, mailbox)
}

func (a *App) mailboxApplyDomains(ctx context.Context, cfg *Config) ([]Domain, error) {
	if !cfg.UserMailboxApplyEnabled {
		return []Domain{}, nil
	}
	ids := cleanIDList(strings.Split(cfg.UserMailboxDomainIDs, ","))
	items := make([]Domain, 0, len(ids))
	// IN does not preserve the configured order. Restore it within each batch
	// and skip missing or disabled domains without fetching private keys.
	for batch := range slices.Chunk(ids, 500) {
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := a.db.QueryContext(ctx, `SELECT id,name,status,dkim_selector,dkim_public_key,dns_status,dns_checked_at,created_at
   FROM domains WHERE status='active' AND id IN (?`+strings.Repeat(",?", len(batch)-1)+")", args...)
		if err != nil {
			return nil, err
		}
		byID := make(map[string]Domain, len(batch))
		for rows.Next() {
			domain, err := scanDomain(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			byID[domain.ID] = domain
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		for _, id := range batch {
			if domain, ok := byID[id]; ok {
				items = append(items, domain)
			}
		}
	}
	return items, nil
}

type contactView struct {
	Contact
	Revision string `json:"revision,omitempty"`
}

const contactListBlockSize = 256

// Bind revisions to the owner, identity and visible fields, even if the
// database clock does not advance between two edits.
func contactRevision(item Contact) string {
	data, _ := json.Marshal(item)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validContactRevision(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (a *App) handleListContacts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := currentUser(r)
	page, err := parseAdminListParams(r, "hasNote", "sortBy", "sortOrder", "includeRevision")
	if err != nil {
		badRequest(w, err)
		return
	}
	withRevision := page.values.Get("includeRevision") == "true"
	if page.values.Has("includeRevision") && !withRevision && page.values.Get("includeRevision") != "false" {
		badRequest(w, errors.New("includeRevision must be true or false"))
		return
	}
	q := strings.TrimSpace(page.values.Get("q"))
	if len([]rune(q)) > 200 {
		badRequest(w, errors.New("search query is too long"))
		return
	}
	query := contactSelect
	args := []any{user.ID}
	if q != "" {
		like := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(q) + "%"
		query += " AND " + contactSearchPredicate(a.config().DBDriver)
		args = append(args, like, like, like)
	}
	switch page.values.Get("hasNote") {
	case "":
	case "true":
		query += " AND note<>''"
	case "false":
		query += " AND note=''"
	default:
		badRequest(w, errors.New("hasNote must be true or false"))
		return
	}
	order := " ASC"
	switch page.values.Get("sortOrder") {
	case "", "asc":
	case "desc":
		order = " DESC"
	default:
		badRequest(w, errors.New("sortOrder must be asc or desc"))
		return
	}
	switch page.values.Get("sortBy") {
	case "", "name":
		query += " ORDER BY LOWER(name)" + order + ",LOWER(email)" + order + ",id" + order
	case "email":
		query += " ORDER BY LOWER(email)" + order + ",id" + order
	default:
		badRequest(w, errors.New("sortBy must be name or email"))
		return
	}
	// The composer reads the full address book unless pagination is requested.
	query, args = page.pageSQL(query, args)
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load contacts")
		return
	}
	defer rows.Close()
	items := []contactView{}
	var itemRefs []*contactView
	var block []contactView
	for rows.Next() {
		item, err := scanContact(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan contacts")
			return
		}
		if page.limit == 0 && len(items) == contactListBlockSize {
			// Keep small lists unchanged. For a full address book, grow only
			// the pointer list; each backing block stays at a fixed capacity.
			if itemRefs == nil {
				itemRefs = make([]*contactView, len(items), 2*len(items))
				for i := range items {
					itemRefs[i] = &items[i]
				}
			}
			if len(block) == cap(block) {
				block = make([]contactView, 0, contactListBlockSize)
			}
			block = append(block, contactView{Contact: item})
			itemRefs = append(itemRefs, &block[len(block)-1])
		} else {
			items = append(items, contactView{Contact: item})
		}
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	if err := rows.Close(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	if itemRefs != nil {
		if withRevision {
			for _, item := range itemRefs {
				item.Revision = contactRevision(item.Contact)
			}
		}
		respondJSON(w, http.StatusOK, map[string]any{"items": itemRefs})
		return
	}
	if withRevision {
		for i := range items {
			items[i].Revision = contactRevision(items[i].Contact)
		}
	}
	if page.limit > 0 {
		respondAdminPage(w, items, page.limit)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

type contactFields struct {
	Name  *string `json:"name"`
	Email *string `json:"email"`
	Note  *string `json:"note"`
}

// Contacts are recipients, including external addresses. Keep the address
// book's lowercase lookup keys, but never strip punctuation from local parts.
func contactEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if strings.ContainsAny(raw, "\r\n") || strings.IndexFunc(email, unicode.IsSpace) >= 0 ||
		validateDisplayText(email, 320, false) != nil || normalizeRecipientAddress(email) != email || !validRecipientAddress(email) {
		return "", errors.New("invalid email")
	}
	return email, nil
}

// The fallback must fit every valid address, including an explicit vCard FN.
func contactNameLimit(name, email string) int {
	if name == email {
		return 320
	}
	return 120
}

func (f contactFields) apply(item Contact) (Contact, error) {
	if f.Email != nil {
		email, err := contactEmail(*f.Email)
		if err != nil {
			return Contact{}, err
		}
		if item.Name == item.Email {
			item.Name = ""
		}
		item.Email = email
	}
	if item.Email == "" {
		return Contact{}, errors.New("invalid email")
	}
	if f.Name != nil {
		item.Name = strings.TrimSpace(*f.Name)
	}
	if item.Name == "" {
		item.Name = item.Email
	}
	if err := validateDisplayText(item.Name, contactNameLimit(item.Name, item.Email), false); err != nil {
		return Contact{}, errors.New("name contains disallowed characters or is too long")
	}
	if f.Note != nil {
		item.Note = strings.TrimSpace(*f.Note)
	}
	if err := validateDisplayText(item.Note, 2000, true); err != nil {
		return Contact{}, errors.New("note contains disallowed characters or is too long")
	}
	return item, nil
}

const contactSelect = "SELECT id,user_id,name,email,note,created_at FROM contacts WHERE user_id=?"
const contactInsert = "INSERT INTO contacts(id,user_id,name,email,note,created_at,updated_at) VALUES "
const contactValues = "(?,?,?,?,?,?,?)"

// Always check an edit or delete guard inside the authenticated write transaction.
func (a *App) lockContact(w http.ResponseWriter, r *http.Request, tx *sql.Tx, userID, id, revision string) (Contact, bool) {
	item, err := scanContact(tx.QueryRowContext(r.Context(), contactSelect+" AND id=?"+a.permissionGroupWriteLock(), userID, id))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		respondError(w, http.StatusNotFound, "contact not found")
	case err != nil:
		respondError(w, http.StatusInternalServerError, "failed to load contact")
	case revision != "" && revision != contactRevision(item):
		respondError(w, http.StatusConflict, "contact changed, reload and try again")
	default:
		return item, true
	}
	return Contact{}, false
}

// POST without an ID retains the original email upsert. An explicit ID edits
// only that record, including its address, and never creates a replacement.
func (a *App) handleCreateContact(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		contactImportRequest
		contactFields
		ID         json.RawMessage `json:"id"`
		Revision   json.RawMessage `json:"revision"`
		CreateOnly json.RawMessage `json:"createOnly"`
	}
	if err := decodeJSONWithLimit(r, &req, 4<<20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		badRequest(w, err)
		return
	}
	if req.PreviewRevision != nil || req.VCard != nil || req.CSV != nil || req.Items != nil || req.OnConflict != "" || req.DryRun != nil {
		if req.ID != nil || req.Revision != nil || req.CreateOnly != nil || req.contactFields != (contactFields{}) {
			badRequest(w, errors.New("cannot combine contact import and single save"))
			return
		}
		a.importContacts(w, r, req.contactImportRequest)
		return
	}
	var id string
	if req.ID != nil && (json.Unmarshal(req.ID, &id) != nil || id == "" || len(id) > 64 || strings.TrimSpace(id) != id || strings.ContainsRune(id, 0) || req.contactFields == (contactFields{})) {
		badRequest(w, errors.New("invalid contact edit"))
		return
	}
	var revision string
	if req.Revision != nil && (id == "" || json.Unmarshal(req.Revision, &revision) != nil || !validContactRevision(revision)) {
		badRequest(w, errors.New("invalid contact revision"))
		return
	}
	var createOnly *bool
	if req.CreateOnly != nil && (id != "" || json.Unmarshal(req.CreateOnly, &createOnly) != nil || createOnly == nil) {
		badRequest(w, errors.New("invalid createOnly for contact"))
		return
	}
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailContacts)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	ctx := r.Context()
	var existing Contact
	if id != "" {
		var ok bool
		existing, ok = a.lockContact(w, r, tx, user.ID, id, revision)
		if !ok {
			return
		}
	}
	item, err := req.apply(existing)
	if err != nil {
		badRequest(w, err)
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	status := http.StatusCreated
	lookup, key := " AND email=?", item.Email
	if id != "" {
		lookup, key = " AND id=?", id
		status = http.StatusOK
		_, err = tx.ExecContext(ctx, "UPDATE contacts SET name=?,email=?,note=?,updated_at=? WHERE user_id=? AND id=?", item.Name, item.Email, item.Note, now, user.ID, id)
	} else if createOnly != nil && *createOnly {
		item.ID = newID("ctc")
		lookup, key = " AND id=?", item.ID
		_, err = tx.ExecContext(ctx, contactInsert+contactValues, item.ID, user.ID, item.Name, item.Email, item.Note, now, now)
	} else {
		query := upsertSQL(a.config().DBDriver, contactInsert+contactValues, "(user_id,email)",
			"name=excluded.name,note=excluded.note,updated_at=excluded.updated_at",
			"name=VALUES(name),note=VALUES(note),updated_at=VALUES(updated_at)")
		_, err = tx.ExecContext(ctx, query, newID("ctc"), user.ID, item.Name, item.Email, item.Note, now, now)
	}
	if isUniqueViolation(err) {
		respondError(w, http.StatusConflict, "contact email already in use")
		return
	}
	// MySQL may report zero rows for a no-op. Verify the actual values
	// for both edit paths before committing and returning the stored row.
	var saved Contact
	if err == nil {
		saved, err = scanContact(tx.QueryRowContext(ctx, contactSelect+lookup, user.ID, key))
	}
	if err != nil || saved.Email != item.Email || saved.Name != item.Name || saved.Note != item.Note {
		respondError(w, http.StatusInternalServerError, "failed to save contact")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save contact") {
		return
	}
	respondJSON(w, status, contactView{Contact: saved, Revision: contactRevision(saved)})
}

// Use the same account and session locks as saves, even for a single DELETE.
func (a *App) deletePersonalItem(w http.ResponseWriter, r *http.Request, permission, query, name string) {
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, permission)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	a.deleteLockedPersonalItem(w, r, tx, session, user.ID, query, name)
}

func (a *App) deleteLockedPersonalItem(w http.ResponseWriter, r *http.Request, tx *sql.Tx, session lockedSession, userID, query, name string) {
	res, err := tx.ExecContext(r.Context(), query, chi.URLParam(r, "id"), userID)
	var n int64
	if err == nil {
		n, err = res.RowsAffected()
	}
	if err == nil && n == 0 {
		respondError(w, http.StatusNotFound, name+" not found")
		return
	}
	if err != nil || n != 1 {
		respondError(w, http.StatusInternalServerError, "failed to delete "+name)
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to delete "+name) {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleDeleteContact(w http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["revision"]) > 1 || (q.Has("revision") && !validContactRevision(q.Get("revision"))) {
		badRequest(w, errors.New("invalid contact revision"))
		return
	}
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailContacts)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if revision := q.Get("revision"); revision != "" {
		if _, ok := a.lockContact(w, r, tx, user.ID, chi.URLParam(r, "id"), revision); !ok {
			return
		}
	}
	a.deleteLockedPersonalItem(w, r, tx, session, user.ID, "DELETE FROM contacts WHERE id=? AND user_id=?", "contact")
}

func (a *App) handleListSignatures(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,mailbox_id,name,content,is_default,created_at,updated_at FROM mail_signatures WHERE user_id=?`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load signatures")
		return
	}
	defer rows.Close()
	items := []MailSignature{}
	for rows.Next() {
		item, err := scanSignature(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan signatures")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	// RFC3339Nano text can use different fractional widths and time zones.
	slices.SortFunc(items, func(left, right MailSignature) int {
		if left.IsDefault != right.IsDefault {
			if left.IsDefault {
				return -1
			}
			return 1
		}
		if order := right.UpdatedAt.Compare(left.UpdatedAt); order != 0 {
			return order
		}
		return right.CreatedAt.Compare(left.CreatedAt)
	})
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

const signatureSelect = "SELECT id,user_id,mailbox_id,name,content,is_default,created_at,updated_at FROM mail_signatures WHERE id=? AND user_id=?"

func (a *App) lockSignature(w http.ResponseWriter, r *http.Request, tx *sql.Tx, id string) (MailSignature, bool) {
	item, err := scanSignature(tx.QueryRowContext(r.Context(), signatureSelect+a.permissionGroupWriteLock(), id, currentUser(r).ID))
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "signature not found")
		return item, false
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load signature")
		return item, false
	}
	return item, true
}

// The account lock serializes even the first default in an empty scope.
// Verify both sides of a switch before commit. RowsAffected alone cannot
// distinguish a skipped write from a valid no-op on MySQL.
func (a *App) saveSignature(w http.ResponseWriter, r *http.Request, tx *sql.Tx, session lockedSession, want MailSignature) {
	ctx := r.Context()
	now := a.now().UTC().Format(time.RFC3339Nano)
	if want.IsDefault {
		if _, err := tx.ExecContext(ctx, "UPDATE mail_signatures SET is_default=0, updated_at=? WHERE user_id=? AND mailbox_id=? AND is_default=1 AND id<>?", now, want.UserID, want.MailboxID, want.ID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update default signature")
			return
		}
	}
	status := http.StatusOK
	var err error
	if want.ID == "" {
		status = http.StatusCreated
		want.ID = newID("sig")
		_, err = tx.ExecContext(ctx, "INSERT INTO mail_signatures(id,user_id,mailbox_id,name,content,is_default,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)",
			want.ID, want.UserID, want.MailboxID, want.Name, want.Content, boolInt(want.IsDefault), now, now)
	} else {
		_, err = tx.ExecContext(ctx, "UPDATE mail_signatures SET mailbox_id=?, name=?, content=?, is_default=?, updated_at=? WHERE id=? AND user_id=?",
			want.MailboxID, want.Name, want.Content, boolInt(want.IsDefault), now, want.ID, want.UserID)
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save signature")
		return
	}
	query := signatureSelect
	args := []any{want.ID, want.UserID}
	if want.IsDefault {
		query += " AND NOT EXISTS (SELECT 1 FROM mail_signatures peer WHERE peer.user_id=? AND peer.mailbox_id=? AND peer.is_default=1 AND peer.id<>?)"
		args = append(args, want.UserID, want.MailboxID, want.ID)
	}
	item, err := scanSignature(tx.QueryRowContext(ctx, query, args...))
	if err != nil || item.MailboxID != want.MailboxID || item.Name != want.Name || item.Content != want.Content || item.IsDefault != want.IsDefault {
		respondError(w, http.StatusInternalServerError, "failed to save signature")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save signature") {
		return
	}
	respondJSON(w, status, item)
}

func (a *App) handleCreateSignature(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID string `json:"mailboxId"`
		Name      string `json:"name"`
		Content   string `json:"content"`
		IsDefault bool   `json:"isDefault"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailSignatures)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	mailboxID, name, content, ok := a.normalizeSignatureInput(w, r, tx, req.MailboxID, req.Name, req.Content)
	if !ok {
		return
	}
	a.saveSignature(w, r, tx, session, MailSignature{UserID: user.ID, MailboxID: mailboxID, Name: name, Content: content, IsDefault: req.IsDefault})
}

func (a *App) handleUpdateSignature(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// 部分更新：省略的字段保持原值。以前用非指针字段，API/脚本只改名字时
	// isDefault 会被当成 false 写回（默认签名被静默清掉），省略 mailboxId
	// 则把邮箱签名变成全局签名。
	var req struct {
		MailboxID *string `json:"mailboxId"`
		Name      *string `json:"name"`
		Content   *string `json:"content"`
		IsDefault *bool   `json:"isDefault"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailSignatures)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	existing, ok := a.lockSignature(w, r, tx, id)
	if !ok {
		return
	}
	rawMailboxID, rawName, rawContent := existing.MailboxID, existing.Name, existing.Content
	if req.MailboxID != nil {
		rawMailboxID = *req.MailboxID
	}
	if req.Name != nil {
		rawName = *req.Name
	}
	if req.Content != nil {
		rawContent = *req.Content
	}
	mailboxID, name, content, ok := a.normalizeSignatureInput(w, r, tx, rawMailboxID, rawName, rawContent)
	if !ok {
		return
	}
	isDefault := existing.IsDefault
	if req.IsDefault != nil {
		isDefault = *req.IsDefault
	}
	a.saveSignature(w, r, tx, session, MailSignature{ID: id, UserID: user.ID, MailboxID: mailboxID, Name: name, Content: content, IsDefault: isDefault})
}

func (a *App) handleDeleteSignature(w http.ResponseWriter, r *http.Request) {
	a.deletePersonalItem(w, r, PermissionMailSignatures, "DELETE FROM mail_signatures WHERE id=? AND user_id=?", "signature")
}

func (a *App) handleSetDefaultSignature(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	tx, _, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailSignatures)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	item, ok := a.lockSignature(w, r, tx, id)
	if !ok || item.MailboxID != "" && !a.lockShareMailboxTx(w, r, tx, item.MailboxID) {
		return
	}
	item.IsDefault = true
	a.saveSignature(w, r, tx, session, item)
}

func (a *App) handleDefaultSignature(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId"))
	item, err := a.defaultSignatureForMailbox(r.Context(), user.ID, mailboxID)
	if errors.Is(err, errNotFound) {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		respondJSON(w, http.StatusOK, map[string]any{"signature": nil})
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load signature")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"signature": item})
}

// A stop-processing rule must take effect at the position shown in the list.
// Older RFC3339Nano strings can sort out of order within the same second.
func sortRulesByExecutionOrder(rules []MailRule) {
	slices.SortFunc(rules, func(left, right MailRule) int {
		if cmp := left.CreatedAt.Compare(right.CreatedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(left.ID, right.ID)
	})
}

func (a *App) handleListRules(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at FROM mail_rules WHERE user_id=?`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load rules")
		return
	}
	defer rows.Close()
	items := []MailRule{}
	for rows.Next() {
		item, err := scanRule(rows)
		if err != nil && !errors.Is(err, errInvalidStoredRule) {
			respondError(w, http.StatusInternalServerError, "failed to scan rules")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	sortRulesByExecutionOrder(items)
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// Read delivery settings through the rule transaction. A preflight check on
// a.db would let a concurrent edit invalidate a destination before the insert.
func (a *App) lockRuleDeliveryTargets(w http.ResponseWriter, r *http.Request, tx *sql.Tx, user *User, telegram bool, recipients []string) bool {
	if !telegram && len(recipients) == 0 {
		return true
	}
	canRead := userHasPermission(user, PermissionMailAccess) && userHasPermission(user, PermissionMailRead)
	if telegram && !canRead {
		respondError(w, http.StatusForbidden, "Telegram 通知规则需要邮箱访问和读取邮件权限")
		return false
	}
	if len(recipients) > 0 && (!canRead || !userHasPermission(user, PermissionMailSend)) {
		respondError(w, http.StatusForbidden, "转发规则需要同时拥有发信、邮箱访问和读取邮件权限")
		return false
	}
	if telegram {
		var found int
		query := "SELECT 1 FROM telegram_notification_settings WHERE user_id=? AND enabled=1 AND bot_token_ciphertext<>'' AND chat_id<>''"
		err := tx.QueryRowContext(r.Context(), query+a.permissionGroupWriteLock(), user.ID).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) || strings.TrimSpace(a.config().NotificationSecretKey) == "" {
			badRequest(w, errors.New("Telegram notifications must be configured and enabled first"))
			return false
		}
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to check Telegram settings")
			return false
		}
	}
	if len(recipients) == 0 {
		return true
	}
	// Batch the same owner-scoped keys and state checks used at delivery.
	keys := make([]string, len(recipients))
	for i, email := range recipients {
		keys[i] = forwardAddressSettingKey(user.ID, forwardAddressID(email))
	}
	values, err := a.readSettingValuesWith(r.Context(), tx, keys, true)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to check forward address verification")
		return false
	}
	for i, email := range recipients {
		raw, ok := values[keys[i]]
		if !ok {
			badRequest(w, errors.New("forward address must be verified first"))
			return false
		}
		state, err := decodeForwardAddressState(forwardAddressID(email), raw)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to check forward address verification")
			return false
		}
		if state.VerifiedAt == "" || !strings.EqualFold(state.Email, email) {
			badRequest(w, errors.New("forward address must be verified first"))
			return false
		}
	}
	return true
}

func (a *App) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID       string              `json:"mailboxId"`
		Name            string              `json:"name"`
		MatchMode       string              `json:"matchMode"`
		Conditions      []MailRuleCondition `json:"conditions"`
		Actions         []MailRuleAction    `json:"actions"`
		FromContains    string              `json:"fromContains"`
		SubjectContains string              `json:"subjectContains"`
		Action          string              `json:"action"`
		ApplyToExisting bool                `json:"applyToExisting"`
		StopProcessing  bool                `json:"stopProcessing"`
		Enabled         *bool               `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mailboxID := strings.TrimSpace(req.MailboxID)
	if mailboxID == "all" {
		mailboxID = ""
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "收件规则"
	}
	if utf8.RuneCountInString(name) > 255 {
		badRequest(w, errors.New("rule name must be at most 255 characters"))
		return
	}
	if !validRuleMatchMode(req.MatchMode) {
		badRequest(w, errors.New("invalid match mode"))
		return
	}
	matchMode := normalizeRuleMatchMode(req.MatchMode)
	if err := validateRuleConditionInputs(req.Conditions); err != nil {
		badRequest(w, err)
		return
	}
	conditions, droppedConditions := normalizeRuleConditionsCount(req.Conditions, req.FromContains, req.SubjectContains)
	if droppedConditions > 0 {
		badRequest(w, errors.New("rule condition contains an unsupported field, operator, or empty value"))
		return
	}
	if len(conditions) == 0 {
		badRequest(w, errors.New("rule condition is required"))
		return
	}
	actions, droppedActions := normalizeRuleActionsCount(req.Actions, req.Action)
	if droppedActions > 0 {
		badRequest(w, errors.New("rule action is invalid"))
		return
	}
	if len(actions) == 0 {
		badRequest(w, errors.New("rule action is required"))
		return
	}
	if err := normalizeRuleLabelNames(actions); err != nil {
		badRequest(w, err)
		return
	}
	if err := validateRuleMoveTargets(actions); err != nil {
		badRequest(w, err)
		return
	}
	recipients := ruleForwardRecipients(actions)
	if len(recipients) > maxRuleForwardRecipients {
		badRequest(w, fmt.Errorf("at most %d forward recipients are allowed", maxRuleForwardRecipients))
		return
	}
	conditionsJSON, err := json.Marshal(conditions)
	if err != nil {
		badRequest(w, err)
		return
	}
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailRules)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if mailboxID != "" && !a.lockShareMailboxTx(w, r, tx, mailboxID) {
		return
	}
	if !a.lockRuleDeliveryTargets(w, r, tx, user, ruleHasAction(actions, "telegram"), recipients) {
		return
	}
	resolved, err := a.resolveRuleLabelTargets(r.Context(), tx, user.ID, mailboxID, actions)
	if err != nil {
		if errors.Is(err, errRuleLabelNotFound) {
			badRequest(w, err)
			return
		}
		a.log.Error("failed to validate rule label target", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to validate rule label")
		return
	}
	actions = resolved
	actionsJSON, err := json.Marshal(actions)
	if err != nil {
		badRequest(w, err)
		return
	}
	fromContains := legacyConditionValue(conditions, "from")
	subjectContains := legacyConditionValue(conditions, "subject")
	action := actions[0].Type
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	id := newID("rule")
	now := messageTimestamp(a.now())
	_, err = tx.ExecContext(r.Context(), `INSERT INTO mail_rules(id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, user.ID, mailboxID, name, matchMode, string(conditionsJSON), string(actionsJSON), fromContains, subjectContains, action, boolInt(req.ApplyToExisting), boolInt(req.StopProcessing), boolInt(enabled), now, now)
	if err != nil {
		a.log.Error("failed to create mail rule", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to create rule")
		return
	}
	// Never change existing mail for an insert that was skipped or rewritten.
	// Commit before the scan, which needs the SQLite connection and can touch Maildir.
	row := tx.QueryRowContext(r.Context(), "SELECT id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at FROM mail_rules WHERE id=? AND user_id=? AND conditions_json=? AND actions_json=?", id, user.ID, string(conditionsJSON), string(actionsJSON))
	item, err := scanRule(row)
	if err != nil || item.MailboxID != mailboxID || item.Name != name || item.MatchMode != matchMode || item.Action != action ||
		item.FromContains != fromContains || item.SubjectContains != subjectContains || item.ApplyToExisting != req.ApplyToExisting ||
		item.StopProcessing != req.StopProcessing || item.Enabled != enabled {
		respondError(w, http.StatusInternalServerError, "failed to save rule")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save rule") {
		return
	}
	if item.ApplyToExisting && item.Enabled {
		var applyErr error
		item.AppliedExistingCount, item.AppliedExistingFailed, applyErr = a.applyRuleToExistingMessages(r.Context(), user.ID, item.MailboxID, item)
		if applyErr != nil {
			a.log.Warn("failed to apply rule to existing messages", "rule", id, "applied", item.AppliedExistingCount, "failed", item.AppliedExistingFailed, "error", applyErr)
		}
	}
	respondJSON(w, http.StatusCreated, item)
}

func (a *App) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	ruleID := chi.URLParam(r, "id")
	ctx := r.Context()
	// 删规则必须连带撤掉它已经排下的副作用：信件到达时规则会先插一条
	// Telegram 推送和一条转发，用户删掉规则后这些队列项仍然会照发，
	// 而且界面上再也没有任何入口能取消它们。
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailRules)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM mail_rules WHERE id=? AND user_id=?`, ruleID, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete rule")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "rule not found")
		return
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM telegram_notification_outbox WHERE rule_id=? AND delivered_at IS NULL`, ruleID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cancel queued notifications")
		return
	}
	now := queueTimestamp(a.now().UTC())
	// sending 的条目可能有 SMTP 会话正在跑，交给它自己跑完；只撤还没开始的。
	if _, err := tx.ExecContext(ctx, `UPDATE send_queue SET status=?,updated_at=?,last_error=? WHERE source=? AND status IN (?,?)`,
		sendQueueStatusCanceled, now, "rule deleted", ruleForwardSource(ruleID), sendQueueStatusQueued, sendQueueStatusFailed); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cancel queued forwards")
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to delete rule") {
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleListBlockedSenders(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,mailbox_id,email,reason,created_at FROM blocked_senders WHERE user_id=? ORDER BY created_at DESC`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load blocked senders")
		return
	}
	defer rows.Close()
	items := []BlockedSender{}
	for rows.Next() {
		item, err := scanBlockedSender(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan blocked senders")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateBlockedSender(w http.ResponseWriter, r *http.Request) {
	a.saveSenderRule(w, r, false)
}

func (a *App) saveSenderRule(w http.ResponseWriter, r *http.Request, allow bool) {
	var req struct {
		MailboxID string `json:"mailboxId"`
		Email     string `json:"email"`
		Reason    string `json:"reason"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mailboxID := strings.TrimSpace(req.MailboxID)
	if mailboxID == "all" {
		mailboxID = ""
	}
	email, emailErr := normalizeEmailStrict(req.Email)
	// 以前只查「含 @」，`a@b@c`、`x@` 这类能存进名单；匹配用的是
	// normalizeEmail(from) 精确比较，这种条目永远命中不了。
	if emailErr != nil || !validRecipientAddress(email) {
		badRequest(w, errors.New("invalid email"))
		return
	}
	// Serialize opposite writes for the same account, including account-wide
	// rules that overlap a mailbox-specific rule. Only publish after commit.
	ctx := r.Context()
	tx, user, session := a.beginAdminSessionWriteWithSession(w, r, PermissionMailBlocked)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	if mailboxID != "" && !a.lockShareMailboxTx(w, r, tx, mailboxID) {
		return
	}
	table, opposite, prefix := "blocked_senders", "allowed_senders", "blk"
	if allow {
		table, opposite, prefix = opposite, table, "alw"
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	query := upsertSQL(a.config().DBDriver, "INSERT INTO "+table+"(id,user_id,mailbox_id,email,reason,created_at,updated_at) VALUES(?,?,?,?,?,?,?)", "(user_id,mailbox_id,email)", "reason=excluded.reason,updated_at=excluded.updated_at", "reason=VALUES(reason),updated_at=VALUES(updated_at)")
	fail := func(err error) {
		a.log.Error("failed to save sender rule", "user", user.ID, "table", table, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to save sender rule")
	}
	if _, err := tx.ExecContext(ctx, query, newID(prefix), user.ID, mailboxID, email, strings.TrimSpace(req.Reason), now, now); err != nil {
		fail(err)
		return
	}
	removed, err := dropOppositeSenderRuleWith(ctx, tx, opposite, user.ID, mailboxID, email)
	if err != nil {
		fail(err)
		return
	}
	// A skipped delete must not publish conflicting inbound decisions.
	readback := "SELECT id,user_id,mailbox_id,email,reason,created_at FROM " + table + " WHERE user_id=? AND mailbox_id=? AND email=?" +
		" AND NOT EXISTS (SELECT 1 FROM " + opposite + " WHERE " + senderRuleOverlap + ")"
	row := tx.QueryRowContext(ctx, readback, user.ID, mailboxID, email, user.ID, email, mailboxID, mailboxID)
	item, err := scanBlockedSender(row)
	if err != nil {
		fail(err)
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save sender rule") {
		return
	}
	item.RemovedOpposite = removed
	if allow {
		respondJSON(w, http.StatusCreated, AllowedSender(item))
		return
	}
	respondJSON(w, http.StatusCreated, item)
}

func (a *App) handleDeleteBlockedSender(w http.ResponseWriter, r *http.Request) {
	a.deletePersonalItem(w, r, PermissionMailBlocked, "DELETE FROM blocked_senders WHERE id=? AND user_id=?", "blocked sender")
}

func (a *App) handleListAllowedSenders(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,mailbox_id,email,reason,created_at FROM allowed_senders WHERE user_id=? ORDER BY created_at DESC`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load allowed senders")
		return
	}
	defer rows.Close()
	items := []AllowedSender{}
	for rows.Next() {
		item, err := scanAllowedSender(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan allowed senders")
			return
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load items")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateAllowedSender(w http.ResponseWriter, r *http.Request) {
	a.saveSenderRule(w, r, true)
}

func (a *App) handleDeleteAllowedSender(w http.ResponseWriter, r *http.Request) {
	a.deletePersonalItem(w, r, PermissionMailBlocked, "DELETE FROM allowed_senders WHERE id=? AND user_id=?", "allowed sender")
}

// MailStatsSummary 是列表页用的轻量统计：邮件页只需要星标数等几个计数，
// 却不必为此拉整个「按文件夹」聚合（5000 封时那部分占 /me/stats 一半时间）。
type MailStatsSummary struct {
	TotalMessages   int64   `json:"totalMessages"`
	UnreadMessages  int64   `json:"unreadMessages"`
	StarredMessages int64   `json:"starredMessages"`
	StorageBytes    int64   `json:"storageBytes"`
	QuotaBytes      int64   `json:"quotaBytes"`
	QuotaUsedPct    float64 `json:"quotaUsedPct"`
}

// 单邮箱的星标数包含外部邮件，其余指标只计本地邮件。先限定可见邮箱，
// 再对邮件做无分组聚合，保留空邮箱的配额并避免逐封处理邮箱字段。
func (a *App) mailStatsSummary(ctx context.Context, userID, mailboxID string) (MailStatsSummary, error) {
	var out MailStatsSummary
	if mailboxID == "" {
		// 多邮箱视图的四项指标均只计本地邮件。
		err := a.db.QueryRowContext(ctx, `SELECT COUNT(*),
 COALESCE(SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END),0),
 COALESCE(SUM(CASE WHEN m.is_starred=1 THEN 1 ELSE 0 END),0),
 COALESCE(SUM(m.size_bytes),0)
 FROM mailboxes mb JOIN messages m ON m.mailbox_id=mb.id
 WHERE mb.user_id=? AND NOT EXISTS (SELECT 1 FROM external_imap_messages em
 WHERE em.local_message_id=m.id AND em.local_message_id<>'')`, userID).
			Scan(&out.TotalMessages, &out.UnreadMessages, &out.StarredMessages, &out.StorageBytes)
		return out, err
	}
	var quotaMB int64
	err := a.db.QueryRowContext(ctx, `WITH owned AS (
 SELECT mb.id,mb.quota_mb FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id
 WHERE mb.id=? AND mb.user_id=? AND mb.status='active' AND d.status='active'
 ) SELECT mb.quota_mb,mc.total,mc.unread,
 (SELECT COUNT(*) FROM messages s WHERE s.mailbox_id=mb.id AND s.is_starred=1),mc.bytes
 FROM owned mb CROSS JOIN (SELECT COUNT(*) AS total,
 COALESCE(SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END),0) AS unread,
 COALESCE(SUM(m.size_bytes),0) AS bytes
 FROM messages m WHERE m.mailbox_id=(SELECT id FROM owned) AND `+a.localStatsMessageSQL()+`) mc`, mailboxID, userID).
		Scan(&quotaMB, &out.TotalMessages, &out.UnreadMessages, &out.StarredMessages, &out.StorageBytes)
	if err != nil {
		return out, err
	}
	out.QuotaBytes = mailboxStorageQuotaBytes(quotaMB)
	if out.QuotaBytes > 0 {
		out.QuotaUsedPct = float64(out.StorageBytes) / float64(out.QuotaBytes) * 100
	}
	return out, nil
}

func respondMailStatsError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	respondError(w, http.StatusInternalServerError, "failed to load stats")
}

func (a *App) handleMailStatsSummary(w http.ResponseWriter, r *http.Request) {
	out, err := a.mailStatsSummary(r.Context(), currentUser(r).ID, strings.TrimSpace(r.URL.Query().Get("mailboxId")))
	if err != nil {
		respondMailStatsError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, out)
}

func (a *App) handleMailStats(w http.ResponseWriter, r *http.Request) {
	stats, err := a.mailStats(r.Context(), a.db, currentUser(r).ID, strings.TrimSpace(r.URL.Query().Get("mailboxId")))
	if err != nil {
		respondMailStatsError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, stats)
}

type mailStatsQueryer interface {
	dbQueryer
	dbRowsQueryer
}

func (a *App) mailStats(ctx context.Context, db mailStatsQueryer, userID, mailboxID string) (MailStats, error) {
	stats, err := a.loadProfileFolderStats(ctx, db, userID, mailboxID)
	if err != nil {
		return stats, err
	}
	// Only SQLite stores interception history. Count distinct messages even
	// when a message has multiple reasons or has already been deleted.
	hasInterceptionHistory := a.config().DBDriver == databaseDriverSQLite
	if mailboxID != "" {
		// Recheck ownership after the folder query to reject concurrent transfers.
		// Single-mailbox stars include imported messages and use the star index.
		interceptions := "0"
		if hasInterceptionHistory {
			interceptions = "(SELECT COUNT(DISTINCT message_id) FROM spam_interceptions WHERE user_id=mb.user_id AND mailbox_id=mb.id)"
		}
		var quotaMB int64
		err = db.QueryRowContext(ctx, `SELECT mb.quota_mb,
 (SELECT COUNT(*) FROM messages s WHERE s.mailbox_id=mb.id AND s.is_starred=1),`+interceptions+`,
 att.total,att.bytes
 FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id CROSS JOIN (
 SELECT COUNT(*) AS total,COALESCE(SUM(a.size_bytes),0) AS bytes
 FROM attachments a JOIN messages m ON m.id=a.message_id
 WHERE m.mailbox_id=? AND `+a.localStatsMessageSQL()+`) att
 WHERE mb.id=? AND mb.user_id=? AND mb.status='active' AND d.status='active'`, mailboxID, mailboxID, userID).
			Scan(&quotaMB, &stats.StarredMessages, &stats.AutoSpamCount, &stats.AttachmentCount, &stats.AttachmentBytes)
		if err != nil {
			return stats, err
		}
		stats.QuotaBytes = mailboxStorageQuotaBytes(quotaMB)
		if stats.QuotaBytes > 0 {
			stats.QuotaUsedPct = float64(stats.StorageBytes) / float64(stats.QuotaBytes) * 100
		}
	} else {
		interceptions := "0"
		args := []any{userID}
		if hasInterceptionHistory {
			interceptions = "(SELECT COUNT(DISTINCT message_id) FROM spam_interceptions WHERE user_id=?)"
			args = []any{userID, userID}
		}
		err = db.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(SUM(a.size_bytes),0),`+interceptions+`
 FROM attachments a JOIN messages m ON m.id=a.message_id JOIN mailboxes mb ON mb.id=m.mailbox_id
 WHERE mb.user_id=? AND `+a.localStatsMessageSQL(), args...).Scan(&stats.AttachmentCount, &stats.AttachmentBytes, &stats.AutoSpamCount)
	}
	return stats, err
}

// Totals include unfiled local mail and local mail in hidden mirror folders.
// Both result sets reuse the same groups before applying folder visibility.
func (a *App) loadProfileFolderStats(ctx context.Context, db dbRowsQueryer, userID, mailboxID string) (MailStats, error) {
	scope := "SELECT id FROM mailboxes WHERE user_id=?"
	messageScope := "m.mailbox_id IN (SELECT id FROM scoped_mailboxes)"
	stars := "SUM(CASE WHEN m.is_starred=1 THEN 1 ELSE 0 END)"
	groupFolders := " GROUP BY f.name,f.role"
	counts := "COALESCE(SUM(g.total),0),COALESCE(SUM(g.unread),0),COALESCE(SUM(g.bytes),0)"
	totalsGuard := ""
	args := []any{userID}
	if mailboxID != "" {
		scope = `SELECT mb.id FROM mailboxes mb JOIN domains d ON d.id=mb.domain_id
 WHERE mb.id=? AND mb.user_id=? AND mb.status='active' AND d.status='active'`
		messageScope = "m.mailbox_id=(SELECT id FROM scoped_mailboxes)"
		stars = "0"
		groupFolders = ""
		counts = "COALESCE(g.total,0),COALESCE(g.unread,0),COALESCE(g.bytes,0)"
		totalsGuard = " HAVING EXISTS (SELECT 1 FROM scoped_mailboxes)"
		args = []any{mailboxID, userID}
	}
	stats := MailStats{ByFolder: []MailStatsFolderCount{}}
	rows, err := db.QueryContext(ctx, `WITH scoped_mailboxes AS (`+scope+`), grouped AS (
 SELECT m.mailbox_id,m.folder_id,COUNT(*) AS total,
 SUM(CASE WHEN m.is_read=0 THEN 1 ELSE 0 END) AS unread,SUM(m.size_bytes) AS bytes,`+stars+` AS starred
 FROM messages m WHERE `+messageScope+` AND `+a.localStatsMessageSQL()+`
 GROUP BY m.mailbox_id,m.folder_id
 ) SELECT 0 AS position_key,'' AS name,'' AS role,COALESCE(SUM(total),0),COALESCE(SUM(unread),0),
 COALESCE(SUM(bytes),0),COALESCE(SUM(starred),0) FROM grouped`+totalsGuard+`
 UNION ALL
 SELECT CASE f.role WHEN 'inbox' THEN 1 WHEN 'sent' THEN 2 WHEN 'drafts' THEN 3 WHEN 'archive' THEN 4 WHEN 'spam' THEN 5 WHEN 'trash' THEN 6 ELSE 99 END,
 f.name,f.role,`+counts+`,0 FROM folders f JOIN scoped_mailboxes mb ON mb.id=f.mailbox_id
 LEFT JOIN grouped g ON g.mailbox_id=f.mailbox_id AND g.folder_id=f.id
 WHERE NOT EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.local_folder_id=f.id)`+groupFolders+`
 ORDER BY position_key,name,role`, args...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()
	haveTotals := false
	for rows.Next() {
		var item MailStatsFolderCount
		var position int
		var starred int64
		if err := rows.Scan(&position, &item.Folder, &item.Role, &item.Count, &item.Unread, &item.Bytes, &starred); err != nil {
			return stats, err
		}
		if position == 0 {
			haveTotals = true
			stats.TotalMessages, stats.UnreadMessages, stats.StorageBytes, stats.StarredMessages = item.Count, item.Unread, item.Bytes, starred
		} else {
			stats.ByFolder = append(stats.ByFolder, item)
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}
	if !haveTotals {
		return stats, sql.ErrNoRows
	}
	return stats, nil
}

func (a *App) handleMailCleanup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MailboxID string `json:"mailboxId"`
		Target    string `json:"target"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mb, err := a.mailboxForCurrentUserWithID(r, req.MailboxID)
	if err != nil {
		respondProfileMailboxError(w, err)
		return
	}
	target := strings.TrimSpace(req.Target)
	affected := int64(0)
	switch target {
	case "empty-trash":
		affected, err = a.deleteMessagesInFolder(r.Context(), mb.ID, "Trash")
	case "empty-spam":
		affected, err = a.deleteMessagesInFolder(r.Context(), mb.ID, "Spam")
	case "archive-read-inbox":
		affected, err = a.archiveReadInbox(r.Context(), mb.ID)
	default:
		badRequest(w, errors.New("invalid cleanup target"))
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to cleanup messages")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "affected": affected})
}

func respondProfileMailboxError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	respondError(w, http.StatusInternalServerError, "failed to load mailbox")
}

type cleanupMessageVersion struct {
	id          string
	uid, modSeq int64
	hasFile     int
}

// SQLite can collect the rowids of a multi-row DELETE before running any
// triggers. Check each version at its own DELETE so an earlier deletion that
// restores a later message cannot remove that message too. Share the commit
// and folder update, and leave schedules and Maildir files to the normal path.
func (a *App) deleteProfileCleanupBatch(ctx context.Context, mailboxID, folderID string, batch []cleanupMessageVersion) bool {
	for i, v := range batch {
		if v.id == "" || (i > 0 && batch[i-1].id >= v.id) {
			return false
		}
		defer a.lockMaildirMessage(v.id)()
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return false
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `DELETE FROM messages WHERE id=? AND mailbox_id=? AND folder_id=? AND raw_path=''
  AND imap_uid=? AND imap_modseq=?
  AND NOT EXISTS (SELECT 1 FROM external_imap_messages WHERE local_message_id=messages.id)
  AND NOT EXISTS (SELECT 1 FROM scheduled_sends WHERE draft_id=messages.id)`)
	if err != nil {
		return false
	}
	defer stmt.Close()
	for _, v := range batch {
		res, err := stmt.ExecContext(ctx, v.id, mailboxID, folderID, v.uid, v.modSeq)
		if err != nil {
			return false
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return false
		}
	}
	var last int64
	if err := tx.QueryRowContext(ctx, `UPDATE folders SET highest_modseq=MAX(highest_modseq,0)+? WHERE id=? AND mailbox_id=? RETURNING highest_modseq`, len(batch), folderID, mailboxID).Scan(&last); err != nil || last < int64(len(batch)) {
		return false
	}
	if err := tx.Commit(); err != nil {
		return false
	}
	for _, v := range batch {
		a.removeMessageAttachmentDir(v.id)
	}
	return true
}

func (a *App) deleteMessagesInFolder(ctx context.Context, mailboxID, folder string) (int64, error) {
	folderID, err := a.ensureFolder(ctx, mailboxID, folder)
	if err != nil {
		return 0, err
	}
	// Keep the original selection until each message lock is acquired. A restore
	// or a new external mapping while the batch runs must survive local cleanup.
	where, eligible, args := clearFolderSelection(mailboxID, folderID, "", "")
	rows, err := a.db.QueryContext(ctx, "SELECT m.id,m.imap_uid,m.imap_modseq,CASE WHEN m.raw_path='' THEN 0 ELSE 1 END FROM messages m WHERE "+where+" AND "+eligible+" ORDER BY m.id", args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var selected []cleanupMessageVersion
	for rows.Next() {
		var v cleanupMessageVersion
		if err := rows.Scan(&v.id, &v.uid, &v.modSeq, &v.hasFile); err != nil {
			return 0, err
		}
		selected = append(selected, v)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	var deleted int64
	var firstErr error
	batchLocal := a.config().DBDriver == databaseDriverSQLite
	for start := 0; start < len(selected); {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		end := start + 1
		if batchLocal && selected[start].hasFile == 0 {
			for end < len(selected) && end-start < clearFolderBatchSize && selected[end].hasFile == 0 {
				end++
			}
		}
		group := selected[start:end]
		start = end
		if len(group) > 1 && a.deleteProfileCleanupBatch(ctx, mailboxID, folderID, group) {
			deleted += int64(len(group))
			continue
		}
		for _, v := range group {
			if err := ctx.Err(); err != nil {
				return deleted, err
			}
			msg := MailMessage{ID: v.id, MailboxID: mailboxID, FolderID: folderID, Folder: folder, IMAPUID: v.uid, IMAPModSeq: v.modSeq}
			err := a.permanentlyDeleteMessage(ctx, &msg)
			if errors.Is(err, errMessageSourceChanged) || errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			deleted++
		}
	}
	if deleted == 0 {
		return 0, firstErr
	}
	if firstErr != nil && a.log != nil {
		a.log.Warn("empty folder partially failed", "deleted", deleted, "total", len(selected), "error", firstErr)
	}
	return deleted, nil
}

func (a *App) archiveReadInbox(ctx context.Context, mailboxID string) (int64, error) {
	inboxID, err := a.ensureFolder(ctx, mailboxID, "Inbox")
	if err != nil {
		return 0, err
	}
	archiveID, err := a.ensureFolder(ctx, mailboxID, "Archive")
	if err != nil {
		return 0, err
	}
	where, eligible, args := clearFolderSelection(mailboxID, inboxID, "", "")
	rows, err := a.db.QueryContext(ctx, "SELECT m.id,m.imap_uid FROM messages m WHERE "+where+" AND m.is_read=1 AND "+eligible+" ORDER BY m.id", args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	type candidate struct {
		id  string
		uid int64
	}
	var selected []candidate
	for rows.Next() {
		var msg candidate
		if err := rows.Scan(&msg.id, &msg.uid); err != nil {
			return 0, err
		}
		selected = append(selected, msg)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	var moved int64
	var firstErr error
	scope := maildirMoveScope{localMessage: true, localTarget: true, requireRead: true}
	for _, msg := range selected {
		if err := ctx.Err(); err != nil {
			return moved, err
		}
		// Moving out and back changes the inbox UID. Flag changes keep it.
		scope.location = &maildirLocation{MailboxID: mailboxID, FolderID: inboxID, IMAPUID: msg.uid}
		err := a.moveMessageMaildirChecked(ctx, msg.id, archiveID, nil, scope)
		if errors.Is(err, errMessageSourceChanged) || errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			// 前几封已经挪走了，整批返回 0 会让界面说「归档 0 封」而实际动了 N 封。
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		moved++
	}
	if moved == 0 && firstErr != nil {
		return 0, firstErr
	}
	if firstErr != nil && a.log != nil {
		a.log.Warn("archive read inbox partially failed", "moved", moved, "total", len(selected), "error", firstErr)
	}
	return moved, nil
}

func scanContact(row messageSummaryScanner) (Contact, error) {
	var item Contact
	var created string
	err := row.Scan(&item.ID, &item.UserID, &item.Name, &item.Email, &item.Note, &created)
	item.CreatedAt = parseTime(created)
	return item, err
}

func scanSignature(row messageSummaryScanner) (MailSignature, error) {
	var item MailSignature
	var isDefault int
	var created, updated string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Name, &item.Content, &isDefault, &created, &updated)
	item.IsDefault = intBool(isDefault)
	item.CreatedAt = parseTime(created)
	item.UpdatedAt = parseTime(updated)
	return item, err
}

func (a *App) normalizeSignatureInput(w http.ResponseWriter, r *http.Request, tx *sql.Tx, rawMailboxID, rawName, rawContent string) (string, string, string, bool) {
	mailboxID := strings.TrimSpace(rawMailboxID)
	if mailboxID != "" && !a.lockShareMailboxTx(w, r, tx, mailboxID) {
		return "", "", "", false
	}
	name := strings.TrimSpace(rawName)
	if name == "" {
		badRequest(w, errors.New("signature name is required"))
		return "", "", "", false
	}
	if err := validateDisplayText(name, 0, false); err != nil {
		badRequest(w, errors.New("signature name contains disallowed characters"))
		return "", "", "", false
	}
	if len([]rune(name)) > 80 {
		badRequest(w, errors.New("signature name is too long"))
		return "", "", "", false
	}
	content := strings.TrimSpace(rawContent)
	if content == "" {
		badRequest(w, errors.New("signature content is required"))
		return "", "", "", false
	}
	if err := validateDisplayText(content, 0, true); err != nil {
		badRequest(w, errors.New("signature content contains disallowed characters"))
		return "", "", "", false
	}
	if len([]rune(content)) > 5000 {
		badRequest(w, errors.New("signature content is too long"))
		return "", "", "", false
	}
	return mailboxID, name, content, true
}

func (a *App) mailboxForUserByID(ctx context.Context, userID, mailboxID string) (*Mailbox, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,domain_id,local_part,address,display_name,quota_mb,status,created_at FROM mailboxes WHERE id=? AND user_id=? AND status='active'`, mailboxID, userID)
	var m Mailbox
	var created string
	if err := row.Scan(&m.ID, &m.UserID, &m.DomainID, &m.LocalPart, &m.Address, &m.DisplayName, &m.QuotaMB, &m.Status, &created); err != nil {
		return nil, err
	}
	m.CreatedAt = parseTime(created)
	return &m, nil
}

func (a *App) defaultSignatureForMailbox(ctx context.Context, userID, mailboxID string) (MailSignature, error) {
	if mailboxID == "" {
		return scanSignature(a.db.QueryRowContext(ctx, `SELECT id,user_id,mailbox_id,name,content,is_default,created_at,updated_at
			FROM mail_signatures WHERE user_id=? AND mailbox_id='' AND is_default=1
			ORDER BY updated_at DESC,id DESC LIMIT 1`, userID))
	}
	// One statement sees mailbox ownership, activity and defaults together.
	// No mailbox produces no row. A valid mailbox without a default has a NULL signature ID.
	const query = `SELECT s.id,m.user_id,COALESCE(s.mailbox_id,''),COALESCE(s.name,''),COALESCE(s.content,''),
		COALESCE(s.is_default,0),COALESCE(s.created_at,''),COALESCE(s.updated_at,'')
		FROM mailboxes m JOIN domains d ON d.id=m.domain_id
		LEFT JOIN mail_signatures s ON s.id=(
			SELECT id FROM mail_signatures
			WHERE user_id=m.user_id AND mailbox_id IN (?,'') AND is_default=1
			ORDER BY CASE WHEN mailbox_id=? THEN 0 ELSE 1 END,updated_at DESC,id DESC LIMIT 1
		)
		WHERE m.id=? AND m.user_id=? AND m.status='active' AND d.status='active'`
	var item MailSignature
	var id sql.NullString
	var isDefault int
	var created, updated string
	err := a.db.QueryRowContext(ctx, query, mailboxID, mailboxID, mailboxID, userID).
		Scan(&id, &item.UserID, &item.MailboxID, &item.Name, &item.Content, &isDefault, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return MailSignature{}, errNotFound
	}
	if err != nil {
		return MailSignature{}, err
	}
	if !id.Valid {
		return MailSignature{}, sql.ErrNoRows
	}
	item.ID, item.IsDefault = id.String, intBool(isDefault)
	item.CreatedAt, item.UpdatedAt = parseTime(created), parseTime(updated)
	return item, nil
}

var errInvalidStoredRule = errors.New("invalid stored mail rule")

func scanRule(row messageSummaryScanner) (MailRule, error) {
	var item MailRule
	var enabled, applyToExisting, stopProcessing int
	var created string
	var conditionsJSON, actionsJSON string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Name, &item.MatchMode, &conditionsJSON, &actionsJSON, &item.FromContains, &item.SubjectContains, &item.Action, &applyToExisting, &stopProcessing, &enabled, &created)
	if err != nil {
		return item, err
	}
	item.ApplyToExisting = intBool(applyToExisting)
	item.StopProcessing = intBool(stopProcessing)
	item.Enabled = intBool(enabled)
	item.CreatedAt = parseTime(created)
	var conditions []MailRuleCondition
	var actions []MailRuleAction
	valid := decodeStoredRuleList(conditionsJSON, &conditions) && decodeStoredRuleList(actionsJSON, &actions) &&
		validRuleMatchMode(item.MatchMode) && validateRuleConditionInputs(conditions) == nil
	var droppedConditions int
	if valid && len(conditions) > 0 {
		// JSON decoding gave this row its own top-level array. Each input
		// produces at most one output, so normalization can reuse its storage.
		conditions, droppedConditions = normalizeRuleConditionsInto(conditions[:0], conditions, "", "")
	} else {
		conditions, droppedConditions = normalizeRuleConditionsCount(conditions, item.FromContains, item.SubjectContains)
	}
	actions, droppedActions := normalizeRuleActionsCount(actions, item.Action)
	if !valid || len(conditions) == 0 || len(actions) == 0 || droppedConditions > 0 || droppedActions > 0 || validateRuleMoveTargets(actions) != nil {
		// Keep the row visible and deletable, but never present a partial plan.
		item.Enabled = false
		item.Conditions = []MailRuleCondition{}
		item.Actions = []MailRuleAction{}
		return item, errInvalidStoredRule
	}
	item.Conditions, item.Actions = conditions, actions
	item.MatchMode = normalizeRuleMatchMode(item.MatchMode)
	return item, nil
}

func scanBlockedSender(row messageSummaryScanner) (BlockedSender, error) {
	var item BlockedSender
	var created string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Email, &item.Reason, &created)
	item.CreatedAt = parseTime(created)
	return item, err
}

func scanAllowedSender(row messageSummaryScanner) (AllowedSender, error) {
	var item AllowedSender
	var created string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Email, &item.Reason, &created)
	item.CreatedAt = parseTime(created)
	return item, err
}

// dropOppositeSenderRule 删掉同一作用域里与刚写入条目冲突的白/黑名单。
// 表名只接受内部常量，不会拼用户输入。
func (a *App) dropOppositeSenderRule(ctx context.Context, table, userID, mailboxID, email string) (bool, error) {
	return dropOppositeSenderRuleWith(ctx, a.db, table, userID, mailboxID, email)
}

// A global rule overlaps every mailbox. A mailbox rule overlaps only that
// mailbox and the global rule. Keep deletion and verification in sync.
const senderRuleOverlap = "user_id=? AND email=? AND (?='' OR mailbox_id IN ('',?))"

func dropOppositeSenderRuleWith(ctx context.Context, db sqlExecer, table, userID, mailboxID, email string) (bool, error) {
	if table != "blocked_senders" && table != "allowed_senders" {
		return false, errors.New("invalid sender rule table")
	}
	res, err := db.ExecContext(ctx, "DELETE FROM "+table+" WHERE "+senderRuleOverlap, userID, email, mailboxID, mailboxID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// messageAuthAllFailed 判断这封信的 SPF/DKIM/DMARC 是否「已检测且全不通过」。
// 白名单是按发件人地址放行的，外部调用方只要来源不符的 From 就能借名单直投收件箱；
// 所以命中白名单时仍要求至少有一项认证检查过且没有一项 pass。
// 三项都是 unknown/none（本地没做认证）时返回 false，保持旧行为。
func (a *App) messageAuthAllFailed(ctx context.Context, messageID string) bool {
	var spf, dkim, dmarc string
	if err := a.db.QueryRowContext(ctx, `SELECT LOWER(COALESCE(auth_spf,'')),LOWER(COALESCE(auth_dkim,'')),LOWER(COALESCE(auth_dmarc,'')) FROM messages WHERE id=?`, messageID).Scan(&spf, &dkim, &dmarc); err != nil {
		// 读不到认证结果时不能给白名单开绿灯：白名单只是「允许跳过黑名单」，
		// 不是「允许来源不符的 From」。数据库错误按「无法证明认证通过」处理。
		a.log.Warn("failed to read message auth results for allowlist check", "message", messageID, "error", err)
		return true
	}
	failed := 0
	for _, value := range []string{spf, dkim, dmarc} {
		switch value {
		case "":
		case "unknown", "none":
		case "pass":
			return false
		default:
			failed++
		}
	}
	return failed > 0
}

// Read the owner and both sender lists in one snapshot. If one list is
// unavailable, still honor the other using the individual lookup paths.
func (a *App) inboundSenderPolicy(ctx context.Context, mailboxID, from string) (userID string, allowed, blocked bool) {
	if email := normalizeEmail(from); email != "" {
		err := a.db.QueryRowContext(ctx, `SELECT m.user_id,
			EXISTS(SELECT 1 FROM allowed_senders s WHERE s.user_id=m.user_id AND s.mailbox_id IN ('',m.id) AND s.email=?),
			EXISTS(SELECT 1 FROM blocked_senders s WHERE s.user_id=m.user_id AND s.mailbox_id IN ('',m.id) AND s.email=?)
			FROM mailboxes m WHERE m.id=?`, email, email, mailboxID).Scan(&userID, &allowed, &blocked)
		if err == nil {
			return userID, allowed, blocked
		}
		if errors.Is(err, sql.ErrNoRows) || ctx.Err() != nil {
			return "", false, false
		}
		a.log.Warn("failed to load combined sender policy", "mailbox", mailboxID, "error", err)
	}
	if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
		return "", false, false
	}
	return userID, a.senderAllowed(ctx, userID, mailboxID, from), a.senderBlocked(ctx, userID, mailboxID, from)
}

func (a *App) applyInboundControls(ctx context.Context, messageID, mailboxID, from, subject string) {
	userID, allowed, blocked := a.inboundSenderPolicy(ctx, mailboxID, from)
	if userID == "" {
		return
	}
	if allowed && a.messageAuthAllFailed(ctx, messageID) {
		// 地址在白名单但 SPF/DKIM/DMARC 全不通过：典型的来源不符的 From，
		// 不能因为名单里有这个名字就直投收件箱。
		a.log.Warn("allowlisted sender failed all authentication checks", "mailbox", mailboxID, "from", from, "message", messageID)
		allowed = false
	}
	if allowed {
		// 白名单发件人：不论反垃圾判成什么，都拉回收件箱。
		a.moveAllowedMessageToInbox(ctx, messageID, mailboxID)
	} else if blocked {
		a.moveBlockedMessageToSpam(ctx, messageID, mailboxID)
		return
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id,user_id,mailbox_id,name,match_mode,conditions_json,actions_json,from_contains,subject_contains,action,apply_to_existing,stop_processing,enabled,created_at FROM mail_rules WHERE user_id=? AND (mailbox_id='' OR mailbox_id=?) AND enabled=1`, userID, mailboxID)
	if err != nil {
		a.log.Warn("failed to load inbound mail rules", "mailbox", mailboxID, "error", err)
		return
	}
	rules := []MailRule{}
	loadFailed := false
	for rows.Next() {
		rule, err := scanRule(rows)
		if err == nil {
			rules = append(rules, rule)
		} else if errors.Is(err, errInvalidStoredRule) {
			a.log.Warn("skipping invalid stored mail rule", "rule", rule.ID, "mailbox", mailboxID)
		} else {
			a.log.Warn("failed to scan inbound mail rule", "mailbox", mailboxID, "error", err)
			loadFailed = true
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("failed to iterate inbound mail rules", "mailbox", mailboxID, "error", err)
		loadFailed = true
	}
	rows.Close()
	if loadFailed || len(rules) == 0 {
		return
	}
	msg, ok := a.ruleMessageByID(ctx, messageID, rules...)
	if !ok {
		// 读不到规则所需的邮件字段时不评估规则：临时构造的对象缺
		// FromAddress/ToAddrs，精确运算符会误判，not-equals 反而恒真。
		a.log.Warn("skipping inbound rule evaluation: message not available", "message", messageID)
		return
	}
	sortRulesByExecutionOrder(rules)
	for _, rule := range rules {
		if !ruleMatches(rule, msg) {
			continue
		}
		if err := a.applyRuleActions(ctx, mailboxID, messageID, rule.ID, rule.Actions, true); err != nil {
			a.log.Warn("failed to apply inbound mail rule", "rule", rule.ID, "message", messageID, "error", err)
		}
		if rule.StopProcessing {
			break
		}
	}
}

func (a *App) senderBlocked(ctx context.Context, userID, mailboxID, from string) bool {
	from = normalizeEmail(from)
	if from == "" {
		return false
	}
	var blocked int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM blocked_senders WHERE user_id=? AND (mailbox_id='' OR mailbox_id=?) AND email=?`, userID, mailboxID, from).Scan(&blocked); err != nil {
		// 查询失败时按「没拉黑」处理（否则数据库抖动会把正常邮件全搬进垃圾箱），
		// 但必须留下日志：静默失败等于黑名单凭空失效。
		a.log.Warn("failed to check blocked senders", "mailbox", mailboxID, "error", err)
		return false
	}
	return blocked > 0
}

func (a *App) senderAllowed(ctx context.Context, userID, mailboxID, from string) bool {
	from = normalizeEmail(from)
	if from == "" {
		return false
	}
	var allowed int
	if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM allowed_senders WHERE user_id=? AND (mailbox_id='' OR mailbox_id=?) AND email=?`, userID, mailboxID, from).Scan(&allowed); err != nil {
		a.log.Warn("failed to check allowed senders", "mailbox", mailboxID, "error", err)
		return false
	}
	return allowed > 0
}

// 白名单/黑名单在入站时也会搬邮件。外部导入件必须落到该账号的镜像收件箱/垃圾邮件，
// 否则搬进普通 Inbox/Spam 后外部视图就看不到这封信了。
func (a *App) moveAllowedMessageToInbox(ctx context.Context, messageID, mailboxID string) {
	target, ok, err := a.externalIMAPMoveTargetForMessage(ctx, mailboxID, messageID, "Inbox")
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to resolve inbox for allowlisted message", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return
	}
	if !ok {
		return
	}
	inboxID, err := a.ensureFolder(ctx, mailboxID, target)
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to ensure inbox folder for allowlisted message", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return
	}
	if err := a.moveMessageMaildir(ctx, messageID, inboxID); err != nil && a.log != nil {
		a.log.Warn("failed to move allowlisted message to inbox", "message", messageID, "mailbox", mailboxID, "error", err)
	}
}

func (a *App) moveBlockedMessageToSpam(ctx context.Context, messageID, mailboxID string) {
	target, ok, err := a.externalIMAPMoveTargetForMessage(ctx, mailboxID, messageID, "Spam")
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to resolve spam folder for blocked message", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return
	}
	if !ok {
		// 外部账号的远端没有 Spam/Junk 角色（自建 IMAP、部分企业邮）：只能
		// 本地标记。界面按这条日志给提示，不能静默当作已经拦下。
		if a.log != nil {
			a.log.Warn("external account has no spam folder; blocked message only marked locally",
				"message", messageID, "mailbox", mailboxID)
		}
		return
	}
	spamID, err := a.ensureFolder(ctx, mailboxID, target)
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to ensure spam folder for blocked message", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return
	}
	if err := a.moveMessageMaildir(ctx, messageID, spamID); err != nil {
		if a.log != nil {
			a.log.Warn("failed to move blocked message to spam", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return
	}
	a.recordSpamInterception(ctx, messageID, mailboxID, spamReasonBlockedSender)
}

// spamReasonBlockedSender 黑名单发件人（个人设置 → 黑名单）命中。
const spamReasonBlockedSender = "blocked_sender"

// spamReasonRspamd 收信时垃圾过滤器（Rspamd）判定并投进 Spam 文件夹。
const spamReasonRspamd = "rspamd"

// recordSpamInterception 记一次「被自动收入垃圾邮件」，供数据统计页计数。
// 用明细表而不是计数器：邮件后来被清空/删除，次数仍然留得住，也方便按原因拆开。
// 只在邮件真的被搬进垃圾邮件之后调用——没有垃圾文件夹的账号不算拦下。
func (a *App) recordSpamInterception(ctx context.Context, messageID, mailboxID, reason string) error {
	var userID, fromAddr string
	err := a.db.QueryRowContext(ctx, `SELECT mb.user_id, COALESCE(m.from_addr,'') FROM mailboxes mb LEFT JOIN messages m ON m.id=? WHERE mb.id=?`, messageID, mailboxID).Scan(&userID, &fromAddr)
	if err != nil {
		if a.log != nil {
			a.log.Warn("failed to record spam interception", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return err
	}
	// 同一封邮件的同一原因只记一次：重启回填、重复扫描都会再走到这里。
	// 由 (message_id, reason) 唯一索引兜底，避免先查后插的并发重复计数。
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO spam_interceptions(id,user_id,mailbox_id,message_id,from_addr,reason,created_at) VALUES(?,?,?,?,?,?,?)`, `(message_id,reason)`)
	if _, err := a.db.ExecContext(ctx, query,
		newID("spam"), userID, mailboxID, messageID, fromAddr, reason, a.now().UTC().Format(time.RFC3339Nano)); err != nil {
		if a.log != nil {
			a.log.Warn("failed to record spam interception", "message", messageID, "mailbox", mailboxID, "error", err)
		}
		return err
	}
	return nil
}

type ruleMessageLocation struct {
	maildirLocation
	ID              string
	FolderName      string
	MirrorAccountID string
}

type ruleMessage struct {
	ruleMessageLocation
	From            string
	FromAddress     string
	FromName        string
	To              string
	ToAddrs         []string
	CC              string
	CCAddrs         []string
	Subject         string
	Snippet         string
	BodyText        string
	AttachmentNames string
	// AttachmentValues 是逐个附件（文件名、MIME）候选。精确运算符必须按单个
	// 值比较：拼成「invoice.pdf application/pdf」后 equals 永远不命中，
	// not-equals 对带该附件的邮件也返回 true。
	AttachmentValues []string
	SizeBytes        int64
	ReceivedAt       time.Time
}

// Collect fields across all rules and nested groups. Legacy conditions use
// only sender and subject. Without a filter, return the full message.
func ruleMessageColumns(rules []MailRule) (columns string, attachments bool) {
	// Match the startup repair's definition of HTML-only mail. Avoid loading
	// a second full body when the stored plain text is already available.
	const bodyColumns = "m.snippet,m.body_text,CASE WHEN TRIM(m.body_text)='' THEN m.body_html ELSE '' END"
	to, cc, body := "''", "''", "'','',''"
	var include func([]MailRuleCondition)
	include = func(conditions []MailRuleCondition) {
		for _, c := range conditions {
			if len(c.Conditions) > 0 {
				include(c.Conditions)
				continue
			}
			switch strings.ToLower(strings.TrimSpace(c.Field)) {
			case "to":
				to = "m.to_addrs"
			case "cc":
				cc = "m.cc_addrs"
			case "body":
				body = bodyColumns
			case "attachment":
				attachments = true
			}
		}
	}
	for _, rule := range rules {
		include(rule.Conditions)
	}
	if len(rules) == 0 {
		to, cc, body, attachments = "m.to_addrs", "m.cc_addrs", bodyColumns, true
	}
	return `m.id,COALESCE(m.mailbox_id,''),COALESCE(m.folder_id,''),m.imap_uid,COALESCE(m.from_addr,''),COALESCE(m.from_name,''),` + to + "," + cc + ",m.subject," + body + ",m.size_bytes,m.received_at", attachments
}

func scanRuleMessage(row messageSummaryScanner) (ruleMessage, error) {
	var msg ruleMessage
	var fromAddr, fromName, toAddrs, ccAddrs, bodyHTML, receivedAt string
	if err := row.Scan(&msg.ID, &msg.MailboxID, &msg.FolderID, &msg.IMAPUID, &fromAddr, &fromName,
		&toAddrs, &ccAddrs, &msg.Subject, &msg.Snippet, &msg.BodyText, &bodyHTML, &msg.SizeBytes, &receivedAt, &msg.FolderName, &msg.MirrorAccountID); err != nil {
		return ruleMessage{}, err
	}
	if bodyHTML != "" {
		msg.BodyText = mailHTMLText(bodyHTML, false)
		msg.Snippet = ""
	}
	msg.ReceivedAt = parseTime(receivedAt)
	// Build sender text in Go. MySQL interprets SQL || as logical OR.
	return ruleMessageWithAddressFields(msg, fromAddr, fromName, toAddrs, ccAddrs), nil
}

func (a *App) ruleMessageByID(ctx context.Context, messageID string, rules ...MailRule) (ruleMessage, bool) {
	columns, attachments := ruleMessageColumns(rules)
	msg, err := scanRuleMessage(a.db.QueryRowContext(ctx, "SELECT "+columns+",'','' FROM messages m WHERE m.id=?", messageID))
	if err != nil {
		return ruleMessage{}, false
	}
	if !attachments {
		return msg, true
	}
	attachmentValues, err := a.ruleAttachmentValues(ctx, messageID)
	if err != nil {
		// 附件读不出来就别评估这条规则：空附件列表会让 not-equals 恒真。
		a.log.Warn("failed to load attachment values for rule evaluation", "message", messageID, "error", err)
		return ruleMessage{}, false
	}
	msg.AttachmentValues = attachmentValues
	msg.AttachmentNames = strings.Join(msg.AttachmentValues, " ")
	return msg, true
}

// ruleMessageWithAddressFields 统一填精确运算符要用的地址字段。
//
// 「应用到已有邮件」的批量查询曾经只把 from_addr 拼进 From 字符串，
// FromAddress/FromName/ToAddrs/CCAddrs 全是零值。精确运算符在批量路径上
// 于是把空候选当成「没有匹配」：from equals 永远 0 命中，而 from not-equals
// 对每一封都返回 true——一条「发件人不等于 X → 移入回收站」的规则勾上
// 「应用于现有邮件」会把整个邮箱搬进回收站。两个读路径必须共用本函数。
func ruleMessageWithAddressFields(msg ruleMessage, fromAddr, fromName, toAddrs, ccAddrs string) ruleMessage {
	msg.FromAddress = strings.TrimSpace(fromAddr)
	msg.FromName = strings.TrimSpace(fromName)
	msg.From = strings.TrimSpace(msg.FromAddress + " " + msg.FromName)
	msg.ToAddrs, msg.To = ruleAddressFields(toAddrs)
	msg.CCAddrs, msg.CC = ruleAddressFields(ccAddrs)
	return msg
}

// ruleAddressFields keeps the individual recipients for exact operators. The
// joined form is only safe for "contains": "equals <a@b>" against
// "a@b c@d" never matches, and "not-equals" matches every message.
func ruleAddressFields(raw string) ([]string, string) {
	var items []string
	if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &items) == nil {
		out := make([]string, 0, len(items)*2)
		for _, item := range items {
			item = strings.TrimSpace(item)
			if item == "" {
				continue
			}
			out = append(out, item)
			if address := strings.TrimSpace(recipientAddress(item)); address != "" && address != item {
				out = append(out, address)
			}
		}
		return out, strings.Join(items, " ")
	}
	if trimmed := strings.TrimSpace(raw); trimmed != "" {
		return []string{trimmed}, raw
	}
	return nil, raw
}

// 查询失败必须返回错误：调用方把空切片当成「这封邮件没有附件」，
// 而 attachment not-equals 在空候选上对每一封都成立——一条
// 「附件名不等于 X → 移入回收站」的规则会把整个邮箱搬空。
func (a *App) ruleAttachmentValues(ctx context.Context, messageID string) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT filename,content_type FROM attachments WHERE message_id=? ORDER BY filename`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []string{}
	for rows.Next() {
		var filename, contentType string
		if err := rows.Scan(&filename, &contentType); err != nil {
			return nil, err
		}
		if filename != "" {
			values = append(values, filename)
		}
		if contentType != "" {
			values = append(values, contentType)
		}
	}
	return values, rows.Err()
}

func normalizeRuleConditions(items []MailRuleCondition, legacyFrom, legacySubject string) []MailRuleCondition {
	conditions, _ := normalizeRuleConditionsCount(items, legacyFrom, legacySubject)
	return conditions
}

func normalizeRuleConditionsCount(items []MailRuleCondition, legacyFrom, legacySubject string) ([]MailRuleCondition, int) {
	return normalizeRuleConditionsInto([]MailRuleCondition{}, items, legacyFrom, legacySubject)
}

// Only callers that own items may reuse its backing array as out. Nested
// condition groups continue to allocate independent normalized slices.
func normalizeRuleConditionsInto(out, items []MailRuleCondition, legacyFrom, legacySubject string) ([]MailRuleCondition, int) {
	if len(items) == 0 {
		if strings.TrimSpace(legacyFrom) != "" {
			items = append(items, MailRuleCondition{Field: "from", Operator: "contains", Value: legacyFrom})
		}
		if strings.TrimSpace(legacySubject) != "" {
			items = append(items, MailRuleCondition{Field: "subject", Operator: "contains", Value: legacySubject})
		}
	}
	dropped := 0
	for _, item := range items {
		normalized, ok, childDropped := normalizeRuleConditionCount(item)
		dropped += childDropped
		if ok {
			out = append(out, normalized)
		} else {
			dropped++
		}
	}
	return out, dropped
}

func normalizeRuleConditionCount(item MailRuleCondition) (MailRuleCondition, bool, int) {
	matchMode := normalizeRuleMatchMode(item.MatchMode)
	if len(item.Conditions) > 0 {
		children, dropped := normalizeRuleConditionsCount(item.Conditions, "", "")
		if len(children) == 0 {
			return MailRuleCondition{}, false, dropped
		}
		return MailRuleCondition{MatchMode: matchMode, Conditions: children}, true, dropped
	}
	field := strings.ToLower(strings.TrimSpace(item.Field))
	operator := strings.ToLower(strings.TrimSpace(item.Operator))
	value := strings.TrimSpace(item.Value)
	if field == "all" {
		return MailRuleCondition{Field: "all", Operator: "equals", Value: "true"}, true, 0
	}
	if value == "" {
		return MailRuleCondition{}, false, 0
	}
	switch field {
	case "from", "to", "cc", "subject", "body", "attachment", "size", "date":
	default:
		return MailRuleCondition{}, false, 0
	}
	if operator == "" {
		operator = "contains"
	}
	switch operator {
	case "contains", "not-contains", "equals", "not-equals", "starts-with", "ends-with":
	case "gt", "gte", "lt", "lte", "before", "after", "on":
	default:
		return MailRuleCondition{}, false, 0
	}
	return MailRuleCondition{Field: field, Operator: operator, Value: value}, true, 0
}

func validRuleMatchMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "all", "and", "any", "or":
		return true
	default:
		return false
	}
}

// Check the original input before legacy normalization rewrites groups and
// catch-all fields. Dropping a bad condition from an AND can broaden a rule.
func validateRuleConditionInputs(items []MailRuleCondition) error {
	for _, item := range items {
		field := strings.ToLower(strings.TrimSpace(item.Field))
		op := strings.ToLower(strings.TrimSpace(item.Operator))
		value := strings.TrimSpace(item.Value)
		if len(item.Conditions) > 0 {
			if !validRuleMatchMode(item.MatchMode) || field != "" || op != "" || value != "" {
				return errors.New("invalid rule condition group")
			}
			if err := validateRuleConditionInputs(item.Conditions); err != nil {
				return err
			}
			continue
		}
		switch field {
		case "all":
			if (op != "" && op != "equals") || (value != "" && !strings.EqualFold(value, "true")) {
				return errors.New("all must match all messages")
			}
		case "size":
			if _, ok := parseRuleSizeValue(value); !ok {
				return errors.New("invalid rule size")
			}
			switch op {
			case "gt", "gte", "lt", "lte", "equals", "not-equals":
			default:
				return errors.New("invalid size operator")
			}
		case "date":
			if _, _, err := parseRuleDateValue(value); err != nil {
				return errors.New("invalid rule date")
			}
			switch op {
			case "before", "after", "on", "lt", "gt", "equals", "not-equals":
			default:
				return errors.New("invalid date operator")
			}
		default:
			switch op {
			case "", "contains", "not-contains", "equals", "not-equals", "starts-with", "ends-with":
			default:
				return errors.New("invalid text operator")
			}
		}
	}
	return nil
}

func normalizeRuleMatchMode(matchMode string) string {
	switch strings.ToLower(strings.TrimSpace(matchMode)) {
	case "any", "or":
		return "any"
	case "all", "and":
		return "all"
	default:
		return "all"
	}
}

func normalizeRuleActions(items []MailRuleAction, legacyAction string) []MailRuleAction {
	actions, _ := normalizeRuleActionsCount(items, legacyAction)
	return actions
}

func normalizeRuleActionsCount(items []MailRuleAction, legacyAction string) ([]MailRuleAction, int) {
	if len(items) == 0 && strings.TrimSpace(legacyAction) != "" {
		items = append(items, MailRuleAction{Type: strings.TrimSpace(legacyAction)})
	}
	out := []MailRuleAction{}
	dropped := 0
	for _, item := range items {
		typ := strings.TrimSpace(item.Type)
		value := strings.TrimSpace(item.Value)
		labelID := strings.TrimSpace(item.LabelID)
		if typ != "archive" && typ != "trash" && typ != "star" && typ != "mark-read" && typ != "label" && typ != "move" && typ != "forward" && typ != "telegram" {
			dropped++
			continue
		}
		if typ == "label" && value == "" && labelID == "" {
			dropped++
			continue
		}
		if typ == "move" && value == "" {
			dropped++
			continue
		}
		if typ == "forward" {
			value = normalizeRuleForwardAddress(value)
			if value == "" {
				dropped++
				continue
			}
		}
		out = append(out, MailRuleAction{Type: typ, Value: value, LabelID: labelID})
	}
	return out, dropped
}

func ruleHasAction(actions []MailRuleAction, actionType string) bool {
	for _, action := range actions {
		if action.Type == actionType {
			return true
		}
	}
	return false
}

// Save by-name targets exactly as ensureLabel will use them. Reject names
// that would be truncated or merged with another action's target.
func normalizeRuleLabelNames(actions []MailRuleAction) error {
	seen := make(map[string]bool)
	for i := range actions {
		action := &actions[i]
		if action.Type != "label" || action.LabelID != "" {
			continue
		}
		name := strings.Join(strings.Fields(action.Value), " ")
		if utf8.RuneCountInString(name) > 32 {
			return errors.New("rule label name must be at most 32 characters")
		}
		key := strings.ToLower(name)
		if seen[key] {
			return errors.New("rule label names must be distinct")
		}
		seen[key] = true
		action.Value = name
	}
	return nil
}

// validateRuleMoveTargets 拒绝 ruleTargetFolder 会静默改写的目标。
//
// ruleTargetFolder 对非法自定义名、Sent/Drafts 这类不能作为规则目标的系统
// 文件夹一律回退成 Archive：用户填「2026/账单」或选「已发送」，规则摘要显示
// 的是他填的名字，实际邮件全进 Archive，接口还返回 201。这里在建规则时先挡。
func validateRuleMoveTargets(actions []MailRuleAction) error {
	for _, action := range actions {
		if action.Type != "move" {
			continue
		}
		value := strings.TrimSpace(action.Value)
		switch strings.ToLower(value) {
		case "inbox", "archive", "spam", "trash":
			continue
		}
		name, err := normalizeFolderNameForUser(value)
		if err != nil {
			return fmt.Errorf("rule move target %q is not a usable folder name", value)
		}
		if isSystemFolderName(name) {
			return fmt.Errorf("rule cannot move messages to the system folder %q", name)
		}
	}
	return nil
}

func legacyConditionValue(items []MailRuleCondition, field string) string {
	for _, item := range items {
		if item.Field == field && item.Operator == "contains" {
			return item.Value
		}
	}
	return ""
}

// An empty list can be a legacy row. A malformed array can leave json.Unmarshal
// with a partial result, which must never be used for execution or fallback.
func decodeStoredRuleList[T any](raw string, items *[]T) bool {
	// JSON null decodes successfully into a nil slice, but is not a legacy
	// empty array. Falling back to only the legacy fields can broaden a rule.
	return strings.TrimSpace(raw) == "" || (json.Unmarshal([]byte(raw), items) == nil && *items != nil)
}

func decodeRuleActions(raw, legacyAction string) []MailRuleAction {
	var items []MailRuleAction
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &items)
	}
	return normalizeRuleActions(items, legacyAction)
}

func ruleMatches(rule MailRule, msg ruleMessage) bool {
	conditions := rule.Conditions
	if len(conditions) == 0 {
		conditions = normalizeRuleConditions(nil, rule.FromContains, rule.SubjectContains)
	}
	if len(conditions) == 0 {
		return false
	}
	matchMode := normalizeRuleMatchMode(rule.MatchMode)
	return ruleConditionsMatch(conditions, matchMode, msg)
}

func ruleConditionsMatch(conditions []MailRuleCondition, matchMode string, msg ruleMessage) bool {
	matched := 0
	for _, condition := range conditions {
		if ruleConditionMatches(condition, msg) {
			matched++
			if matchMode == "any" {
				return true
			}
		} else if matchMode == "all" {
			return false
		}
	}
	return matched == len(conditions)
}

func ruleConditionMatches(condition MailRuleCondition, msg ruleMessage) bool {
	if len(condition.Conditions) > 0 {
		return ruleConditionsMatch(condition.Conditions, normalizeRuleMatchMode(condition.MatchMode), msg)
	}
	var source string
	field := strings.ToLower(strings.TrimSpace(condition.Field))
	if operator, exact := ruleExactTextOperator(condition.Operator); exact {
		switch field {
		case "from":
			// 只比较地址，不比较显示名：显示名是发件人可任意来源不符的文本，
			// From: "boss@example.com" <attacker@evil.test> 会命中
			// 「发件人 equals boss@example.com / ends-with @example.com」，
			// 反过来「不等于」规则对这类来源未验证的信又会漏掉。UI 字段名也是「发件人地址」。
			return ruleAddressMatches([]string{msg.FromAddress}, operator, condition.Value)
		case "to":
			return ruleAddressMatches(msg.ToAddrs, operator, condition.Value)
		case "cc":
			return ruleAddressMatches(msg.CCAddrs, operator, condition.Value)
		case "attachment":
			// 附件名/MIME 也要逐个比较。拼串后 "equals invoice.pdf" 永远不命中，
			// "not-equals invoice.pdf" 对带该附件的邮件也为真；配 move Trash +
			// 应用到现有邮件会把整个邮箱搬进回收站。
			return ruleAddressMatches(msg.AttachmentValues, operator, condition.Value)
		}
	}
	operator := strings.ToLower(strings.TrimSpace(condition.Operator))
	switch field {
	case "all":
		return true
	case "from":
		source = msg.From
	case "to":
		source = msg.To
	case "cc":
		source = msg.CC
	case "subject":
		source = msg.Subject
	case "body":
		source = msg.BodyText
		if source == "" {
			source = msg.Snippet
			// A truncated preview only establishes a prefix or a positive hit.
			if prefix, cut := strings.CutSuffix(source, "…"); cut && utf8.RuneCountInString(source) >= messageSnippetLimit {
				if operator != "" && operator != "contains" && operator != "starts-with" {
					return false
				}
				source = prefix
			}
		}
	case "attachment":
		return ruleAddressMatches(msg.AttachmentValues, operator, condition.Value)
	case "size":
		return ruleNumericConditionMatches(condition, msg.SizeBytes)
	case "date":
		return ruleDateConditionMatches(condition, msg.ReceivedAt)
	default:
		return false
	}
	source = strings.ToLower(source)
	value := strings.ToLower(condition.Value)
	switch operator {
	case "", "contains":
		return strings.Contains(source, value)
	case "not-contains":
		return !strings.Contains(source, value)
	case "equals":
		return source == value
	case "not-equals":
		return source != value
	case "starts-with":
		return strings.HasPrefix(source, value)
	case "ends-with":
		return strings.HasSuffix(source, value)
	default:
		return false
	}
}

// ruleExactTextOperator reports the operators that must look at one address at a
// time. "from equals <addr>" used to compare against "<addr> <display name>",
// so it never matched a normal sender; worse, "from not-equals <addr>" matched
// every message with a display name and could trash an entire inbox.
func ruleExactTextOperator(operator string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(operator)) {
	case "equals", "not-equals", "starts-with", "ends-with":
		return strings.ToLower(strings.TrimSpace(operator)), true
	}
	return "", false
}

func ruleAddressMatches(candidates []string, operator, value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	matched := false
	for _, candidate := range candidates {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if candidate == "" {
			continue
		}
		var hit bool
		switch operator {
		case "", "contains", "not-contains":
			hit = strings.Contains(candidate, value)
		case "equals", "not-equals":
			hit = candidate == value
		case "starts-with":
			hit = strings.HasPrefix(candidate, value)
		case "ends-with":
			hit = strings.HasSuffix(candidate, value)
		}
		if hit {
			matched = true
			break
		}
	}
	if operator == "not-equals" || operator == "not-contains" {
		return !matched
	}
	return matched
}

func ruleNumericConditionMatches(condition MailRuleCondition, source int64) bool {
	value, ok := parseRuleSizeValue(condition.Value)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(condition.Operator)) {
	case "gt":
		return source > value
	case "gte":
		return source >= value
	case "lt":
		return source < value
	case "lte":
		return source <= value
	case "equals":
		return source == value
	case "not-equals":
		return source != value
	default:
		return false
	}
}

func parseRuleSizeValue(raw string) (int64, bool) {
	value := strings.ToLower(strings.TrimSpace(raw))
	multiplier := int64(1)
	for _, suffix := range []struct {
		text       string
		multiplier int64
	}{
		{"kb", 1024},
		{"k", 1024},
		{"mb", 1024 * 1024},
		{"m", 1024 * 1024},
		{"gb", 1024 * 1024 * 1024},
		{"g", 1024 * 1024 * 1024},
		{"b", 1},
	} {
		if strings.HasSuffix(value, suffix.text) {
			multiplier = suffix.multiplier
			value = strings.TrimSpace(strings.TrimSuffix(value, suffix.text))
			break
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	// 溢出会让 size 条件静默定成败（回绕成负数 → gt 恒不命中 / lt 恒命中），
	// 直接判为非法值，由规则编辑器回校验错误。
	if multiplier > 0 && n > math.MaxInt64/multiplier {
		return 0, false
	}
	return n * multiplier, true
}

// ruleDateZone 是规则「日期」条件的解释时区，由 BLUE_MAIL_RULE_TIMEZONE 配置；
// 未配置时跟随进程时区。容器默认 TZ=UTC，用 UTC 解释日历日会把 CST 凌晨
// 00:00–08:00 的信算到前一天，"on 2026-12-02" 这类规则整天错位。
var ruleDateZone atomic.Pointer[time.Location]

func ruleDateLocation() *time.Location {
	if zone := ruleDateZone.Load(); zone != nil {
		return zone
	}
	return time.Local
}

func ruleDateConditionMatches(condition MailRuleCondition, source time.Time) bool {
	if source.IsZero() {
		return false
	}
	target, dateOnly, err := parseRuleDateValue(condition.Value)
	if err != nil {
		return false
	}
	loc := ruleDateLocation()
	op := strings.ToLower(strings.TrimSpace(condition.Operator))
	switch op {
	case "before", "lt", "after", "gt":
		if dateOnly {
			target = ruleDayStart(target, loc)
		}
		if op == "before" || op == "lt" {
			return source.Before(target)
		}
		return source.After(target)
	case "on", "equals", "not-equals":
		// 纯日期保留输入的年月日。当地零点可能不存在，不能用它推算日期。
		if !dateOnly {
			target = target.In(loc)
		}
		y1, m1, d1 := source.In(loc).Date()
		y2, m2, d2 := target.Date()
		sameDay := y1 == y2 && m1 == m2 && d1 == d2
		if op == "not-equals" {
			return !sameDay
		}
		return sameDay
	default:
		return false
	}
}

func parseRuleDateValue(raw string) (target time.Time, dateOnly bool, err error) {
	value := strings.TrimSpace(raw)
	if len(value) == len(time.DateOnly) {
		target, err = time.Parse(time.DateOnly, value)
		return target, true, err
	}
	target, err = time.Parse(time.RFC3339Nano, value)
	return target, false, err
}

// day 是用 UTC 零点表示的日历日。从最早可能的时区偏移开始，按时间顺序
// 找到第一个达到该日期的时刻。重复零点取第一次，跳过零点取切换时刻。
func ruleDayStart(day time.Time, loc *time.Location) time.Time {
	start := day.Add(-24 * time.Hour).In(loc)
	for {
		_, offset := start.Zone()
		midnight := day.Add(-time.Duration(offset) * time.Second)
		if midnight.Before(start) {
			return start
		}
		_, end := start.ZoneBounds()
		if end.IsZero() || !end.After(start) || midnight.Before(end) {
			return midnight
		}
		start = end
	}
}

// applyRuleFolderMove 按规则把邮件挪到目标文件夹。外部导入件只允许留在该账号的
// 镜像文件夹：规则以前直接建普通 Archive/自定义文件夹并搬过去，邮件随即从外部
// 视图消失（列表按 folder_id 过滤），映射还在、同步也不会重导。不允许时保留原位。
func (a *App) applyRuleFolderMove(ctx context.Context, mailboxID, messageID, desired string, location *maildirLocation) error {
	target, ok, err := a.externalIMAPMoveTargetForMessage(ctx, mailboxID, messageID, desired)
	if err != nil || !ok {
		return err
	}
	folderID, err := a.ensureFolder(ctx, mailboxID, target)
	if err != nil {
		return err
	}
	return a.moveMessageMaildirChecked(ctx, messageID, folderID, nil, maildirMoveScope{location: location})
}

func (a *App) applyRuleActions(ctx context.Context, mailboxID, messageID, ruleID string, actions []MailRuleAction, allowExternalDelivery bool) error {
	return a.applyRuleActionsFrom(ctx, mailboxID, messageID, ruleID, actions, allowExternalDelivery, nil)
}

func (a *App) applyRuleActionsFrom(ctx context.Context, mailboxID, messageID, ruleID string, actions []MailRuleAction, allowExternalDelivery bool, location *maildirLocation) error {
	// 动作之间互不依赖：之前第一个动作失败就 return，后面的 star/label/forward
	// 全部跳过，用户只看到规则「保存成功」。现在逐个执行、收集错误。
	var actionErrs []error
	for _, action := range normalizeRuleActions(actions, "") {
		if err := a.applyRuleAction(ctx, mailboxID, messageID, ruleID, action, allowExternalDelivery, location); err != nil {
			// 来源变化后停止处理此邮件，保留此前动作的实际失败。
			if location != nil && errors.Is(err, errMessageSourceChanged) {
				if len(actionErrs) > 0 {
					return errors.Join(actionErrs...)
				}
				return errMessageSourceChanged
			}
			actionErrs = append(actionErrs, fmt.Errorf("%s: %w", action.Type, err))
		}
	}
	if allowExternalDelivery {
		if recipients := ruleForwardRecipients(normalizeRuleActions(actions, "")); len(recipients) > 0 {
			if err := a.enqueueRuleForward(ctx, mailboxID, messageID, ruleID, recipients); err != nil {
				actionErrs = append(actionErrs, fmt.Errorf("forward: %w", err))
			}
		}
	}
	return errors.Join(actionErrs...)
}

func (a *App) applyRuleAction(ctx context.Context, mailboxID, messageID, ruleID string, action MailRuleAction, allowExternalDelivery bool, location *maildirLocation) error {
	switch action.Type {
	case "archive":
		return a.applyRuleFolderMove(ctx, mailboxID, messageID, "Archive", location)
	case "trash":
		return a.applyRuleFolderMove(ctx, mailboxID, messageID, "Trash", location)
	case "move":
		return a.applyRuleFolderMove(ctx, mailboxID, messageID, ruleTargetFolder(action.Value), location)
	// The Maildir helper commits flags and MODSEQ under the message lock.
	// A second write here could overwrite a later flag change after unlock.
	case "star":
		starred := true
		return a.updateMessageMaildirFlagsFrom(ctx, messageID, nil, &starred, location)
	case "mark-read":
		read := true
		return a.updateMessageMaildirFlagsFrom(ctx, messageID, &read, nil, location)
	case "label":
		return a.applyRuleLabelFrom(ctx, mailboxID, messageID, action, location)
	case "telegram":
		if !allowExternalDelivery {
			return nil
		}
		var userID string
		if err := a.db.QueryRowContext(ctx, `SELECT user_id FROM mailboxes WHERE id=?`, mailboxID).Scan(&userID); err != nil {
			return err
		}
		_, err := a.enqueueTelegramNotification(ctx, userID, mailboxID, messageID, ruleID, false)
		return err
	default:
		return nil
	}
}

func (a *App) applyRuleLabel(ctx context.Context, mailboxID, messageID string, action MailRuleAction) error {
	return a.applyRuleLabelFrom(ctx, mailboxID, messageID, action, nil)
}

func (a *App) applyRuleLabelFrom(ctx context.Context, mailboxID, messageID string, action MailRuleAction, location *maildirLocation) error {
	if location != nil {
		unlock, err := a.lockMaildirMessageContext(ctx, messageID)
		if err != nil {
			return err
		}
		defer unlock()
		state, err := a.maildirMessageState(ctx, messageID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !location.matches(state) {
			return errMessageSourceChanged
		}
		if err != nil {
			return err
		}
	}
	// 外部邮箱导入件在本地标签视图里看不见（列表、线程、标签接口都排除它们），
	// 给它打标签只会留下「外部视图行上有色点、点标签 0 封」的幽灵关联，
	// 并让侧栏标签计数对不上。手工标签接口已经有同一道门，规则路径漏了。
	if external, err := a.messageIsExternalImport(ctx, messageID); err != nil {
		return err
	} else if external {
		return nil
	}
	var label MailLabel
	if action.LabelID != "" {
		var count int
		if err := a.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM mail_labels WHERE id=? AND mailbox_id=?`, action.LabelID, mailboxID).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			// 规则引用的标签已被删除（或不属于这个邮箱）：什么都不做。
			// 以前这里会按 action.Value 的名字 ensureLabel，等于规则在下一封
			// 命中的邮件上把用户刚删掉的标签重新建出来。
			a.log.Warn("rule label does not belong to message mailbox; skipping", "message", messageID, "mailbox", mailboxID, "label", action.LabelID)
			return nil
		}
		label.ID = action.LabelID
	}
	if label.ID == "" {
		name := strings.TrimSpace(action.Value)
		if name == "" {
			name = "规则标签"
		}
		var err error
		label, err = a.ensureLabel(ctx, mailboxID, name, "")
		if err != nil {
			return err
		}
	}
	if location != nil {
		return a.addExistingRuleLabel(ctx, ruleMessageLocation{maildirLocation: *location, ID: messageID}, label.ID)
	}
	return a.addMessageLabel(ctx, messageID, label.ID)
}

// resolveRuleLabelTargets 在建规则时校验 label 动作指向的标签真实存在于
// 操作者名下。以前任意 labelId（打错、别的邮箱的、已删的）都能写进规则，
// 执行时才静默退化成「按名字建标签」，用户看到的是「规则建好了但标签不对」。
//
// 账号级规则的 label 动作只保留名称：labelId 绑定在某个邮箱上，存下来后
// 在其它邮箱里永远查不到，规则会 201 保存却一封都不打标签。按名称匹配
// 才能让规则在每个命中的邮箱里落到各自的同名标签上。
func (a *App) resolveRuleLabelTargets(ctx context.Context, tx *sql.Tx, userID, mailboxID string, actions []MailRuleAction) ([]MailRuleAction, error) {
	for i := range actions {
		action := &actions[i]
		if action.Type != "label" || action.LabelID == "" {
			continue
		}
		query := `SELECT l.name FROM mail_labels l JOIN mailboxes mb ON mb.id=l.mailbox_id WHERE l.id=? AND mb.user_id=?`
		args := []any{action.LabelID, userID}
		if mailboxID != "" {
			query += ` AND l.mailbox_id=?`
			args = append(args, mailboxID)
		}
		var name string
		if err := tx.QueryRowContext(ctx, query+a.permissionGroupWriteLock(), args...).Scan(&name); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("%w: label %q does not belong to this mailbox", errRuleLabelNotFound, action.LabelID)
			}
			return nil, err
		}
		if mailboxID == "" {
			name = strings.TrimSpace(name)
			if name == "" {
				return nil, fmt.Errorf("%w: label %q has no name", errRuleLabelNotFound, action.LabelID)
			}
			action.Value = name
			action.LabelID = ""
		}
	}
	return actions, nil
}

var errRuleLabelNotFound = errors.New("rule label not found")

func ruleTargetFolder(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "inbox":
		return "Inbox"
	case "archive":
		return "Archive"
	case "spam":
		return "Spam"
	case "trash":
		return "Trash"
	default:
		// 规则支持「移动到自定义文件夹」；以前这里一律返回 Archive，
		// 用户选 Receipts 结果信被塞进 Archive，还报告应用成功。
		name := strings.TrimSpace(value)
		if name != "" {
			if normalized, err := normalizeFolderNameForUser(name); err == nil && !isSystemFolderName(normalized) {
				return normalized
			}
		}
		return "Archive"
	}
}

// Apply a mailbox-scoped label to one scan batch. Keep the message IDs as
// the driving lookup and recheck ownership, label scope and external mappings
// in the write itself. A deleted label must never be recreated by name.
func (a *App) insertExistingRuleLabels(ctx context.Context, userID, mailboxID, labelID string, ids []string) error {
	return a.insertExistingRuleLabelsWith(ctx, a.db, userID, mailboxID, labelID, ids)
}

func (a *App) insertExistingRuleLabelsWith(ctx context.Context, db dbExecutor, userID, mailboxID, labelID string, ids []string) error {
	args := make([]any, 0, len(ids)+5)
	args = append(args, labelID, a.now().UTC().Format(time.RFC3339Nano))
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, labelID, mailboxID, userID)
	params := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	query := insertIgnoreSQL(a.config().DBDriver, `INSERT INTO message_labels(message_id,label_id,created_at)
 SELECT m.id,?,? FROM messages m WHERE m.id IN (`+params+`)
 AND EXISTS (SELECT 1 FROM mail_labels l JOIN mailboxes mb ON mb.id=l.mailbox_id
 WHERE l.id=? AND l.mailbox_id=? AND mb.user_id=? AND mb.id=m.mailbox_id)
 AND `+a.localStatsMessageSQL(), `(message_id,label_id)`)
	_, err := db.ExecContext(ctx, query, args...)
	return err
}

func (a *App) applyRuleToExistingMessages(ctx context.Context, userID, mailboxID string, rule MailRule) (int64, int64, error) {
	// 对外投递类动作（转发、Telegram 推送）不参与「应用到已有邮件」：UI 的
	// 说明就是「不执行自动转发或 Telegram 通知」。之前只过滤了 forward，
	// telegram-only 规则会报告「已应用 N 封」而实际什么都没做。
	existingActions := make([]MailRuleAction, 0, len(rule.Actions))
	for _, action := range normalizeRuleActions(rule.Actions, "") {
		if action.Type != "forward" && action.Type != "telegram" {
			existingActions = append(existingActions, action)
		}
	}
	if len(existingActions) == 0 {
		return 0, 0, nil
	}
	args := []any{userID}
	where := `mb.user_id=?`
	if mailboxID != "" {
		where += ` AND m.mailbox_id=?`
		args = append(args, mailboxID)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT m.id FROM messages m JOIN mailboxes mb ON mb.id=m.mailbox_id WHERE `+where, args...)
	if err != nil {
		return 0, 0, err
	}
	// 先把 id 收完、关掉游标，再批量查详情。
	//
	// SQLite 只有一条连接（database.go 里 SetMaxOpenConns(1)），游标没关就再发
	// 一条查询会永远拿不到连接：这里以前是在 rows.Next() 循环里调 ruleMessageByID，
	// 等于把整个进程的数据库连接占死，任何「应用到已有邮件」的规则都能让站点挂住。
	// 收完 id 后也不能逐封点查：10 万封就是 20 万次往返。
	ids := make([]string, 0, 256)
	for rows.Next() {
		var messageID string
		if err := rows.Scan(&messageID); err != nil {
			rows.Close()
			return 0, 0, err
		}
		ids = append(ids, messageID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	// 单封失败不中止整批：以前第一封 rename 失败就把后面的邮件全跳过，
	// 接口仍返回 201，用户只看到「已应用 N 封」而不知道有一批没动。
	var applied, failed int64
	var applyErrs []error
	record := func(id string, err error) {
		if err != nil {
			failed++
			applyErrs = append(applyErrs, fmt.Errorf("%s: %w", id, err))
			return
		}
		applied++
	}
	// Mixed actions keep their per-message execution order. Account-wide
	// labels resolve by name in each mailbox and can require label creation.
	batchLabel := mailboxID != "" && len(existingActions) == 1 && existingActions[0].Type == "label" && existingActions[0].LabelID != ""
	mirrorExclusions := make(map[string]map[string]bool)
	var matches []ruleMessageLocation
	for start := 0; start < len(ids); start += ruleApplyScanBatch {
		end := min(start+ruleApplyScanBatch, len(ids))
		batch, err := a.matchingRuleMessagesByIDs(ctx, ids[start:end], rule)
		if err != nil {
			return applied, failed, err
		}
		matches = matches[:0]
		for _, msg := range batch {
			// 「应用到已有邮件」不动回收站/垃圾邮件里的信：这两处是用户已经
			// 判定为待删除/垃圾的内容，规则再打标签/星标/移动会把它们拉回
			// 正常视图，甚至改变「清空回收站」的预期。
			// 详情游标已关闭，跨批次只为每个外部账号读取一次快照和镜像映射。
			account := msg.MirrorAccountID
			if account != "" && mirrorExclusions[account] == nil {
				folders, _, _ := a.externalIMAPFolderSnapshot(ctx, account)
				mirrorExclusions[account], err = a.externalIMAPFolderExclusions(ctx, account, folders)
				if err != nil {
					return applied, failed, err
				}
			}
			skip, mapped := mirrorExclusions[account][msg.FolderID]
			if skip || !mapped && (isTrashFolderName(msg.FolderName) || isSpamFolderName(msg.FolderName)) {
				continue
			}
			if batchLabel {
				matches = append(matches, msg)
			} else {
				location := msg.maildirLocation
				err := a.applyRuleActionsFrom(ctx, msg.MailboxID, msg.ID, rule.ID, existingActions, false, &location)
				if !errors.Is(err, errMessageSourceChanged) {
					record(msg.ID, err)
				}
			}
		}
		if len(matches) == 0 {
			continue
		}
		labelID := existingActions[0].LabelID
		n, err := a.applyExistingRuleLabels(ctx, userID, mailboxID, labelID, matches)
		if err == nil {
			// As with individual actions, count successful matches, including
			// duplicates and intentionally skipped external messages, but skip moves.
			applied += n
		} else if len(matches) == 1 {
			record(matches[0].ID, err)
		} else {
			// The insert is idempotent. Isolate a failing row without losing the
			// other matches or skipping the scope checks on retry.
			for _, msg := range matches {
				n, err := a.applyExistingRuleLabels(ctx, userID, mailboxID, labelID, []ruleMessageLocation{msg})
				if err != nil {
					record(msg.ID, err)
				} else {
					applied += n
				}
			}
		}
	}
	return applied, failed, errors.Join(applyErrs...)
}

// ruleApplyScanBatch 是一次批量取详情、比对的邮件数。
//
// 「应用到已有邮件」以前对每一封邮件各发一次 SELECT（还带整段 body_text），
// 10 万封的邮箱就是 10 万次往返；这里按批取，把往返压到百分之一。
const ruleApplyScanBatch = 200

// 先批量取附件，再逐行匹配。只保留命中邮件的位置，避免整批正文驻留；
// 游标关闭后调用方才能用 SQLite 的同一条连接检查镜像和执行动作。
func (a *App) matchingRuleMessagesByIDs(ctx context.Context, ids []string, rule MailRule) ([]ruleMessageLocation, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	columns, attachments := ruleMessageColumns([]MailRule{rule})
	var values map[string][]string
	if attachments {
		var err error
		values, err = a.ruleAttachmentValuesByMessages(ctx, ids)
		if err != nil {
			return nil, err
		}
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	// 只取当前目录所属的外部账号。一个本地副本可能有多条远端映射，直接
	// JOIN 会让同一封信重复执行规则。移动后映射的远端名也可能仍是原目录。
	rows, err := a.db.QueryContext(ctx, `SELECT `+columns+`,COALESCE(f.name,''),
        COALESCE((SELECT fs.account_id FROM external_imap_folder_states fs
          WHERE fs.local_folder_id=m.folder_id AND EXISTS (SELECT 1 FROM external_imap_messages em
            WHERE em.local_message_id=m.id AND em.local_message_id<>'' AND em.account_id=fs.account_id) LIMIT 1),'')
        FROM messages m LEFT JOIN folders f ON f.id=m.folder_id WHERE m.id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []ruleMessageLocation
	for rows.Next() {
		msg, err := scanRuleMessage(rows)
		if err != nil {
			return nil, err
		}
		if attachments {
			msg.AttachmentValues = values[msg.ID]
			msg.AttachmentNames = strings.Join(msg.AttachmentValues, " ")
		}
		if ruleMatches(rule, msg) {
			matches = append(matches, msg.ruleMessageLocation)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return matches, nil
}

func (a *App) ruleAttachmentValuesByMessages(ctx context.Context, ids []string) (map[string][]string, error) {
	result := make(map[string][]string, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := a.db.QueryContext(ctx, `SELECT message_id,filename,content_type FROM attachments WHERE message_id IN (`+placeholders+`) ORDER BY message_id,filename`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var messageID, filename, contentType string
		if err := rows.Scan(&messageID, &filename, &contentType); err != nil {
			return nil, err
		}
		if filename != "" {
			result[messageID] = append(result[messageID], filename)
		}
		if contentType != "" {
			result[messageID] = append(result[messageID], contentType)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// ruleFolderReferences 返回账号级和本邮箱的规则中引用该文件夹的规则名。
// 文件夹删掉后规则仍会在新邮件到达时把文件夹重新建出来，所以要提前告知用户。
func (a *App) ruleFolderReferences(ctx context.Context, userID, mailboxID, folderName string) []string {
	target := strings.TrimSpace(folderName)
	if target == "" {
		return []string{}
	}
	names := []string{}
	rows, err := a.db.QueryContext(ctx, `SELECT name,actions_json,action FROM mail_rules
 WHERE user_id=? AND (mailbox_id='' OR mailbox_id=?) ORDER BY created_at,id`, userID, mailboxID)
	if err != nil {
		a.log.Warn("failed to load rules for folder references", "user", userID, "error", err)
		return names
	}
	defer rows.Close()
	for rows.Next() {
		var name, actionsJSON, legacyAction string
		if err := rows.Scan(&name, &actionsJSON, &legacyAction); err != nil {
			continue
		}
		for _, action := range decodeRuleActions(actionsJSON, legacyAction) {
			if action.Type == "move" && strings.EqualFold(ruleTargetFolder(action.Value), target) {
				names = append(names, name)
				break
			}
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("failed to scan rules for folder references", "user", userID, "error", err)
	}
	return names
}
