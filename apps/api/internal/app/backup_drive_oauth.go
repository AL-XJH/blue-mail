package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"blue-mail-api/internal/backup/storage"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"
)

const backupDriveScope = "https://www.googleapis.com/auth/drive.file"
const backupDriveOAuthPrefix = "backup.drive.oauth.v1."
const backupDriveOAuthSupersededLimit = 8

var backupDriveStatePattern = regexp.MustCompile(`^([A-Za-z0-9_-]{1,64})\.([a-f0-9]{64})$`)
var backupDriveOAuthErrorCodePattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
var errBackupDriveOAuth = errors.New("backup_drive_authorization_failed")
var errBackupDriveOAuthSuperseded = errors.New("backup_drive_authorization_superseded")
var errBackupDriveInvalidToken = errors.New("backup_drive_token_invalid")

type backupDriveOAuthState struct {
	Version          int       `json:"version"`
	ActorID          string    `json:"actorId"`
	SessionBinding   string    `json:"sessionBinding"`
	DestinationID    string    `json:"destinationId"`
	StateHash        string    `json:"stateHash"`
	Fingerprint      string    `json:"fingerprint"`
	ClientID         string    `json:"clientId"`
	ClientGeneration string    `json:"clientGeneration"`
	RedirectURI      string    `json:"redirectUri"`
	Verifier         string    `json:"verifier"`
	ExpiresAt        time.Time `json:"expiresAt"`
	Used             bool      `json:"used"`
	Superseded       []string  `json:"superseded,omitempty"`
}

func backupDriveStateKey(actor, destination string) string {
	h := sha256.Sum256([]byte(actor + "\x00" + destination))
	return backupDriveOAuthPrefix + hex.EncodeToString(h[:])
}

func backupDriveHash(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

func backupDriveSessionBinding(cookie *http.Cookie) string {
	return backupDriveHash("backup/drive/oauth/session/v1\x00" + cookie.Value)
}

func (a *App) beginBackupDriveOAuth(ctx context.Context, actor, sessionBinding, id, revision string) (string, error) {
	if sessionBinding == "" {
		return "", errBackupDriveOAuth
	}
	config, generation, err := a.backupDriveOAuthConfigFor(ctx)
	if err != nil {
		return "", err
	}
	state, raw, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return "", err
	}
	if revision != backupRevision(raw) {
		return "", errBackupConflict
	}
	var target *backupDestinationRecord
	for i := range state.Items {
		if state.Items[i].Config.ID == id {
			target = &state.Items[i]
			break
		}
	}
	if target == nil {
		return "", errBackupMissing
	}
	if target.Config.Type != "drive" || target.Config.Disabled {
		return "", errBackupInvalid
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", errBackupExecution
	}
	value := id + "." + hex.EncodeToString(random[:])
	verifier := oauth2.GenerateVerifier()
	record := backupDriveOAuthState{Version: 1, ActorID: actor, SessionBinding: sessionBinding, DestinationID: id, StateHash: backupDriveHash(value), Fingerprint: backupTargetFingerprint(*target), ClientID: config.ClientID, ClientGeneration: generation, RedirectURI: config.RedirectURL, Verifier: verifier, ExpiresAt: a.now().UTC().Add(10 * time.Minute)}
	key := backupDriveStateKey(actor, id)
	var old backupDriveOAuthState
	previous, err := a.backupRead(ctx, key, &old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	// 同一定向再次发起授权时保留旧 state 的 hash，旧标签页回跳后可明确
	// 提示「已被新请求取代」，而不是与真正的失败混在一起。
	if err == nil && old.Version == 1 && old.ActorID == actor && old.DestinationID == id && !old.Used && old.ExpiresAt.After(a.now()) && old.StateHash != "" {
		record.Superseded = append([]string{old.StateHash}, old.Superseded...)
		if len(record.Superseded) > backupDriveOAuthSupersededLimit {
			record.Superseded = record.Superseded[:backupDriveOAuthSupersededLimit]
		}
	}
	// Serialize starts with callback commits in vault -> state order. If the
	// previous callback won, this URL would already target a stale binding.
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := a.backupCASCompare(ctx, tx, backupDestinationSetting, raw); err != nil {
		return "", err
	}
	if err := a.backupCAS(ctx, tx, key, previous, record); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return config.AuthCodeURL(value, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"), oauth2.SetAuthURLParam("include_granted_scopes", "false"), oauth2.S256ChallengeOption(verifier)), nil
}

func (a *App) consumeBackupDriveOAuth(ctx context.Context, actor, sessionBinding, value string) (backupDriveOAuthState, *oauth2.Config, error) {
	var empty backupDriveOAuthState
	parts := backupDriveStatePattern.FindStringSubmatch(value)
	if len(parts) != 3 {
		return empty, nil, errBackupDriveOAuth
	}
	config, generation, err := a.backupDriveOAuthConfigFor(ctx)
	if err != nil {
		return empty, nil, err
	}
	key := backupDriveStateKey(actor, parts[1])
	var record backupDriveOAuthState
	raw, err := a.backupRead(ctx, key, &record)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return empty, nil, errBackupDriveOAuth
		}
		return empty, nil, err
	}
	// A fresh login to the same account cannot complete or consume a pending grant.
	if sessionBinding == "" || record.SessionBinding != sessionBinding {
		return empty, nil, errBackupDriveOAuth
	}
	presented := backupDriveHash(value)
	if record.Version == 1 && record.ActorID == actor && record.DestinationID == parts[1] && record.ExpiresAt.After(a.now()) && record.StateHash != presented {
		for _, superseded := range record.Superseded {
			if superseded == presented {
				return empty, nil, errBackupDriveOAuthSuperseded
			}
		}
	}
	if record.Version != 1 || record.Used || record.ActorID != actor || record.DestinationID != parts[1] || record.StateHash != presented || !record.ExpiresAt.After(a.now()) || record.ClientID != config.ClientID || record.ClientGeneration != generation || record.RedirectURI != config.RedirectURL || len(record.Verifier) < 43 {
		return empty, nil, errBackupDriveOAuth
	}
	// Consume before network exchange, including denial/error callbacks. A lost
	// token response requires a new consent flow rather than replaying the code.
	used := record
	used.Used = true
	used.Verifier = ""
	if err := a.backupCAS(ctx, a.db, key, raw, used); err != nil {
		if errors.Is(err, errBackupConflict) {
			return empty, nil, errBackupDriveOAuth
		}
		return empty, nil, err
	}
	vault, _, err := a.loadBackupDestinationState(ctx)
	if err != nil {
		return empty, nil, err
	}
	for _, target := range vault.Items {
		if target.Config.ID == record.DestinationID && target.Config.Type == "drive" && !target.Config.Disabled && backupTargetFingerprint(target) == record.Fingerprint {
			return record, config, nil
		}
	}
	return empty, nil, errBackupDriveOAuth
}

type backupDriveExchanger func(context.Context, *oauth2.Config, string, string) (*oauth2.Token, error)

func (a *App) processBackupDriveCallback(ctx context.Context, actor string, cookie *http.Cookie, state, code, providerError string, exchange backupDriveExchanger) error {
	if cookie == nil || cookie.Value == "" {
		return errBackupDriveOAuth
	}
	sessionBinding := backupDriveSessionBinding(cookie)
	record, config, err := a.consumeBackupDriveOAuth(ctx, actor, sessionBinding, state)
	if err != nil {
		a.log.Warn("backup drive oauth state rejected", "actor", actor, "error", err)
		if errors.Is(err, errBackupDriveOAuthSuperseded) {
			return errBackupDriveOAuthSuperseded
		}
		return errBackupDriveOAuth
	}
	if providerError != "" {
		// provider 回调参数是用户可控文本，只记录发生了拒绝，不写原文。
		a.log.Warn("backup drive oauth provider returned an error", "actor", actor, "destination", record.DestinationID)
		return errBackupDriveOAuth
	}
	if code == "" || len(code) > 8192 || strings.IndexAny(code, "\r\n\x00") >= 0 {
		a.log.Warn("backup drive oauth callback code rejected", "actor", actor, "destination", record.DestinationID)
		return errBackupDriveOAuth
	}
	token, err := exchange(ctx, config, code, record.Verifier)
	if err != nil {
		a.log.Warn("backup drive oauth token exchange failed", "actor", actor, "destination", record.DestinationID, "error", err)
		return errBackupDriveOAuth
	}
	if !validBackupDriveToken(token, true) {
		a.log.Warn("backup drive oauth token rejected", "actor", actor, "destination", record.DestinationID)
		return errBackupDriveOAuth
	}
	if err := a.completeBackupDriveAuthorization(ctx, record, token, hashToken(cookie.Value)); err != nil {
		a.log.Warn("backup drive oauth authorization completion failed", "actor", actor, "destination", record.DestinationID, "error", err)
		if errors.Is(err, errBackupDriveOAuthSuperseded) {
			return errBackupDriveOAuthSuperseded
		}
		return errBackupDriveOAuth
	}
	return nil
}

func validBackupDriveToken(token *oauth2.Token, requireRefresh bool) bool {
	if token == nil || !validBackupSecret(token.AccessToken) || !strings.EqualFold(token.TokenType, "Bearer") || token.Expiry.IsZero() || !token.Expiry.After(time.Now()) || requireRefresh && !validBackupSecret(token.RefreshToken) {
		return false
	}
	scope, _ := token.Extra("scope").(string)
	for _, part := range strings.Fields(scope) {
		if part == backupDriveScope {
			return true
		}
	}
	return false
}

func exchangeBackupDriveCode(ctx context.Context, config *oauth2.Config, code, verifier string, client *http.Client) (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)
	token, err := config.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, backupDriveExchangeError(err)
	}
	if !validBackupDriveToken(token, true) {
		return nil, errBackupDriveInvalidToken
	}
	return token, nil
}

// backupDriveExchangeError 只保留可安全落日志的分类：OAuth 错误码或传输层
// 错误，用于区分 invalid_client、invalid_grant 与 TLS/代理故障。provider 的
// error_description 和响应体可能包含用户可控文本，不进入错误或日志。
func backupDriveExchangeError(err error) error {
	var retrieve *oauth2.RetrieveError
	if errors.As(err, &retrieve) {
		code := strings.ToLower(retrieve.ErrorCode)
		if backupDriveOAuthErrorCodePattern.MatchString(code) {
			return fmt.Errorf("backup drive oauth token exchange rejected: %s", code)
		}
		if retrieve.Response != nil {
			return fmt.Errorf("backup drive oauth token exchange rejected: http %d", retrieve.Response.StatusCode)
		}
		return errBackupDriveOAuth
	}
	return fmt.Errorf("backup drive oauth token exchange failed: %w", err)
}

func (a *App) handleBackupDriveAuthorize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := currentUser(r)
	cookie, cookieErr := a.sessionCookieValue(r)
	if cookieErr != nil || user == nil || user.Role != "admin" {
		respondError(w, http.StatusForbidden, "forbidden")
		return
	}
	var req struct {
		Revision string `json:"revision"`
	}
	if err := decodeBackupRequest(r, &req); err != nil {
		a.backupError(w, err)
		return
	}
	value, err := a.beginBackupDriveOAuth(r.Context(), user.ID, backupDriveSessionBinding(cookie), chi.URLParam(r, "id"), req.Revision)
	if err != nil {
		a.backupError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]string{"authorizationUrl": value})
}

func (a *App) handleBackupDriveCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	user := currentUser(r)
	cookie, cookieErr := a.sessionCookieValue(r)
	if cookieErr != nil || user == nil || user.Role != "admin" {
		respondError(w, http.StatusForbidden, "forbidden")
		return
	}
	client := a.backupDriveOAuthClient
	closeClient := func() {}
	if client == nil {
		client, closeClient = storage.GoogleDriveHTTPClient()
	}
	defer closeClient()
	// The parent router's logger must redact this callback's query; no provider
	// strings, codes, state values or token bodies are included in errors here.
	query := r.URL.Query()
	err := a.processBackupDriveCallback(r.Context(), user.ID, cookie, query.Get("state"), query.Get("code"), query.Get("error"), func(ctx context.Context, c *oauth2.Config, code, verifier string) (*oauth2.Token, error) {
		return exchangeBackupDriveCode(ctx, c, code, verifier, client)
	})
	result := "success"
	switch {
	case errors.Is(err, errBackupDriveOAuthSuperseded):
		result = "superseded"
	case err != nil:
		result = "failed"
	}
	http.Redirect(w, r, "/admin?section=backups&driveOAuth="+result, http.StatusSeeOther)
}
