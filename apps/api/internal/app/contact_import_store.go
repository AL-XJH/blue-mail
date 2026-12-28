package app

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Use a candidate ID to distinguish an insert from an existing address even
// on MySQL with CLIENT_FOUND_ROWS. Never overwrite a saved name or note.
func (a *App) insertContactBatch(r *http.Request, tx *sql.Tx, b *contactImportBatch) (map[string]string, error) {
	ctx, userID := r.Context(), currentUser(r).ID
	now := a.now().UTC().Format(time.RFC3339Nano)
	ids := make(map[string]string)
	unique := make([]contactImportEntry, 0, len(b.entries))
	for _, e := range b.entries {
		if _, ok := ids[e.email]; ok {
			continue
		}
		ids[e.email] = newID("ctc")
		unique = append(unique, e)
	}
	for chunk := range slices.Chunk(unique, 100) {
		params := []any{}
		emails := []any{userID}
		for _, e := range chunk {
			params = append(params, ids[e.email], userID, e.name, e.email, e.note, now, now)
			emails = append(emails, e.email)
		}
		query := "INSERT INTO contacts(id,user_id,name,email,note,created_at,updated_at) VALUES " + strings.TrimSuffix(strings.Repeat("(?,?,?,?,?,?,?),", len(chunk)), ",")
		if a.config().DBDriver == databaseDriverMySQL {
			query += " ON DUPLICATE KEY UPDATE id=contacts.id"
		} else {
			query += " ON CONFLICT (user_id,email) DO NOTHING"
		}
		if _, err := tx.ExecContext(ctx, query, params...); err != nil {
			return nil, err
		}
		query = "SELECT id,email FROM contacts WHERE user_id=? AND email IN (" + strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",") + ")"
		if a.config().DBDriver == databaseDriverMySQL {
			query += " FOR UPDATE"
		}
		rows, err := tx.QueryContext(ctx, query, emails...)
		if err != nil {
			return nil, err
		}
		found := 0
		for rows.Next() {
			var id, email string
			if err := rows.Scan(&id, &email); err != nil {
				rows.Close()
				return nil, err
			}
			if ids[email] == id {
				b.result.Imported++
			}
			ids[email] = id
			found++
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if found != len(chunk) {
			return nil, errors.New("incomplete contact import")
		}
	}
	b.result.Duplicates = len(b.entries) - b.result.Imported
	return ids, nil
}

// Repeated addresses still contribute tags. Use an index to keep assigning
// many records to the same group linear in the number of memberships.
func (b *contactImportBatch) assignGroups(groups []contactGroup, ids map[string]string, target string) ([]contactGroup, error) {
	members := make(map[int]map[string]bool)
	add := func(i int, id string) {
		if members[i] == nil {
			members[i] = make(map[string]bool)
			for _, existing := range groups[i].ContactIDs {
				members[i][existing] = true
			}
		}
		if !members[i][id] {
			groups[i].ContactIDs = append(groups[i].ContactIDs, id)
			members[i][id] = true
			b.result.MembershipsAdded++
		}
	}
	targetIndex := contactGroupIndex(groups, target)
	byName := make(map[string]int)
	for _, e := range b.entries {
		id := ids[e.email]
		if targetIndex >= 0 {
			add(targetIndex, id)
		}
		for _, name := range e.groups {
			i, ok := byName[name]
			if !ok {
				i = slices.IndexFunc(groups, func(g contactGroup) bool { return strings.EqualFold(g.Name, name) })
				if i < 0 {
					if len(groups) >= maxContactGroups {
						return nil, errContactImportLimit
					}
					i = len(groups)
					groups = append(groups, contactGroup{ID: newID("cg"), Name: name})
					b.result.GroupsCreated++
				}
				byName[name] = i
			}
			add(i, id)
		}
	}
	return groups, nil
}
