package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"blue-mail-api/internal/backup/storage"
	"golang.org/x/oauth2"
)

// errBackupDriveTransient 表示刷新令牌时的临时故障：网络超时、限流、provider
// 5xx 或本地配置库读写失败。调用方应保留目标并稍后重试，不能要求管理员重新授权。
var errBackupDriveTransient = errors.New("backup_drive_transient_failure")

// backupDriveToken refreshes before every job rather than handing the uploader a
// nearly expired cached access token. Credential generations are bound to an
// authorization ID; a late refresh cannot overwrite a newly authorized target.
func (a *App) backupDriveToken(ctx context.Context, id string, expectedFingerprint ...string) (string, error) {
	config, generation, err := a.backupDriveOAuthConfigFor(ctx)
	if err != nil {
		return "", errBackupDriveOAuth
	}
	client := a.backupDriveOAuthClient
	closeClient := func() {}
	if client == nil {
		client, closeClient = storage.GoogleDriveHTTPClient()
	}
	defer closeClient()
refreshNextGrant:
	for range 3 {
		vault, _, err := a.loadBackupDestinationState(ctx)
		if err != nil {
			return "", errBackupDriveTransient
		}
		index := -1
		for i := range vault.Items {
			if vault.Items[i].Config.ID == id {
				index = i
				break
			}
		}
		if index < 0 {
			return "", errBackupDriveOAuth
		}
		original := vault.Items[index]
		var grant backupDriveGuard
		if original.Config.Disabled || !grant.accepts(ctx, a, original) || grant.generation != generation || grant.clientID != config.ClientID {
			return "", errBackupDriveOAuth
		}
		fingerprint := backupTargetFingerprint(original)
		if len(expectedFingerprint) > 0 && fingerprint != expectedFingerprint[0] {
			return "", errBackupDriveOAuth
		}
		token, err := refreshBackupDriveAccess(ctx, config, original.Credentials.DriveRefreshToken, client)
		if err != nil {
			if !a.driveClientGenerationCurrent(ctx, generation) {
				return "", errBackupDriveOAuth
			}
			// A concurrent successful refresh may have rotated the refresh token.
			// Retry only that demonstrated generation-preserving change.
			current, _, loadErr := a.loadBackupDestinationState(ctx)
			if loadErr == nil {
				changed := false
				for _, item := range current.Items {
					if item.Config.ID == id && backupTargetFingerprint(item) == fingerprint && item.Credentials.DriveRefreshToken != original.Credentials.DriveRefreshToken {
						changed = true
					}
				}
				if changed {
					continue
				}
			}
			return "", err
		}
		// Retry metadata CAS with this SAME successful token. A global vault
		// conflict can be an unrelated destination edit; making another network
		// refresh with the old token could lose an already rotated grant.
		rotatedGrant := token.RefreshToken != original.Credentials.DriveRefreshToken
		// Once the provider rotates a grant the old secret may already be
		// unusable. Give only the local write a bounded chance to finish,
		// even if the upload or HTTP request has just been cancelled.
		persistCtx := ctx
		if rotatedGrant {
			var cancel context.CancelFunc
			persistCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
		}
		for attempt := 1; ; attempt++ {
			current, currentRaw, err := a.loadBackupDestinationState(persistCtx)
			if err != nil {
				return "", errBackupDriveTransient
			}
			found := -1
			for i := range current.Items {
				if current.Items[i].Config.ID == id {
					found = i
					break
				}
			}
			if found < 0 || backupTargetFingerprint(current.Items[found]) != fingerprint {
				return "", errBackupDriveOAuth
			}
			item := &current.Items[found]
			// Disabling a destination preserves its grant for re-enabling later.
			// Persist an already rotated secret without letting the caller use it.
			disabled := item.Config.Disabled
			if disabled && (!rotatedGrant || item.Credentials.DriveRefreshToken != original.Credentials.DriveRefreshToken) {
				return "", errBackupDriveOAuth
			}
			var currentGrant backupDriveGuard
			if !currentGrant.accepts(persistCtx, a, *item) || currentGrant.generation != generation {
				return "", errBackupDriveOAuth
			}
			if item.Credentials.DriveRefreshToken != original.Credentials.DriveRefreshToken {
				if ctx.Err() != nil {
					return "", errBackupDriveTransient
				}
				continue refreshNextGrant // A demonstrated concurrent refresh won.
			}
			if !disabled {
				item.Credentials.DriveAccessToken = token.AccessToken
				item.Credentials.DriveTokenExpiry = token.Expiry
			}
			item.Credentials.DriveRefreshToken = token.RefreshToken
			if err := a.saveBackupDriveRefresh(persistCtx, currentRaw, current, currentGrant); err != nil {
				if errors.Is(err, errBackupConflict) {
					if !rotatedGrant && attempt >= 5 {
						return "", errBackupDriveTransient
					}
					if rotatedGrant && attempt >= 5 {
						// The provider may have invalidated the previous grant when
						// it rotated this refresh token. Keep retrying the metadata
						// CAS with the same successful token; returning here would
						// make the next attempt reuse a dead refresh token.
						timer := time.NewTimer(25 * time.Millisecond)
						select {
						case <-persistCtx.Done():
							timer.Stop()
							a.log.Warn("backup drive rotated refresh token could not be persisted", "destination", id, "error", persistCtx.Err())
							return "", errBackupDriveTransient
						case <-timer.C:
						}
					}
					continue
				}
				if rotatedGrant {
					a.log.Warn("backup drive rotated refresh token could not be persisted", "destination", id, "error", err)
				}
				return "", errBackupDriveTransient
			}
			if disabled || !a.driveClientGenerationCurrent(persistCtx, generation) {
				return "", errBackupDriveOAuth
			}
			if ctx.Err() != nil {
				return "", errBackupDriveTransient
			}
			return token.AccessToken, nil
		}
	}
	return "", errBackupDriveTransient
}

// Pin the database client in the same transaction as the vault write. As in
// OAuth binding, lock the vault first. A concurrent edit of either row rolls
// back the refresh and lets the caller recheck the grant before retrying.
func (a *App) saveBackupDriveRefresh(ctx context.Context, raw string, current backupDestinationState, grant backupDriveGuard) error {
	if grant.raw == "" {
		return a.saveBackupDestinationState(ctx, raw, current)
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := a.backupCAS(ctx, tx, backupDestinationSetting, raw, current); err != nil {
		return err
	}
	if err := grant.checkTx(ctx, a, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func refreshBackupDriveAccess(ctx context.Context, config *oauth2.Config, refresh string, client *http.Client) (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)
	token, err := config.TokenSource(ctx, &oauth2.Token{RefreshToken: refresh}).Token()
	if err != nil {
		return nil, backupDriveRefreshError(err)
	}
	if token == nil || !validBackupSecret(token.AccessToken) || !strings.EqualFold(token.TokenType, "Bearer") || token.Expiry.IsZero() || !token.Expiry.After(time.Now()) {
		// 2xx 响应里的畸形令牌属于 provider 协议异常，不能据此认定授权失效。
		return nil, errBackupDriveTransient
	}
	scope, _ := token.Extra("scope").(string)
	if scope != "" {
		granted := false
		for _, part := range strings.Fields(scope) {
			if part == backupDriveScope {
				granted = true
			}
		}
		if !granted {
			return nil, errBackupDriveOAuth
		}
	}
	// Scope omission on refresh retains the initial, already validated grant.
	if token.RefreshToken == "" {
		token.RefreshToken = refresh
	}
	if !validBackupSecret(token.RefreshToken) {
		return nil, errBackupDriveTransient
	}
	return token, nil
}

// backupDriveRefreshError 只把 provider 明确拒绝授权（invalid_grant 等）视为
// 终态；网络/TLS 故障、超时、429 和 5xx 都是可重试的临时故障。provider 的
// error_description 与响应体可能含敏感文本，因此只返回分类后的哨兵错误。
func backupDriveRefreshError(err error) error {
	var retrieve *oauth2.RetrieveError
	if !errors.As(err, &retrieve) {
		return errBackupDriveTransient
	}
	switch strings.ToLower(retrieve.ErrorCode) {
	case "invalid_grant", "invalid_client", "unauthorized_client", "access_denied", "consent_required":
		return errBackupDriveOAuth
	case "temporarily_unavailable", "server_error", "rate_limit_exceeded":
		return errBackupDriveTransient
	}
	if retrieve.Response == nil {
		return errBackupDriveTransient
	}
	switch status := retrieve.Response.StatusCode; {
	case status == http.StatusTooManyRequests, status == http.StatusRequestTimeout, status >= 500:
		return errBackupDriveTransient
	case status >= 400:
		return errBackupDriveOAuth
	}
	return errBackupDriveTransient
}
