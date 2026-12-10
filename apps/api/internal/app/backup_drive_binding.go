package app

import (
	"context"
	"errors"
	"time"

	"golang.org/x/oauth2"
	"lanqin-email-api/internal/backup/storage"
)

func backupDriveBound(record backupDestinationRecord) bool {
	return record.Config.Type == "drive" && record.Config.Drive != nil && storage.ValidDriveID(record.Config.Drive.FolderID) && validBackupSecret(record.Credentials.DriveRefreshToken) && record.Credentials.DriveAuthID != "" && record.Credentials.DriveClientID != ""
}

func (a *App) completeBackupDriveAuthorization(ctx context.Context, id, expected string, token *oauth2.Token, clientID, generation string) error {
	if !validBackupDriveToken(token, true) {
		return errBackupDriveOAuth
	}
	effective, currentGeneration, clientErr := a.backupDriveOAuthConfigFor(ctx)
	if clientErr != nil || effective.ClientID != clientID || currentGeneration != generation {
		return errBackupDriveOAuth
	}
	vault, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return err
	}
	name := ""
	for _, r := range vault.Items {
		if r.Config.ID == id && r.Config.Type == "drive" && !r.Config.Disabled && backupTargetFingerprint(r) == expected {
			name = r.Config.Name
			break
		}
	}
	if name == "" {
		return errBackupConflict
	}
	client := a.backupDriveOAuthClient
	closeClient := func() {}
	if client == nil {
		client, closeClient = storage.GoogleDriveHTTPClient()
	}
	defer closeClient()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	folder, err := storage.CreateDriveBackupFolder(ctx, client, token.AccessToken, name, id)
	if err != nil {
		return errBackupDriveOAuth
	}
	// The folder is not referenced by the vault until the CAS below succeeds.
	// Remove it on every failed or superseded authorization so retries do not
	// accumulate empty remote folders.
	keepFolder := false
	defer func() {
		if keepFolder {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cleanupCancel()
		if err := storage.DeleteDriveBackupFolder(cleanupCtx, client, token.AccessToken, folder, id); err != nil {
			a.log.Warn("backup drive folder cleanup failed", "destination", id, "error", err)
		}
	}()
	// Network work finished before taking a DB write slot. A concurrently
	// changed/deleted destination must not receive this authorization.
	for range 5 {
		if !a.driveClientGenerationCurrent(ctx, generation) {
			return errBackupDriveOAuth
		}
		current, raw, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			return err
		}
		authID := newID("bda")
		found := false
		for i := range current.Items {
			r := &current.Items[i]
			if r.Config.ID != id {
				continue
			}
			if r.Config.Type != "drive" || r.Config.Disabled || backupTargetFingerprint(*r) != expected {
				return errBackupConflict
			}
			r.Config.Drive = &storage.DriveConfig{FolderID: folder, AccessTokenEnv: "BACKUP_DRIVE_TOKEN"}
			r.Credentials = backupCredentials{DriveRefreshToken: token.RefreshToken, DriveAccessToken: token.AccessToken, DriveTokenExpiry: token.Expiry, DriveClientID: clientID, DriveClientGeneration: generation, DriveAuthID: authID}
			found = true
			break
		}
		if !found {
			return errBackupMissing
		}
		if !a.driveClientGenerationCurrent(ctx, generation) {
			return errBackupDriveOAuth
		}
		err = a.saveBackupDestinationState(ctx, raw, current)
		if !errors.Is(err, errBackupConflict) {
			if err == nil && !a.driveClientGenerationCurrent(ctx, generation) {
				// The client rotated after the CAS committed. Undo that exact
				// binding before reporting failure; otherwise the vault appears
				// bound while every refresh is rejected by the grant check.
				rollbackCtx, rollbackCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				rolledBack := a.rollbackBackupDriveBinding(rollbackCtx, id, generation, authID)
				rollbackCancel()
				if !rolledBack {
					// Keep the folder when rollback could not be confirmed: the
					// committed record may still reference it.
					keepFolder = true
				}
				return errBackupDriveOAuth
			}
			keepFolder = err == nil
			return err
		}
	}
	return errBackupConflict
}

func (a *App) rollbackBackupDriveBinding(ctx context.Context, id, generation, authID string) bool {
	for range 3 {
		current, raw, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			return false
		}
		changed := false
		for i := range current.Items {
			r := &current.Items[i]
			if r.Config.ID != id || r.Credentials.DriveAuthID != authID || r.Credentials.DriveClientGeneration != generation {
				continue
			}
			r.Config.Drive = nil
			r.Credentials = backupCredentials{}
			changed = true
			break
		}
		if !changed {
			return true
		}
		err = a.saveBackupDestinationState(ctx, raw, current)
		if !errors.Is(err, errBackupConflict) {
			return err == nil
		}
	}
	return false
}
