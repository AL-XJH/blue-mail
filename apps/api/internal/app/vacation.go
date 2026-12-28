package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

type vacationSettings struct {
	Enabled bool   `json:"enabled"`
	StartAt string `json:"startAt"`
	EndAt   string `json:"endAt"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// SQLite 的迁移可以重复执行。外部数据库的原生备份和启动校验都要求
// 固定表清单，沿用转发地址的做法，在 system_settings 中按用户隔离。
func (a *App) migrateVacation(ctx context.Context) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS vacation_settings (
			user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			enabled INTEGER NOT NULL DEFAULT 0,
			start_at TEXT NOT NULL, end_at TEXT NOT NULL,
			subject TEXT NOT NULL, body TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS vacation_replies (
			user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			sender_hash TEXT NOT NULL, replied_at TEXT NOT NULL,
			PRIMARY KEY(user_id,sender_hash)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_vacation_expiry ON vacation_replies(user_id,replied_at)`,
	} {
		if _, err := a.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) vacationSettings(ctx context.Context, db dbQueryer, userID string) (vacationSettings, error) {
	var s vacationSettings
	var err error
	if a.config().DBDriver == databaseDriverSQLite {
		err = db.QueryRowContext(ctx, `SELECT enabled,start_at,end_at,subject,body FROM vacation_settings WHERE user_id=?`, userID).
			Scan(&s.Enabled, &s.StartAt, &s.EndAt, &s.Subject, &s.Body)
	} else {
		var raw string
		key := keyColumnSQL(a.config().DBDriver)
		err = db.QueryRowContext(ctx, "SELECT value FROM system_settings WHERE "+key+"=?", "vacation:"+userID).Scan(&raw)
		if err == nil {
			err = json.Unmarshal([]byte(raw), &s)
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return vacationSettings{}, nil
	}
	return s, err
}

func (a *App) saveVacationSettings(ctx context.Context, tx *sql.Tx, userID string, s vacationSettings) error {
	if a.config().DBDriver != databaseDriverSQLite {
		return a.saveVacationRecord(ctx, tx, "vacation:"+userID, jsonEncode(s), a.now())
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO vacation_settings(user_id,enabled,start_at,end_at,subject,body)
		VALUES(?,?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET enabled=excluded.enabled,start_at=excluded.start_at,
		end_at=excluded.end_at,subject=excluded.subject,body=excluded.body`,
		userID, boolInt(s.Enabled), s.StartAt, s.EndAt, s.Subject, s.Body)
	return err
}

func (a *App) saveVacationRecord(ctx context.Context, tx *sql.Tx, name, value string, now time.Time) error {
	driver := a.config().DBDriver
	key := keyColumnSQL(driver)
	query := upsertSQL(driver, "INSERT INTO system_settings("+key+",value,updated_at) VALUES(?,?,?)", "("+key+")",
		"value=excluded.value,updated_at=excluded.updated_at", "value=VALUES(value),updated_at=VALUES(updated_at)")
	_, err := tx.ExecContext(ctx, query, name, value, localDeliveryTimestamp(now))
	return err
}

func (s *vacationSettings) validate() error {
	for _, field := range []*string{&s.StartAt, &s.EndAt} {
		if *field == "" {
			continue
		}
		stamp := parseTime(*field).UTC()
		if stamp.IsZero() || stamp.Year() < 1 || stamp.Year() > 9999 {
			return errors.New("startAt and endAt must be RFC3339 timestamps or empty")
		}
		*field = stamp.Format(time.RFC3339Nano)
	}
	if s.StartAt != "" && s.EndAt != "" && !parseTime(s.EndAt).After(parseTime(s.StartAt)) {
		return errors.New("endAt must be after startAt")
	}
	if err := validateDisplayText(s.Subject, 200, false); err != nil {
		return err
	}
	if err := validateDisplayText(s.Body, 10000, true); err != nil {
		return err
	}
	s.Subject = strings.TrimSpace(s.Subject)
	if s.Enabled && (s.Subject == "" || strings.TrimSpace(s.Body) == "") {
		return errors.New("subject and body are required when enabled")
	}
	return nil
}

func (s vacationSettings) active(now time.Time) bool {
	return s.Enabled && (s.StartAt == "" || !now.Before(parseTime(s.StartAt))) &&
		(s.EndAt == "" || now.Before(parseTime(s.EndAt)))
}

func (a *App) respondVacation(w http.ResponseWriter, s vacationSettings) {
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, struct {
		vacationSettings
		Active bool `json:"active"`
	}{s, s.active(a.now())})
}

func (a *App) handleGetVacation(w http.ResponseWriter, r *http.Request) {
	s, err := a.vacationSettings(r.Context(), a.db, currentUser(r).ID)
	if err != nil {
		a.respondInternalError(w, err)
		return
	}
	a.respondVacation(w, s)
}

// 只切换开关时保留已有模板。显式传空字符串可以清空单侧时间限制。
func (a *App) handleSaveVacation(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool   `json:"enabled"`
		StartAt *string `json:"startAt"`
		EndAt   *string `json:"endAt"`
		Subject *string `json:"subject"`
		Body    *string `json:"body"`
	}
	if err := decodeJSONWithLimit(r, &req, 128<<10); err != nil {
		badRequest(w, err)
		return
	}
	if req.Enabled == nil {
		badRequest(w, errors.New("enabled is required"))
		return
	}
	ctx, userID := r.Context(), currentUser(r).ID
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		a.respondInternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err := a.lockUserQuotaRowTx(ctx, tx, userID); err != nil {
		a.respondInternalError(w, err)
		return
	}
	s, err := a.vacationSettings(ctx, tx, userID)
	if err != nil {
		a.respondInternalError(w, err)
		return
	}
	s.Enabled = *req.Enabled
	if req.StartAt != nil {
		s.StartAt = *req.StartAt
	}
	if req.EndAt != nil {
		s.EndAt = *req.EndAt
	}
	if req.Subject != nil {
		s.Subject = *req.Subject
	}
	if req.Body != nil {
		s.Body = *req.Body
	}
	if err := s.validate(); err != nil {
		badRequest(w, err)
		return
	}
	if err := a.saveVacationSettings(ctx, tx, userID, s); err != nil {
		a.respondInternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.respondInternalError(w, err)
		return
	}
	a.respondVacation(w, s)
}
