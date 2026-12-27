package app

import (
	"context"
	"errors"
	"time"

	"blue-mail-api/internal/backup/storage"
	"golang.org/x/oauth2"
)

func backupDriveBound(record backupDestinationRecord) bool {
	return record.Config.Type == "drive" && record.Config.Drive != nil && storage.ValidDriveID(record.Config.Drive.FolderID) && validBackupSecret(record.Credentials.DriveRefreshToken) && record.Credentials.DriveAuthID != "" && record.Credentials.DriveClientID != ""
}

func (a *App) completeBackupDriveAuthorization(ctx context.Context, record backupDriveOAuthState, token *oauth2.Token, sessionHash string) error {
	if !validBackupDriveToken(token, true) {
		return errBackupDriveOAuth
	}
	id, expected := record.DestinationID, record.Fingerprint
	clientID, generation := record.ClientID, record.ClientGeneration
	// A new authorization may have replaced the consumed state during the
	// token exchange. Avoid creating a folder and pin this exact row for commit.
	key := backupDriveStateKey(record.ActorID, id)
	var used backupDriveOAuthState
	stateRaw, err := a.backupRead(ctx, key, &used)
	if err != nil {
		return err
	}
	if used.StateHash != record.StateHash {
		return errBackupDriveOAuthSuperseded
	}
	if !used.ExpiresAt.After(a.now()) || !used.Used || used.ActorID != record.ActorID || used.DestinationID != id || used.SessionBinding != record.SessionBinding {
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
	// Clean up on every failure before commit, including superseded flows.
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
		current, raw, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			return err
		}
		authID := newID("bda")
		var drive backupDriveGuard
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
			if !drive.accepts(ctx, a, *r) {
				return errBackupDriveOAuth
			}
			found = true
			break
		}
		if !found {
			return errBackupMissing
		}
		// Match job admission's vault -> client lock order. The vault update
		// stays invisible until both the grant and consumed state are pinned.
		tx, err := a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		// The provider exchange and folder creation run without database locks.
		// Recheck the initiating administrator and session before binding the grant.
		var expires string
		query := "SELECT s.expires_at FROM users u JOIN sessions s ON s.user_id=u.id WHERE u.id=? AND u.disabled=0 AND u.role='admin' AND s.token_hash=?" + a.permissionGroupWriteLock()
		if err := tx.QueryRowContext(ctx, query, record.ActorID, sessionHash).Scan(&expires); err != nil {
			tx.Rollback()
			return errBackupDriveOAuth
		}
		if err = a.backupCAS(ctx, tx, backupDestinationSetting, raw, current); err == nil {
			err = drive.checkTx(ctx, a, tx)
		}
		if err != nil {
			tx.Rollback()
			if errors.Is(err, errBackupConflict) {
				continue // Recheck generation even if only the ciphertext changed.
			}
			return err
		}
		if err := a.backupCASCompare(ctx, tx, key, stateRaw); err != nil {
			tx.Rollback()
			if errors.Is(err, errBackupConflict) {
				return errBackupDriveOAuthSuperseded
			}
			return err
		}
		now := a.now()
		if !used.ExpiresAt.After(now) || !parseTime(expires).After(now) {
			tx.Rollback()
			return errBackupDriveOAuth
		}
		// A lost commit acknowledgement can still leave a live binding.
		keepFolder = true
		return tx.Commit()
	}
	return errBackupConflict
}
