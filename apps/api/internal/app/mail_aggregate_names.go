package app

import (
	"strings"

	sqlite3 "modernc.org/sqlite"
)

func init() {
	// Keep SQLite aggregation consistent with the sidebar on every connection.
	sqlite3.MustRegisterCollationUtf8("blue_mail_aggregate_name", func(left, right string) int {
		return strings.Compare(aggregateMailNameKey(left), aggregateMailNameKey(right))
	})
}

func aggregateMailNameKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func aggregateMailNamePredicate(dbDriver, column string) string {
	if dbDriver == databaseDriverSQLite {
		return column + " COLLATE blue_mail_aggregate_name = ?"
	}
	return "lower(" + column + ")=lower(?)"
}
