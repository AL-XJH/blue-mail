package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"lanqin-email-api/internal/backup"
)

var errRestoreIncomplete = errors.New("restore data is not activated; complete explicit install or rollback before starting services")

// These markers are owned by the offline restore transaction. Presence of any
// always blocks API startup, regardless of its content/type. They are NOT a
// replacement for stopping all other mail writers before directory switching.
func checkRestoreActivation(dataDir string) error {
	for _, name := range backup.RestoreActivationGuardNames() {
		_, err := os.Lstat(filepath.Join(dataDir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("cannot verify restore activation state for %q: %w", name, err)
		}
		return fmt.Errorf("%w: found %q", errRestoreIncomplete, filepath.Join(dataDir, name))
	}
	return nil
}
