package app

import (
	"context"
	"database/sql"
	sqldriver "database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

const externalSchemaVersion = 14

// Keep additive v14 repairs out of the historical migration table sets.
const (
	externalIMAPDeletedMessagesTable = "external_imap_deleted_messages"
	externalAllowedSendersTable      = "allowed_senders"
	externalIMAPPendingFetchesTable  = "external_imap_pending_fetches"
	externalIMAPFolderSnapshotsTable = "external_imap_folder_snapshots"
	externalIMAPAccountOrderTable    = "external_imap_account_order"
	externalIMAPFolderOrderTable     = "external_imap_folder_order"
)

var externalAdditiveTables = []struct {
	name string
	ddl  func(string) string
}{
	{externalIMAPDeletedMessagesTable, externalIMAPDeletedMessagesDDL},
	{externalAllowedSendersTable, externalAllowedSendersDDL},
	{externalIMAPPendingFetchesTable, externalIMAPPendingFetchesDDL},
	{externalIMAPFolderSnapshotsTable, externalIMAPFolderSnapshotsDDL},
	{externalIMAPAccountOrderTable, externalIMAPAccountOrderDDL},
	{externalIMAPFolderOrderTable, externalIMAPFolderOrderDDL},
}

func externalIMAPAccountOrderDDL(driver string) string {
	statement := `CREATE TABLE IF NOT EXISTS external_imap_account_order (
			user_id VARCHAR(64) NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			account_id VARCHAR(64) NOT NULL REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			position INTEGER NOT NULL DEFAULT 0,
			created_at VARCHAR(35) NOT NULL,
			PRIMARY KEY(user_id,account_id)
		)`
	if driver == databaseDriverMySQL {
		return postgresTableToMySQL(statement)
	}
	return statement
}

func externalIMAPFolderOrderDDL(driver string) string {
	statement := `CREATE TABLE IF NOT EXISTS external_imap_folder_order (
			account_id VARCHAR(64) NOT NULL REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			remote_folder VARCHAR(255) NOT NULL,
			position INTEGER NOT NULL DEFAULT 0,
			created_at VARCHAR(35) NOT NULL,
			PRIMARY KEY(account_id,remote_folder)
		)`
	if driver == databaseDriverMySQL {
		return postgresTableToMySQL(statement)
	}
	return statement
}

func externalIMAPPendingFetchesDDL(driver string) string {
	statement := `CREATE TABLE IF NOT EXISTS external_imap_pending_fetches (
			account_id VARCHAR(64) NOT NULL REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			remote_folder VARCHAR(255) NOT NULL,
			uid_validity BIGINT NOT NULL,
			uid BIGINT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			next_attempt_at VARCHAR(35) NOT NULL,
			created_at VARCHAR(35) NOT NULL,
			updated_at VARCHAR(35) NOT NULL,
			PRIMARY KEY(account_id,remote_folder,uid_validity,uid)
		)`
	const due = `idx_external_imap_pending_due (account_id,remote_folder,uid_validity,next_attempt_at)`
	if driver == databaseDriverMySQL {
		return addMySQLTableDefinitions(postgresTableToMySQL(statement), "INDEX "+due)
	}
	return statement + `; CREATE INDEX IF NOT EXISTS idx_external_imap_pending_due
		ON external_imap_pending_fetches(account_id,remote_folder,uid_validity,next_attempt_at)`
}

func externalIMAPFolderSnapshotsDDL(driver string) string {
	statement := `CREATE TABLE IF NOT EXISTS external_imap_folder_snapshots (
			account_id VARCHAR(64) PRIMARY KEY REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			payload TEXT NOT NULL,
			fetched_at VARCHAR(35) NOT NULL
		)`
	if driver == databaseDriverMySQL {
		return postgresTableToMySQL(statement)
	}
	return statement
}

func externalIMAPDeletedMessagesDDL(driver string) string {
	statement := `CREATE TABLE IF NOT EXISTS external_imap_deleted_messages (
			account_id VARCHAR(64) NOT NULL REFERENCES external_imap_accounts(id) ON DELETE CASCADE,
			remote_folder VARCHAR(255) NOT NULL,
			uid_validity BIGINT NOT NULL DEFAULT 0,
			uid BIGINT NOT NULL DEFAULT 0,
			created_at VARCHAR(35) NOT NULL,
			PRIMARY KEY(account_id,remote_folder,uid_validity,uid)
		)`
	if driver == databaseDriverMySQL {
		return postgresTableToMySQL(statement)
	}
	return statement
}

func externalAllowedSendersDDL(driver string) string {
	statement := `CREATE TABLE IF NOT EXISTS allowed_senders (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id VARCHAR(64) NOT NULL DEFAULT '',
			email VARCHAR(320) NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			created_at VARCHAR(35) NOT NULL,
			updated_at VARCHAR(35) NOT NULL,
			UNIQUE(user_id,mailbox_id,email)
		)`
	if driver == databaseDriverMySQL {
		return postgresTableToMySQL(statement)
	}
	return statement
}

// Additive indexes preserve the native archive schema and column layout.
const inviteCreatorIndex = "idx_registration_invites_creator_page ON registration_invites(created_by,created_at DESC,id DESC)"
const aliasDomainIndex = "idx_aliases_domain_page ON aliases(domain_id,source,id)"
const userRoleIndex = "idx_users_role_page ON users(role,created_at DESC,id DESC)"
const mailboxDomainIndex = "idx_mailboxes_domain_page ON mailboxes(domain_id,address,id)"
const shareOwnerIndex = "idx_mailbox_shares_owner ON mailbox_shares(owner_user_id,expires_at,mailbox_id)"
const mailboxUserIndex = "idx_mailboxes_user_page ON mailboxes(user_id,address,id)"

// Snapshot and draft collection check ownership by local folder across accounts.
const externalIMAPLocalFolderIndex = "idx_external_imap_folder_local ON external_imap_folder_states(local_folder_id,account_id)"

// Revocation deletes challenges by user in the same transaction as sessions.
// InnoDB already indexes this foreign key. SQLite and PostgreSQL need the DDL.
const loginChallengeUserIndex = "CREATE INDEX IF NOT EXISTS idx_login_challenges_user ON login_challenges(user_id)"

// Collection guards look up every referring domain by the target mailbox.
// InnoDB already supplies this index for the target foreign key.
const collectionTargetIndex = "CREATE INDEX IF NOT EXISTS idx_domain_collections_target ON domain_collections(target_mailbox_id)"

// Only link flows have a user to revoke. Keep anonymous login traffic out
// of this index. InnoDB already supplies a full index for the foreign key.
const oauthStateUserIndex = "CREATE INDEX IF NOT EXISTS idx_oauth_login_states_user ON oauth_login_states(user_id) WHERE user_id IS NOT NULL"

func postgresAdminPageIndexes() string {
	return "CREATE INDEX IF NOT EXISTS " + strings.Join([]string{
		inviteCreatorIndex, aliasDomainIndex, mailboxDomainIndex, mailboxUserIndex, shareOwnerIndex, userRoleIndex, externalIMAPLocalFolderIndex, folderUIDValidityIndex,
	}, ";CREATE INDEX IF NOT EXISTS ")
}

func ensureAdminPageIndexes(ctx context.Context, conn *sql.Conn, driver string) error {
	if driver == databaseDriverPostgres {
		// pgx executes parameter-free statements together in a single round trip.
		_, err := conn.ExecContext(ctx, postgresAdminPageIndexes())
		return err
	}
	var invites, aliases, domains, owners, shareOwners, roles int
	var recipient, pending, pendingColumn, localFolder, folderValidity int
	if driver != databaseDriverMySQL {
		return errors.New("unsupported index dialect")
	}
	// Avoid a DDL lock on every startup. Check all indexes in one round
	// trip under the schema lock, including retries after a partial upgrade.
	err := conn.QueryRowContext(ctx, `SELECT
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='registration_invites' AND index_name='idx_registration_invites_creator_page'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='aliases' AND index_name='idx_aliases_domain_page'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='mailboxes' AND index_name='idx_mailboxes_domain_page'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='mailboxes' AND index_name='idx_mailboxes_user_page'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='mailbox_shares' AND index_name='idx_mailbox_shares_owner'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='users' AND index_name='idx_users_role_page'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='mailbox_push_requests' AND index_name='idx_mailbox_push_recipient'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='mailbox_push_requests' AND index_name='idx_mailbox_push_one_pending'),
    EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='mailbox_push_requests' AND column_name='pending_mailbox_id'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='external_imap_folder_states' AND index_name='idx_external_imap_folder_local'),
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='folders' AND index_name='idx_folders_uid_validity')`).Scan(&invites, &aliases, &domains, &owners, &shareOwners, &roles, &recipient, &pending, &pendingColumn, &localFolder, &folderValidity)
	if err != nil {
		return err
	}
	if pendingColumn == 0 {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE mailbox_push_requests ADD COLUMN pending_mailbox_id VARCHAR(64) GENERATED ALWAYS AS (CASE WHEN status='pending' THEN mailbox_id ELSE NULL END) VIRTUAL`); err != nil {
			return err
		}
	}
	if pending == 0 {
		if _, err := conn.ExecContext(ctx, `CREATE UNIQUE INDEX idx_mailbox_push_one_pending ON mailbox_push_requests(pending_mailbox_id)`); err != nil {
			return err
		}
	}
	for _, idx := range []struct {
		definition string
		present    int
	}{
		{inviteCreatorIndex, invites}, {aliasDomainIndex, aliases},
		{mailboxDomainIndex, domains}, {mailboxUserIndex, owners},
		{shareOwnerIndex, shareOwners}, {userRoleIndex, roles},
		{"idx_mailbox_push_recipient ON mailbox_push_requests(to_user_id,status,created_at DESC)", recipient},
		{externalIMAPLocalFolderIndex, localFolder},
		{folderUIDValidityIndex, folderValidity},
	} {
		if idx.present == 0 {
			if _, err := conn.ExecContext(ctx, "CREATE INDEX "+idx.definition); err != nil {
				return err
			}
		}
	}
	return nil
}

var externalSchemaTables = []string{
	"domain_collections",
	"domain_collection_audit",
	"local_delivery_jobs",
	"aliases",
	"api_tokens",
	"attachments",
	"blocked_senders",
	"contacts",
	"delivery_events",
	"domains",
	"external_imap_accounts",
	"external_imap_folder_states",
	"external_imap_hidden_folders",
	"external_imap_messages",
	"external_imap_sync_runs",
	"folders",
	"imap_events",
	"login_challenges",
	"login_rate_limits",
	"oauth_identities",
	"oauth_login_states",
	"oauth_registration_challenges",
	"registration_invites",
	"mail_labels",
	"mail_rules",
	"mail_signatures",
	"mail_templates",
	"mailbox_share_audit_events",
	"mailbox_share_folders",
	"mailbox_share_labels",
	"mailbox_shares",
	"mailboxes",
	"mailbox_creation_events",
	"message_labels",
	"messages",
	"permission_groups",
	"pop3_events",
	"scheduled_sends",
	"schema_migrations",
	"send_as_grants",
	"send_audit_events",
	"send_idempotency_keys",
	"send_queue",
	"sent_message_dedupe_keys",
	"sessions",
	"smtp_send_events",
	"status_webhook_outbox",
	"system_settings",
	"telegram_notification_outbox",
	"telegram_notification_settings",
	"user_permission_groups",
	"users",
	"user_notifications",
	"mailbox_push_requests",
}

// initializeExternalSchema initializes or upgrades a PostgreSQL or MySQL database.
// Existing unversioned databases are intentionally rejected: importing SQLite
// data requires an explicit data migration and must never happen at startup.
func initializeExternalSchema(ctx context.Context, db *sql.DB, driver string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("external schema: reserve connection: %w", err)
	}
	defer conn.Close()
	return initializeExternalSchemaOnConn(ctx, conn, driver, false)
}

// A native restore holds this same connection's schema lock until row import
// commits, and requires an empty database rather than migrating existing data.
func initializeExternalSchemaOnConn(ctx context.Context, conn *sql.Conn, driver string, requireEmpty bool) (err error) {
	driver = strings.ToLower(strings.TrimSpace(driver))
	var migrationName string
	switch driver {
	case databaseDriverPostgres:
		migrationName = "external_schema_v1_postgres"
	case databaseDriverMySQL:
		migrationName = "external_schema_v1_mysql"
	default:
		return fmt.Errorf("external schema: unsupported database driver %q", driver)
	}

	unlock, err := lockExternalSchema(ctx, conn, driver)
	if err != nil {
		return err
	}
	defer unlock()

	tables, err := listExternalSchemaTables(ctx, conn, driver)
	if err != nil {
		return err
	}
	if requireEmpty && len(tables) != 0 {
		return errNativeDatabaseBackup
	}
	if driver == databaseDriverMySQL && len(tables) != 0 {
		partial, checkErr := incompleteMySQLFreshSchema(ctx, conn, tables)
		if checkErr != nil {
			return checkErr
		}
		if partial {
			// A previous fresh installation was interrupted after MySQL had
			// committed some DDL but before schema_migrations existed or got
			// any rows. Drop only that partial state and retry from scratch.
			if cleanupErr := cleanupIncompleteMySQLFreshSchema(ctx, conn); cleanupErr != nil {
				return fmt.Errorf("external schema: cleanup incomplete MySQL fresh schema: %w", cleanupErr)
			}
			tables = nil
		}
	}
	if len(tables) == 0 && driver == databaseDriverMySQL {
		// MySQL cannot roll back DDL. The database was empty immediately above,
		// so every table now present belongs to this failed fresh installation.
		defer func() {
			if err == nil {
				return
			}
			cleanupErr := cleanupIncompleteMySQLFreshSchema(ctx, conn)
			if cleanupErr != nil {
				err = fmt.Errorf("%w; cleanup incomplete MySQL schema: %v", err, cleanupErr)
			}
		}()
	}
	if len(tables) != 0 {
		if err := applyExternalSchemaMigrations(ctx, conn, driver, tables, migrationName); err != nil {
			return err
		}
		if !slices.Contains(tables, "mailbox_push_requests") {
			pushTable := strings.Replace(mailboxPushExternalTable(driver), "CREATE TABLE ", "CREATE TABLE IF NOT EXISTS ", 1)
			if _, err := conn.ExecContext(ctx, pushTable); err != nil {
				return err
			}
		}
		if driver == databaseDriverPostgres {
			// Send the idempotent DDL as one pgx batch, leaving a separate
			// catalog check for the v14 mail columns after validation.
			ddl := append(outboundWebhookSchemaStatements(driver),
				loginChallengeUserIndex, oauthStateUserIndex, collectionTargetIndex,
				`CREATE INDEX IF NOT EXISTS idx_mailbox_push_recipient ON mailbox_push_requests(to_user_id,status,created_at DESC)`,
				`CREATE UNIQUE INDEX IF NOT EXISTS idx_mailbox_push_one_pending ON mailbox_push_requests(mailbox_id) WHERE status='pending'`,
				postgresAdminPageIndexes())
			if _, err := conn.ExecContext(ctx, strings.Join(ddl, ";")); err != nil {
				return err
			}
		} else if err := ensureMySQLWebhookSchema(ctx, conn, tables); err != nil {
			return err
		}
		tables, err = listExternalSchemaTables(ctx, conn, driver)
		if err != nil {
			return err
		}
		if err := validateExternalSchema(ctx, conn, tables, migrationName); err != nil {
			return err
		}
		for _, table := range externalAdditiveTables {
			if !slices.Contains(tables, table.name) {
				if _, err := conn.ExecContext(ctx, table.ddl(driver)); err != nil {
					return fmt.Errorf("external schema: create %s: %w", table.name, err)
				}
			}
		}
		if err := ensureExternalColumnRepairs(ctx, conn, driver); err != nil {
			return fmt.Errorf("external schema: %w", err)
		}
		if driver == databaseDriverMySQL {
			return ensureAdminPageIndexes(ctx, conn, driver)
		}
		return nil
	}

	var statements []string
	if driver == databaseDriverPostgres {
		statements = append(postgresFreshSchema(), loginChallengeUserIndex, oauthStateUserIndex, collectionTargetIndex)
	} else {
		statements = mysqlFreshSchema()
	}
	for _, table := range externalAdditiveTables {
		statements = append(statements, table.ddl(driver))
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("external schema: apply v%d statement %d: %w", externalSchemaVersion, i+1, err)
		}
	}
	if !requireEmpty {
		if err := ensureOutboundWebhookSchema(ctx, executor, driver); err != nil {
			return err
		}
	}
	if err := recordExternalSchemaHistory(ctx, executor, migrationName); err != nil {
		return err
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit PostgreSQL migration: %w", err)
		}
	}
	return nil
}

// Some v14 installations and native snapshots predate sort_order. Repair
// them under the schema lock without changing the migration history.
func ensureExternalLabelOrder(ctx context.Context, conn *sql.Conn, driver string, exists bool) error {
	const add = `ALTER TABLE mail_labels ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0`
	if driver == databaseDriverPostgres {
		if exists {
			return nil
		}
		// A parameter-free pgx batch is one implicit transaction.
		_, err := conn.ExecContext(ctx, add+";"+externalLabelOrderSQL(driver))
		return err
	}
	// MySQL commits DDL before the backfill. Retry zero positions after an
	// interrupted upgrade without rewriting positions already set by users.
	if !exists {
		if _, err := conn.ExecContext(ctx, add); err != nil {
			return err
		}
	} else {
		var pending bool
		if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM mail_labels WHERE sort_order=0)").Scan(&pending); err != nil || !pending {
			return err
		}
	}
	_, err := conn.ExecContext(ctx, externalLabelOrderSQL(driver))
	return err
}

func externalLabelOrderSQL(driver string) string {
	const positions = `SELECT l.id,p.last_order+ROW_NUMBER() OVER (PARTITION BY l.mailbox_id ORDER BY l.created_at,l.id) AS new_order
 FROM mail_labels l JOIN (SELECT mailbox_id,MAX(sort_order) AS last_order FROM mail_labels GROUP BY mailbox_id) p
 ON l.mailbox_id=p.mailbox_id WHERE l.sort_order=0`
	if driver == databaseDriverMySQL {
		return `UPDATE mail_labels l JOIN (` + positions + `) ranked ON l.id=ranked.id SET l.sort_order=ranked.new_order WHERE l.sort_order=0`
	}
	return `UPDATE mail_labels l SET sort_order=ranked.new_order FROM (` + positions + `) ranked WHERE l.id=ranked.id AND l.sort_order=0`
}

// Called under the schema lock. On a current database avoid one version
// probe per historical migration and the intervening catalog reloads. This
// check only controls migration dispatch. The caller still repairs additive
// indexes and validates every marker and table before accepting the database.
func applyExternalSchemaMigrations(ctx context.Context, conn *sql.Conn, driver string, tables []string, migrationName string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations").Scan(&count, &version); err != nil {
		return fmt.Errorf("external schema: read migration version: %w", err)
	}
	if count == externalSchemaVersion && version == externalSchemaVersion {
		return nil
	}
	var err error
	if err := migrateExternalSchemaV2(ctx, conn, driver, tables, migrationName); err != nil {
		return err
	}
	tables, err = listExternalSchemaTables(ctx, conn, driver)
	if err != nil {
		return err
	}
	if err := migrateExternalSchemaV3(ctx, conn, driver, tables); err != nil {
		return err
	}
	tables, err = listExternalSchemaTables(ctx, conn, driver)
	if err != nil {
		return err
	}
	if err := migrateExternalSchemaV4(ctx, conn, driver, tables); err != nil {
		return err
	}
	tables, err = listExternalSchemaTables(ctx, conn, driver)
	if err != nil {
		return err
	}
	if err := migrateExternalSchemaV5(ctx, conn, driver, tables); err != nil {
		return err
	}
	tables, err = listExternalSchemaTables(ctx, conn, driver)
	if err != nil {
		return err
	}
	if err := migrateExternalSchemaV6(ctx, conn, driver); err != nil {
		return err
	}
	if err := migrateExternalSchemaV7(ctx, conn, driver); err != nil {
		return err
	}
	if err := migrateExternalSchemaV8(ctx, conn, driver); err != nil {
		return err
	}
	tables, err = listExternalSchemaTables(ctx, conn, driver)
	if err != nil {
		return err
	}
	if err := migrateExternalSchemaV9(ctx, conn, driver, tables); err != nil {
		return err
	}
	if err := migrateExternalSchemaV10(ctx, conn, driver); err != nil {
		return err
	}
	if err := migrateExternalSchemaV11(ctx, conn, driver); err != nil {
		return err
	}
	if err := migrateExternalSchemaV12(ctx, conn, driver); err != nil {
		return err
	}
	if err := migrateExternalSchemaV13(ctx, conn, driver); err != nil {
		return err
	}
	if err := migrateExternalSchemaV14(ctx, conn, driver); err != nil {
		return err
	}
	return nil
}

type externalSchemaExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// MySQL commits each DDL statement immediately. If the process stops before the
// version marker is written, replaying an already applied statement is safe and
// must not leave the database permanently unable to start.
func externalSchemaStatementAlreadyApplied(driver string, err error) bool {
	if driver != databaseDriverMySQL || err == nil {
		return false
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		// MySQL messages follow the server locale; object-exists error numbers
		// remain stable when replaying DDL after a partially applied migration.
		switch mysqlErr.Number {
		case 1050, 1060, 1061: // table, column, index already exists
			return true
		default:
			return false
		}
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "duplicate column") ||
		strings.Contains(message, "duplicate key name") ||
		(strings.Contains(message, "table") && strings.Contains(message, "already exists"))
}

// externalSchemaTablesMatch accepts the pre-migration table set plus any tables
// the pending migration already created. MySQL commits each DDL statement, so a
// crash between creating those tables and writing the version marker must be
// treated as replayable instead of an unknown schema.
func externalSchemaTablesMatch(actual, expected []string, pending ...string) bool {
	pendingSet := make(map[string]bool, len(pending))
	for _, table := range pending {
		pendingSet[table] = true
	}
	got := make([]string, 0, len(actual))
	for _, table := range actual {
		if !pendingSet[table] {
			got = append(got, table)
		}
	}
	sort.Strings(got)
	want := append([]string(nil), expected...)
	sort.Strings(want)
	return strings.Join(got, "\x00") == strings.Join(want, "\x00")
}

// externalSchemaColumnExists reports whether table already has column. The
// historical migration DDL is derived from the current schema, so a later
// ALTER must be skipped when the column arrived early; PostgreSQL rejects
// duplicate columns instead of ignoring them.
func externalSchemaColumnExists(ctx context.Context, conn *sql.Conn, driver, table, column string) (bool, error) {
	query := `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name=? AND column_name=?`
	if driver == databaseDriverPostgres {
		query = `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=? AND column_name=?`
	}
	var count int
	if err := conn.QueryRowContext(ctx, query, table, column).Scan(&count); err != nil {
		return false, fmt.Errorf("external schema: inspect column %s.%s: %w", table, column, err)
	}
	return count > 0, nil
}

// skipExternalSchemaAppliedColumns removes "ALTER TABLE ... ADD COLUMN ..."
// statements whose column is already present.
func skipExternalSchemaAppliedColumns(ctx context.Context, conn *sql.Conn, driver string, statements []string) ([]string, error) {
	out := make([]string, 0, len(statements))
	for _, statement := range statements {
		fields := strings.Fields(statement)
		if len(fields) >= 6 && strings.EqualFold(fields[0], "ALTER") && strings.EqualFold(fields[1], "TABLE") && strings.EqualFold(fields[3], "ADD") && strings.EqualFold(fields[4], "COLUMN") {
			table := strings.Trim(fields[2], "`\"")
			column := strings.Trim(fields[5], "`\"")
			exists, err := externalSchemaColumnExists(ctx, conn, driver, table, column)
			if err != nil {
				return nil, err
			}
			if exists {
				continue
			}
		}
		out = append(out, statement)
	}
	return out, nil
}

// Keep one column per line and the closing parenthesis on its own line:
// postgresTableToMySQL extracts inline references into table-level foreign keys.
func mailboxPushExternalTable(driver string) string {
	statement := `CREATE TABLE mailbox_push_requests (
			id VARCHAR(64) PRIMARY KEY,
			mailbox_id VARCHAR(64) NOT NULL REFERENCES mailboxes(id) ON DELETE CASCADE,
			from_user_id VARCHAR(64) NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			to_user_id VARCHAR(64) NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			status VARCHAR(16) NOT NULL,
			expires_at VARCHAR(35) NOT NULL,
			version INTEGER NOT NULL DEFAULT 1,
			created_at VARCHAR(35) NOT NULL,
			updated_at VARCHAR(35) NOT NULL,
			resolved_at VARCHAR(35),
			resolved_by VARCHAR(64),
			pending_mailbox_id VARCHAR(64) GENERATED ALWAYS AS (CASE WHEN status='pending' THEN mailbox_id ELSE NULL END) STORED
		)`
	if driver == databaseDriverMySQL {
		// The generated key depends on a column with an ON DELETE CASCADE FK.
		statement = strings.Replace(statement, "END) STORED", "END) VIRTUAL", 1)
		return postgresTableToMySQL(statement)
	}
	return statement
}

func lockExternalSchema(ctx context.Context, conn *sql.Conn, driver string) (func(), error) {
	switch driver {
	case databaseDriverPostgres:
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(4810941213515201)`); err != nil {
			return nil, fmt.Errorf("external schema: acquire PostgreSQL lock: %w", err)
		}
		return func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := conn.ExecContext(unlockCtx, `SELECT pg_advisory_unlock(4810941213515201)`); err != nil {
				slog.Error("external schema: release PostgreSQL lock", "err", err)
				discardExternalSchemaConn(conn)
			}
		}, nil
	case databaseDriverMySQL:
		var acquired sql.NullInt64
		if err := conn.QueryRowContext(ctx, `SELECT GET_LOCK('blue_mail_external_schema_v1', 30)`).Scan(&acquired); err != nil {
			return nil, fmt.Errorf("external schema: acquire MySQL lock: %w", err)
		}
		if !acquired.Valid || acquired.Int64 != 1 {
			return nil, fmt.Errorf("external schema: timed out acquiring MySQL initialization lock")
		}
		return func() {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := conn.ExecContext(unlockCtx, `SELECT RELEASE_LOCK('blue_mail_external_schema_v1')`); err != nil {
				slog.Error("external schema: release MySQL lock", "err", err)
				discardExternalSchemaConn(conn)
			}
		}, nil
	default:
		return nil, fmt.Errorf("external schema: unsupported database driver %q", driver)
	}
}

func discardExternalSchemaConn(conn *sql.Conn) {
	if err := conn.Raw(func(any) error { return sqldriver.ErrBadConn }); err != nil {
		slog.Error("external schema: discard lock-holding connection", "err", err)
	}
}

func cleanupIncompleteMySQLFreshSchema(ctx context.Context, conn *sql.Conn) error {
	tables, err := listExternalSchemaTables(ctx, conn, databaseDriverMySQL)
	if err != nil {
		return err
	}
	if len(tables) == 0 {
		return nil
	}
	// Recheck the exact list we are about to drop. This also covers the
	// deferred cleanup after a failed fresh installation.
	safe, err := incompleteMySQLFreshSchema(ctx, conn, tables)
	if err != nil {
		return err
	}
	if !safe {
		return errors.New("external schema: refusing to drop unrecognized or populated tables")
	}
	// Keep the first-created table until the end so interrupted cleanup can retry.
	for i, table := range tables {
		if table == "schema_migrations" {
			tables[i], tables[len(tables)-1] = tables[len(tables)-1], tables[i]
			break
		}
	}
	if _, err := conn.ExecContext(ctx, `SET FOREIGN_KEY_CHECKS=0`); err != nil {
		return fmt.Errorf("disable foreign key checks: %w", err)
	}
	defer func() {
		resetCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(resetCtx, `SET FOREIGN_KEY_CHECKS=1`); err != nil {
			slog.Error("external schema: restore MySQL foreign key checks", "err", err)
			discardExternalSchemaConn(conn)
		}
	}()
	for _, table := range tables {
		if !nativeIdentifierPattern.MatchString(table) {
			return fmt.Errorf("unexpected table name %q", table)
		}
		if _, err := conn.ExecContext(ctx, "DROP TABLE IF EXISTS `"+table+"`"); err != nil {
			return fmt.Errorf("drop table %s: %w", table, err)
		}
	}
	return nil
}

// A fresh install creates schema_migrations first and writes its first rows
// only after all DDL succeeds. Never infer ownership from table names alone.
// Existing user data, an absent marker table or an unreadable catalog must
// preclude automatic cleanup, including on the failed-installation path.
func incompleteMySQLFreshSchema(ctx context.Context, conn *sql.Conn, tables []string) (bool, error) {
	known := make(map[string]bool, len(externalSchemaTables))
	for _, table := range externalSchemaTables {
		known[table] = true
	}
	// mailbox_push_requests is created via mailboxPushExternalTable and is
	// not part of the versioned table set.
	known["mailbox_push_requests"] = true
	for _, table := range externalAdditiveTables {
		known[table.name] = true
	}
	known[outboundSettingsTable], known[outboundOutboxTable] = true, true
	hasHistory := false
	for _, table := range tables {
		if !known[table] {
			return false, nil
		}
		if table == "schema_migrations" {
			hasHistory = true
		}
	}
	if !hasHistory {
		return false, nil
	}
	var populated bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations)").Scan(&populated); err != nil {
		return false, fmt.Errorf("external schema: inspect migration history: %w", err)
	}
	if populated {
		return false, nil
	}
	for _, table := range tables {
		if table == "schema_migrations" {
			continue
		}
		if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM `"+table+"`)").Scan(&populated); err != nil {
			return false, fmt.Errorf("external schema: inspect incomplete table %s: %w", table, err)
		}
		if populated {
			return false, nil
		}
	}
	return true, nil
}

func listExternalSchemaTables(ctx context.Context, conn *sql.Conn, driver string) ([]string, error) {
	var query string
	switch driver {
	case databaseDriverPostgres:
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema=current_schema() AND table_type='BASE TABLE' ORDER BY table_name`
	case databaseDriverMySQL:
		query = `SELECT table_name FROM information_schema.tables WHERE table_schema=DATABASE() AND table_type='BASE TABLE' ORDER BY table_name`
	default:
		return nil, fmt.Errorf("external schema: unsupported database driver %q", driver)
	}
	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("external schema: inspect database: %w", err)
	}
	defer rows.Close()
	tables := make([]string, 0, len(externalSchemaTables))
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, fmt.Errorf("external schema: inspect table name: %w", err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("external schema: inspect database: %w", err)
	}
	return tables, nil
}

func externalMigrationNames(first string) [externalSchemaVersion]string {
	return [externalSchemaVersion]string{
		first,
		"external_schema_v2_linuxdo_sso",
		"external_schema_v3_registration_invites",
		"external_schema_v4_telegram_notifications",
		"external_schema_v5_login_rate_limits",
		"external_schema_v6_queue_leases",
		"external_schema_v7_message_threads",
		"external_schema_v8_mailbox_quota",
		"external_schema_v9_invite_groups_mailbox_rate",
		"external_schema_v10_session_indexes_totp_replay",
		"external_schema_v11_smtp_rate_recipients",
		"external_schema_v12_domain_collection",
		"external_schema_v13_invite_list_index",
		"external_schema_v14_sync_run_retention_index",
	}
}

// A fresh installation writes the complete history atomically, including on
// MySQL where DDL and the following marker inserts cannot share a transaction.
func recordExternalSchemaHistory(ctx context.Context, db externalSchemaExecutor, first string) error {
	args := make([]any, 0, 2*externalSchemaVersion)
	for i, name := range externalMigrationNames(first) {
		args = append(args, i+1, name)
	}
	values := strings.TrimSuffix(strings.Repeat("(?,?,CURRENT_TIMESTAMP),", externalSchemaVersion), ",")
	if _, err := db.ExecContext(ctx, "INSERT INTO schema_migrations(version,name,applied_at) VALUES"+values, args...); err != nil {
		return fmt.Errorf("external schema: record migration history: %w", err)
	}
	return nil
}

var errUnsupportedMigrationHistory = errors.New("external schema: unsupported migration history")

func validateExternalSchema(ctx context.Context, conn dbRowsQueryer, actual []string, migrationName string) error {
	expected := append([]string(nil), externalSchemaTables...)
	if slices.Contains(actual, outboundSettingsTable) {
		expected = append(expected, outboundSettingsTable, outboundOutboxTable)
	}
	for _, table := range externalAdditiveTables {
		if slices.Contains(actual, table.name) {
			expected = append(expected, table.name)
		}
	}
	sort.Strings(expected)
	actual = append([]string(nil), actual...)
	sort.Strings(actual)
	if strings.Join(actual, "\x00") != strings.Join(expected, "\x00") {
		return fmt.Errorf(
			"external schema: database is not empty and does not match LapisMail schema v%d; use a new empty database or run an explicit import (found tables: %s)",
			externalSchemaVersion,
			strings.Join(actual, ", "),
		)
	}

	// Read one consistent snapshot. One extra row detects newer schemas
	// without downloading an unbounded history from an unknown database.
	names := externalMigrationNames(migrationName)
	rows, err := conn.QueryContext(ctx, fmt.Sprintf("SELECT version,name FROM schema_migrations ORDER BY version LIMIT %d", len(names)+1))
	if err != nil {
		return fmt.Errorf("external schema: read migration history: %w", err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var version int
		var name string
		if err := rows.Scan(&version, &name); err != nil {
			return fmt.Errorf("external schema: read migration marker: %w", err)
		}
		if count >= len(names) || version != count+1 {
			return fmt.Errorf("%w: unexpected version %d at position %d", errUnsupportedMigrationHistory, version, count+1)
		}
		if name != names[count] {
			if version == 1 {
				return fmt.Errorf("external schema: database belongs to %q, expected %q", name, migrationName)
			}
			return fmt.Errorf("external schema: unexpected v%d migration %q", version, name)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("external schema: read migration history: %w", err)
	}
	if count != len(names) {
		return fmt.Errorf("%w: found %d versions, expected %d", errUnsupportedMigrationHistory, count, len(names))
	}
	return nil
}

func migrateExternalSchemaV14(ctx context.Context, conn *sql.Conn, driver string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return err
	}
	if count >= 14 && version >= 14 {
		return nil
	}
	if count != 13 || version != 13 {
		return fmt.Errorf("unexpected schema before v14: %d/%d", count, version)
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		executor = tx
	}
	createIndex := `CREATE INDEX idx_external_imap_sync_runs_started ON external_imap_sync_runs(started_at)`
	if driver != databaseDriverMySQL {
		createIndex = `CREATE INDEX IF NOT EXISTS idx_external_imap_sync_runs_started ON external_imap_sync_runs(started_at)`
	}
	if _, err := executor.ExecContext(ctx, createIndex); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
		return fmt.Errorf("external schema: create sync run retention index: %w", err)
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(14,'external_schema_v14_sync_run_retention_index',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v14: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v14 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

func migrateExternalSchemaV13(ctx context.Context, conn *sql.Conn, driver string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return err
	}
	if count >= 13 && version >= 13 {
		return nil
	}
	if count != 12 || version != 12 {
		return fmt.Errorf("unexpected schema before v13: %d/%d", count, version)
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		executor = tx
	}
	createIndex := `CREATE INDEX idx_registration_invites_created_id ON registration_invites(created_at DESC,id DESC)`
	if driver != databaseDriverMySQL {
		// SQLite commits DDL separately from the migration marker. A process
		// restart after index creation must be able to replay this migration.
		createIndex = `CREATE INDEX IF NOT EXISTS idx_registration_invites_created_id ON registration_invites(created_at DESC,id DESC)`
	}
	if _, err := executor.ExecContext(ctx, createIndex); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
		return fmt.Errorf("external schema: create invite list index: %w", err)
	}
	if driver == databaseDriverMySQL {
		var oldIndexCount int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name='registration_invites' AND index_name='idx_registration_invites_created'`).Scan(&oldIndexCount); err != nil {
			return fmt.Errorf("external schema: inspect old invite list index: %w", err)
		}
		if oldIndexCount > 0 {
			if _, err := executor.ExecContext(ctx, `DROP INDEX idx_registration_invites_created ON registration_invites`); err != nil {
				return fmt.Errorf("external schema: drop old invite list index: %w", err)
			}
		}
	} else if _, err := executor.ExecContext(ctx, `DROP INDEX IF EXISTS idx_registration_invites_created`); err != nil {
		return fmt.Errorf("external schema: drop old invite list index: %w", err)
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(13,'external_schema_v13_invite_list_index',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v13: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v13 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

func migrateExternalSchemaV2(ctx context.Context, conn *sql.Conn, driver string, actual []string, migrationName string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return fmt.Errorf("external schema: read migration version: %w", err)
	}
	if count >= 2 && version >= 2 {
		return nil
	}
	if count != 1 || version != 1 {
		return fmt.Errorf("external schema: unsupported migration history (count=%d, version=%d)", count, version)
	}
	legacy := make([]string, 0, len(externalSchemaTables)-9)
	for _, table := range externalSchemaTables {
		if table == "domain_collections" || table == "domain_collection_audit" || table == "local_delivery_jobs" || table == "mailbox_creation_events" || table == "mailbox_push_requests" {
			continue
		}
		if table != "oauth_identities" && table != "oauth_login_states" && table != "oauth_registration_challenges" && table != "registration_invites" && table != "telegram_notification_settings" && table != "telegram_notification_outbox" && table != "login_rate_limits" {
			legacy = append(legacy, table)
		}
	}
	sort.Strings(legacy)
	got := append([]string(nil), actual...)
	sort.Strings(got)
	if !externalSchemaTablesMatch(got, legacy, "oauth_identities", "oauth_login_states", "oauth_registration_challenges") {
		return fmt.Errorf("external schema: database does not match LapisMail schema v1 (found tables: %s)", strings.Join(got, ", "))
	}
	var name string
	if err := conn.QueryRowContext(ctx, `SELECT name FROM schema_migrations WHERE version=1`).Scan(&name); err != nil || name != migrationName {
		return fmt.Errorf("external schema: invalid v1 migration marker")
	}
	statements := linuxDoExternalSchemaStatements()
	if driver == databaseDriverMySQL {
		for i := range statements {
			if strings.HasPrefix(strings.TrimSpace(statements[i]), "CREATE TABLE ") {
				statements[i] = postgresTableToMySQL(statements[i])
			}
		}
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var beginErr error
		tx, beginErr = conn.BeginTx(ctx, nil)
		if beginErr != nil {
			return fmt.Errorf("external schema: begin v2 PostgreSQL migration: %w", beginErr)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v2 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(2,'external_schema_v2_linuxdo_sso',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v2: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v2 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

func migrateExternalSchemaV3(ctx context.Context, conn *sql.Conn, driver string, actual []string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return fmt.Errorf("external schema: read migration version: %w", err)
	}
	if count >= 3 && version >= 3 {
		return nil
	}
	if count != 2 || version != 2 {
		return fmt.Errorf("external schema: unsupported migration history before v3 (count=%d, version=%d)", count, version)
	}
	legacy := make([]string, 0, len(externalSchemaTables)-6)
	for _, table := range externalSchemaTables {
		if table == "domain_collections" || table == "domain_collection_audit" || table == "local_delivery_jobs" || table == "mailbox_creation_events" || table == "mailbox_push_requests" {
			continue
		}
		if table != "registration_invites" && table != "telegram_notification_settings" && table != "telegram_notification_outbox" && table != "login_rate_limits" {
			legacy = append(legacy, table)
		}
	}
	sort.Strings(legacy)
	got := append([]string(nil), actual...)
	sort.Strings(got)
	if !externalSchemaTablesMatch(got, legacy, "registration_invites") {
		return fmt.Errorf("external schema: database does not match LapisMail schema v2 (found tables: %s)", strings.Join(got, ", "))
	}
	statements := registrationInviteExternalSchemaStatements()
	if driver == databaseDriverMySQL {
		for i := range statements {
			if strings.HasPrefix(strings.TrimSpace(statements[i]), "CREATE TABLE ") {
				statements[i] = postgresTableToMySQL(statements[i])
			}
		}
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin v3 PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v3 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(3,'external_schema_v3_registration_invites',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v3: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v3 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

func linuxDoExternalSchemaStatements() []string {
	all := postgresFreshSchema()
	out := make([]string, 0, 5)
	wanted := map[string]bool{"oauth_identities": true, "oauth_login_states": true, "oauth_registration_challenges": true}
	for _, statement := range all {
		fields := strings.Fields(statement)
		if len(fields) >= 3 && strings.EqualFold(fields[0], "CREATE") && strings.EqualFold(fields[1], "TABLE") && wanted[strings.Trim(fields[2], "`\"")] {
			out = append(out, statement)
			continue
		}
		if strings.Contains(statement, "idx_oauth_") {
			out = append(out, statement)
		}
	}
	return out
}

func registrationInviteExternalSchemaStatements() []string {
	all := postgresFreshSchema()
	out := make([]string, 0, 2)
	for _, statement := range all {
		fields := strings.Fields(statement)
		if len(fields) >= 3 && strings.EqualFold(fields[0], "CREATE") && strings.EqualFold(fields[1], "TABLE") && strings.Trim(fields[2], "`\"") == "registration_invites" {
			out = append(out, statement)
			continue
		}
		if strings.Contains(statement, "idx_registration_invites_") {
			out = append(out, statement)
		}
	}
	return out
}

func migrateExternalSchemaV4(ctx context.Context, conn *sql.Conn, driver string, actual []string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return fmt.Errorf("external schema: read migration version: %w", err)
	}
	if count >= 4 && version >= 4 {
		return nil
	}
	if count != 3 || version != 3 {
		return fmt.Errorf("external schema: unsupported migration history before v4 (count=%d, version=%d)", count, version)
	}
	legacy := make([]string, 0, len(externalSchemaTables)-5)
	for _, table := range externalSchemaTables {
		if table == "domain_collections" || table == "domain_collection_audit" || table == "local_delivery_jobs" || table == "mailbox_creation_events" || table == "mailbox_push_requests" {
			continue
		}
		if table != "telegram_notification_settings" && table != "telegram_notification_outbox" && table != "login_rate_limits" {
			legacy = append(legacy, table)
		}
	}
	sort.Strings(legacy)
	got := append([]string(nil), actual...)
	sort.Strings(got)
	if !externalSchemaTablesMatch(got, legacy, "telegram_notification_settings", "telegram_notification_outbox") {
		return fmt.Errorf("external schema: database does not match LapisMail schema v3 (found tables: %s)", strings.Join(got, ", "))
	}
	statements := telegramNotificationExternalSchemaStatements()
	if driver == databaseDriverMySQL {
		for i := range statements {
			if strings.HasPrefix(strings.TrimSpace(statements[i]), "CREATE TABLE ") {
				statements[i] = postgresTableToMySQL(statements[i])
			}
		}
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin v4 PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v4 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(4,'external_schema_v4_telegram_notifications',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v4: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v4 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

func telegramNotificationExternalSchemaStatements() []string {
	all := postgresFreshSchema()
	out := make([]string, 0, 4)
	wanted := map[string]bool{"telegram_notification_settings": true, "telegram_notification_outbox": true}
	for _, statement := range all {
		fields := strings.Fields(statement)
		if len(fields) >= 3 && strings.EqualFold(fields[0], "CREATE") && strings.EqualFold(fields[1], "TABLE") && wanted[strings.Trim(fields[2], "`\"")] {
			out = append(out, statement)
			continue
		}
		if strings.Contains(statement, "idx_telegram_notification_") {
			out = append(out, statement)
		}
	}
	return out
}

func migrateExternalSchemaV5(ctx context.Context, conn *sql.Conn, driver string, actual []string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return fmt.Errorf("external schema: read migration version: %w", err)
	}
	if count >= 5 && version >= 5 {
		return nil
	}
	if count != 4 || version != 4 {
		return fmt.Errorf("external schema: unsupported migration history before v5 (count=%d, version=%d)", count, version)
	}
	legacy := make([]string, 0, len(externalSchemaTables)-5)
	for _, table := range externalSchemaTables {
		if table == "domain_collections" || table == "domain_collection_audit" || table == "local_delivery_jobs" || table == "mailbox_creation_events" || table == "mailbox_push_requests" {
			continue
		}
		if table != "login_rate_limits" {
			legacy = append(legacy, table)
		}
	}
	sort.Strings(legacy)
	got := append([]string(nil), actual...)
	sort.Strings(got)
	if !externalSchemaTablesMatch(got, legacy, "login_rate_limits") {
		return fmt.Errorf("external schema: database does not match LapisMail schema v4 (found tables: %s)", strings.Join(got, ", "))
	}
	statements := loginRateLimitExternalSchemaStatements()
	if driver == databaseDriverMySQL {
		for i := range statements {
			if strings.HasPrefix(strings.TrimSpace(statements[i]), "CREATE TABLE ") {
				statements[i] = postgresTableToMySQL(statements[i])
			}
		}
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin v5 PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v5 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(5,'external_schema_v5_login_rate_limits',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v5: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v5 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

func loginRateLimitExternalSchemaStatements() []string {
	all := postgresFreshSchema()
	out := make([]string, 0, 2)
	for _, statement := range all {
		fields := strings.Fields(statement)
		if len(fields) >= 3 && strings.EqualFold(fields[0], "CREATE") && strings.EqualFold(fields[1], "TABLE") && strings.Trim(fields[2], "`\"") == "login_rate_limits" {
			out = append(out, statement)
			continue
		}
		if strings.Contains(statement, "idx_login_rate_limits_") {
			out = append(out, statement)
		}
	}
	return out
}

func migrateExternalSchemaV6(ctx context.Context, conn *sql.Conn, driver string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return fmt.Errorf("external schema: read migration version: %w", err)
	}
	if count >= 6 && version >= 6 {
		return nil
	}
	if count != 5 || version != 5 {
		return fmt.Errorf("external schema: unsupported migration history before v6 (count=%d, version=%d)", count, version)
	}
	statements := queueLeaseExternalSchemaStatements()
	statements, err := skipExternalSchemaAppliedColumns(ctx, conn, driver, statements)
	if err != nil {
		return err
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin v6 PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v6 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(6,'external_schema_v6_queue_leases',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v6: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v6 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

// migrateExternalSchemaV8 adds the per-user mailbox counters.
//
// Existing rows are backfilled from the current mailbox count. Mailboxes deleted
// before this migration ran leave no trace, so the backfilled total is a lower
// bound for pre-existing accounts. That is an accepted one-time imprecision.
func migrateExternalSchemaV8(ctx context.Context, conn *sql.Conn, driver string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return err
	}
	if count >= 8 && version >= 8 {
		return nil
	}
	if count != 7 || version != 7 {
		return fmt.Errorf("external schema: unsupported migration history before v8 (count=%d, version=%d)", count, version)
	}
	statements := []string{
		`ALTER TABLE users ADD COLUMN mailboxes_created_total INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE users ADD COLUMN mailbox_quota_bonus INTEGER NOT NULL DEFAULT 0`,
		`UPDATE users SET mailboxes_created_total =
			(SELECT COUNT(*) FROM mailboxes WHERE mailboxes.user_id = users.id)`,
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin v8 PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v8 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(8,'external_schema_v8_mailbox_quota',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v8: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v8 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

const mysqlInviteGroupsColumn = "permission_group_ids_json LONGTEXT NOT NULL DEFAULT ('[]')"

// migrateExternalSchemaV9 adds the invite-to-permission-group binding and the
// mailbox creation event log used by the per-day creation limit.
//
// mailbox_creation_events needs no backfill: an empty log means nobody has used
// today's allowance yet, which is the correct post-upgrade state.
func migrateExternalSchemaV9(ctx context.Context, conn *sql.Conn, driver string, actual []string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return err
	}
	if count >= 9 && version >= 9 {
		return nil
	}
	if count != 8 || version != 8 {
		return fmt.Errorf("external schema: unsupported migration history before v9 (count=%d, version=%d)", count, version)
	}
	legacy := make([]string, 0, len(externalSchemaTables)-5)
	for _, table := range externalSchemaTables {
		if table == "domain_collections" || table == "domain_collection_audit" || table == "local_delivery_jobs" || table == "mailbox_creation_events" || table == "mailbox_push_requests" {
			continue
		}
		legacy = append(legacy, table)
	}
	sort.Strings(legacy)
	got := append([]string(nil), actual...)
	sort.Strings(got)
	matches := strings.Join(got, "\x00") == strings.Join(legacy, "\x00")
	if !matches && driver == databaseDriverMySQL {
		// MySQL may have committed the v9 table but lost the version marker.
		partial := append(append([]string(nil), legacy...), "mailbox_creation_events")
		sort.Strings(partial)
		matches = strings.Join(got, "\x00") == strings.Join(partial, "\x00")
	}
	if !matches {
		return fmt.Errorf("external schema: database does not match LapisMail schema v8 (found tables: %s)", strings.Join(got, ", "))
	}
	inviteGroups := `permission_group_ids_json TEXT NOT NULL DEFAULT ('[]')`
	if driver == databaseDriverMySQL {
		inviteGroups = mysqlInviteGroupsColumn
	}
	statements := []string{
		"ALTER TABLE registration_invites ADD COLUMN " + inviteGroups,
		`CREATE TABLE mailbox_creation_events (
			id VARCHAR(64) PRIMARY KEY,
			user_id VARCHAR(64) NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			mailbox_id VARCHAR(64) NOT NULL,
			created_at VARCHAR(35) NOT NULL
		)`,
		`CREATE INDEX idx_mailbox_creation_events_user ON mailbox_creation_events(user_id,created_at)`,
	}
	if driver == databaseDriverMySQL {
		for i := range statements {
			if strings.HasPrefix(strings.TrimSpace(statements[i]), "CREATE TABLE ") {
				statements[i] = postgresTableToMySQL(statements[i])
			}
		}
	}
	filtered, filterErr := skipExternalSchemaAppliedColumns(ctx, conn, driver, statements)
	if filterErr != nil {
		return filterErr
	}
	statements = filtered
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin v9 PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v9 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(9,'external_schema_v9_invite_groups_mailbox_rate',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v9: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v9 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

// migrateExternalSchemaV10 indexes sessions and adds the TOTP replay guard.
//
// Only token_hash was indexed, so revoking a user's sessions and pruning expired
// rows both had to scan the whole table — and the new cleanup worker does the latter
// on a timer. two_factor_last_counter records the last accepted TOTP step so a code
// cannot be presented twice inside its acceptance window.
func migrateExternalSchemaV10(ctx context.Context, conn *sql.Conn, driver string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return err
	}
	if count >= 10 && version >= 10 {
		return nil
	}
	if count != 9 || version != 9 {
		return fmt.Errorf("external schema: unsupported migration history before v10 (count=%d, version=%d)", count, version)
	}
	statements := []string{
		`CREATE INDEX idx_sessions_user ON sessions(user_id)`,
		`CREATE INDEX idx_sessions_expires ON sessions(expires_at)`,
		`ALTER TABLE users ADD COLUMN two_factor_last_counter BIGINT NOT NULL DEFAULT 0`,
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin v10 PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v10 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(10,'external_schema_v10_session_indexes_totp_replay',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v10: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v10 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

// migrateExternalSchemaV11 charges the SMTP daily allowance per recipient.
//
// Existing rows default to 1, which is what they always meant: the allowance used to
// be charged once per message no matter how many addresses it carried.
func migrateExternalSchemaV11(ctx context.Context, conn *sql.Conn, driver string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return err
	}
	if count >= 11 && version >= 11 {
		return nil
	}
	if count != 10 || version != 10 {
		return fmt.Errorf("external schema: unsupported migration history before v11 (count=%d, version=%d)", count, version)
	}
	statements := []string{
		`ALTER TABLE smtp_send_events ADD COLUMN recipients INTEGER NOT NULL DEFAULT 1`,
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("external schema: begin v11 PostgreSQL migration: %w", err)
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v11 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(11,'external_schema_v11_smtp_rate_recipients',CURRENT_TIMESTAMP)`); err != nil {
		return fmt.Errorf("external schema: record v11: %w", err)
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("external schema: commit v11 PostgreSQL migration: %w", err)
		}
	}
	return nil
}

func queueLeaseExternalSchemaStatements() []string {
	return []string{
		`ALTER TABLE send_queue ADD COLUMN lease_owner VARCHAR(128) NOT NULL DEFAULT ''`,
		`ALTER TABLE send_queue ADD COLUMN lease_token VARCHAR(128) NOT NULL DEFAULT ''`,
		`ALTER TABLE send_queue ADD COLUMN lease_until VARCHAR(35)`,
		`ALTER TABLE status_webhook_outbox ADD COLUMN lease_owner VARCHAR(128) NOT NULL DEFAULT ''`,
		`ALTER TABLE status_webhook_outbox ADD COLUMN lease_token VARCHAR(128) NOT NULL DEFAULT ''`,
		`ALTER TABLE status_webhook_outbox ADD COLUMN lease_until VARCHAR(35)`,
		`ALTER TABLE telegram_notification_outbox ADD COLUMN lease_owner VARCHAR(128) NOT NULL DEFAULT ''`,
		`ALTER TABLE telegram_notification_outbox ADD COLUMN lease_token VARCHAR(128) NOT NULL DEFAULT ''`,
		`ALTER TABLE telegram_notification_outbox ADD COLUMN lease_until VARCHAR(35)`,
	}
}

func migrateExternalSchemaV7(ctx context.Context, conn *sql.Conn, driver string) error {
	var count, version int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*),COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&count, &version); err != nil {
		return err
	}
	if count >= 7 && version >= 7 {
		return nil
	}
	if count != 6 || version != 6 {
		return fmt.Errorf("external schema: unsupported migration history before v7 (count=%d, version=%d)", count, version)
	}
	statements := []string{
		`ALTER TABLE messages ADD COLUMN thread_id VARCHAR(512) NOT NULL DEFAULT ''`,
	}
	var executor externalSchemaExecutor = conn
	var tx *sql.Tx
	if driver == databaseDriverPostgres {
		var err error
		tx, err = conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		executor = tx
		defer func() { _ = tx.Rollback() }()
	}
	for i, statement := range statements {
		if _, err := executor.ExecContext(ctx, statement); err != nil && !externalSchemaStatementAlreadyApplied(driver, err) {
			return fmt.Errorf("external schema: apply v7 statement %d: %w", i+1, err)
		}
	}
	if _, err := executor.ExecContext(ctx, `INSERT INTO schema_migrations(version,name,applied_at) VALUES(7,'external_schema_v7_message_threads',CURRENT_TIMESTAMP)`); err != nil {
		return err
	}
	if tx != nil {
		return tx.Commit()
	}
	return nil
}
