package install

import (
	"lanqin-email-api/internal/backup"
)

// Test-only helpers kept out of the production binary.

func sourceRelative(root, name string, scopes ...string) (string, error) {
	scope := "data"
	if len(scopes) > 1 {
		return "", errInvalid
	}
	if len(scopes) == 1 {
		scope = scopes[0]
		if scope != "mail" && scope != "data" {
			return "", errInvalid
		}
	}
	rel, err := backup.SourceRelative(root, name, scope)
	if err != nil {
		return "", errInvalid
	}
	return rel, nil
}
