package app

import (
	"database/sql/driver"
	"strings"

	sqlite3 "modernc.org/sqlite"
)

func init() {
	// SQLite's built-in LOWER only converts ASCII. Register before any pool
	// opens so replacement connections use the same contact search behavior.
	sqlite3.MustRegisterDeterministicScalarFunction("blue_mail_contact_lower", 1, func(_ *sqlite3.FunctionContext, args []driver.Value) (driver.Value, error) {
		switch value := args[0].(type) {
		case string:
			return strings.ToLower(value), nil
		case []byte:
			return strings.ToLower(string(value)), nil
		default:
			return value, nil
		}
	})
}

func contactSearchPredicate(dbDriver string) string {
	const predicate = `(LOWER(name) LIKE LOWER(?) ESCAPE '!' OR LOWER(email) LIKE LOWER(?) ESCAPE '!' OR LOWER(note) LIKE LOWER(?) ESCAPE '!')`
	if dbDriver == databaseDriverSQLite {
		return strings.ReplaceAll(predicate, "LOWER(", "blue_mail_contact_lower(")
	}
	return predicate
}
