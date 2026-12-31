package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"blue-mail-api/internal/backup/nativedb"
)

type nativeForeignKey struct {
	Table, Name, Parent, Definition string
	Columns, ParentColumns          []string
}

func readNativeForeignKeys(ctx context.Context, db backupSnapshotQuery, driver string) ([]nativeForeignKey, error) {
	query := `SELECT k.table_name,k.constraint_name,k.column_name,k.referenced_table_name,k.referenced_column_name,k.ordinal_position,k.referenced_table_schema,''
		FROM information_schema.key_column_usage k WHERE k.table_schema=DATABASE() AND k.referenced_table_name IS NOT NULL ORDER BY k.table_name,k.constraint_name,k.ordinal_position`
	if driver == databaseDriverPostgres {
		query = `SELECT child.relname,c.conname,ca.attname,parent.relname,pa.attname,ord.n,pns.nspname,pg_get_constraintdef(c.oid)
		FROM pg_constraint c JOIN pg_class child ON child.oid=c.conrelid JOIN pg_namespace ns ON ns.oid=child.relnamespace
		JOIN pg_class parent ON parent.oid=c.confrelid JOIN pg_namespace pns ON pns.oid=parent.relnamespace
		CROSS JOIN LATERAL unnest(c.conkey,c.confkey) WITH ORDINALITY AS ord(childatt,parentatt,n)
		JOIN pg_attribute ca ON ca.attrelid=child.oid AND ca.attnum=ord.childatt
		JOIN pg_attribute pa ON pa.attrelid=parent.oid AND pa.attnum=ord.parentatt
		WHERE ns.nspname=current_schema() AND c.contype='f' ORDER BY child.relname,c.conname,ord.n`
	}
	var schema string
	schemaQuery := "SELECT DATABASE()"
	if driver == databaseDriverPostgres {
		schemaQuery = "SELECT current_schema()"
	}
	if err := db.QueryRowContext(ctx, schemaQuery).Scan(&schema); err != nil {
		return nil, errNativeDatabaseBackup
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, errNativeDatabaseBackup
	}
	defer rows.Close()
	keys := []nativeForeignKey{}
	allowed := map[string]bool{outboundSettingsTable: true, outboundOutboxTable: true}
	for _, table := range externalAdditiveTables {
		allowed[table.name] = true
	}
	for _, name := range externalSchemaTables {
		allowed[name] = true
	}
	for rows.Next() {
		var table, name, column, parent, parentColumn, parentSchema, definition string
		var order int
		if rows.Scan(&table, &name, &column, &parent, &parentColumn, &order, &parentSchema, &definition) != nil || !allowed[table] || !allowed[parent] || parentSchema != schema || !nativeIdentifierPattern.MatchString(name) || !nativeIdentifierPattern.MatchString(column) || !nativeIdentifierPattern.MatchString(parentColumn) || len(definition) > 4096 {
			return nil, errNativeDatabaseBackup
		}
		if len(keys) == 0 || keys[len(keys)-1].Table != table || keys[len(keys)-1].Name != name {
			keys = append(keys, nativeForeignKey{Table: table, Name: name, Parent: parent, Definition: definition})
		}
		key := &keys[len(keys)-1]
		if order != len(key.Columns)+1 || key.Parent != parent {
			return nil, errNativeDatabaseBackup
		}
		key.Columns = append(key.Columns, column)
		key.ParentColumns = append(key.ParentColumns, parentColumn)
		if len(keys) > 1024 || len(key.Columns) > 32 {
			return nil, errNativeDatabaseBackup
		}
	}
	if rows.Err() != nil {
		return nil, errNativeDatabaseBackup
	}
	return keys, nil
}

// Each predicate identifies a condition that prohibits restoring this
// database. Bound the statement size even for schemas with many composite
// keys, and let the database stop at the first offending row.
func checkNativeRestorePredicates(ctx context.Context, db backupSnapshotQuery, predicates []string, violation error) error {
	for batch := range slices.Chunk(predicates, 16) {
		var found bool
		if err := db.QueryRowContext(ctx, "SELECT "+strings.Join(batch, " OR ")).Scan(&found); err != nil {
			return nativeTargetDatabaseError(ctx, err)
		}
		if found {
			return violation
		}
	}
	return nil
}

func validateNativeForeignKeys(ctx context.Context, db backupSnapshotQuery, driver string, keys []nativeForeignKey) error {
	checks := make([]string, 0, len(keys))
	for _, key := range keys {
		table, tableErr := nativeIdentifier(driver, key.Table)
		parent, parentErr := nativeIdentifier(driver, key.Parent)
		if tableErr != nil || parentErr != nil || len(key.Columns) == 0 || len(key.Columns) != len(key.ParentColumns) {
			return errNativeDatabaseBackup
		}
		nonnull, equalities := make([]string, len(key.Columns)), make([]string, len(key.Columns))
		for i, column := range key.Columns {
			child, childErr := nativeIdentifier(driver, column)
			ref, refErr := nativeIdentifier(driver, key.ParentColumns[i])
			if childErr != nil || refErr != nil {
				return errNativeDatabaseBackup
			}
			nonnull[i] = "c." + child + " IS NOT NULL"
			equalities[i] = "p." + ref + "=c." + child
		}
		checks = append(checks, "EXISTS(SELECT 1 FROM "+table+" c WHERE "+strings.Join(nonnull, " AND ")+" AND NOT EXISTS (SELECT 1 FROM "+parent+" p WHERE "+strings.Join(equalities, " AND ")+"))")
	}
	return checkNativeRestorePredicates(ctx, db, checks, errNativeDatabaseBackup)
}

func checkNativeTargetEmpty(ctx context.Context, db backupSnapshotQuery, driver string, tables []nativedb.Table) error {
	checks := make([]string, 0, len(tables))
	for _, table := range tables {
		if table.Name == "schema_migrations" {
			continue
		}
		name, err := nativeIdentifier(driver, table.Name)
		if err != nil {
			return errNativeTargetDatabase
		}
		checks = append(checks, "EXISTS(SELECT 1 FROM "+name+")")
	}
	return checkNativeRestorePredicates(ctx, db, checks, errNativeTargetDatabase)
}

// Bound both statement parameters (at most 100 x 256 base columns) and
// buffered data. A larger individual row retains the archive's own limits.
const nativeInsertRows = 100
const nativeInsertBytes = 256 << 10

// insertNativeSnapshot runs inside the restore transaction, after checking
// the archive header against the trusted target schema. Keep only one batch
// even if the input interleaves tables. Never use SQL from the archive.
func insertNativeSnapshot(ctx context.Context, tx *sql.Tx, input io.Reader, header nativedb.Header, limits nativedb.Limits) (int64, error) {
	type insert struct{ prefix, tuple string }
	inserts := make(map[string]insert, len(header.Tables))
	for _, table := range header.Tables {
		name, err := nativeIdentifier(header.Driver, table.Name)
		if err != nil {
			return 0, err
		}
		var columns []string
		for _, column := range table.Columns {
			if column.Generated {
				continue
			}
			quoted, err := nativeIdentifier(header.Driver, column.Name)
			if err != nil {
				return 0, err
			}
			columns = append(columns, quoted)
		}
		inserts[table.Name] = insert{
			prefix: "INSERT INTO " + name + "(" + strings.Join(columns, ",") + ") VALUES ",
			tuple:  "(" + strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",") + ")",
		}
	}
	var current string
	var args []any
	var count, size int
	flush := func() error {
		if count == 0 {
			return nil
		}
		stmt := inserts[current]
		query := stmt.prefix + strings.TrimSuffix(strings.Repeat(stmt.tuple+",", count), ",")
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return nativeTargetDatabaseError(ctx, err)
		}
		clear(args)
		args = args[:0]
		count, size = 0, 0
		return nil
	}
	_, rows, err := nativedb.Read(ctx, input, limits, func(other nativedb.Header) error {
		if jsonEncode(other) != jsonEncode(header) {
			return errNativeDatabaseBackup
		}
		return nil
	}, func(table string, cells []nativedb.Cell) error {
		rowBytes := 0
		for _, cell := range cells {
			rowBytes += len(cell.Data)
		}
		if table != current || size+rowBytes > nativeInsertBytes {
			if err := flush(); err != nil {
				return err
			}
		}
		current = table
		for _, cell := range cells {
			value, err := cell.Value(limits.MaxCellBytes)
			if err != nil {
				return errNativeDatabaseBackup
			}
			args = append(args, value)
		}
		count++
		size += rowBytes
		if count == nativeInsertRows || size >= nativeInsertBytes {
			return flush()
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return rows, flush()
}

// Compare the complete archive with the trusted target, allowing only
// known v14 upgrades. Keep both headers intact for import.
// Missing mail columns use target defaults. Labels also need a backfill.
// Additive tables missing from legacy snapshots start empty.
func compareNativeSnapshotSchema(target, archive nativedb.Header) (matches, backfillLabels bool) {
	if reflect.DeepEqual(target, archive) {
		return true, false
	}
	if target.SchemaVersion != 14 {
		return false, false
	}
	target.Tables = slices.Clone(target.Tables)
	for _, table := range externalAdditiveTables {
		if !slices.ContainsFunc(archive.Tables, func(t nativedb.Table) bool { return t.Name == table.name }) {
			target.Tables = slices.DeleteFunc(target.Tables, func(t nativedb.Table) bool { return t.Name == table.name })
		}
	}
	if len(target.Tables) != len(archive.Tables) {
		return false, false
	}
	optional := map[string][]string{
		"messages":        {"reply_to", "in_reply_to", "msg_references", "draft_token", "draft_token_key"},
		"mail_labels":     {"sort_order"},
		"attachments":     {"content_id"},
		"scheduled_sends": {"batch_id", "batch_revoked", "mailbox_retries"},
		"send_queue":      {"marker_valid_after"},
	}
	for i, table := range target.Tables {
		if table.Name != archive.Tables[i].Name {
			return false, false
		}
		var current, legacy nativedb.Column
		switch {
		case table.Name == "folders":
			// Older v14 snapshots stored the lowercased name in VARCHAR(32).
			current = nativedb.Column{Name: "role", Type: "character varying", MaxLength: 255}
			if target.Driver == databaseDriverMySQL {
				current.Type, current.Collation = "varchar", "utf8mb4_bin"
			}
			legacy = current
			legacy.MaxLength = 32
		case target.Driver == databaseDriverMySQL && table.Name == "registration_invites":
			// The old v9 migration added TEXT instead of the fresh schema's
			// LONGTEXT.
			current, legacy = nativeMySQLInviteColumns()
		}
		if current.Name != "" {
			if j := slices.Index(table.Columns, current); j >= 0 && slices.Contains(archive.Tables[i].Columns, legacy) {
				target.Tables[i].Columns = slices.Clone(table.Columns)
				target.Tables[i].Columns[j] = legacy
			}
		}
		if optional[table.Name] == nil {
			continue
		}
		target.Tables[i].Columns = slices.DeleteFunc(slices.Clone(table.Columns), func(col nativedb.Column) bool {
			if !slices.Contains(optional[table.Name], col.Name) || slices.ContainsFunc(archive.Tables[i].Columns, func(c nativedb.Column) bool { return c.Name == col.Name }) {
				return false
			}
			if table.Name == "mail_labels" {
				backfillLabels = true
			}
			return true
		})
	}
	if !reflect.DeepEqual(target, archive) {
		return false, false
	}
	return true, backfillLabels
}

// restoreNativeDatabaseRows imports only into an explicitly selected EMPTY
// same-engine database. Tables are created by the trusted application schema,
// never from archived DDL. It does not activate the database or start workers.
func restoreNativeDatabaseRows(ctx context.Context, cfg Config, input string, maxBytes int64, expectedDatabaseSHA256 ...string) (nativedb.Header, int64, error) {
	var empty nativedb.Header
	cfg = normalizeDatabaseConfig(cfg)
	info, err := os.Lstat(input)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return empty, 0, errNativeDatabaseBackup
	}
	file, err := os.Open(input)
	if err != nil {
		return empty, 0, errNativeDatabaseBackup
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return empty, 0, errNativeDatabaseBackup
	}
	limits := nativedb.DefaultLimits()
	limits.MaxBytes = maxBytes
	firstDigest := sha256.New()
	header, expectedRows, err := nativedb.Read(ctx, io.TeeReader(file, firstDigest), limits, nil, nil)
	if err != nil {
		return empty, 0, nativeImportFailure(ctx, err, errNativeDatabaseBackup)
	}
	if header.Driver != cfg.DBDriver || header.SchemaVersion != externalSchemaVersion {
		return empty, 0, errNativeDatabaseBackup
	}
	if len(expectedDatabaseSHA256) > 1 {
		return empty, 0, errNativeDatabaseBackup
	}
	if len(expectedDatabaseSHA256) == 1 {
		if hex.EncodeToString(firstDigest.Sum(nil)) != strings.ToLower(expectedDatabaseSHA256[0]) {
			return empty, 0, errNativeDatabaseBackup
		}
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return empty, 0, errNativeDatabaseBackup
	}
	db, err := openNativeBackupDatabase(ctx, cfg)
	if err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	defer conn.Close()
	unlock, err := lockExternalSchema(ctx, conn, cfg.DBDriver)
	if err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	defer unlock()
	family, err := nativeDatabaseFamily(ctx, conn, cfg.DBDriver)
	if err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	if family != header.Family {
		return empty, 0, errNativeTargetDatabase
	}
	if err := initializeExternalSchemaOnConn(ctx, conn, cfg.DBDriver, true); err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	if slices.ContainsFunc(header.Tables, func(t nativedb.Table) bool { return t.Name == outboundSettingsTable }) {
		if err := ensureOutboundWebhookSchema(ctx, conn, cfg.DBDriver); err != nil {
			return empty, 0, nativeTargetDatabaseError(ctx, err)
		}
	}
	actual, err := nativeSchemaHeader(ctx, conn, cfg.DBDriver)
	if err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	matches, backfillLabels := compareNativeSnapshotSchema(actual, header)
	if !matches {
		return empty, 0, errNativeTargetDatabase
	}
	keys, err := readNativeForeignKeys(ctx, conn, cfg.DBDriver)
	if err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	if cfg.DBDriver == databaseDriverMySQL {
		if _, err := conn.ExecContext(ctx, "SET SESSION FOREIGN_KEY_CHECKS=0"); err != nil {
			return empty, 0, nativeTargetDatabaseError(ctx, err)
		}
		defer func() {
			cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			conn.ExecContext(cleanup, "SET SESSION FOREIGN_KEY_CHECKS=1")
		}()
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable})
	if err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	defer tx.Rollback()
	if err := checkNativeTargetEmpty(ctx, tx, cfg.DBDriver, actual.Tables); err != nil {
		return empty, 0, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM schema_migrations"); err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	if cfg.DBDriver == databaseDriverPostgres {
		for _, key := range keys {
			table, _ := nativeIdentifier(cfg.DBDriver, key.Table)
			name, _ := nativeIdentifier(cfg.DBDriver, key.Name)
			if _, err := tx.ExecContext(ctx, "ALTER TABLE "+table+" DROP CONSTRAINT "+name); err != nil {
				return empty, 0, nativeTargetDatabaseError(ctx, err)
			}
		}
	}
	secondDigest := sha256.New()
	rows, err := insertNativeSnapshot(ctx, tx, io.TeeReader(file, secondDigest), header, limits)
	if err != nil {
		return empty, 0, nativeImportFailure(ctx, err, errNativeDatabaseBackup)
	}
	if rows != expectedRows || hex.EncodeToString(firstDigest.Sum(nil)) != hex.EncodeToString(secondDigest.Sum(nil)) {
		return empty, 0, errNativeDatabaseBackup
	}
	if backfillLabels {
		if _, err := tx.ExecContext(ctx, externalLabelOrderSQL(cfg.DBDriver)); err != nil {
			return empty, 0, nativeTargetDatabaseError(ctx, err)
		}
	}
	if err := validateNativeForeignKeys(ctx, tx, cfg.DBDriver, keys); err != nil {
		return empty, 0, err
	}
	if err := validateExternalSchema(ctx, tx, externalSchemaTables, "external_schema_v1_"+cfg.DBDriver); err != nil {
		if errors.Is(err, errUnsupportedMigrationHistory) {
			return empty, 0, errNativeDatabaseBackup
		}
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	if cfg.DBDriver == databaseDriverPostgres {
		for _, key := range keys {
			table, _ := nativeIdentifier(cfg.DBDriver, key.Table)
			name, _ := nativeIdentifier(cfg.DBDriver, key.Name)
			if _, err := tx.ExecContext(ctx, "ALTER TABLE "+table+" ADD CONSTRAINT "+name+" "+key.Definition); err != nil {
				return empty, 0, nativeTargetDatabaseError(ctx, err)
			}
		}
	}
	final, err := file.Stat()
	if err != nil || !os.SameFile(opened, final) || final.Size() != info.Size() || !final.ModTime().Equal(info.ModTime()) {
		return empty, 0, errNativeDatabaseBackup
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return empty, 0, errNativeDatabaseBackup
	}
	marker, err := json.Marshal(map[string]any{"version": 1, "driver": cfg.DBDriver, "databaseSHA256": hex.EncodeToString(firstDigest.Sum(nil)), "operation": hex.EncodeToString(random[:]), "createdAt": time.Now().UTC()})
	if err != nil {
		return empty, 0, errNativeDatabaseBackup
	}
	key, _ := nativeIdentifier(cfg.DBDriver, "key")
	if _, err := tx.ExecContext(ctx, "INSERT INTO system_settings("+key+",value,updated_at) VALUES(?,?,?)", nativeRestorePendingKey, string(marker), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	if err := tx.Commit(); err != nil {
		return empty, 0, nativeTargetDatabaseError(ctx, err)
	}
	return header, rows, nil
}

const nativeRestorePendingKey = "backup.native.restore.pending.v1"

func checkNativeRestoreActivation(ctx context.Context, db backupSnapshotQuery, driver string, roots ...string) error {
	_, err := validatedNativeActivation(ctx, db, driver, roots...)
	return err
}

// A clean database with no installed plan returns (nil, nil). Deployment
// verification requires the active marker from this same statement snapshot.
func validatedNativeActivation(ctx context.Context, db backupSnapshotQuery, driver string, roots ...string) (*nativeRestoreMarker, error) {
	key, err := nativeIdentifier(driver, "key")
	if err != nil {
		return nil, errNativeDatabaseBackup
	}
	// Rollback keeps the active marker and inserts a pending guard. Read both
	// from one statement snapshot so the checks cannot straddle that commit.
	lookup := " FROM system_settings WHERE " + key + "=?"
	var pending bool
	var raw sql.NullString
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+lookup+"),(SELECT value"+lookup+")", nativeRestorePendingKey, nativeRestoreActiveKey).Scan(&pending, &raw); err != nil {
		return nil, errNativeDatabaseBackup
	}
	if pending {
		return nil, errors.New("native restored database is not activated; complete verified maintenance installation before starting services")
	}
	if len(roots) < 2 {
		if raw.Valid {
			return nil, errNativeDatabaseBackup
		}
		return nil, nil
	}
	planBytes, planErr := nativeFileBytes(filepath.Join(roots[0], "restore-install-plan.json"), 32<<10)
	if !raw.Valid {
		if !errors.Is(planErr, os.ErrNotExist) {
			return nil, errNativeDatabaseBackup
		}
		return nil, nil
	}
	active, err := decodeNativeRestoreMarker(raw.String, driver)
	if err != nil || planErr != nil || active.Phase != "active" || active.Plan == nil || !sameNativePlan(active, active.Plan.Targets) || active.Plan.RuntimeDataRoot != roots[0] || active.Plan.RuntimeMailRoot != roots[1] {
		return nil, errNativeDatabaseBackup
	}
	digest := sha256.Sum256(planBytes)
	if hex.EncodeToString(digest[:]) != active.PlanSHA256 {
		return nil, errNativeDatabaseBackup
	}
	var plan NativeInstallationPlan
	if json.Unmarshal(planBytes, &plan) != nil || !reflect.DeepEqual(&plan, active.Plan) {
		return nil, errNativeDatabaseBackup
	}
	return &active, nil
}
