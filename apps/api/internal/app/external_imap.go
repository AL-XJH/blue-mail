package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/go-chi/chi/v5"
	"golang.org/x/oauth2"
)

const (
	externalIMAPStorageLocal     = "local"
	externalIMAPStorageRemote    = "remote"
	externalIMAPTLS              = "tls"
	externalIMAPStartTLS         = "starttls"
	externalIMAPPlain            = "plain"
	externalIMAPMaxFetch         = 30
	externalIMAPAuthPassword     = "password"
	externalIMAPAuthOAuth2       = "oauth2"
	externalIMAPOAuthGmail       = "gmail"
	externalIMAPOAuthOutlook     = "outlook"
	externalIMAPOAuthNonceCookie = "external_imap_oauth_nonce"
	// Gmail 的 \All（「所有邮件」）角色：导入时跨文件夹按 Message-ID 去重。
	externalIMAPFolderRoleAll = "All"
	externalIMAPSyncBatchSize = 10
	externalIMAPSyncMaxPerRun = 100
	// 单封导入失败不能只推进游标了事：以前那封邮件就永久留在远端、本地
	// 永远看不到。失败的 UID 记进 external_imap_pending_fetches，按退避
	// 重试；连续失败到这个次数才放弃并写 Error 日志。
	externalIMAPPendingMaxAttempts = 5
	externalIMAPPendingBatch       = 20

	// 单封超过这个体积就不跟着整批拉了：批量取正文时 10 封 20MB 的邮件
	// 会同时驻留内存。超过的改用 FetchRaw 逐封取，峰值只跟最大的一封有关。
	externalIMAPInlineBodyMaxBytes = 2 << 20
)

type externalIMAPClientFactory interface {
	openExternalIMAPClient(ctx context.Context, account externalIMAPAccountRecord) (externalIMAPClient, error)
}

type externalIMAPClient interface {
	Close() error
	ListFolders(ctx context.Context) ([]externalIMAPRemoteFolder, error)
	FetchSummaries(ctx context.Context, folder string, query string, cursor string, limit int, filter string) ([]externalIMAPRemoteMessage, string, int, error)
	FetchNew(ctx context.Context, folder string, afterUID uint32, limit int) ([]externalIMAPRemoteMessage, error)
	FetchRaw(ctx context.Context, folder string, uid uint32) ([]byte, externalIMAPRemoteMessage, error)
	FetchAttachments(ctx context.Context, folder string, uid uint32) ([]Attachment, error)
	FetchPart(ctx context.Context, folder string, uid uint32, partID string) ([]byte, Attachment, error)
	SetRead(ctx context.Context, folder string, uid uint32, read bool) error
}

type externalIMAPAccountRecord struct {
	ExternalIMAPAccount
	PasswordCiphertext          string
	OAuthAccessTokenCiphertext  string
	OAuthRefreshTokenCiphertext string
}

type externalIMAPRemoteFolder struct {
	Name        string `json:"name"`
	Role        string `json:"role,omitempty"`
	UnreadCount int    `json:"unreadCount,omitempty"`
	TotalCount  int    `json:"totalCount,omitempty"`
	UIDValidity uint32 `json:"uidValidity,omitempty"`
}

type externalIMAPRemoteMessage struct {
	UID         uint32
	UIDValidity uint32
	Folder      string
	MessageID   string
	Subject     string
	From        string
	FromName    string
	To          []string
	CC          []string
	SentAt      time.Time
	ReceivedAt  time.Time
	Snippet     string
	IsRead      bool
	// IsStarred 只对远端直连列表有意义：来自 FETCH FLAGS 的 \\Flagged。
	IsStarred   bool
	SizeBytes   int64
	Raw         []byte
	Attachments []Attachment
	// parsed 缓存同一份 raw 的完整解析结果：取正文时已经解析过一次，导入时
	// 直接复用，避免同一封邮件做第二次 MIME 解析与 HTML 净化。
	parsed *externalIMAPParsedMessage
}

type externalIMAPParsedMessage struct {
	stored      storedMessage
	attachments []AttachmentInput
}

type externalIMAPAttachmentPart struct {
	Attachment
	Encoding string
}

type externalIMAPPayload struct {
	MailboxID     string `json:"mailboxId"`
	Name          string `json:"name"`
	Host          string `json:"host"`
	Port          int    `json:"port"`
	TLSMode       string `json:"tlsMode"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	StorageMode   string `json:"storageMode"`
	SyncReadState *bool  `json:"syncReadState"`
	Enabled       *bool  `json:"enabled"`
}

type externalIMAPOAuthStartPayload struct {
	// AccountID 非空表示「重新授权」已有账号：只换 token，不动绑定邮箱、
	// 存储模式与已同步的本地邮件。新建账号时留空。
	AccountID     string `json:"accountId"`
	MailboxID     string `json:"mailboxId"`
	Name          string `json:"name"`
	Email         string `json:"email"`
	StorageMode   string `json:"storageMode"`
	SyncReadState *bool  `json:"syncReadState"`
	Enabled       *bool  `json:"enabled"`
}

type externalIMAPOAuthState struct {
	UserID        string `json:"userId"`
	AccountID     string `json:"accountId,omitempty"`
	MailboxID     string `json:"mailboxId"`
	Provider      string `json:"provider"`
	Name          string `json:"name"`
	Email         string `json:"email"`
	StorageMode   string `json:"storageMode"`
	SyncReadState bool   `json:"syncReadState"`
	Enabled       bool   `json:"enabled"`
	Nonce         string `json:"nonce"`
	ExpiresAt     int64  `json:"expiresAt"`
}

// externalIMAPSyncInterval 每次调用都读当前配置，设置页改完后无需重启容器。
func (a *App) externalIMAPSyncInterval() time.Duration {
	interval := time.Duration(a.config().ExternalIMAPSyncSeconds) * time.Second
	if interval <= 0 {
		return 5 * time.Minute
	}
	return interval
}

func (a *App) externalIMAPWorker(ctx context.Context) {
	// 与原行为一致：启动后先等一个间隔再同步，不在进程启动时额外打一轮。
	lastRun := time.Now()
	wake := time.NewTicker(workerWakeInterval)
	defer wake.Stop()
	for {
		// 每轮重新读配置：把「后台同步间隔秒数」从 300 改成 60 后，
		// 不需要重启容器就会按新间隔调度。
		if workerRunDue(lastRun, a.externalIMAPSyncInterval(), time.Now()) {
			a.syncDueExternalIMAPAccounts(ctx)
			lastRun = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-wake.C:
		}
	}
}

func (a *App) syncDueExternalIMAPAccounts(ctx context.Context) {
	if !a.config().ExternalIMAPEnabled {
		return
	}
	accountIDs, err := a.dueExternalIMAPAccountIDs(ctx)
	if err != nil {
		a.log.Warn("failed to list external imap accounts", "error", err)
		return
	}
	for _, id := range accountIDs {
		if ctx.Err() != nil {
			return
		}
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		_, _ = a.syncExternalIMAPAccount(runCtx, id)
		cancel()
	}
}

// dueExternalIMAPAccountIDs returns the accounts the worker may touch. The
// users join is deliberate: disabling a user must also stop the background
// sync that acts on their behalf against third-party mailboxes, even though
// the account row itself is still enabled.
func (a *App) dueExternalIMAPAccountIDs(ctx context.Context) ([]string, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT a.id FROM external_imap_accounts a JOIN users u ON u.id=a.user_id JOIN mailboxes mb ON mb.id=a.mailbox_id JOIN domains d ON d.id=mb.domain_id WHERE a.enabled=1 AND a.storage_mode=? AND a.last_status<>? AND u.disabled=0 AND mb.status='active' AND d.status='active' ORDER BY COALESCE(a.last_sync_at, a.created_at) ASC LIMIT 10`, externalIMAPStorageLocal, "reauth")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accountIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		accountIDs = append(accountIDs, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return accountIDs, nil
}

func (a *App) requireExternalIMAPEnabled(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.config().ExternalIMAPEnabled {
			respondError(w, http.StatusForbidden, "external imap is disabled")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) handleListExternalIMAPAccounts(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	mailboxID := strings.TrimSpace(r.URL.Query().Get("mailboxId"))
	args := []any{user.ID}
	where := "a.user_id=?"
	if mailboxID != "" {
		if _, err := a.mailboxForUserByID(r.Context(), user.ID, mailboxID); err != nil {
			respondError(w, http.StatusNotFound, "mailbox not found")
			return
		}
		where += " AND a.mailbox_id=?"
		args = append(args, mailboxID)
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT a.id,a.user_id,a.mailbox_id,a.name,a.host,a.port,a.tls_mode,a.username,a.password_ciphertext,a.auth_mode,a.oauth_provider,a.oauth_email,a.oauth_access_token_ciphertext,a.oauth_refresh_token_ciphertext,a.oauth_expiry,a.storage_mode,a.sync_read_state,a.enabled,a.last_sync_at,a.last_status,a.last_error,a.created_at,a.updated_at FROM external_imap_accounts a LEFT JOIN external_imap_account_order o ON o.user_id=a.user_id AND o.account_id=a.id WHERE `+where+` ORDER BY COALESCE(o.position, 1000000000), a.created_at DESC`, args...)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load external accounts")
		return
	}
	defer rows.Close()
	items := []ExternalIMAPAccount{}
	for rows.Next() {
		item, err := scanExternalIMAPAccount(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan external accounts")
			return
		}
		items = append(items, item.ExternalIMAPAccount)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load external accounts")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleCreateExternalIMAPAccount(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req externalIMAPPayload
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	mb, err := a.mailboxForUserByID(r.Context(), user.ID, strings.TrimSpace(req.MailboxID))
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	req.MailboxID = mb.ID
	if strings.TrimSpace(req.Password) == "" {
		badRequest(w, errors.New("password is required"))
		return
	}
	normalized, err := a.normalizeExternalIMAPPayload(r.Context(), req)
	if err != nil {
		badRequest(w, err)
		return
	}
	ciphertext, err := a.encryptExternalIMAPPassword(normalized.Password)
	if err != nil {
		a.respondExternalIMAPCipherError(w, err)
		return
	}
	// 先真连一次再落库：账号存进去才发现连不上，用户看到的是「添加成功但用不了」。
	// BLUE_MAIL_EXTERNAL_IMAP_VERIFY_ON_CREATE=0 可关掉（测试/内网环境）。
	var createdProbeFolders []externalIMAPRemoteFolder
	if a.config().ExternalIMAPVerifyOnCreate {
		probeCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		probe := externalIMAPAccountRecord{
			ExternalIMAPAccount: ExternalIMAPAccount{
				ID:          "probe",
				MailboxID:   normalized.MailboxID,
				Name:        normalized.Name,
				Host:        normalized.Host,
				Port:        normalized.Port,
				TLSMode:     normalized.TLSMode,
				Username:    normalized.Username,
				AuthMode:    externalIMAPAuthPassword,
				StorageMode: normalized.StorageMode,
				Enabled:     true,
			},
			PasswordCiphertext: ciphertext,
		}
		probeClient, err := a.externalIMAP.openExternalIMAPClient(probeCtx, probe)
		if err != nil {
			a.log.Warn("external imap create probe failed", "host", probe.Host, "port", probe.Port, "tls", probe.TLSMode, "error", err)
			respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
			return
		}
		probeFolders, err := probeClient.ListFolders(probeCtx)
		if err != nil {
			probeClient.Close()
			respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
			return
		}
		probeClient.Close()
		createdProbeFolders = probeFolders
	}

	now := a.now().UTC().Format(time.RFC3339Nano)
	id := newID("ximap")
	if _, err := a.db.ExecContext(r.Context(), `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, user.ID, normalized.MailboxID, normalized.Name, normalized.Host, normalized.Port, normalized.TLSMode, normalized.Username, ciphertext, normalized.StorageMode, boolInt(*normalized.SyncReadState), boolInt(*normalized.Enabled), "idle", now, now); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to create external account")
		return
	}
	// 探活已经 LIST 过一遍，顺手存成快照：用户加完账号立刻展开下拉不用再等一次现连。
	if len(createdProbeFolders) > 0 {
		a.saveExternalIMAPFolderSnapshot(r.Context(), id, createdProbeFolders)
	}
	account, err := a.externalIMAPAccountForUser(r.Context(), user.ID, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load external account")
		return
	}
	respondJSON(w, http.StatusCreated, account.ExternalIMAPAccount)
}

func (a *App) handleUpdateExternalIMAPAccount(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	id := chi.URLParam(r, "id")
	current, err := a.externalIMAPAccountForUser(r.Context(), user.ID, id)
	if err != nil {
		respondError(w, http.StatusNotFound, "external account not found")
		return
	}
	var req externalIMAPPayload
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if strings.TrimSpace(req.MailboxID) == "" {
		req.MailboxID = current.MailboxID
	}
	if _, err := a.mailboxForUserByID(r.Context(), user.ID, strings.TrimSpace(req.MailboxID)); err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	normalized, err := a.normalizeExternalIMAPPayload(r.Context(), req)
	if err != nil {
		badRequest(w, err)
		return
	}
	// OAuth 账号没有可用的密码，也没有可单独更换的服务器凭据：直接改
	// host/username 会让库里留着旧 token、XOAUTH2 却拿新用户名登录，账号
	// 永久锁死；填进来的密码也会被静默忽略。这类改动只能走重新授权。
	if current.AuthMode == externalIMAPAuthOAuth2 {
		if strings.TrimSpace(normalized.Password) != "" {
			badRequest(w, errors.New("OAuth 账号不支持密码登录，请使用「重新授权」"))
			return
		}
		if normalized.Host != current.Host || normalized.Port != current.Port ||
			normalized.TLSMode != current.TLSMode || normalized.Username != current.Username {
			badRequest(w, errors.New("OAuth 账号的服务器与用户名不能直接修改，请使用「重新授权」"))
			return
		}
	}
	ciphertext := current.PasswordCiphertext
	if strings.TrimSpace(normalized.Password) != "" {
		ciphertext, err = a.encryptExternalIMAPPassword(normalized.Password)
		if err != nil {
			a.respondExternalIMAPCipherError(w, err)
			return
		}
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	_, err = a.db.ExecContext(r.Context(), `UPDATE external_imap_accounts SET mailbox_id=?,name=?,host=?,port=?,tls_mode=?,username=?,password_ciphertext=?,storage_mode=?,sync_read_state=?,enabled=?,updated_at=? WHERE id=? AND user_id=?`,
		normalized.MailboxID, normalized.Name, normalized.Host, normalized.Port, normalized.TLSMode, normalized.Username, ciphertext, normalized.StorageMode, boolInt(*normalized.SyncReadState), boolInt(*normalized.Enabled), now, id, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update external account")
		return
	}
	// 换了服务器/账号/绑定邮箱/存储模式，旧的 UID 游标和已导入邮件都不再对应
	// 同一个空间：留着会让新服务器上 UID 更小的邮件被永久跳过，或者让旧邮件
	// 挂在新邮箱下永远看不见。直接按「重新接入」处理，清了重新同步。
	// 必须放在 UPDATE 成功之后：更新失败时不能先把用户数据删了。
	if normalized.Host != current.Host || normalized.Port != current.Port ||
		normalized.TLSMode != current.TLSMode || normalized.Username != current.Username ||
		normalized.MailboxID != current.MailboxID || normalized.StorageMode != current.StorageMode {
		a.log.Info("external imap account connection changed, clearing imported data",
			"account", current.ID, "host", normalized.Host, "mailbox", normalized.MailboxID)
		if err := a.deleteExternalIMAPLocalData(r.Context(), current.ID, user.ID); err != nil {
			a.log.Warn("failed to clear old external imap data after reconnect", "account", current.ID, "error", err)
		}
	}
	account, err := a.externalIMAPAccountForUser(r.Context(), user.ID, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load external account")
		return
	}
	respondJSON(w, http.StatusOK, account.ExternalIMAPAccount)
}

func (a *App) handleDeleteExternalIMAPAccount(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	accountID := chi.URLParam(r, "id")
	// 必须先校验归属再清数据：deleteExternalIMAPLocalData 会无条件清掉该
	// account_id 的映射与 UID 游标，先清后校验会让越权请求把别人的外部账号
	// 数据破坏掉，最后只回一个 404。
	if _, err := a.externalIMAPAccountForUser(r.Context(), user.ID, accountID); err != nil {
		respondError(w, http.StatusNotFound, "external account not found")
		return
	}
	// 先清掉这个账号导入到本地的邮件和「External …」文件夹。
	// 只删账号行的话，external_imap_messages 级联删除后这些邮件就失去了
	// 「属于外部账号」的标记，整批历史外部邮件会突然出现在主邮箱列表里。
	if err := a.deleteExternalIMAPLocalData(r.Context(), accountID, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to remove external account messages")
		return
	}
	res, err := a.db.ExecContext(r.Context(), `DELETE FROM external_imap_accounts WHERE id=? AND user_id=?`, accountID, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to delete external account")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		respondError(w, http.StatusNotFound, "external account not found")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) handleTestExternalIMAPAccount(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	// 「测试连接」也要有上限：服务端不响应时别让请求无限挂着。
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	client, err := a.externalIMAP.openExternalIMAPClient(ctx, account)
	if err != nil {
		a.updateExternalIMAPStatus(r.Context(), account.ID, "error", err.Error())
		respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
		return
	}
	defer client.Close()
	folders, err := client.ListFolders(ctx)
	if err != nil {
		a.updateExternalIMAPStatus(r.Context(), account.ID, "error", err.Error())
		a.log.Warn("external imap list folders failed", "account", account.ID, "error", err)
		respondError(w, http.StatusBadRequest, "list folders failed: IMAP server did not return the folder list")
		return
	}
	a.saveExternalIMAPFolderSnapshot(ctx, account.ID, folders)
	a.updateExternalIMAPStatus(r.Context(), account.ID, "ok", "")
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "folders": len(folders)})
}

func (a *App) handleSyncExternalIMAPAccount(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	if account.StorageMode != externalIMAPStorageLocal {
		badRequest(w, errors.New("remote storage accounts do not sync into local mailbox"))
		return
	}
	run, err := a.syncExternalIMAPAccount(r.Context(), account.ID)
	if err != nil {
		if errors.Is(err, errExternalIMAPSyncInProgress) {
			respondError(w, http.StatusConflict, err.Error())
			return
		}
		// R6 BUG-004：同步错误链可能含远端/内网主机端口，只写日志。
		a.log.Warn("external imap sync failed", "account", account.ID, "error", err)
		respondError(w, http.StatusBadRequest, "外部邮箱同步失败，请稍后重试")
		return
	}
	respondJSON(w, http.StatusOK, run)
}

// respondExternalIMAPCipherError：加密失败属于服务端内部错误（R6 BUG-004），
// 原始错误只写日志，返回 500 通用提示。
func (a *App) respondExternalIMAPCipherError(w http.ResponseWriter, err error) {
	a.log.Error("external imap credential encryption failed", "error", err)
	respondError(w, http.StatusInternalServerError, "外部邮箱凭据处理失败，请稍后重试")
}

func (a *App) handleExternalIMAPSyncRuns(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	account, err := a.externalIMAPAccountForUser(r.Context(), user.ID, chi.URLParam(r, "id"))
	if err != nil {
		respondError(w, http.StatusNotFound, "external account not found")
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,account_id,folder,status,imported,skipped,failed,error,started_at,finished_at FROM external_imap_sync_runs WHERE account_id=? ORDER BY started_at DESC LIMIT 20`, account.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load sync runs")
		return
	}
	defer rows.Close()
	items := []ExternalIMAPSyncRun{}
	for rows.Next() {
		run, err := scanExternalIMAPSyncRun(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan sync runs")
			return
		}
		items = append(items, run)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load sync runs")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleSyncExternalIMAPFolder(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	if account.StorageMode != externalIMAPStorageLocal {
		badRequest(w, errors.New("remote storage accounts do not sync into local mailbox"))
		return
	}
	var req struct {
		Folder string `json:"folder"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	folder := strings.TrimSpace(req.Folder)
	if folder == "" {
		badRequest(w, errors.New("folder is required"))
		return
	}
	run, err := a.syncExternalIMAPAccountFolder(r.Context(), account.ID, folder)
	if err != nil {
		if errors.Is(err, errExternalIMAPSyncInProgress) {
			respondError(w, http.StatusConflict, err.Error())
			return
		}
		// R6 BUG-004：同步错误链可能含远端/内网主机端口，只写日志。
		a.log.Warn("external imap sync failed", "account", account.ID, "error", err)
		respondError(w, http.StatusBadRequest, "外部邮箱同步失败，请稍后重试")
		return
	}
	respondJSON(w, http.StatusOK, run)
}

func (a *App) handleStartExternalIMAPOAuth(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	provider := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "provider")))
	conf, profile, err := a.externalIMAPOAuthConfig(provider)
	if err != nil {
		badRequest(w, err)
		return
	}
	var req externalIMAPOAuthStartPayload
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	// 重新授权：连接参数、绑定邮箱、存储模式都以库里那条账号为准，
	// 请求只用来指明是哪一条。前端因此不需要再填一遍表单。
	reauthAccountID := strings.TrimSpace(req.AccountID)
	if reauthAccountID != "" {
		account, err := a.externalIMAPAccountForUser(r.Context(), user.ID, reauthAccountID)
		if err != nil {
			respondError(w, http.StatusNotFound, "external account not found")
			return
		}
		if account.AuthMode != externalIMAPAuthOAuth2 || account.OAuthProvider != provider {
			badRequest(w, errors.New("only a matching OAuth account can be reauthorized"))
			return
		}
		req.MailboxID = account.MailboxID
		req.Name = account.Name
		req.Email = account.Username
		req.StorageMode = account.StorageMode
		syncRead := account.SyncReadState
		req.SyncReadState = &syncRead
		enabled := account.Enabled
		req.Enabled = &enabled
	}
	mb, err := a.mailboxForUserByID(r.Context(), user.ID, strings.TrimSpace(req.MailboxID))
	if err != nil {
		respondError(w, http.StatusNotFound, "mailbox not found")
		return
	}
	email := normalizeEmail(req.Email)
	if email != "" && !strings.Contains(email, "@") {
		badRequest(w, errors.New("invalid oauth email"))
		return
	}
	req.StorageMode = strings.ToLower(strings.TrimSpace(req.StorageMode))
	if req.StorageMode == "" {
		req.StorageMode = externalIMAPStorageLocal
	}
	if req.StorageMode != externalIMAPStorageLocal && req.StorageMode != externalIMAPStorageRemote {
		badRequest(w, errors.New("invalid storage mode"))
		return
	}
	syncRead := true
	if req.SyncReadState != nil {
		syncRead = *req.SyncReadState
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	state := externalIMAPOAuthState{
		UserID:        user.ID,
		AccountID:     reauthAccountID,
		MailboxID:     mb.ID,
		Provider:      provider,
		Name:          strings.Join(strings.Fields(req.Name), " "),
		Email:         email,
		StorageMode:   req.StorageMode,
		SyncReadState: syncRead,
		Enabled:       enabled,
		Nonce:         newID("oauth"),
		ExpiresAt:     a.now().Add(10 * time.Minute).Unix(),
	}
	if state.Name == "" {
		state.Name = profile.Name
	}
	// 与普通新建路径同一个上限，避免回调落库时才在数据库层报 500。
	if len([]rune(state.Name)) > 80 {
		badRequest(w, errors.New("name is too long"))
		return
	}
	stateValue, err := a.encryptExternalIMAPOAuthState(state)
	if err != nil {
		a.respondExternalIMAPCipherError(w, err)
		return
	}
	// 把 nonce 绑到发起请求的浏览器：否则攻击者可以把自己的 state 链接发给
	// 受害者，受害者授权后 Gmail token 会落到攻击者账号下。
	http.SetCookie(w, &http.Cookie{
		Name:     externalIMAPOAuthNonceCookie,
		Value:    state.Nonce,
		Path:     "/",
		HttpOnly: true,
		Secure:   strings.HasPrefix(strings.ToLower(a.config().PublicBaseURL), "https://"),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   10 * 60,
	})
	// 必须显式 prompt=consent：Google 只在「首次同意」返回 refresh_token，
	// 之前授权过的账号再走一遍只会拿到一次性 access token，一小时后同步就废了。
	respondJSON(w, http.StatusOK, map[string]any{"url": conf.AuthCodeURL(stateValue,
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("include_granted_scopes", "false"),
	)})
}

// pickExternalIMAPOAuthUsername 用候选地址逐个试 XOAUTH2 登录，返回第一个能连上的。
// 授权返回的身份可能是登录别名，IMAP 只认邮箱主地址（或 UPN），必须实测。
func (a *App) pickExternalIMAPOAuthUsername(ctx context.Context, provider string, profile externalIMAPOAuthProvider, candidates []string, accessCipher, refreshCipher string) (string, error) {
	seen := map[string]bool{}
	var lastErr error
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || seen[strings.ToLower(candidate)] {
			continue
		}
		seen[strings.ToLower(candidate)] = true
		account := externalIMAPAccountRecord{
			ExternalIMAPAccount: ExternalIMAPAccount{
				ID:            "probe-oauth",
				Host:          profile.Host,
				Port:          profile.Port,
				TLSMode:       externalIMAPTLS,
				Username:      candidate,
				AuthMode:      externalIMAPAuthOAuth2,
				OAuthProvider: provider,
				Enabled:       true,
			},
			OAuthAccessTokenCiphertext:  accessCipher,
			OAuthRefreshTokenCiphertext: refreshCipher,
		}
		probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		client, err := a.externalIMAP.openExternalIMAPClient(probeCtx, account)
		if err == nil {
			_, err = client.ListFolders(probeCtx)
			client.Close()
		}
		cancel()
		if err == nil {
			return candidate, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的邮箱地址")
	}
	return "", lastErr
}

func (a *App) handleExternalIMAPOAuthCallback(w http.ResponseWriter, r *http.Request) {
	provider := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "provider")))
	conf, profile, err := a.externalIMAPOAuthConfig(provider)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	state, err := a.decryptExternalIMAPOAuthState(r.URL.Query().Get("state"))
	if err != nil || state.Provider != provider || state.ExpiresAt < a.now().Unix() {
		respondError(w, http.StatusBadRequest, "invalid oauth state")
		return
	}
	nonceCookie, cookieErr := r.Cookie(externalIMAPOAuthNonceCookie)
	if cookieErr != nil || subtle.ConstantTimeCompare([]byte(nonceCookie.Value), []byte(state.Nonce)) != 1 {
		respondError(w, http.StatusBadRequest, "oauth state does not belong to this browser")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: externalIMAPOAuthNonceCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	if oauthErr := strings.TrimSpace(r.URL.Query().Get("error")); oauthErr != "" {
		respondError(w, http.StatusBadRequest, "oauth failed: "+oauthErr)
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	if code == "" {
		respondError(w, http.StatusBadRequest, "missing oauth code")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	token, err := conf.Exchange(ctx, code)
	if err != nil {
		respondError(w, http.StatusBadRequest, "oauth exchange failed")
		return
	}
	accessCipher, err := a.encryptExternalIMAPPassword(token.AccessToken)
	if err != nil {
		a.respondExternalIMAPCipherError(w, err)
		return
	}
	// 没有 refresh token 的账号只有 1 小时寿命（access token 一过期就再也续不上），
	// 与其存进去过一小时再报错，不如当场拒绝，让用户重新授权。
	if strings.TrimSpace(token.RefreshToken) == "" {
		respondError(w, http.StatusBadRequest, "服务商未返回 refresh token，请重新授权（授权页需勾选全部权限）")
		return
	}
	refreshCipher, err := a.encryptExternalIMAPPassword(token.RefreshToken)
	if err != nil {
		a.respondExternalIMAPCipherError(w, err)
		return
	}
	name := state.Name
	if name == "" {
		name = profile.Name
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	expiry := ""
	if !token.Expiry.IsZero() {
		expiry = token.Expiry.UTC().Format(time.RFC3339Nano)
	}
	// id_token 里的 email 只作为候选兜底：重授权分支用的是账号现有用户名，
	// 新建账号也能靠用户自己填的地址登进去。解析失败不该把整次授权挡成 400。
	authorizedEmail := ""
	if email, emailErr := externalIMAPOAuthEmail(provider, token); emailErr != nil {
		a.log.Warn("failed to derive email from oauth token", "provider", provider, "error", emailErr)
	} else {
		authorizedEmail = email
	}
	// 重新授权：只换 token，账号原有绑定邮箱、用户名和已同步邮件全部保留。
	// 这里只允许用账号现有的用户名登录；如果用户在授权页选了另一个邮箱，
	// 新 token 与现有 username 对不上，必须拒绝，否则会把两箱邮件混进同一条
	// 映射里（远端 UID 全部失效，本地也会混入别人的邮件）。
	if state.AccountID != "" {
		account, err := a.externalIMAPAccountForUser(r.Context(), state.UserID, state.AccountID)
		if err != nil {
			respondError(w, http.StatusBadRequest, "external account not found")
			return
		}
		if account.AuthMode != externalIMAPAuthOAuth2 || account.OAuthProvider != provider {
			respondError(w, http.StatusBadRequest, "external account is not a matching OAuth account")
			return
		}
		if _, err := a.mailboxForUserByID(r.Context(), state.UserID, account.MailboxID); err != nil {
			respondError(w, http.StatusBadRequest, "mailbox not found for this account")
			return
		}
		username, probeErr := a.pickExternalIMAPOAuthUsername(r.Context(), provider, profile, []string{account.Username}, accessCipher, refreshCipher)
		if username == "" {
			msg := "重新授权的账号与当前外部邮箱不一致（当前为 " + account.Username + "），请选择该邮箱对应的账号"
			if probeErr != nil {
				msg += "：" + probeErr.Error()
			}
			respondError(w, http.StatusBadRequest, msg)
			return
		}
		if err := a.applyExternalIMAPOAuthTokens(r.Context(), state.UserID, account.ID, accessCipher, refreshCipher, expiry); err != nil {
			a.log.Warn("failed to store reauthorized external imap tokens", "account", account.ID, "error", err)
			respondError(w, http.StatusInternalServerError, "failed to save oauth account")
			return
		}
		a.log.Info("external imap oauth account reauthorized", "account", account.ID)
		http.Redirect(w, r, strings.TrimRight(a.config().PublicBaseURL, "/")+"/profile?tab=mailboxes&externalImapOauth=ok", http.StatusFound)
		return
	}
	// 微软 id_token 里的 email/preferred_username 经常只是登录别名（例如登录名
	// xjh@alxjh.cn，真正的邮箱是 al-xjh@outlook.com），拿它当 IMAP 用户名会得到
	// "User is authenticated but not connected"。把用户填的地址排在前面，claims 兜底，
	// 逐个用 XOAUTH2 真连一次，谁能登进去就用谁。
	candidates := make([]string, 0, 2)
	if state.Email != "" {
		candidates = append(candidates, normalizeEmail(state.Email))
	}
	if authorizedEmail != "" {
		candidates = append(candidates, normalizeEmail(authorizedEmail))
	}
	username, probeErr := a.pickExternalIMAPOAuthUsername(r.Context(), provider, profile, candidates, accessCipher, refreshCipher)
	if username == "" {
		msg := "授权成功但邮箱登录失败"
		if probeErr != nil {
			msg += "：" + probeErr.Error()
		}
		respondError(w, http.StatusBadRequest, msg)
		return
	}
	// OAuth 窗口有 10 分钟：期间邮箱可能被转走，落库前再确认一次归属。
	if _, err := a.mailboxForUserByID(r.Context(), state.UserID, state.MailboxID); err != nil {
		respondError(w, http.StatusBadRequest, "mailbox not found for this account")
		return
	}
	// 同一个 OAuth 邮箱只允许一条账号。以前重复点「添加」会插入第二条，
	// 两套镜像文件夹同时同步，同一封信在本地和侧栏各出现两遍。
	if existingID, err := a.externalIMAPOAuthDuplicateAccountID(r.Context(), state.UserID, provider, username); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to check existing oauth account")
		return
	} else if existingID != "" {
		respondError(w, http.StatusConflict, "该 OAuth 邮箱已存在，请在账号卡片上使用「重新授权」")
		return
	}
	id := newID("ximap")
	_, err = a.db.ExecContext(r.Context(), `INSERT INTO external_imap_accounts(id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,auth_mode,oauth_provider,oauth_email,oauth_access_token_ciphertext,oauth_refresh_token_ciphertext,oauth_expiry,storage_mode,sync_read_state,enabled,last_status,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, state.UserID, state.MailboxID, name, profile.Host, profile.Port, externalIMAPTLS, username, "", externalIMAPAuthOAuth2, provider, username, accessCipher, refreshCipher, expiry, state.StorageMode, boolInt(state.SyncReadState), boolInt(state.Enabled), "idle", now, now)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save oauth account")
		return
	}
	http.Redirect(w, r, strings.TrimRight(a.config().PublicBaseURL, "/")+"/profile?tab=mailboxes&externalImapOauth=ok", http.StatusFound)
}

func (a *App) handleMailExternalAccounts(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	rows, err := a.db.QueryContext(r.Context(), `SELECT a.id,a.user_id,a.mailbox_id,a.name,a.host,a.port,a.tls_mode,a.username,a.password_ciphertext,a.auth_mode,a.oauth_provider,a.oauth_email,a.oauth_access_token_ciphertext,a.oauth_refresh_token_ciphertext,a.oauth_expiry,a.storage_mode,a.sync_read_state,a.enabled,a.last_sync_at,a.last_status,a.last_error,a.created_at,a.updated_at FROM external_imap_accounts a LEFT JOIN external_imap_account_order o ON o.user_id=a.user_id AND o.account_id=a.id WHERE a.user_id=? AND a.enabled=1 ORDER BY COALESCE(o.position, 1000000000), a.name`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load external accounts")
		return
	}
	defer rows.Close()
	items := []ExternalIMAPAccount{}
	for rows.Next() {
		item, err := scanExternalIMAPAccount(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan external accounts")
			return
		}
		items = append(items, item.ExternalIMAPAccount)
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load external accounts")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// externalIMAPFolderSnapshotTTL 决定文件夹快照多久后重新向服务端 LIST。
// 定时同步每轮都会刷新快照，所以正常情况下这里几乎不会触发现连。
const externalIMAPFolderSnapshotTTL = 30 * time.Minute

func (a *App) saveExternalIMAPFolderSnapshot(ctx context.Context, accountID string, folders []externalIMAPRemoteFolder) {
	payload, err := json.Marshal(folders)
	if err != nil {
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_folder_snapshots(account_id,payload,fetched_at) VALUES(?,?,?)
		ON CONFLICT(account_id) DO UPDATE SET payload=excluded.payload,fetched_at=excluded.fetched_at`, accountID, string(payload), now); err != nil {
		a.log.Debug("external imap folder snapshot save failed", "account", accountID, "error", err)
	}
}

func (a *App) loadExternalIMAPFolderSnapshot(ctx context.Context, accountID string) ([]externalIMAPRemoteFolder, time.Time, bool) {
	var payload, fetched string
	if err := a.db.QueryRowContext(ctx, `SELECT payload,fetched_at FROM external_imap_folder_snapshots WHERE account_id=?`, accountID).Scan(&payload, &fetched); err != nil {
		return nil, time.Time{}, false
	}
	var folders []externalIMAPRemoteFolder
	if err := json.Unmarshal([]byte(payload), &folders); err != nil {
		return nil, time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, fetched)
	if err != nil {
		return nil, time.Time{}, false
	}
	return folders, at, true
}

func (a *App) handleExternalIMAPFolders(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	// 列文件夹要新建一条 IMAP 连接并 LIST，Gmail/Outlook 这类海外服务单程就要
	// 几百毫秒到几秒；下拉菜单每展开一次都现连，用户体感就是卡。本地存储模式的
	// 账号同步时已经 LIST 过一遍，这里优先用快照，没有或过期才现连。
	folders, fetchedAt, hasSnapshot := a.loadExternalIMAPFolderSnapshot(r.Context(), account.ID)
	fresh := hasSnapshot && a.now().Sub(fetchedAt) < externalIMAPFolderSnapshotTTL
	if !fresh {
		listCtx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		client, err := a.externalIMAP.openExternalIMAPClient(listCtx, account)
		if err != nil {
			cancel()
			if hasSnapshot {
				a.log.Warn("external imap folders live list failed, serving stale snapshot", "account", account.ID, "error", err)
			} else {
				respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
				return
			}
		} else {
			live, listErr := client.ListFolders(listCtx)
			_ = client.Close()
			cancel()
			if listErr != nil {
				if hasSnapshot {
					a.log.Warn("external imap folders live list failed, serving stale snapshot", "account", account.ID, "error", listErr)
				} else {
					respondError(w, http.StatusBadRequest, "failed to list folders")
					return
				}
			} else {
				folders = live
				a.saveExternalIMAPFolderSnapshot(r.Context(), account.ID, folders)
			}
		}
	}
	// 默认只回可见文件夹；设置页要用 ?all=1 拿全集，才能把隐藏的再打开。
	showAll := strings.TrimSpace(r.URL.Query().Get("all")) == "1" || strings.EqualFold(r.URL.Query().Get("all"), "true")
	hidden, hiddenErr := a.externalIMAPHiddenFolderSet(r.Context(), account.ID)
	if hiddenErr != nil {
		// 列表只是展示：读不到就按「没有隐藏项」渲染，但要留下日志。
		a.log.Warn("external imap hidden folders read failed", "account", account.ID, "error", hiddenErr)
		hidden = map[string]bool{}
	}
	// 每个文件夹一条 COUNT 在这里会变成 N 次全表聚合；一次 GROUP BY 拿全，
	// 文件夹多的时候（Gmail 十几个）差别很明显。
	folderCounts := map[string][2]int{}
	if account.StorageMode == externalIMAPStorageLocal {
		// COUNT(DISTINCT m.id)：同一封邮件在 UIDVALIDITY 重建后可能留下两条映射
		// （同账号同远端文件夹），按映射行计数会把文件夹总数/未读翻倍。
		rows, err := a.db.QueryContext(r.Context(), `SELECT em.remote_folder,COUNT(DISTINCT m.id),COUNT(DISTINCT CASE WHEN m.is_read=0 THEN m.id END)
			FROM external_imap_messages em
			JOIN messages m ON m.id=em.local_message_id
			JOIN external_imap_folder_states fs ON fs.account_id=em.account_id AND fs.remote_folder=em.remote_folder
			WHERE em.account_id=? AND m.mailbox_id=? AND m.folder_id=fs.local_folder_id
			GROUP BY em.remote_folder`, account.ID, account.MailboxID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to count external messages")
			return
		}
		for rows.Next() {
			var name string
			var total, unread int
			if err := rows.Scan(&name, &total, &unread); err != nil {
				rows.Close()
				respondError(w, http.StatusInternalServerError, "failed to count external messages")
				return
			}
			folderCounts[name] = [2]int{total, unread}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to count external messages")
			return
		}
		rows.Close()
	}
	allMailTotal, allMailUnread := 0, 0
	if account.StorageMode == externalIMAPStorageLocal {
		var err error
		allMailTotal, allMailUnread, err = a.externalIMAPAllMailCounts(r.Context(), account)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to count external messages")
			return
		}
	}
	items := make([]ExternalIMAPFolder, 0, len(folders))
	for _, folder := range folders {
		isHidden := hidden[folder.Name]
		if isHidden && !showAll {
			continue
		}
		if account.StorageMode == externalIMAPStorageLocal {
			// 计数口径要和列表一致：只算仍在这个镜像文件夹里的邮件，已移走的
			//（删到 Trash、归档到别处）不再计入。「所有邮件」的列表按本账号映射
			// 跨文件夹取，不能用镜像文件夹里的行数，否则永远显示 0。
			if externalIMAPFolderIsAllMail(externalIMAPRemoteFolder{Name: folder.Name}) {
				folder.TotalCount, folder.UnreadCount = allMailTotal, allMailUnread
			} else if counts, ok := folderCounts[folder.Name]; ok {
				folder.TotalCount, folder.UnreadCount = counts[0], counts[1]
			} else {
				folder.TotalCount, folder.UnreadCount = 0, 0
			}
		}
		items = append(items, ExternalIMAPFolder{Name: folder.Name, DisplayName: externalIMAPFolderDisplayName(folder.Name), Hidden: isHidden, Role: folder.Role, UnreadCount: folder.UnreadCount, TotalCount: folder.TotalCount})
	}
	// 用户在「文件夹显示」里拖出来的顺序优先，没排过的保持服务端顺序排后面。
	if order := a.externalIMAPFolderOrder(r.Context(), account.ID); len(order) > 0 {
		position := make(map[string]int, len(order))
		for index, remoteFolder := range order {
			position[remoteFolder] = index
		}
		sort.SliceStable(items, func(i, j int) bool {
			left, leftOK := position[items[i].Name]
			right, rightOK := position[items[j].Name]
			if leftOK != rightOK {
				return leftOK
			}
			if leftOK && left != right {
				return left < right
			}
			return false
		})
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

// externalIMAPAllMailWhere 构造「所有邮件」视图的过滤条件。计数与列表必须使用
// 同一份 where/args，否则以后调整隐藏文件夹或 UIDVALIDITY 规则时两处会悄悄漂移。
func (a *App) externalIMAPAllMailWhere(ctx context.Context, account externalIMAPAccountRecord) (string, []any) {
	where := `m.mailbox_id=? AND m.folder_id NOT IN (SELECT id FROM folders WHERE mailbox_id=? AND lower(name) IN ('trash','spam'))`
	args := []any{account.MailboxID, account.MailboxID}
	for _, id := range a.externalIMAPExcludedFolderIDs(ctx, account.ID) {
		where += ` AND m.folder_id<>?`
		args = append(args, id)
	}
	where += ` AND EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id AND em.account_id=?)`
	args = append(args, account.ID)
	return where, args
}

// externalIMAPAllMailCounts 统计「所有邮件」视图的邮件数。该视图的列表按
// 「本账号的映射 + 排除回收站/垃圾邮件镜像」取，跨文件夹去重后邮件不一定落在
// 「所有邮件」镜像文件夹里，按 folder_id 计数会恒为 0。
func (a *App) externalIMAPAllMailCounts(ctx context.Context, account externalIMAPAccountRecord) (int, int, error) {
	where, args := a.externalIMAPAllMailWhere(ctx, account)
	var total, unread int
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT m.id),COUNT(DISTINCT CASE WHEN m.is_read=0 THEN m.id END) FROM messages m WHERE `+where, args...).Scan(&total, &unread)
	return total, unread, err
}

func (a *App) handleExternalIMAPMessages(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	folder := strings.TrimSpace(r.URL.Query().Get("folder"))
	if folder == "" {
		folder = "INBOX"
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	limit, err := mailMessagePageLimit(r)
	if err != nil {
		badRequest(w, err)
		return
	}
	if account.StorageMode == externalIMAPStorageLocal {
		// 必须按「当前所在的本地文件夹」过滤，不能只看映射里的 remote_folder：
		// 删除只是把本地邮件移进 Trash，映射仍指向 INBOX，只按映射过滤会让删掉的
		// 邮件继续留在列表里，用户以为没删掉、反复点删除。
		access := &mailboxReadAccess{Mailbox: &Mailbox{ID: account.MailboxID, UserID: account.UserID}, Owner: true}
		// 「所有邮件」跨文件夹去重后，一封邮件只有一份本地副本，不能按 folder_id
		// 过滤；但它也不该显示已经删进 Trash/Spam 的邮件。
		if externalIMAPFolderIsAllMail(externalIMAPRemoteFolder{Name: folder}) {
			// 外部账号的回收站/垃圾邮件本地名是「外部 · Gmail · 已删除邮件」「… · 垃圾邮件」，
			// 只按系统文件夹名 Trash/Spam 排除会让删进镜像文件夹的信继续出现在
			// 「所有邮件」里（Gmail 自己的所有邮件不含这些）。按本账号的文件夹映射排除。
			where, args := a.externalIMAPAllMailWhere(r.Context(), account)
			a.respondMailMessageListInternal(w, r, access, where, args, true, account.ID)
			return
		}
		localFolderID := a.externalIMAPLocalFolderID(r.Context(), account.ID, folder)
		if localFolderID == "" {
			respondJSON(w, http.StatusOK, map[string]any{"items": []MailMessage{}, "nextCursor": "", "totalCount": 0})
			return
		}
		a.respondMailMessageListInternal(w, r, access,
			`m.mailbox_id=? AND m.folder_id=? AND EXISTS (SELECT 1 FROM external_imap_messages em WHERE em.local_message_id=m.id AND em.account_id=?)`,
			[]any{account.MailboxID, localFolderID, account.ID}, true, account.ID)
		return
	}
	client, err := a.externalIMAP.openExternalIMAPClient(r.Context(), account)
	if err != nil {
		respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
		return
	}
	defer client.Close()
	filter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("filter")))
	remote, next, totalCount, err := client.FetchSummaries(r.Context(), folder, query, cursor, limit, filter)
	if err != nil {
		respondError(w, http.StatusBadRequest, "failed to load remote messages")
		return
	}
	items := make([]MailMessage, 0, len(remote))
	for _, msg := range remote {
		items = append(items, externalRemoteMessageToMailMessage(account, msg, false))
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": next, "totalCount": totalCount})
}

func (a *App) handleExternalIMAPMessage(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	if account.StorageMode == externalIMAPStorageLocal {
		messageID := chi.URLParam(r, "remoteId")
		var mappedID string
		if err := a.db.QueryRowContext(r.Context(), `SELECT em.local_message_id FROM external_imap_messages em JOIN messages m ON m.id=em.local_message_id
			WHERE em.account_id=? AND em.local_message_id=? AND m.mailbox_id=? LIMIT 1`, account.ID, messageID, account.MailboxID).Scan(&mappedID); err != nil {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		msg, err := a.messageByID(r.Context(), mappedID, true)
		if err != nil {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		msg.ExternalAccountID = account.ID
		if len(msg.Attachments) == 0 {
			var rawPath string
			if err := a.db.QueryRowContext(r.Context(), `SELECT raw_path FROM messages WHERE id=? AND mailbox_id=?`, mappedID, account.MailboxID).Scan(&rawPath); err == nil {
				if ok, pathErr := a.pathIsUnderMaildirRoot(rawPath); pathErr == nil && ok {
					if info, err := os.Stat(rawPath); err == nil {
						msg.Attachments = []Attachment{{ID: "raw", MessageID: msg.ID, Filename: safeExternalEMLFilename(msg.Subject), ContentType: "message/rfc822", SizeBytes: info.Size(), CreatedAt: a.now().UTC()}}
						msg.HasAttachments = true
					}
				}
			}
		}
		respondJSON(w, http.StatusOK, msg)
		return
	}
	folder, uid, ok := decodeExternalRemoteID(w, chi.URLParam(r, "remoteId"))
	if !ok {
		return
	}
	client, err := a.externalIMAP.openExternalIMAPClient(r.Context(), account)
	if err != nil {
		respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
		return
	}
	defer client.Close()
	raw, remote, err := client.FetchRaw(r.Context(), folder, uid)
	if err != nil {
		if errors.Is(err, errExternalIMAPMessageTooLarge) {
			respondError(w, http.StatusRequestEntityTooLarge, "邮件超过单封大小上限，无法在网页打开")
			return
		}
		respondError(w, http.StatusBadRequest, "failed to load remote message")
		return
	}
	stored, attachments, err := a.parseMaildirMessage(raw, account.Username)
	msg := externalRemoteMessageToMailMessage(account, remote, true)
	if err == nil {
		msg.BodyText = stored.BodyText
		msg.BodyHTML = stored.BodyHTML
		msg.Snippet = stored.Snippet
		if len(attachments) > 0 {
			msg.HasAttachments = true
		}
	}
	if parts, err := client.FetchAttachments(r.Context(), folder, uid); err == nil {
		for i := range parts {
			parts[i].MessageID = msg.ID
		}
		msg.Attachments = parts
		msg.HasAttachments = len(parts) > 0
	}
	if len(msg.Attachments) == 0 {
		msg.Attachments = []Attachment{{ID: "raw", MessageID: msg.ID, Filename: safeExternalEMLFilename(msg.Subject), ContentType: "message/rfc822", SizeBytes: int64(len(raw)), CreatedAt: a.now().UTC()}}
	}
	respondJSON(w, http.StatusOK, msg)
}

func (a *App) handleExternalIMAPAttachment(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	partID := chi.URLParam(r, "partId")
	inline := r.URL.Query().Get("inline") == "1"
	if account.StorageMode == externalIMAPStorageLocal {
		messageID := chi.URLParam(r, "remoteId")
		var exists int
		if err := a.db.QueryRowContext(r.Context(), `SELECT 1 FROM external_imap_messages em JOIN messages m ON m.id=em.local_message_id
			WHERE em.account_id=? AND em.local_message_id=? AND m.mailbox_id=? LIMIT 1`, account.ID, messageID, account.MailboxID).Scan(&exists); err != nil {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		if partID != "raw" {
			var filename, contentType, path string
			if err := a.db.QueryRowContext(r.Context(), `SELECT att.filename,att.content_type,att.storage_path
				FROM attachments att JOIN external_imap_messages em ON em.local_message_id=att.message_id
				WHERE att.id=? AND em.account_id=? AND em.local_message_id=?`, partID, account.ID, messageID).Scan(&filename, &contentType, &path); err != nil {
				respondError(w, http.StatusNotFound, "attachment not found")
				return
			}
			// 数据库里的路径必须先证明落在附件目录里再打开：写脏一行就是任意
			// 文件读取。常规附件接口一直有这道检查，外部导入件这边漏了。
			// 经 os.Root 打开：校验与打开之间被换成根外符号链接也无法逃逸（r10 BUG-002）。
			f, err := openAttachmentUnderRoot(filepath.Join(a.config().DataDir, "attachments"), path)
			if err != nil {
				respondError(w, http.StatusNotFound, "attachment file missing")
				return
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				respondError(w, http.StatusNotFound, "attachment file missing")
				return
			}
			w.Header().Set("Content-Type", safeAttachmentContentType(contentType))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			if inline {
				mediaType, ok := inlineImageFileType(f, contentType)
				if !ok {
					respondError(w, http.StatusNotFound, "attachment not found")
					return
				}
				writeInlineImageHeaders(w, mediaType, filename)
				http.ServeContent(w, r, filename, info.ModTime(), f)
				return
			}
			w.Header().Set("Content-Type", downloadAttachmentContentType(contentType))
			w.Header().Set("Content-Security-Policy", attachmentDownloadCSP)
			w.Header().Set("Content-Disposition", attachmentDisposition(filename))
			w.Header().Set("Cache-Control", "private, no-store")
			// ServeContent 支持 Range：大附件能续传、音视频能拖动，也不会
			// 像 os.ReadFile 那样把整份文件读进内存。
			http.ServeContent(w, r, filename, info.ModTime(), f)
			return
		}
		var rawPath, subject string
		if err := a.db.QueryRowContext(r.Context(), `SELECT m.raw_path,m.subject FROM messages m
			JOIN external_imap_messages em ON em.local_message_id=m.id
			WHERE m.id=? AND m.mailbox_id=? AND em.account_id=?`, messageID, account.MailboxID, account.ID).Scan(&rawPath, &subject); err != nil {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		// 原文同样经 os.Root（Maildir 根）打开，消除校验与打开之间的符号链接 TOCTOU（r10 BUG-002）。
		f, err := openAttachmentUnderRoot(strings.TrimSpace(a.config().MaildirRoot), rawPath)
		if err != nil {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		w.Header().Set("Content-Type", "message/rfc822")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", attachmentDisposition(safeExternalEMLFilename(subject)))
		w.Header().Set("Cache-Control", "private, no-store")
		http.ServeContent(w, r, safeExternalEMLFilename(subject), info.ModTime(), f)
		return
	}
	folder, uid, ok := decodeExternalRemoteID(w, chi.URLParam(r, "remoteId"))
	if !ok {
		return
	}
	client, err := a.externalIMAP.openExternalIMAPClient(r.Context(), account)
	if err != nil {
		respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
		return
	}
	defer client.Close()
	if partID != "raw" {
		data, att, err := client.FetchPart(r.Context(), folder, uid, partID)
		if err != nil {
			if errors.Is(err, errExternalIMAPMessageTooLarge) {
				respondError(w, http.StatusRequestEntityTooLarge, "附件超过单个大小上限")
				return
			}
			respondError(w, http.StatusNotFound, "attachment not found")
			return
		}
		if inline {
			// 远端直连以前忽略 ?inline=1，cid 内嵌图即使有映射也会被判成下载。
			// 与本地路径同一口径：声明类型在白名单、且字节魔数匹配才内联。
			mediaType, ok := inlineImageDataType(data, att.ContentType)
			if !ok {
				respondError(w, http.StatusNotFound, "attachment not found")
				return
			}
			writeInlineImageHeaders(w, mediaType, att.Filename)
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
			return
		}
		writeAttachmentHeaders(w, att.ContentType, att.Filename, int64(len(data)))
		_, _ = w.Write(data)
		return
	}
	raw, remote, err := client.FetchRaw(r.Context(), folder, uid)
	if err != nil {
		if errors.Is(err, errExternalIMAPMessageTooLarge) {
			respondError(w, http.StatusRequestEntityTooLarge, "邮件超过单封大小上限")
			return
		}
		respondError(w, http.StatusBadRequest, "failed to load remote message")
		return
	}
	writeAttachmentHeaders(w, "message/rfc822", safeExternalEMLFilename(remote.Subject), int64(len(raw)))
	_, _ = w.Write(raw)
}

func (a *App) handleExternalIMAPMarkRead(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	if account.StorageMode != externalIMAPStorageLocal && !account.SyncReadState {
		badRequest(w, errors.New("read state sync is disabled"))
		return
	}
	var req struct {
		Read *bool `json:"read"`
	}
	if err := decodeJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
		badRequest(w, err)
		return
	}
	read := true
	if req.Read != nil {
		read = *req.Read
	}
	if account.StorageMode == externalIMAPStorageLocal {
		messageID := chi.URLParam(r, "remoteId")
		var folder string
		var uid uint32
		// 只取当前 UID 空间里的映射：UIDVALIDITY 变更后残留的旧行 UID 可能
		// 已经在远端指向另一封信，SetRead 会写错人。
		if err := a.db.QueryRowContext(r.Context(), `SELECT em.remote_folder,em.uid FROM external_imap_messages em
			JOIN messages m ON m.id=em.local_message_id
			LEFT JOIN external_imap_folder_states fs ON fs.account_id=em.account_id AND fs.remote_folder=em.remote_folder
			WHERE em.account_id=? AND em.local_message_id=? AND m.mailbox_id=?
			  AND (fs.uid_validity IS NULL OR fs.uid_validity=0 OR fs.uid_validity=em.uid_validity)
			ORDER BY em.uid_validity DESC LIMIT 1`, account.ID, messageID, account.MailboxID).Scan(&folder, &uid); err != nil {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		msg, err := a.loadMessageForRequest(r, messageID, false)
		if err != nil || msg.MailboxID != account.MailboxID {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		if err := a.updateMessageMaildirFlags(r.Context(), msg.ID, &read, nil); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update message")
			return
		}
		modSeq, err := a.updateMessageModSeq(r.Context(), msg.ID, msg.FolderID)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update message")
			return
		}
		if _, err := a.db.ExecContext(r.Context(), `UPDATE messages SET is_read=?, imap_modseq=CASE WHEN ? > 0 THEN ? ELSE imap_modseq END,updated_at=? WHERE id=?`, boolInt(read), modSeq, modSeq, a.now().UTC().Format(time.RFC3339Nano), msg.ID); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update message")
			return
		}
		remoteSynced := false
		if account.SyncReadState {
			client, err := a.externalIMAP.openExternalIMAPClient(r.Context(), account)
			if err == nil {
				if err = client.SetRead(r.Context(), folder, uid, read); err == nil {
					remoteSynced = true
					a.markExternalIMAPMappingsRead(r.Context(), account.ID, folder, []uint32{uid}, read)
				}
				_ = client.Close()
			}
			if err != nil {
				a.log.Warn("failed to sync external imap read state", "account", account.ID, "error", err)
			}
		}
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "read": read, "remoteSynced": remoteSynced})
		return
	}
	folder, uid, ok := decodeExternalRemoteID(w, chi.URLParam(r, "remoteId"))
	if !ok {
		return
	}
	client, err := a.externalIMAP.openExternalIMAPClient(r.Context(), account)
	if err != nil {
		respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
		return
	}
	defer client.Close()
	if err := client.SetRead(r.Context(), folder, uid, read); err != nil {
		respondError(w, http.StatusBadRequest, "failed to update remote message")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "read": read})
}

// handleExternalIMAPStar 是远端直连视图里的星标入口：远端模式没有本地导入行，
// 只能直接对远端 UID 写 \Flagged。本地模式也有这条路由（remoteId 传本地邮件
// ID），走与 /mail/messages/{id}/star 相同的本地写入 + 回写。
func (a *App) handleExternalIMAPStar(w http.ResponseWriter, r *http.Request) {
	account, ok := a.externalIMAPAccountForMailRequest(w, r)
	if !ok {
		return
	}
	var req struct {
		Starred *bool `json:"starred"`
	}
	if err := decodeJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
		badRequest(w, err)
		return
	}
	starred := true
	if req.Starred != nil {
		starred = *req.Starred
	}
	if account.StorageMode == externalIMAPStorageLocal {
		msg, err := a.loadMessageForRequest(r, chi.URLParam(r, "remoteId"), false)
		if err != nil || msg.MailboxID != account.MailboxID {
			respondError(w, http.StatusNotFound, "message not found")
			return
		}
		if err := a.applyMessageStar(r.Context(), msg, starred); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to update message")
			return
		}
		a.externalIMAPSyncStarStateOnServer(r.Context(), []string{msg.ID}, starred)
		respondJSON(w, http.StatusOK, map[string]any{"ok": true, "starred": starred})
		return
	}
	folder, uid, ok := decodeExternalRemoteID(w, chi.URLParam(r, "remoteId"))
	if !ok {
		return
	}
	client, err := a.externalIMAP.openExternalIMAPClient(r.Context(), account)
	if err != nil {
		respondError(w, http.StatusBadRequest, externalIMAPGenericConnectError)
		return
	}
	defer client.Close()
	if err := setExternalIMAPStarState(r.Context(), client, folder, []uint32{uid}, starred); err != nil {
		respondError(w, http.StatusBadRequest, "failed to update remote message")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "starred": starred})
}

func (a *App) normalizeExternalIMAPPayload(ctx context.Context, req externalIMAPPayload) (externalIMAPPayload, error) {
	req.Name = strings.Join(strings.Fields(req.Name), " ")
	if req.Name == "" {
		req.Name = req.Username
	}
	if req.Name == "" {
		req.Name = req.Host
	}
	if len([]rune(req.Name)) > 80 {
		return req, errors.New("name is too long")
	}
	req.Host = strings.ToLower(strings.TrimSpace(req.Host))
	if req.Host == "" {
		return req, errors.New("host is required")
	}
	if err := a.validateExternalIMAPHost(ctx, req.Host); err != nil {
		return req, err
	}
	req.TLSMode = strings.ToLower(strings.TrimSpace(req.TLSMode))
	if req.TLSMode == "" {
		req.TLSMode = externalIMAPTLS
	}
	if req.TLSMode != externalIMAPTLS && req.TLSMode != externalIMAPStartTLS && req.TLSMode != externalIMAPPlain {
		return req, errors.New("invalid TLS mode")
	}
	// 明文 IMAP 等于把邮箱口令和整箱邮件交给同一网段：只允许回环地址
	// （测试用），自建服务器请用 TLS 或 STARTTLS，确需放开时显式设
	// BLUE_MAIL_EXTERNAL_IMAP_ALLOW_INSECURE=true。
	if req.TLSMode == externalIMAPPlain && !a.plaintextIMAPAllowed(req.Host) {
		return req, errors.New("plaintext IMAP is only allowed for loopback hosts; use TLS or STARTTLS")
	}
	if req.Port <= 0 {
		if req.TLSMode == externalIMAPTLS {
			req.Port = 993
		} else {
			req.Port = 143
		}
	}
	if req.Port <= 0 || req.Port > 65535 {
		return req, errors.New("invalid port")
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" {
		return req, errors.New("username is required")
	}
	req.StorageMode = strings.ToLower(strings.TrimSpace(req.StorageMode))
	if req.StorageMode == "" {
		req.StorageMode = externalIMAPStorageLocal
	}
	if req.StorageMode != externalIMAPStorageLocal && req.StorageMode != externalIMAPStorageRemote {
		return req, errors.New("invalid storage mode")
	}
	if req.SyncReadState == nil {
		v := true
		req.SyncReadState = &v
	}
	if req.Enabled == nil {
		v := true
		req.Enabled = &v
	}
	return req, nil
}

func (a *App) validateExternalIMAPHost(ctx context.Context, host string) error {
	if a.config().ExternalIMAPAllowPrivateHosts {
		return nil
	}
	if strings.EqualFold(host, "localhost") {
		return errors.New("localhost is not allowed")
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		if ip := net.ParseIP(host); ip != nil {
			ips = []net.IP{ip}
		} else {
			return fmt.Errorf("failed to resolve host: %w", err)
		}
	}
	for _, ip := range ips {
		if !isPublicUnicastIP(ip) {
			return errors.New("private or local IMAP hosts are not allowed")
		}
	}
	return nil
}

// externalIMAPDialer returns a dialer that re-checks the destination after DNS
// resolution.
//
// validateExternalIMAPHost resolves the hostname itself, so on its own it leaves
// a DNS rebinding window: a hostile resolver can answer with a public address
// for the check and a private one for the connection that follows. Dialer.Control
// runs once per connection attempt with the address actually being dialed, which
// is the only point where the check cannot be raced.
func (a *App) externalIMAPDialer() *net.Dialer {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	if a.config().ExternalIMAPAllowPrivateHosts {
		return dialer
	}
	dialer.Control = func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if !isPublicUnicastIP(net.ParseIP(host)) {
			return errors.New("private or local IMAP hosts are not allowed")
		}
		return nil
	}
	return dialer
}

func (a *App) encryptExternalIMAPPassword(password string) (string, error) {
	key, err := a.externalIMAPKey()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := append(nonce, gcm.Seal(nil, nonce, []byte(password), nil)...)
	return base64.StdEncoding.EncodeToString(out), nil
}

func (a *App) decryptExternalIMAPPassword(ciphertext string) (string, error) {
	key, err := a.externalIMAPKey()
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(ciphertext)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("invalid encrypted password")
	}
	nonce, data := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, data, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func (a *App) externalIMAPKey() ([]byte, error) {
	secret := strings.TrimSpace(a.config().ExternalIMAPSecretKey)
	if secret == "" {
		return nil, errors.New("BLUE_MAIL_EXTERNAL_IMAP_SECRET_KEY is required")
	}
	sum := sha256.Sum256([]byte(secret))
	return sum[:], nil
}

type externalIMAPOAuthProvider struct {
	Name string
	Host string
	Port int
}

func (a *App) externalIMAPOAuthConfig(provider string) (*oauth2.Config, externalIMAPOAuthProvider, error) {
	callback := strings.TrimRight(a.config().PublicBaseURL, "/") + "/api/external-imap-oauth/" + provider + "/callback"
	switch provider {
	case externalIMAPOAuthGmail:
		if a.config().ExternalIMAPGmailClientID == "" || a.config().ExternalIMAPGmailClientSecret == "" {
			return nil, externalIMAPOAuthProvider{}, errors.New("gmail oauth is not configured")
		}
		return &oauth2.Config{
			ClientID:     a.config().ExternalIMAPGmailClientID,
			ClientSecret: a.config().ExternalIMAPGmailClientSecret,
			RedirectURL:  callback,
			Scopes:       []string{"openid", "email", "profile", "https://mail.google.com/"},
			Endpoint: oauth2.Endpoint{
				AuthURL:  "https://accounts.google.com/o/oauth2/v2/auth",
				TokenURL: "https://oauth2.googleapis.com/token",
			},
		}, externalIMAPOAuthProvider{Name: "Gmail", Host: "imap.gmail.com", Port: 993}, nil
	case externalIMAPOAuthOutlook:
		if a.config().ExternalIMAPOutlookClientID == "" || a.config().ExternalIMAPOutlookClientSecret == "" {
			return nil, externalIMAPOAuthProvider{}, errors.New("outlook oauth is not configured")
		}
		return &oauth2.Config{
			ClientID:     a.config().ExternalIMAPOutlookClientID,
			ClientSecret: a.config().ExternalIMAPOutlookClientSecret,
			RedirectURL:  callback,
			Scopes:       []string{"openid", "email", "profile", "offline_access", "https://outlook.office.com/IMAP.AccessAsUser.All"},
			Endpoint: oauth2.Endpoint{
				AuthURL:  "https://login.microsoftonline.com/common/oauth2/v2.0/authorize",
				TokenURL: "https://login.microsoftonline.com/common/oauth2/v2.0/token",
			},
		}, externalIMAPOAuthProvider{Name: "Outlook", Host: "outlook.office365.com", Port: 993}, nil
	default:
		return nil, externalIMAPOAuthProvider{}, errors.New("unsupported oauth provider")
	}
}

func externalIMAPOAuthEmail(provider string, token *oauth2.Token) (string, error) {
	if token == nil {
		return "", errors.New("oauth token is missing")
	}
	idToken, _ := token.Extra("id_token").(string)
	claims, err := externalIMAPOIDCClaims(idToken)
	if err != nil {
		return "", err
	}
	fields := []string{"email"}
	if provider == externalIMAPOAuthOutlook {
		fields = []string{"email", "preferred_username", "upn"}
	}
	for _, field := range fields {
		value, _ := claims[field].(string)
		email := normalizeEmail(value)
		if email != "" && strings.Contains(email, "@") {
			return email, nil
		}
	}
	return "", errors.New("oauth provider did not return an email address")
}

func externalIMAPOIDCClaims(idToken string) (map[string]any, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return nil, errors.New("oauth provider did not return an id token")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid oauth id token")
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, errors.New("invalid oauth id token")
	}
	return claims, nil
}

func (a *App) encryptExternalIMAPOAuthState(state externalIMAPOAuthState) (string, error) {
	raw, err := json.Marshal(state)
	if err != nil {
		return "", err
	}
	ciphertext, err := a.encryptExternalIMAPPassword(string(raw))
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString([]byte(ciphertext)), nil
}

func (a *App) decryptExternalIMAPOAuthState(value string) (externalIMAPOAuthState, error) {
	var state externalIMAPOAuthState
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(value))
	if err != nil {
		return state, err
	}
	plain, err := a.decryptExternalIMAPPassword(string(raw))
	if err != nil {
		return state, err
	}
	err = json.Unmarshal([]byte(plain), &state)
	return state, err
}

func (a *App) externalIMAPAccountForUser(ctx context.Context, userID, id string) (externalIMAPAccountRecord, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,auth_mode,oauth_provider,oauth_email,oauth_access_token_ciphertext,oauth_refresh_token_ciphertext,oauth_expiry,storage_mode,sync_read_state,enabled,last_sync_at,last_status,last_error,created_at,updated_at FROM external_imap_accounts WHERE id=? AND user_id=?`, id, userID)
	return scanExternalIMAPAccount(row)
}

func (a *App) externalIMAPAccountForMailRequest(w http.ResponseWriter, r *http.Request) (externalIMAPAccountRecord, bool) {
	user := currentUser(r)
	account, err := a.externalIMAPAccountForUser(r.Context(), user.ID, chi.URLParam(r, "id"))
	if err != nil || !account.Enabled {
		respondError(w, http.StatusNotFound, "external account not found")
		return externalIMAPAccountRecord{}, false
	}
	// 外部镜像的正文/附件同样是邮箱内容。邮箱或域名被停用后，本地邮件读取
	// 已经要求两者 active；这里也必须一致，否则管理员停用邮箱后，用户仍能
	// 通过外部账号视图继续读取已导入的正文与附件。
	if _, err := a.mailboxForCurrentUserWithID(r, account.MailboxID); err != nil {
		respondError(w, http.StatusNotFound, "external account not found")
		return externalIMAPAccountRecord{}, false
	}
	return account, true
}

type externalIMAPScanner interface {
	Scan(dest ...any) error
}

func scanExternalIMAPAccount(row externalIMAPScanner) (externalIMAPAccountRecord, error) {
	var item externalIMAPAccountRecord
	var syncRead, enabled int
	var lastSync, oauthExpiry sql.NullString
	var created, updated string
	err := row.Scan(&item.ID, &item.UserID, &item.MailboxID, &item.Name, &item.Host, &item.Port, &item.TLSMode, &item.Username, &item.PasswordCiphertext, &item.AuthMode, &item.OAuthProvider, &item.OAuthEmail, &item.OAuthAccessTokenCiphertext, &item.OAuthRefreshTokenCiphertext, &oauthExpiry, &item.StorageMode, &syncRead, &enabled, &lastSync, &item.LastStatus, &item.LastError, &created, &updated)
	if err != nil {
		return item, err
	}
	if item.AuthMode == "" {
		item.AuthMode = externalIMAPAuthPassword
	}
	item.OAuthConfigured = item.AuthMode == externalIMAPAuthOAuth2 && item.OAuthAccessTokenCiphertext != ""
	item.SyncReadState = syncRead != 0
	item.Enabled = enabled != 0
	if lastSync.Valid && strings.TrimSpace(lastSync.String) != "" {
		t := parseTime(lastSync.String)
		item.LastSyncAt = &t
	}
	item.CreatedAt = parseTime(created)
	item.UpdatedAt = parseTime(updated)
	return item, nil
}

func (a *App) updateExternalIMAPStatus(ctx context.Context, accountID, status, errText string) {
	if status == "error" && externalIMAPOAuthErrorNeedsReauth(errors.New(errText)) {
		status = "reauth"
		errText = externalIMAPReauthMessage
	}
	_, _ = a.db.ExecContext(ctx, `UPDATE external_imap_accounts SET last_status=?,last_error=?,updated_at=? WHERE id=?`, status, trimExternalIMAPError(errText), a.now().UTC().Format(time.RFC3339Nano), accountID)
}

// externalIMAPReauthMessage is what the account card shows when the stored
// OAuth grant can no longer be refreshed. It has to name the fix; the raw
// provider error ("oauth2: cannot fetch token ... invalid_grant") is useless
// to the person reading the card and the generic UI fallback turns it into
// "操作未完成，请稍后重试", which invites retrying a permanently dead grant.
const externalIMAPReauthMessage = "OAuth 授权已失效，请重新授权"

// externalIMAPReauthError wraps a token refresh failure that only a new
// authorization can fix. Sync classifies it to stop the 5-minute retry loop.
type externalIMAPReauthError struct{ err error }

func (e *externalIMAPReauthError) Error() string { return e.err.Error() }
func (e *externalIMAPReauthError) Unwrap() error { return e.err }

func externalIMAPOAuthErrorNeedsReauth(err error) bool {
	if err == nil {
		return false
	}
	var reauth *externalIMAPReauthError
	if errors.As(err, &reauth) {
		return true
	}
	msg := strings.ToLower(err.Error())
	// Google returns invalid_grant for expired/revoked grants; Microsoft uses
	// invalid_grant as well. invalid_client means our OAuth app is broken, which
	// a user cannot fix by reauthorizing, so it deliberately stays out.
	return strings.Contains(msg, "invalid_grant") || strings.Contains(msg, "token has been expired or revoked")
}

// applyExternalIMAPOAuthTokens stores a fresh grant in place. It deliberately
// leaves username, mailbox binding, folder states and imported messages alone:
// reauthorization is a credential refresh, not a reconnect.
func (a *App) applyExternalIMAPOAuthTokens(ctx context.Context, userID, accountID, accessCipher, refreshCipher, expiry string) error {
	res, err := a.db.ExecContext(ctx, `UPDATE external_imap_accounts SET oauth_access_token_ciphertext=?,oauth_refresh_token_ciphertext=?,oauth_expiry=?,last_status=?,last_error='',updated_at=? WHERE id=? AND user_id=? AND auth_mode=?`,
		accessCipher, refreshCipher, expiry, "ok", a.now().UTC().Format(time.RFC3339Nano), accountID, userID, externalIMAPAuthOAuth2)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("oauth account not found")
	}
	return nil
}

// externalIMAPOAuthDuplicateAccountID reports an existing OAuth account for the
// same user, provider and mailbox address. Two rows would sync the same remote
// mailbox into two mirror folder sets and import every message twice.
func (a *App) externalIMAPOAuthDuplicateAccountID(ctx context.Context, userID, provider, email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return "", nil
	}
	var id string
	err := a.db.QueryRowContext(ctx, `SELECT id FROM external_imap_accounts WHERE user_id=? AND auth_mode=? AND oauth_provider=? AND (lower(oauth_email)=? OR lower(username)=?) LIMIT 1`,
		userID, externalIMAPAuthOAuth2, provider, email, email).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return id, nil
}

func (a *App) migrateExternalIMAP(ctx context.Context) error {
	columns := []struct {
		table string
		name  string
		sql   string
	}{
		{"external_imap_sync_runs", "folder", `ALTER TABLE external_imap_sync_runs ADD COLUMN folder TEXT NOT NULL DEFAULT ''`},
		{"external_imap_accounts", "auth_mode", `ALTER TABLE external_imap_accounts ADD COLUMN auth_mode TEXT NOT NULL DEFAULT 'password'`},
		{"external_imap_accounts", "oauth_provider", `ALTER TABLE external_imap_accounts ADD COLUMN oauth_provider TEXT NOT NULL DEFAULT ''`},
		{"external_imap_accounts", "oauth_email", `ALTER TABLE external_imap_accounts ADD COLUMN oauth_email TEXT NOT NULL DEFAULT ''`},
		{"external_imap_accounts", "oauth_access_token_ciphertext", `ALTER TABLE external_imap_accounts ADD COLUMN oauth_access_token_ciphertext TEXT NOT NULL DEFAULT ''`},
		{"external_imap_accounts", "oauth_refresh_token_ciphertext", `ALTER TABLE external_imap_accounts ADD COLUMN oauth_refresh_token_ciphertext TEXT NOT NULL DEFAULT ''`},
		{"external_imap_accounts", "oauth_expiry", `ALTER TABLE external_imap_accounts ADD COLUMN oauth_expiry TEXT`},
		{"external_imap_folder_states", "rescan_uid_validity", `ALTER TABLE external_imap_folder_states ADD COLUMN rescan_uid_validity INTEGER NOT NULL DEFAULT 0`},
		{"external_imap_messages", "is_starred", `ALTER TABLE external_imap_messages ADD COLUMN is_starred INTEGER NOT NULL DEFAULT 0`},
	}
	for _, column := range columns {
		if err := a.ensureTableColumn(ctx, column.table, column.name, column.sql); err != nil {
			return err
		}
	}
	// 老库升级：隐藏文件夹表后加，建表语句两种驱动都吃 TEXT。
	if _, err := a.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS external_imap_hidden_folders (
		account_id TEXT NOT NULL,
		remote_folder TEXT NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY(account_id, remote_folder)
	)`); err != nil {
		return err
	}
	// 用户在本地删掉的外部邮件，记 UID 墓碑：同步游标被重置（自愈）时也不能
	// 把这些信再拉回来。否则「删 50 封 → 下一轮同步全回来」。
	if _, err := a.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS external_imap_deleted_messages (
		account_id TEXT NOT NULL,
		remote_folder TEXT NOT NULL,
		uid_validity INTEGER NOT NULL DEFAULT 0,
		uid INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		PRIMARY KEY(account_id, remote_folder, uid_validity, uid)
	)`); err != nil {
		return err
	}
	// 用户手动拖出来的文件夹顺序，未记录的排在后面。
	if _, err := a.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS external_imap_folder_order (
		account_id TEXT NOT NULL,
		remote_folder TEXT NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		PRIMARY KEY(account_id, remote_folder)
	)`); err != nil {
		return err
	}
	// 外部邮箱账户在侧栏中的顺序；按 user 维度保存，跨邮箱共享。
	if _, err := a.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS external_imap_account_order (
		user_id TEXT NOT NULL,
		account_id TEXT NOT NULL,
		position INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		PRIMARY KEY(user_id, account_id)
	)`); err != nil {
		return err
	}
	// 单封邮件导入失败（取信超时、解析失败、临时写库失败）时记下 UID，
	// 按退避重试。没有这张表时 last_uid 会直接越过失败的那封，邮件永久
	// 留在远端、本地列表永远缺这一封。
	if _, err := a.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS external_imap_pending_fetches (
		account_id TEXT NOT NULL,
		remote_folder TEXT NOT NULL,
		uid_validity INTEGER NOT NULL DEFAULT 0,
		uid INTEGER NOT NULL DEFAULT 0,
		attempts INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		next_attempt_at TEXT NOT NULL,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		PRIMARY KEY(account_id, remote_folder, uid_validity, uid)
	)`); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_external_imap_pending_due
		ON external_imap_pending_fetches(account_id, remote_folder, next_attempt_at)`); err != nil {
		return err
	}
	return nil
}

// externalIMAPHiddenFolderSet 返回某账号被隐藏的远端文件夹集合。
// hiddenExternalLocalFolderIDs 找出被隐藏的远端文件夹对应的本地文件夹 id，
// 本地存储模式下这些文件夹也不该出现在侧栏。
func (a *App) hiddenExternalLocalFolderIDs(ctx context.Context, mailboxID string) map[string]bool {
	out := map[string]bool{}
	rows, err := a.db.QueryContext(ctx, `SELECT s.local_folder_id
		FROM external_imap_hidden_folders h
		JOIN external_imap_accounts acc ON acc.id=h.account_id
		JOIN external_imap_folder_states s ON s.account_id=h.account_id AND s.remote_folder=h.remote_folder
		WHERE acc.mailbox_id=? AND s.local_folder_id<>''`, mailboxID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" {
			out[id] = true
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("hidden external folders read incompletely", "mailbox", mailboxID, "error", err)
	}
	return out
}

func (a *App) externalIMAPHiddenFolderSet(ctx context.Context, accountID string) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := a.db.QueryContext(ctx, `SELECT remote_folder FROM external_imap_hidden_folders WHERE account_id=?`, accountID)
	if err != nil {
		// 读不到隐藏列表必须让调用方知道：当成「没有隐藏项」会把用户藏起来的
		// 文件夹重新同步进来并占用配额。
		return out, fmt.Errorf("read hidden folders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return out, fmt.Errorf("scan hidden folder: %w", err)
		}
		out[name] = true
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("read hidden folders: %w", err)
	}
	return out, nil
}

func (a *App) replaceExternalIMAPHiddenFolders(ctx context.Context, accountID string, folders []string) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_hidden_folders WHERE account_id=?`, accountID); err != nil {
		return err
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	seen := map[string]bool{}
	for _, name := range folders {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO external_imap_hidden_folders(account_id,remote_folder,created_at) VALUES(?,?,?)`, accountID, name, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// externalIMAPLocalFolderID 取某远端文件夹对应的本地镜像文件夹 id。
func (a *App) externalIMAPLocalFolderID(ctx context.Context, accountID, remoteFolder string) string {
	var folderID string
	if err := a.db.QueryRowContext(ctx, `SELECT local_folder_id FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, accountID, remoteFolder).Scan(&folderID); err != nil {
		return ""
	}
	return folderID
}

// externalIMAPFolderIsMirror 判断 folderName 是否是该账号镜像出来的本地文件夹。
// 外部导入件只能在这些文件夹之间移动：移到普通文件夹后外部视图按 folder_id
// 过滤会看不到它，而映射还在、同步也不会重新导入，等于静默丢信。
func (a *App) externalIMAPFolderIsMirror(ctx context.Context, mailboxID, accountID, folderName string) bool {
	folderName = strings.TrimSpace(folderName)
	if folderName == "" || strings.TrimSpace(accountID) == "" {
		return false
	}
	var count int
	err := a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM folders f
		JOIN external_imap_folder_states fs ON fs.local_folder_id=f.id
		WHERE f.mailbox_id=? AND fs.account_id=? AND lower(f.name)=lower(?)`, mailboxID, accountID, folderName).Scan(&count)
	return err == nil && count > 0
}

// externalIMAPMoveTargetForMessage 给内部流程（收信规则、白名单/黑名单）算一个
// 可用的目标文件夹名。外部导入件只能落在同一账号的镜像文件夹里：外部列表按
// folder_id 过滤，搬进普通本地文件夹后邮件会从外部视图消失，而映射还在、同步
// 也不会重新导入（与 handleMove 的 .179 校验同一口径）。
// 返回 ok=false 表示这封邮件不该被搬动，调用方保持原位。
func (a *App) externalIMAPMoveTargetForMessage(ctx context.Context, mailboxID, messageID, desired string) (string, bool) {
	mappings, err := a.externalIMAPMappingsForMessage(ctx, messageID)
	if err != nil {
		return "", false
	}
	if len(mappings) == 0 {
		return desired, true
	}
	accountID := strings.TrimSpace(mappings[0].AccountID)
	if accountID == "" {
		return desired, true
	}
	if a.externalIMAPFolderIsMirror(ctx, mailboxID, accountID, desired) {
		return desired, true
	}
	if mirror, ok := a.externalIMAPMirrorFolderNameForRole(ctx, accountID, desired); ok &&
		a.externalIMAPFolderIsMirror(ctx, mailboxID, accountID, mirror) {
		return mirror, true
	}
	return "", false
}

// externalIMAPExcludedFolderIDs 返回该账号镜像出来的回收站与垃圾邮件本地文件夹
// id。「所有邮件」要像 Gmail 一样排除这两类；镜像文件夹名形如
// 「外部 · Gmail · 已删除邮件」，只按系统名 Trash/Spam 过滤不够。
// 直接读 folder_states，不依赖远端 LIST 快照（快照缺失时排除就失效了）。
func (a *App) externalIMAPExcludedFolderIDs(ctx context.Context, accountID string) []string {
	rows, err := a.db.QueryContext(ctx, `SELECT f.id,f.name FROM external_imap_folder_states fs
		JOIN folders f ON f.id=fs.local_folder_id WHERE fs.account_id=?`, accountID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return ids
		}
		if isTrashFolderName(name) || isSpamFolderName(name) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("excluded external folders read incompletely", "account", accountID, "error", err)
	}
	return ids
}

// externalIMAPFolderOrder 返回用户保存的文件夹顺序（按 position 升序）。
func (a *App) externalIMAPFolderOrder(ctx context.Context, accountID string) []string {
	rows, err := a.db.QueryContext(ctx, `SELECT remote_folder FROM external_imap_folder_order WHERE account_id=? ORDER BY position,created_at`, accountID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err == nil {
			out = append(out, name)
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("external folder order read incompletely", "account", accountID, "error", err)
	}
	return out
}

// replaceExternalIMAPFolderOrder 覆盖式保存顺序；本地存储模式顺带把镜像文件夹的
// sort_order 按同一顺序重排，侧栏才会跟着变。
func (a *App) replaceExternalIMAPFolderOrder(ctx context.Context, account externalIMAPAccountRecord, folders []string) error {
	normalized := make([]string, 0, len(folders))
	seen := map[string]bool{}
	for _, name := range folders {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		normalized = append(normalized, name)
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_folder_order WHERE account_id=?`, account.ID); err != nil {
		return err
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	for index, name := range normalized {
		if _, err := tx.ExecContext(ctx, `INSERT INTO external_imap_folder_order(account_id,remote_folder,position,created_at) VALUES(?,?,?,?)`, account.ID, name, index, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if account.StorageMode == externalIMAPStorageLocal {
		a.reorderExternalIMAPLocalFolders(ctx, account, normalized)
	}
	return nil
}

// reorderExternalIMAPLocalFolders 只在这些镜像文件夹原本占用的 sort_order 值之间
// 互换，不把外部文件夹整体挪到侧栏最前/最后。
func (a *App) reorderExternalIMAPLocalFolders(ctx context.Context, account externalIMAPAccountRecord, ordered []string) {
	if len(ordered) == 0 {
		return
	}
	rows, err := a.db.QueryContext(ctx, `SELECT fs.remote_folder,f.id,f.sort_order FROM external_imap_folder_states fs
		JOIN folders f ON f.id=fs.local_folder_id WHERE fs.account_id=?`, account.ID)
	if err != nil {
		return
	}
	localByRemote := map[string]string{}
	orders := []int{}
	for rows.Next() {
		var remote, folderID string
		var sortOrder int
		if err := rows.Scan(&remote, &folderID, &sortOrder); err != nil {
			continue
		}
		localByRemote[remote] = folderID
		orders = append(orders, sortOrder)
	}
	if err := rows.Err(); err != nil {
		// 读不全时重排会错位，直接放弃本次重排。
		rows.Close()
		a.log.Warn("external local folders read incompletely", "account", account.ID, "error", err)
		return
	}
	rows.Close()
	if len(localByRemote) == 0 {
		return
	}
	sort.Ints(orders)
	slot := 0
	for _, remote := range ordered {
		folderID, ok := localByRemote[remote]
		if !ok {
			continue
		}
		if slot >= len(orders) {
			break
		}
		_, _ = a.db.ExecContext(ctx, `UPDATE folders SET sort_order=? WHERE id=?`, orders[slot], folderID)
		slot++
	}
}

// handleSetExternalIMAPAccountOrder 保存侧栏外部邮箱账户顺序（按 user 维度）。
func (a *App) handleSetExternalIMAPAccountOrder(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	var req struct {
		AccountIDs []string `json:"accountIds"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if len(req.AccountIDs) > 200 {
		badRequest(w, errors.New("too many accounts"))
		return
	}
	// 只接受当前用户自己的账户，防止写别人的 ID 或写入不存在账户。
	rows, err := a.db.QueryContext(r.Context(), `SELECT id FROM external_imap_accounts WHERE user_id=?`, user.ID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load external accounts")
		return
	}
	valid := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			respondError(w, http.StatusInternalServerError, "failed to load external accounts")
			return
		}
		valid[id] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		respondError(w, http.StatusInternalServerError, "failed to load external accounts")
		return
	}
	_ = rows.Close()
	normalized := make([]string, 0, len(req.AccountIDs))
	seen := map[string]bool{}
	for _, id := range req.AccountIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || !valid[id] {
			continue
		}
		seen[id] = true
		normalized = append(normalized, id)
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save account order")
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM external_imap_account_order WHERE user_id=?`, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save account order")
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	for index, id := range normalized {
		if _, err := tx.ExecContext(r.Context(), `INSERT INTO external_imap_account_order(user_id,account_id,position,created_at) VALUES(?,?,?,?)`, user.ID, id, index, now); err != nil {
			respondError(w, http.StatusInternalServerError, "failed to save account order")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save account order")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "accountIds": normalized})
}

// handleSetExternalIMAPFolderOrder 保存用户拖出来的文件夹顺序。
func (a *App) handleSetExternalIMAPFolderOrder(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	accountID := chi.URLParam(r, "id")
	account, err := a.externalIMAPAccountForUser(r.Context(), user.ID, accountID)
	if err != nil {
		respondError(w, http.StatusNotFound, "external account not found")
		return
	}
	var req struct {
		Folders []string `json:"folders"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if len(req.Folders) > 500 {
		badRequest(w, errors.New("too many folders"))
		return
	}
	if err := a.replaceExternalIMAPFolderOrder(r.Context(), account, req.Folders); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save folder order")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "folders": req.Folders})
}

func (a *App) handleSetExternalIMAPHiddenFolders(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	accountID := chi.URLParam(r, "id")
	account, err := a.externalIMAPAccountForUser(r.Context(), user.ID, accountID)
	if err != nil {
		respondError(w, http.StatusNotFound, "external account not found")
		return
	}
	var req struct {
		Folders []string `json:"folders"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if len(req.Folders) > 500 {
		badRequest(w, errors.New("too many folders"))
		return
	}
	// 隐藏不只是「不显示」：本地存储模式下被隐藏的文件夹整段不再同步，
	// 收件箱隐藏后新邮件根本不会入库，界面却只显示账号状态正常。这里直接
	// 拒绝，别让用户把自己最重要的文件夹关掉。
	for _, name := range req.Folders {
		if normalizeExternalIMAPFolderName(name) == "Inbox" {
			badRequest(w, errors.New("收件箱不能隐藏：隐藏后本地模式会停止同步新邮件"))
			return
		}
	}
	if err := a.replaceExternalIMAPHiddenFolders(r.Context(), account.ID, req.Folders); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save hidden folders")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"ok": true, "hiddenFolders": req.Folders})
}

var errExternalIMAPSyncInProgress = errors.New("external imap sync already in progress")

// tryLockExternalIMAPSync 按账号串行化同步：手工同步、单文件夹同步和定时
// worker 都会读改写 last_uid 与 pending 重试计数，并发跑会丢失更新、重复扫描。
// 拿不到锁时直接返回忙，不排队占用请求或 worker 的时间。
func (a *App) tryLockExternalIMAPSync(accountID string) (func(), bool) {
	a.externalIMAPSyncLocksMu.Lock()
	if a.externalIMAPSyncLocks == nil {
		a.externalIMAPSyncLocks = map[string]*sync.Mutex{}
	}
	lock := a.externalIMAPSyncLocks[accountID]
	if lock == nil {
		lock = &sync.Mutex{}
		a.externalIMAPSyncLocks[accountID] = lock
	}
	a.externalIMAPSyncLocksMu.Unlock()
	if !lock.TryLock() {
		return nil, false
	}
	return lock.Unlock, true
}

func (a *App) syncExternalIMAPAccount(ctx context.Context, accountID string) (ExternalIMAPSyncRun, error) {
	unlock, ok := a.tryLockExternalIMAPSync(accountID)
	if !ok {
		return ExternalIMAPSyncRun{}, errExternalIMAPSyncInProgress
	}
	defer unlock()
	account, err := a.externalIMAPAccountByID(ctx, accountID)
	if err != nil {
		return ExternalIMAPSyncRun{}, err
	}
	if account.StorageMode != externalIMAPStorageLocal {
		return ExternalIMAPSyncRun{}, errors.New("account is not configured for local storage")
	}
	a.pruneOrphanExternalIMAPMessages(ctx, account.ID)
	run := ExternalIMAPSyncRun{ID: newID("ximrun"), AccountID: account.ID, Status: "running", StartedAt: a.now().UTC()}
	_, _ = a.db.ExecContext(ctx, `INSERT INTO external_imap_sync_runs(id,account_id,folder,status,started_at) VALUES(?,?,?,?,?)`, run.ID, run.AccountID, run.Folder, run.Status, run.StartedAt.Format(time.RFC3339Nano))
	client, err := a.externalIMAP.openExternalIMAPClient(ctx, account)
	if err != nil {
		return a.finishExternalIMAPRun(ctx, run, "failed", err)
	}
	defer client.Close()
	folders, err := client.ListFolders(ctx)
	if err != nil {
		return a.finishExternalIMAPRun(ctx, run, "failed", err)
	}
	a.saveExternalIMAPFolderSnapshot(ctx, account.ID, folders)
	a.reconcileExternalIMAPFolders(ctx, account, folders)
	// 客户端自己带命令级超时（响应 30s、字面量 5min、写 30s），但一次同步可能遍历
	// 几十个文件夹，每轮都在超时内也可能跑很久。这里按 context 的 deadline 在文件夹之间
	// 主动收手，别让 worker 的一个账号卡住整条定时链路。
	deadlineHit := false
	var firstFolderErr error
	hidden, hiddenErr := a.externalIMAPHiddenFolderSet(ctx, account.ID)
	if hiddenErr != nil {
		// 同步必须 fail-closed：读不到隐藏列表就中止本轮，绝不能把用户隐藏的
		// 文件夹当成可见文件夹导入。同时 run 行已经写成 running，必须收尾，
		// 否则它会永远停在 running，账号状态也不再更新（其它错误路径都走 finish）。
		return a.finishExternalIMAPRun(ctx, run, "failed", fmt.Errorf("external imap %s: %w", account.ID, hiddenErr))
	}
	for _, folder := range folders {
		if hidden[folder.Name] {
			// 用户把这个文件夹隐藏了：不导入、不建本地文件夹，省流量也省通知。
			continue
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			a.log.Warn("external imap sync stopped early", "account", account.ID, "error", ctxErr)
			deadlineHit = true
			break
		}
		imported, skipped, failed, err := a.syncExternalIMAPFolder(ctx, account, client, folder)
		run.Imported += imported
		run.Skipped += skipped
		run.Failed += failed
		if err != nil {
			run.Failed++
			if firstFolderErr == nil {
				firstFolderErr = fmt.Errorf("%s: %w", folder.Name, err)
			}
			a.log.Warn("external imap folder sync failed", "account", account.ID, "folder", folder.Name, "error", err)
		}
	}
	status := "ok"
	if run.Failed > 0 || deadlineHit {
		status = "partial"
	}
	// partial 也要把原因写到账号上：否则 UI 只显示「部分成功」，用户没有任何线索。
	if firstFolderErr != nil {
		return a.finishExternalIMAPRun(ctx, run, status, firstFolderErr)
	}
	if deadlineHit {
		return a.finishExternalIMAPRun(ctx, run, status, errors.New("同步时间用尽，剩余邮件下一轮继续"))
	}
	if run.Failed > 0 {
		return a.finishExternalIMAPRun(ctx, run, status, fmt.Errorf("%d 封邮件导入失败，详见日志", run.Failed))
	}
	return a.finishExternalIMAPRun(ctx, run, status, nil)
}

func (a *App) syncExternalIMAPAccountFolder(ctx context.Context, accountID, folderName string) (ExternalIMAPSyncRun, error) {
	unlock, ok := a.tryLockExternalIMAPSync(accountID)
	if !ok {
		return ExternalIMAPSyncRun{}, errExternalIMAPSyncInProgress
	}
	defer unlock()
	account, err := a.externalIMAPAccountByID(ctx, accountID)
	if err != nil {
		return ExternalIMAPSyncRun{}, err
	}
	if account.StorageMode != externalIMAPStorageLocal {
		return ExternalIMAPSyncRun{}, errors.New("account is not configured for local storage")
	}
	a.pruneOrphanExternalIMAPMessages(ctx, account.ID)
	run := ExternalIMAPSyncRun{ID: newID("ximrun"), AccountID: account.ID, Folder: folderName, Status: "running", StartedAt: a.now().UTC()}
	_, _ = a.db.ExecContext(ctx, `INSERT INTO external_imap_sync_runs(id,account_id,folder,status,started_at) VALUES(?,?,?,?,?)`, run.ID, run.AccountID, run.Folder, run.Status, run.StartedAt.Format(time.RFC3339Nano))
	client, err := a.externalIMAP.openExternalIMAPClient(ctx, account)
	if err != nil {
		return a.finishExternalIMAPRun(ctx, run, "failed", err)
	}
	defer client.Close()
	folders, err := client.ListFolders(ctx)
	if err != nil {
		return a.finishExternalIMAPRun(ctx, run, "failed", err)
	}
	a.saveExternalIMAPFolderSnapshot(ctx, account.ID, folders)
	a.reconcileExternalIMAPFolders(ctx, account, folders)
	var selected externalIMAPRemoteFolder
	for _, folder := range folders {
		if strings.EqualFold(folder.Name, folderName) {
			selected = folder
			break
		}
	}
	if strings.TrimSpace(selected.Name) == "" {
		return a.finishExternalIMAPRun(ctx, run, "failed", errors.New("remote folder not found"))
	}
	imported, skipped, failed, err := a.syncExternalIMAPFolder(ctx, account, client, selected)
	run.Imported = imported
	run.Skipped = skipped
	run.Failed = failed
	status := "ok"
	if failed > 0 {
		status = "partial"
	}
	if err != nil {
		status = "failed"
	}
	return a.finishExternalIMAPRun(ctx, run, status, externalIMAPRunFailureReason(status, failed, err))
}

// externalIMAPRunFailureReason 保证 partial 一定带原因。
//
// 单封导入失败时 syncExternalIMAPFolder 只返回失败计数、不返回 error（它不能
// 因为一封坏信就中断整个文件夹）。手工「同步此文件夹」以前直接把 nil 写进
// run.error，界面只显示「部分成功」，用户没有任何线索可查。
func externalIMAPRunFailureReason(status string, failed int, err error) error {
	if err != nil {
		return err
	}
	if status == "partial" && failed > 0 {
		return fmt.Errorf("%d 封邮件导入失败，详见日志", failed)
	}
	return nil
}

// externalIMAPPendingBackoff 让重试不要每秒打一次远端：临时故障通常几分钟内
// 恢复，永久坏信则逐步拉长到一天。attempts 从 1 开始。
func externalIMAPPendingBackoff(attempts int) time.Duration {
	switch {
	case attempts <= 1:
		return 5 * time.Minute
	case attempts == 2:
		return 15 * time.Minute
	case attempts == 3:
		return time.Hour
	case attempts == 4:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

func (a *App) deleteExternalIMAPPendingFetch(ctx context.Context, accountID, folder string, uidValidity, uid uint32) {
	if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches
		WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`,
		accountID, folder, uidValidity, uid); err != nil && a.log != nil {
		a.log.Warn("failed to clear external imap pending fetch", "account", accountID, "folder", folder, "uid", uid, "error", err)
	}
}

// recordExternalIMAPPendingFetch 在单封导入失败后记下 UID。last_uid 仍会前进
// （否则一封坏信会把后面整段邮件永远卡住），但这封会在下一轮按 UID 单独重试；
// 连续失败到上限才放弃并写 Error，避免坏信无限重试。
func (a *App) recordExternalIMAPPendingFetch(ctx context.Context, accountID, folder string, uidValidity, uid uint32, cause error) {
	if uid == 0 || cause == nil {
		return
	}
	attempts := 0
	if err := a.db.QueryRowContext(ctx, `SELECT attempts FROM external_imap_pending_fetches
		WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`,
		accountID, folder, uidValidity, uid).Scan(&attempts); err != nil && !errors.Is(err, sql.ErrNoRows) && a.log != nil {
		a.log.Warn("failed to read external imap pending fetch", "account", accountID, "folder", folder, "uid", uid, "error", err)
	}
	attempts++
	if attempts > externalIMAPPendingMaxAttempts {
		if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches
			WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`,
			accountID, folder, uidValidity, uid); err != nil && a.log != nil {
			a.log.Warn("failed to drop external imap pending fetch", "account", accountID, "folder", folder, "uid", uid, "error", err)
		}
		if a.log != nil {
			a.log.Error("external imap message import permanently failed",
				"account", accountID, "folder", folder, "uid", uid,
				"attempts", attempts-1, "error", cause.Error())
		}
		return
	}
	now := a.now().UTC()
	message := cause.Error()
	if len(message) > 500 {
		message = message[:500]
	}
	stamp := now.Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(ctx, `INSERT INTO external_imap_pending_fetches
		(account_id,remote_folder,uid_validity,uid,attempts,last_error,next_attempt_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(account_id,remote_folder,uid_validity,uid) DO UPDATE SET
			attempts=excluded.attempts,
			last_error=excluded.last_error,
			next_attempt_at=excluded.next_attempt_at,
			updated_at=excluded.updated_at`,
		accountID, folder, uidValidity, uid, attempts, message,
		now.Add(externalIMAPPendingBackoff(attempts)).Format(time.RFC3339Nano), stamp, stamp); err != nil && a.log != nil {
		a.log.Warn("failed to record external imap pending fetch", "account", accountID, "folder", folder, "uid", uid, "error", err)
	}
}

// externalIMAPMessageBody 返回整封报文。FetchNew 已把 2 MiB 以内的正文内联；
// 更大的按 UID 单独取。返回的 item 带 Raw，供后续解析。
func (a *App) externalIMAPMessageBody(ctx context.Context, client externalIMAPClient, folder string, item externalIMAPRemoteMessage) (externalIMAPRemoteMessage, []byte, error) {
	if len(item.Raw) > 0 {
		return item, item.Raw, nil
	}
	raw, fetched, err := client.FetchRaw(ctx, folder, item.UID)
	if err != nil {
		return item, nil, err
	}
	if len(raw) == 0 {
		return item, nil, errors.New("empty message body")
	}
	if fetched.UID == 0 {
		fetched.UID = item.UID
	}
	if fetched.UIDValidity == 0 {
		fetched.UIDValidity = item.UIDValidity
	}
	if fetched.Folder == "" {
		fetched.Folder = item.Folder
	}
	fetched.Raw = raw
	return fetched, raw, nil
}

// importExternalIMAPMessage 把一封远端邮件解析、落库并写 maildir。返回
// (imported, skipped, err)：skipped 表示 Message-ID 去重复用了已有本地行
// （只补了映射），maildir 不需要再写。
func (a *App) importExternalIMAPMessage(ctx context.Context, account externalIMAPAccountRecord, folder externalIMAPRemoteFolder, localFolderID string, rescanDedupe bool, item externalIMAPRemoteMessage, raw []byte) (bool, bool, error) {
	stored, attachments, err := a.externalIMAPMessageParts(item, raw, account.Username)
	if err != nil {
		return false, false, err
	}
	stored.MailboxID = account.MailboxID
	stored.FolderID = localFolderID
	stored.RecipientAddr = account.Username
	// 排序用 IMAP 的 InternalDate（真实到达时间），不要用发件人可伪造的 Date 头。
	// 统一转 UTC：分页游标和 after/before 都按 received_at 的字符串比较，
	// 带 +08:00 的行会排在错误位置并让翻页跳过一整段时间。
	if !item.ReceivedAt.IsZero() {
		stored.ReceivedAt = item.ReceivedAt.UTC()
	}
	if stored.MessageID == "" && item.MessageID != "" {
		stored.MessageID = item.MessageID
	}
	if strings.TrimSpace(stored.Subject) == "" && strings.TrimSpace(item.Subject) != "" {
		stored.Subject = item.Subject
	}
	stored.IsRead = item.IsRead
	// 远端 \Flagged 必须一起带进来：不复制星标时，手机上已加星的邮件在网页
	// 显示未加星，maildir 文件名也不带 S 旗标，下一轮扫描还会按文件把库里改回去。
	stored.IsStarred = item.IsStarred
	msgID, reused, err := a.insertExternalIMAPMessageOnce(ctx, account, folder.Name, item, stored, attachments, rescanDedupe, externalIMAPFolderIsAllMail(folder))
	if err != nil {
		return false, false, err
	}
	if msgID == "" {
		return false, true, nil
	}
	if reused {
		// 这封信已经由本账号的别的文件夹（Gmail 的「所有邮件」通常先同步）导入过，
		// 本地只有一份副本，folder_id 还留在那个镜像文件夹里。收件箱视图和侧栏
		// 计数按 folder_id 取，「所有邮件」按映射取：不把副本挪进收件箱镜像，
		// 用户就只能在「所有邮件」里看到新信，收件箱里永远少这一封，入站规则和
		// Telegram 通知也不会跑。迁到收件箱镜像后「所有邮件」照旧可见（按映射）。
		if strings.EqualFold(strings.TrimSpace(folder.Name), "INBOX") {
			if err := a.moveMessageMaildir(ctx, msgID, localFolderID); err != nil {
				a.log.Warn("failed to move reused external copy into inbox mirror", "message", msgID, "folder", localFolderID, "error", err)
			}
			a.applyInboundControls(ctx, msgID, account.MailboxID, stored.From, stored.Subject)
		}
		return false, true, nil
	}
	if err := a.writeStoredMessageToMaildir(ctx, msgID, stored, attachments); err != nil {
		a.log.Warn("failed to write external imap message to maildir", "message", msgID, "error", err)
	}
	if strings.EqualFold(folder.Name, "INBOX") {
		a.applyInboundControls(ctx, msgID, account.MailboxID, stored.From, stored.Subject)
	}
	return true, false, nil
}

// retryExternalIMAPPendingFetches 重试上一轮失败的 UID。用 FetchNew(uid-1, 1)
// 精确取那一封：远端已经删掉/移动走时返回的是下一个 UID，据此丢弃待重试项。
func (a *App) retryExternalIMAPPendingFetches(ctx context.Context, account externalIMAPAccountRecord, client externalIMAPClient, folder externalIMAPRemoteFolder, localFolderID string, rescanDedupe bool) (imported, skipped, failed int, stop bool) {
	rows, err := a.db.QueryContext(ctx, `SELECT uid FROM external_imap_pending_fetches
		WHERE account_id=? AND remote_folder=? AND uid_validity=? AND next_attempt_at<=?
		ORDER BY uid LIMIT ?`,
		account.ID, folder.Name, folder.UIDValidity, a.now().UTC().Format(time.RFC3339Nano), externalIMAPPendingBatch)
	if err != nil {
		a.log.Warn("failed to list external imap pending fetches", "account", account.ID, "folder", folder.Name, "error", err)
		return 0, 0, 0, false
	}
	uids := []uint32{}
	for rows.Next() {
		var uid uint32
		if err := rows.Scan(&uid); err == nil && uid > 0 {
			uids = append(uids, uid)
		}
	}
	if err := rows.Err(); err != nil {
		a.log.Warn("external imap pending fetches read incompletely", "account", account.ID, "folder", folder.Name, "error", err)
	}
	rows.Close()
	for _, uid := range uids {
		if ctx.Err() != nil {
			break
		}
		items, err := client.FetchNew(ctx, folder.Name, uid-1, 1)
		if err != nil {
			failed++
			a.recordExternalIMAPPendingFetch(ctx, account.ID, folder.Name, folder.UIDValidity, uid, err)
			continue
		}
		var item externalIMAPRemoteMessage
		found := false
		for _, candidate := range items {
			if candidate.UID == uid {
				item = candidate
				found = true
				break
			}
		}
		if !found {
			// 远端已不存在（用户删除/移动）或 UID 被复用成了别的邮件。
			a.deleteExternalIMAPPendingFetch(ctx, account.ID, folder.Name, folder.UIDValidity, uid)
			skipped++
			continue
		}
		if a.externalIMAPRemoteMessageExists(ctx, account.ID, folder.Name, folder.UIDValidity, uid) {
			a.deleteExternalIMAPPendingFetch(ctx, account.ID, folder.Name, folder.UIDValidity, uid)
			skipped++
			continue
		}
		enriched, raw, err := a.externalIMAPMessageBody(ctx, client, folder.Name, item)
		if err != nil {
			failed++
			a.recordExternalIMAPPendingFetch(ctx, account.ID, folder.Name, folder.UIDValidity, uid, err)
			continue
		}
		importedOne, skippedOne, err := a.importExternalIMAPMessage(ctx, account, folder, localFolderID, rescanDedupe, enriched, raw)
		if err != nil {
			failed++
			if errors.Is(err, errMailboxQuotaExceeded) {
				// 配额是用户可恢复的，别把待重试项计成坏信；下一轮继续。
				stop = true
				break
			}
			a.recordExternalIMAPPendingFetch(ctx, account.ID, folder.Name, folder.UIDValidity, uid, err)
			continue
		}
		a.deleteExternalIMAPPendingFetch(ctx, account.ID, folder.Name, folder.UIDValidity, uid)
		if importedOne {
			imported++
		} else if skippedOne {
			skipped++
		}
	}
	return imported, skipped, failed, stop
}

// externalIMAPDeletedUIDs 返回某文件夹在指定 UIDVALIDITY 下被本地删掉的 UID。
// UIDVALIDITY 变了以后 UID 空间重建，旧墓碑不再适用。
func (a *App) externalIMAPDeletedUIDs(ctx context.Context, accountID, folder string, uidValidity uint32) (map[uint32]bool, error) {
	out := map[uint32]bool{}
	if uidValidity == 0 {
		return out, nil
	}
	rows, err := a.db.QueryContext(ctx, `SELECT uid FROM external_imap_deleted_messages
		WHERE account_id=? AND remote_folder=? AND uid_validity=?`, accountID, folder, uidValidity)
	if err != nil {
		// 墓碑读失败不能当成「没有墓碑」：那样用户本地删掉的邮件会在下一轮
		// 被重新导回来。宁可这一轮同步失败（下一轮重试），也不 fail-open。
		return nil, fmt.Errorf("external imap tombstones read failed: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var uid uint32
		if err := rows.Scan(&uid); err == nil {
			out[uid] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("external imap tombstones read failed: %w", err)
	}
	return out, nil
}

// recordExternalIMAPDeletion 在本地彻底删除一封外部导入的邮件时，把它的远端
// UID 记成墓碑并移除映射。映射留着会在下一轮 prune 里被当成孤儿、连带把游标
// 归零，已删的邮件就被重新导入了。本地删除不代表远端删除，墓碑只用于阻止回填。
func (a *App) recordExternalIMAPDeletion(ctx context.Context, messageID string) {
	rows, err := a.db.QueryContext(ctx, `SELECT account_id,remote_folder,uid_validity,uid FROM external_imap_messages WHERE local_message_id=?`, messageID)
	if err != nil {
		a.log.Warn("failed to load external imap mapping for deletion", "message", messageID, "error", err)
		return
	}
	type tombstone struct {
		accountID, folder string
		uidValidity, uid  uint32
	}
	items := []tombstone{}
	for rows.Next() {
		var item tombstone
		if err := rows.Scan(&item.accountID, &item.folder, &item.uidValidity, &item.uid); err == nil {
			items = append(items, item)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		a.log.Warn("failed to scan external imap mappings for deletion", "message", messageID, "error", err)
		return
	}
	if len(items) == 0 {
		return
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		a.log.Warn("failed to begin external imap deletion transaction", "message", messageID, "error", err)
		return
	}
	defer tx.Rollback()
	now := a.now().UTC().Format(time.RFC3339Nano)
	for _, item := range items {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO external_imap_deleted_messages(account_id,remote_folder,uid_validity,uid,created_at) VALUES(?,?,?,?,?)`,
			item.accountID, item.folder, item.uidValidity, item.uid, now); err != nil {
			a.log.Warn("failed to record external imap tombstone", "message", messageID, "folder", item.folder, "uid", item.uid, "error", err)
			return
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM external_imap_messages WHERE local_message_id=?`, messageID); err != nil {
		a.log.Warn("failed to drop external imap mapping after deletion", "message", messageID, "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.log.Warn("failed to commit external imap deletion", "message", messageID, "error", err)
	}
}

func (a *App) pruneOrphanExternalIMAPMessages(ctx context.Context, accountID string) {
	// 早先版本切换存储模式/换服务器时只删 messages 没删映射，这些 UID 之后
	// 一直被当成「已导入」跳过，外部邮箱在本地模式下永远空白。同步前自愈。
	folderRows, err := a.db.QueryContext(ctx, `SELECT DISTINCT remote_folder FROM external_imap_messages
		WHERE account_id=? AND local_message_id<>'' AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.id=external_imap_messages.local_message_id)`, accountID)
	if err != nil {
		a.log.Warn("failed to inspect orphan external imap mappings", "account", accountID, "error", err)
		return
	}
	orphanFolders := []string{}
	for folderRows.Next() {
		var folder string
		if err := folderRows.Scan(&folder); err == nil && folder != "" {
			orphanFolders = append(orphanFolders, folder)
		}
	}
	folderRows.Close()
	res, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_messages WHERE account_id=? AND local_message_id<>'' AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.id=external_imap_messages.local_message_id)`, accountID)
	if err != nil {
		a.log.Warn("failed to prune orphan external imap mappings", "account", accountID, "error", err)
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return
	}
	// 只把真正有孤儿的文件夹游标归零重扫；以前是整账号重置，一个文件夹出问题
	// 会把所有文件夹都倒回去重拉一遍。用户删掉的邮件已记墓碑，重扫也不会回来。
	for _, folder := range orphanFolders {
		if _, err := a.db.ExecContext(ctx, `UPDATE external_imap_folder_states SET last_uid=0 WHERE account_id=? AND remote_folder=?`, accountID, folder); err != nil {
			a.log.Warn("failed to reset external imap folder cursor after prune", "account", accountID, "folder", folder, "error", err)
		}
	}
	a.log.Info("pruned orphan external imap mappings", "account", accountID, "rows", n, "folders", len(orphanFolders))
}

func (a *App) externalIMAPAccountByID(ctx context.Context, id string) (externalIMAPAccountRecord, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,mailbox_id,name,host,port,tls_mode,username,password_ciphertext,auth_mode,oauth_provider,oauth_email,oauth_access_token_ciphertext,oauth_refresh_token_ciphertext,oauth_expiry,storage_mode,sync_read_state,enabled,last_sync_at,last_status,last_error,created_at,updated_at FROM external_imap_accounts WHERE id=? AND enabled=1`, id)
	return scanExternalIMAPAccount(row)
}

// saveExternalIMAPFolderState 把同步游标落库。单账号同步有 2 分钟预算
// （syncDueExternalIMAPAccounts），扫到一半预算用尽是正常路径（界面会显示
// 「同步时间用尽，剩余邮件下一轮继续」）；跟着过期的 ctx 写库会把本轮已推进的
// 游标整段丢掉，下一轮从旧位置重扫。写失败也必须留痕，否则唯一症状是
// 「同步看起来一直在跑，游标却不动」。
func (a *App) saveExternalIMAPFolderState(ctx context.Context, accountID, folderName, localFolderID string, uidValidity, lastUID uint32, now string) {
	// UIDVALIDITY 变了就不能再对 last_uid 取 max：新空间里的 UID 可能更小，
	// 取 max 会把游标永久钉在旧值上，之后的邮件全部漏掉。
	maxLastUID := scalarMaxSQL(databaseDriverSQLite, "last_uid", "excluded.last_uid")
	query := upsertSQL(databaseDriverSQLite, `INSERT INTO external_imap_folder_states(account_id,remote_folder,local_folder_id,uid_validity,last_uid,last_sync_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?)`, `(account_id,remote_folder)`,
		`local_folder_id=excluded.local_folder_id,uid_validity=excluded.uid_validity,last_uid=CASE WHEN external_imap_folder_states.uid_validity=excluded.uid_validity THEN `+maxLastUID+` ELSE excluded.last_uid END,last_sync_at=excluded.last_sync_at,updated_at=excluded.updated_at`,
		`local_folder_id=VALUES(local_folder_id),uid_validity=VALUES(uid_validity),last_uid=CASE WHEN uid_validity=VALUES(uid_validity) THEN GREATEST(last_uid,VALUES(last_uid)) ELSE VALUES(last_uid) END,last_sync_at=VALUES(last_sync_at),updated_at=VALUES(updated_at)`)
	// 用脱离取消的 ctx 写库：预算用尽/客户端断开时这一笔仍必须落地，
	// 否则本轮已经推进的游标整段丢失。
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := a.db.ExecContext(writeCtx, query,
		accountID, folderName, localFolderID, uidValidity, lastUID, now, now, now); err != nil && a.log != nil {
		a.log.Warn("failed to persist external imap folder cursor",
			"account", accountID, "folder", folderName, "last_uid", lastUID, "error", err)
	}
}

func (a *App) syncExternalIMAPFolder(ctx context.Context, account externalIMAPAccountRecord, client externalIMAPClient, folder externalIMAPRemoteFolder) (int, int, int, error) {
	state, err := a.loadExternalIMAPFolderState(ctx, account.ID, folder.Name)
	if err != nil {
		a.log.Warn("failed to load external imap folder cursor; skipping folder", "account", account.ID, "folder", folder.Name, "error", err)
		return 0, 0, 0, err
	}
	localFolderName := a.externalIMAPLocalFolderName(ctx, account, folder.Name)
	localFolderID := state.LocalFolderID
	if localFolderID != "" {
		// 已有映射的文件夹就地改名（旧命名是 External <键> <哈希>），
		// 不要新建一个空文件夹再把几百封邮件搬过去。
		if _, err := a.db.ExecContext(ctx, `UPDATE folders SET name=? WHERE id=? AND mailbox_id=? AND name<>?`,
			localFolderName, localFolderID, account.MailboxID, localFolderName); err != nil {
			a.log.Warn("failed to rename external imap local folder", "folder", localFolderID, "name", localFolderName, "error", err)
		}
		var exists string
		if a.db.QueryRowContext(ctx, `SELECT id FROM folders WHERE id=? AND mailbox_id=?`, localFolderID, account.MailboxID).Scan(&exists) != nil {
			localFolderID = ""
		}
	}
	if localFolderID == "" {
		var err error
		localFolderID, err = a.ensureFolder(ctx, account.MailboxID, localFolderName)
		if err != nil {
			return 0, 0, 0, err
		}
	}
	lastUID := state.LastUID
	// 某些服务器偶尔拿不到 UIDVALIDITY（Outlook 的 LIST-STATUS 被拒后走逐文件夹
	// STATUS，单次失败就让这个字段为空）。未知不等于 0：墓碑集合、pending 重试
	// 与变更检测都按 uid_validity 匹配，把它写成 0 会让三者静默失效，而且之后
	// 没有自愈路径（游标一旦归零，用户删过的信会整批回来）。沿用库里已知的值。
	if folder.UIDValidity == 0 && state.UIDValidity != 0 {
		folder.UIDValidity = state.UIDValidity
	}
	uidValidityChanged := state.UIDValidity != 0 && folder.UIDValidity != 0 && state.UIDValidity != folder.UIDValidity
	if uidValidityChanged {
		// 远端重建了 UID 空间（迁移/重建索引）。旧的 last_uid 在新空间里没有意义，
		// 继续用它会导致「新邮件 UID 比旧值小」而被永久跳过。从头扫一遍，
		// 重复的邮件靠 Message-ID 去重。
		a.log.Info("external imap uidvalidity changed, rescanning folder",
			"account", account.ID, "folder", folder.Name,
			"old", state.UIDValidity, "new", folder.UIDValidity)
		lastUID = 0
		// 待重试项对应的是旧 UID 空间，留着会拿旧 UID 去新空间里乱取。
		if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches WHERE account_id=? AND remote_folder=?`,
			account.ID, folder.Name); err != nil {
			a.log.Warn("failed to clear stale external imap pending fetches", "account", account.ID, "folder", folder.Name, "error", err)
		}
		// 旧 UID 空间里的映射在新空间里可能指向另一封信：MOVE / 删除 / 写已读
		// 会作用到错误的那一封（UID 被复用时就是远端误删）。旧墓碑同样只对旧
		// uid_validity 生效，永远不可能再命中。本地 messages 行不动，重扫时
		// 按 Message-ID 复用。
		mappings, tombstones, err := a.clearExternalIMAPStaleUIDState(ctx, account.ID, folder.Name, folder.UIDValidity)
		if err != nil {
			a.log.Warn("failed to clear stale external imap uid state", "account", account.ID, "folder", folder.Name, "error", err)
		} else if mappings > 0 || tombstones > 0 {
			a.log.Info("cleared stale external imap uid state", "account", account.ID, "folder", folder.Name,
				"mappings", mappings, "tombstones", tombstones)
		}
	}
	// 重扫可能跨多轮（每轮最多 externalIMAPSyncMaxPerRun 封）。只要还没扫完，
	// 就一直按 Message-ID 去重：否则第二轮起没有旧映射可对照，会把已经在
	// 本地的邮件再插一份（去年那次 UIDVALIDITY 变更后文件夹里出现两份）。
	rescanDedupe := uidValidityChanged || (state.RescanUIDValidity != 0 && state.RescanUIDValidity == folder.UIDValidity)
	imported, skipped, failed := 0, 0, 0
	// 上一轮失败的单封先重试；它们的 UID 已经在 last_uid 之后，正常增量扫描
	// 永远不会再碰到，不单独取回来就永久缺这一封。
	pendingImported, pendingSkipped, pendingFailed, pendingStop := a.retryExternalIMAPPendingFetches(ctx, account, client, folder, localFolderID, rescanDedupe)
	imported += pendingImported
	skipped += pendingSkipped
	failed += pendingFailed
	processed := 0
	quotaStop := false
	fetchAborted := false
	deletedUIDs, tombstoneErr := a.externalIMAPDeletedUIDs(ctx, account.ID, folder.Name, folder.UIDValidity)
	if tombstoneErr != nil {
		return imported, skipped, failed, tombstoneErr
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	for !pendingStop && processed < externalIMAPSyncMaxPerRun {
		batchLimit := min(externalIMAPSyncBatchSize, externalIMAPSyncMaxPerRun-processed)
		remote, err := client.FetchNew(ctx, folder.Name, lastUID, batchLimit)
		if err != nil {
			if processed == 0 {
				// pending 重试可能已经导入过邮件，不能因为首轮新邮件抓取失败就把
				// 已有计数清零，否则 run 记录和 UI 刷新事件都会丢掉。
				return imported, skipped, failed, err
			}
			failed++
			fetchAborted = true
			break
		}
		if len(remote) == 0 {
			break
		}
		stop := false
		for _, item := range remote {
			// 本地删过的不再导回来；UIDVALIDITY 换了的话墓碑不适用（map 为空）。
			if deletedUIDs[item.UID] {
				skipped++
				lastUID = item.UID
				processed++
				continue
			}
			if a.externalIMAPRemoteMessageExists(ctx, account.ID, folder.Name, item.UIDValidity, item.UID) {
				skipped++
				lastUID = item.UID
				processed++
				continue
			}
			// 外部 IMAP 的整封信当前只能整封读进内存（BODY[] 落在 []byte）。
			// 超大附件会把进程内存顶穿，连带 SMTP/IMAP/网页全挂；这里先按
			// RFC822.SIZE 拦住，宁可跳过这一封并留日志，也不要整个服务 OOM。
			// 超限是这封信的固有属性，重试也不会变小，所以不记待重试。
			if limit := a.externalIMAPMaxMessageBytes(); limit > 0 && item.SizeBytes > limit {
				a.log.Warn("external imap message exceeds size limit, skipped",
					"account", account.ID, "folder", folder.Name, "uid", item.UID,
					"size_bytes", item.SizeBytes, "limit_bytes", limit)
				skipped++
				lastUID = item.UID
				processed++
				continue
			}
			enriched, raw, err := a.externalIMAPMessageBody(ctx, client, folder.Name, item)
			if err != nil {
				// 单封取不下来（远端临时异常、连接被掐）不能卡住整个文件夹，
				// 但也不能只推进游标：那封邮件会永久留在远端。游标照进，UID
				// 记进待重试表，下一轮单独取。
				failed++
				a.log.Warn("failed to fetch external imap message, will retry", "account", account.ID, "folder", folder.Name, "uid", item.UID, "error", err)
				a.recordExternalIMAPPendingFetch(ctx, account.ID, folder.Name, item.UIDValidity, item.UID, err)
				lastUID = item.UID
				processed++
				continue
			}
			item = enriched
			importedOne, skippedOne, err := a.importExternalIMAPMessage(ctx, account, folder, localFolderID, rescanDedupe, item, raw)
			if err != nil {
				failed++
				if errors.Is(err, errMailboxQuotaExceeded) {
					// 配额是用户可恢复的：不要吞邮件，停下来等用户清理。
					stop = true
					quotaStop = true
					break
				}
				a.log.Warn("failed to import external imap message, will retry", "account", account.ID, "folder", folder.Name, "uid", item.UID, "error", err)
				a.recordExternalIMAPPendingFetch(ctx, account.ID, folder.Name, item.UIDValidity, item.UID, err)
				lastUID = item.UID
				processed++
				continue
			}
			if importedOne {
				imported++
			} else if skippedOne {
				skipped++
			}
			lastUID = item.UID
			processed++
		}
		if stop || len(remote) < batchLimit {
			break
		}
	}
	// 远端已读状态回写（sync_read_state）：用户在手机/其它客户端读过或标未读，
	// 这里按远端 SEARCH 结果纠正本地，否则网页会一直显示旧状态。
	if account.SyncReadState {
		changed, reconcileErr := a.reconcileExternalIMAPReadState(ctx, account, client, folder, localFolderID)
		if reconcileErr != nil {
			a.log.Warn("failed to reconcile external imap read state", "account", account.ID, "folder", folder.Name, "error", reconcileErr)
		} else if changed > 0 {
			a.log.Info("external imap read state reconciled", "account", account.ID, "folder", folder.Name, "changed", changed)
		}
		starChanged, starErr := a.reconcileExternalIMAPStarState(ctx, account, client, folder, localFolderID)
		if starErr != nil {
			a.log.Warn("failed to reconcile external imap star state", "account", account.ID, "folder", folder.Name, "error", starErr)
		} else if starChanged > 0 {
			a.log.Info("external imap star state reconciled", "account", account.ID, "folder", folder.Name, "changed", starChanged)
		}
	}
	// UIDVALIDITY 变了就不能再对 last_uid 取 max：新空间里的 UID 可能更小，
	// 取 max 会把游标永久钉在旧值上，之后的邮件全部漏掉。
	a.saveExternalIMAPFolderState(ctx, account.ID, folder.Name, localFolderID, folder.UIDValidity, lastUID, now)
	// 重扫走完（这一轮没有被每轮上限截断、没有因配额或取信失败停下）才清标记。
	// 清失败也没关系：下一轮从 last_uid 之后只会取到少量新信，会再次走到这里
	// 重试，自愈。
	if rescanDedupe && !pendingStop && !quotaStop && !fetchAborted && processed < externalIMAPSyncMaxPerRun {
		if _, err := a.db.ExecContext(ctx, `UPDATE external_imap_folder_states SET rescan_uid_validity=0 WHERE account_id=? AND remote_folder=?`,
			account.ID, folder.Name); err != nil {
			a.log.Warn("failed to clear external imap rescan marker", "account", account.ID, "folder", folder.Name, "error", err)
		}
	}
	return imported, skipped, failed, ctx.Err()
}

// clearExternalIMAPStaleUIDState 在 UIDVALIDITY 变化时清掉旧 UID 空间的映射与
// 墓碑，并把文件夹标成「重扫中」，让跨多轮的重扫也按 Message-ID 去重。
// 旧映射在新 UID 空间里可能正好指向另一封信，留着会让 MOVE / 删除 / 写已读
// 作用到错误的邮件上；旧墓碑只按旧 uid_validity 匹配，永远不会再命中。
// 本地 messages 行不动，重扫时按 Message-ID 复用。
func (a *App) clearExternalIMAPStaleUIDState(ctx context.Context, accountID, folder string, uidValidity uint32) (mappings, tombstones int64, err error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	res, err := tx.ExecContext(ctx, `DELETE FROM external_imap_messages WHERE account_id=? AND remote_folder=? AND uid_validity<>?`,
		accountID, folder, uidValidity)
	if err != nil {
		return 0, 0, err
	}
	mappings, _ = res.RowsAffected()
	res, err = tx.ExecContext(ctx, `DELETE FROM external_imap_deleted_messages WHERE account_id=? AND remote_folder=? AND uid_validity<>?`,
		accountID, folder, uidValidity)
	if err != nil {
		return 0, 0, err
	}
	tombstones, _ = res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `UPDATE external_imap_folder_states SET rescan_uid_validity=?,updated_at=? WHERE account_id=? AND remote_folder=?`,
		uidValidity, a.now().UTC().Format(time.RFC3339Nano), accountID, folder); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	committed = true
	return mappings, tombstones, nil
}

type externalIMAPUnseenFetcher interface {
	FetchUnseenUIDs(ctx context.Context, folder string) (map[uint32]bool, error)
}

// externalIMAPLocalReadGuard：本地刚改过的已读状态先不按远端覆盖，给写入
// 远端留出落地时间，避免「刚点已读又被同步翻回未读」。正常邮件早过了这个
// 窗口，不影响手机读过 -> 网页变已读。
const externalIMAPLocalReadGuard = 10 * time.Minute

// externalIMAPFlagReconcile 描述一次「远端标志回写本地」的差异点：读哪一列、
// 用哪条 SEARCH 拿远端集合、集合里的元素代表 true 还是 false，以及把结果落到
// 映射行 / 本地行的函数。已读与星标只差这些参数，保护窗口逻辑共用一份。
type externalIMAPFlagReconcile struct {
	// column 只允许调用方写死内部常量（is_read / is_starred），不得来自输入。
	column       string
	fetch        func(context.Context, string) (map[uint32]bool, error)
	remoteValue  func(map[uint32]bool, uint32) bool
	markMappings func(context.Context, string, string, []uint32, bool)
	apply        func(context.Context, *MailMessage, bool) error
	logMessage   string
	logKey       string
}

// reconcileExternalIMAPFlagState 把远端标志状态回写到本地导入件。只处理当前
// 就在该远端文件夹镜像里的本地行：Gmail 同一封会同时挂在 INBOX 和「所有
// 邮件」，不能两边互相覆盖。
func (a *App) reconcileExternalIMAPFlagState(ctx context.Context, account externalIMAPAccountRecord, folder externalIMAPRemoteFolder, localFolderID string, opt externalIMAPFlagReconcile) (int, error) {
	if account.StorageMode != externalIMAPStorageLocal || strings.TrimSpace(localFolderID) == "" {
		return 0, nil
	}
	query := fmt.Sprintf(`SELECT em.uid,em.%s,m.id,m.%s,m.updated_at
		FROM external_imap_messages em JOIN messages m ON m.id=em.local_message_id
		WHERE em.account_id=? AND em.remote_folder=? AND m.folder_id=?`, opt.column, opt.column)
	args := []any{account.ID, folder.Name, localFolderID}
	if folder.UIDValidity != 0 {
		query += ` AND em.uid_validity=?`
		args = append(args, folder.UIDValidity)
	}
	rows, err := a.db.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	type localFlagState struct {
		uid          uint32
		mappingValue bool
		id           string
		localValue   bool
		updatedAt    time.Time
	}
	items := []localFlagState{}
	for rows.Next() {
		var item localFlagState
		var mappingValue, value int
		var updated string
		if err := rows.Scan(&item.uid, &mappingValue, &item.id, &value, &updated); err != nil {
			rows.Close()
			return 0, err
		}
		item.mappingValue = intBool(mappingValue)
		item.localValue = intBool(value)
		item.updatedAt = parseTime(updated)
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	if len(items) == 0 {
		return 0, nil
	}
	remoteSet, err := opt.fetch(ctx, folder.Name)
	if err != nil {
		return 0, err
	}
	// 本地刚改过的状态还没落到远端时，不能被这一轮旧的 SEARCH 结果改回去。
	cutoff := a.now().Add(-externalIMAPLocalReadGuard)
	changed := 0
	for _, item := range items {
		if !item.updatedAt.IsZero() && item.updatedAt.After(cutoff) {
			continue
		}
		remoteValue := opt.remoteValue(remoteSet, item.uid)
		if remoteValue == item.localValue {
			// 本地与远端已经一致，但映射行可能是旧值（历史上网页标记已读
			// 没有回写映射）。这里把「上次已知远端状态」校正过来，否则它会
			// 永远停在旧值，下一轮还会被当成未同步改动。
			if item.mappingValue != remoteValue {
				opt.markMappings(ctx, account.ID, folder.Name, []uint32{item.uid}, remoteValue)
			}
			continue
		}
		msg := &MailMessage{ID: item.id, FolderID: localFolderID}
		if err := opt.apply(ctx, msg, remoteValue); err != nil {
			a.log.Warn(opt.logMessage, "message", item.id, opt.logKey, remoteValue, "error", err)
			continue
		}
		opt.markMappings(ctx, account.ID, folder.Name, []uint32{item.uid}, remoteValue)
		changed++
	}
	return changed, nil
}

// reconcileExternalIMAPReadState 把远端 \Seen 状态回写到本地导入件。用一条
// SEARCH UNSEEN 拿未读集合，只处理当前就在该远端文件夹镜像里的本地行：
// Gmail 同一封会同时挂在 INBOX 和「所有邮件」，不能两边互相覆盖。
func (a *App) reconcileExternalIMAPReadState(ctx context.Context, account externalIMAPAccountRecord, client externalIMAPClient, folder externalIMAPRemoteFolder, localFolderID string) (int, error) {
	if account.StorageMode != externalIMAPStorageLocal || strings.TrimSpace(localFolderID) == "" {
		return 0, nil
	}
	fetcher, ok := client.(externalIMAPUnseenFetcher)
	if !ok {
		return 0, nil
	}
	return a.reconcileExternalIMAPFlagState(ctx, account, folder, localFolderID, externalIMAPFlagReconcile{
		column:       "is_read",
		fetch:        fetcher.FetchUnseenUIDs,
		remoteValue:  func(unseen map[uint32]bool, uid uint32) bool { return !unseen[uid] },
		markMappings: a.markExternalIMAPMappingsRead,
		apply:        a.applyMessageRead,
		logMessage:   "failed to apply remote read state",
		logKey:       "read",
	})
}

// reconcileExternalIMAPStarState 按远端 \Flagged 纠正本地星标。与已读回写共用
// 「同步已读状态」开关：手机上加的星，回到网页也应该在星标视图里。
func (a *App) reconcileExternalIMAPStarState(ctx context.Context, account externalIMAPAccountRecord, client externalIMAPClient, folder externalIMAPRemoteFolder, localFolderID string) (int, error) {
	if account.StorageMode != externalIMAPStorageLocal || strings.TrimSpace(localFolderID) == "" {
		return 0, nil
	}
	fetcher, ok := client.(externalIMAPFlaggedFetcher)
	if !ok {
		return 0, nil
	}
	return a.reconcileExternalIMAPFlagState(ctx, account, folder, localFolderID, externalIMAPFlagReconcile{
		column:       "is_starred",
		fetch:        fetcher.FetchFlaggedUIDs,
		remoteValue:  func(flagged map[uint32]bool, uid uint32) bool { return flagged[uid] },
		markMappings: a.markExternalIMAPMappingsStarred,
		apply:        a.applyMessageStar,
		logMessage:   "failed to apply remote star state",
		logKey:       "starred",
	})
}

type externalIMAPFolderState struct {
	LocalFolderID     string
	UIDValidity       uint32
	LastUID           uint32
	RescanUIDValidity uint32
}

// 只有「没有这一行」才算零值游标；其他查询错误必须中止，否则空游标会
// 被当真同步并持久化，用户删过的信整批回流（r05 BUG-006）。
func (a *App) loadExternalIMAPFolderState(ctx context.Context, accountID, folder string) (externalIMAPFolderState, error) {
	var state externalIMAPFolderState
	err := a.db.QueryRowContext(ctx, `SELECT local_folder_id,uid_validity,last_uid,rescan_uid_validity FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, accountID, folder).Scan(&state.LocalFolderID, &state.UIDValidity, &state.LastUID, &state.RescanUIDValidity)
	if errors.Is(err, sql.ErrNoRows) {
		return externalIMAPFolderState{}, nil
	}
	if err != nil {
		return externalIMAPFolderState{}, err
	}
	return state, nil
}

// externalIMAPFolderDisplayName 去掉 Gmail 的层级前缀，并把常见的英文系统
// 文件夹名换成中文，避免侧栏出现「[Gmail]/已删除邮件」这种夹杂层级路径的名字。
func externalIMAPFolderDisplayName(remoteFolder string) string {
	name := strings.TrimSpace(remoteFolder)
	for _, prefix := range []string{"[Gmail]/", "[Google Mail]/"} {
		if len(name) > len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
			name = strings.TrimSpace(name[len(prefix):])
			break
		}
	}
	// 逐段翻译：Outlook 返回的是 INBOX/Junk/Sent/Trash/Deleted/Outbox/Notes
	// 这类英文系统名，Gmail 中文界面则已经给中文；自定义子文件夹保持原样。
	segments := strings.Split(name, "/")
	for i, segment := range segments {
		if label, ok := externalIMAPSystemFolderNames[strings.ToLower(strings.TrimSpace(segment))]; ok {
			segments[i] = label
		}
	}
	return strings.Join(segments, "/")
}

// externalIMAPSystemFolderNames 各家 IMAP 服务端对系统文件夹的叫法不统一，
// 统一翻成中文，免得设置页里出现 Junk/Sent/Trash 混排。
var externalIMAPSystemFolderNames = map[string]string{
	"inbox":                  "收件箱",
	"all mail":               "所有邮件",
	"sent":                   "已发送",
	"sent mail":              "已发送",
	"sent messages":          "已发送",
	"sent items":             "已发送",
	"drafts":                 "草稿",
	"draft":                  "草稿",
	"spam":                   "垃圾邮件",
	"junk":                   "垃圾邮件",
	"junk e-mail":            "垃圾邮件",
	"junk email":             "垃圾邮件",
	"trash":                  "已删除邮件",
	"deleted":                "已删除邮件",
	"deleted items":          "已删除邮件",
	"deleted messages":       "已删除邮件",
	"bin":                    "已删除邮件",
	"outbox":                 "发件箱",
	"notes":                  "备忘录",
	"starred":                "已加星标",
	"important":              "重要",
	"archive":                "归档",
	"journal":                "日记",
	"conversation history":   "会话历史",
	"synchronization issues": "同步问题",
	"sync issues":            "同步问题",
	"conflicts":              "冲突",
	"server failures":        "服务器故障",
	"local failures":         "本地故障",
}

// sanitizeRemoteFolderLocalName 把远端文件夹名压成安全的本地目录名：逐段去掉
// 空段、`.`、`..` 与控制字符。远端名直接参与 Maildir 路径拼接，带 `../` 的名字
// 会把邮件写到 Maildir 根之外（之后无法从网页管理，也不会被 cleanup 清理）。
func sanitizeRemoteFolderLocalName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	segments := strings.Split(name, "/")
	out := make([]string, 0, len(segments))
	for _, segment := range segments {
		segment = strings.TrimSpace(segment)
		segment = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, segment)
		if segment == "" || segment == "." || segment == ".." {
			continue
		}
		// 反斜杠在 Linux 上不是分隔符，但保留下来只会让人看不出层级。
		segment = strings.ReplaceAll(segment, "\\", "_")
		out = append(out, segment)
	}
	if len(out) == 0 {
		return ""
	}
	return strings.Join(out, "/")
}

// externalIMAPLocalFolderName 起一个能认出来的本地文件夹名。
// 以前是「External <账号键> <远端名哈希>」，界面上完全看不出对应哪个文件夹。
// 现在带上账号名与远端名；两个账号撞名时补 4 位账号键，保证 UNIQUE(mailbox,name)。
func (a *App) externalIMAPLocalFolderName(ctx context.Context, account externalIMAPAccountRecord, remoteFolder string) string {
	label := strings.TrimSpace(account.Name)
	if label == "" {
		label = strings.TrimSpace(account.Username)
	}
	if label == "" {
		label = strings.TrimPrefix(account.ID, "ximap_")
		if len(label) > 8 {
			label = label[:8]
		}
	}
	display := sanitizeRemoteFolderLocalName(externalIMAPFolderDisplayName(remoteFolder))
	if display == "" {
		display = "未命名文件夹"
	}
	base := fmt.Sprintf("外部 · %s · %s", label, display)
	var owner string
	err := a.db.QueryRowContext(ctx, `SELECT COALESCE(fs.account_id,'') FROM folders f
		LEFT JOIN external_imap_folder_states fs ON fs.local_folder_id=f.id
		WHERE f.mailbox_id=? AND lower(f.name)=lower(?)`, account.MailboxID, base).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (owner == "" || owner == account.ID)) {
		return base
	}
	key := strings.TrimPrefix(account.ID, "ximap_")
	if len(key) > 4 {
		key = key[:4]
	}
	return fmt.Sprintf("外部 · %s（%s） · %s", label, key, display)
}

func (a *App) externalIMAPRemoteMessageExists(ctx context.Context, accountID, folder string, uidValidity, uid uint32) bool {
	var exists int
	_ = a.db.QueryRowContext(ctx, `SELECT 1 FROM external_imap_messages WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`, accountID, folder, uidValidity, uid).Scan(&exists)
	return exists == 1
}

// insertExternalIMAPMessageOnce 插入一行远端邮件；同账号别的文件夹已经有同一封时
// 只补映射并返回 (已有行 id, true, nil)，由调用方决定要不要按收件箱到达处理。
// 映射行已存在时返回 ("", false, nil)。
func (a *App) insertExternalIMAPMessageOnce(ctx context.Context, account externalIMAPAccountRecord, folder string, item externalIMAPRemoteMessage, msg storedMessage, attachments []AttachmentInput, dedupeByMessageID, dedupeAnyCopy bool) (string, bool, error) {
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	committed := false
	createdMessageID := ""
	defer func() {
		if committed {
			return
		}
		_ = tx.Rollback()
		if createdMessageID == "" {
			return
		}
		// 事务回滚会连 attachments 行一起抹掉，deleteMessageFiles 之后就查不到
		// 路径了；这里用本次生成的 id 直接回收附件目录，否则磁盘上会永久留下
		// 没有任何行引用的文件（external import 是唯一会写文件的失败路径）。
		if err := os.RemoveAll(filepath.Join(a.config().DataDir, "attachments", createdMessageID)); err != nil && a.log != nil {
			a.log.Warn("failed to remove attachment files after external import rollback", "message", createdMessageID, "error", err)
		}
	}()
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO external_imap_messages(account_id,remote_folder,uid_validity,uid,message_id,is_read,is_starred,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`, `(account_id,remote_folder,uid_validity,uid)`)
	res, err := tx.ExecContext(ctx, query, account.ID, folder, item.UIDValidity, item.UID, msg.MessageID, boolInt(item.IsRead), boolInt(item.IsStarred), now, now)
	if err != nil {
		return "", false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if err := tx.Commit(); err != nil {
			return "", false, err
		}
		committed = true
		return "", false, nil
	}
	if msg.MessageID != "" {
		// Gmail 的标签和「所有邮件」是同一封信的不同视图，第一次同步时哪个
		// 文件夹先跑不确定：只给「所有邮件」单向去重时，反方向（INBOX 后跑）
		// 仍会再插一份。这里改成账号内跨文件夹双向认：只要这封信已经落在本
		// 账号的别的远端文件夹里，就复用那一行，只补映射。
		var existingID string
		err := tx.QueryRowContext(ctx, `SELECT m.id FROM messages m
			JOIN external_imap_messages em ON em.local_message_id=m.id
			WHERE em.account_id=? AND em.remote_folder<>? AND m.message_id=? LIMIT 1`,
			account.ID, folder, msg.MessageID).Scan(&existingID)
		switch {
		case err == nil:
			if _, err := tx.ExecContext(ctx, `UPDATE external_imap_messages SET local_message_id=?,updated_at=? WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`,
				existingID, now, account.ID, folder, item.UIDValidity, item.UID); err != nil {
				return "", false, err
			}
			if err := tx.Commit(); err != nil {
				return "", false, err
			}
			committed = true
			return existingID, true, nil
		case !errors.Is(err, sql.ErrNoRows):
			return "", false, err
		}
		if dedupeAnyCopy {
			// 「所有邮件」再兜一层：早期版本导入的副本可能没有映射行（切换过
			// 存储模式、手工清理过），只按映射找不到它们。只认本账号镜像文件夹
			// 里的副本：本地 Sent/Inbox 里恰好同 Message-ID 的信（例如发给自己
			// 外部地址）不能被认领，否则它带着映射从本地视图和计数里消失。
			var anyID string
			err := tx.QueryRowContext(ctx, `SELECT m.id FROM messages m
				WHERE m.mailbox_id=? AND m.message_id=?
					AND EXISTS (SELECT 1 FROM external_imap_folder_states efs WHERE efs.account_id=? AND efs.local_folder_id=m.folder_id)
				ORDER BY m.received_at DESC, id LIMIT 1`,
				msg.MailboxID, msg.MessageID, account.ID).Scan(&anyID)
			switch {
			case err == nil:
				if _, err := tx.ExecContext(ctx, `UPDATE external_imap_messages SET local_message_id=?,updated_at=? WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`,
					anyID, now, account.ID, folder, item.UIDValidity, item.UID); err != nil {
					return "", false, err
				}
				if err := tx.Commit(); err != nil {
					return "", false, err
				}
				committed = true
				return anyID, true, nil
			case !errors.Is(err, sql.ErrNoRows):
				return "", false, err
			}
		}
		if dedupeByMessageID {
			// UIDVALIDITY 重置后的重扫只在同文件夹内去重：同一文件夹里两封不同
			// 邮件复用同一个 Message-ID（营销邮件、坏客户端）不能吞掉一封。
			var sameFolderID string
			err := tx.QueryRowContext(ctx, `SELECT id FROM messages WHERE mailbox_id=? AND folder_id=? AND message_id=? LIMIT 1`,
				msg.MailboxID, msg.FolderID, msg.MessageID).Scan(&sameFolderID)
			switch {
			case err == nil:
				if _, err := tx.ExecContext(ctx, `UPDATE external_imap_messages SET local_message_id=?,updated_at=? WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`,
					sameFolderID, now, account.ID, folder, item.UIDValidity, item.UID); err != nil {
					return "", false, err
				}
				if err := tx.Commit(); err != nil {
					return "", false, err
				}
				committed = true
				// 同一个文件夹里的去重：位置本来就对，不需要再按收件箱到达处理。
				return "", false, nil
			case !errors.Is(err, sql.ErrNoRows):
				return "", false, err
			}
		}
	}
	id, err := a.insertMessageWithDB(ctx, tx, msg, attachments)
	if err != nil {
		return "", false, err
	}
	// 附件文件已经落盘；从这里往后任何失败都要由 defer 回收它们。
	createdMessageID = id
	_, err = tx.ExecContext(ctx, `UPDATE external_imap_messages SET local_message_id=?,updated_at=? WHERE account_id=? AND remote_folder=? AND uid_validity=? AND uid=?`, id, now, account.ID, folder, item.UIDValidity, item.UID)
	if err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	committed = true
	return id, false, nil
}

func (a *App) finishExternalIMAPRun(ctx context.Context, run ExternalIMAPSyncRun, status string, err error) (ExternalIMAPSyncRun, error) {
	// 收尾写库不能用会被取消的 ctx：关机/超时把同步打断后，这些 UPDATE 会
	// 全部失败，同步记录永远停在 running，账号的 last_status 也不再更新。
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ctx = finishCtx
	run.Status = status
	if err != nil {
		run.Error = trimExternalIMAPError(err.Error())
	}
	finished := a.now().UTC()
	run.FinishedAt = &finished
	if _, execErr := a.db.ExecContext(ctx, `UPDATE external_imap_sync_runs SET status=?,imported=?,skipped=?,failed=?,error=?,finished_at=? WHERE id=?`,
		run.Status, run.Imported, run.Skipped, run.Failed, run.Error, finished.Format(time.RFC3339Nano), run.ID); execErr != nil {
		// 这里失败就意味着 run 永远停在 running，必须留下可追踪的日志。
		a.log.Warn("failed to finish external imap sync run", "run", run.ID, "account", run.AccountID, "status", run.Status, "error", execErr)
	}
	lastStatus := status
	lastErrorText := run.Error
	if status == "failed" {
		lastStatus = "error"
		if externalIMAPOAuthErrorNeedsReauth(err) {
			lastStatus = "reauth"
			lastErrorText = externalIMAPReauthMessage
		}
	}
	if _, execErr := a.db.ExecContext(ctx, `UPDATE external_imap_accounts SET last_sync_at=?,last_status=?,last_error=?,updated_at=? WHERE id=?`,
		finished.Format(time.RFC3339Nano), lastStatus, lastErrorText, finished.Format(time.RFC3339Nano), run.AccountID); execErr != nil {
		// 失败时账号的 last_status 不再更新，UI 会一直显示旧的同步结果。
		a.log.Warn("failed to update external imap account sync status", "account", run.AccountID, "status", lastStatus, "error", execErr)
	}
	if run.Imported > 0 {
		// The account names the mailbox the messages landed in, so only that mailbox's
		// audience needs waking rather than every open stream.
		var mailboxID string
		if scanErr := a.db.QueryRowContext(ctx, `SELECT mailbox_id FROM external_imap_accounts WHERE id=?`, run.AccountID).Scan(&mailboxID); scanErr != nil {
			a.log.Warn("failed to resolve external IMAP sync audience", "account", run.AccountID, "error", scanErr)
			a.publishSyncEventToAll()
		} else {
			a.publishSyncEventForMailboxes(ctx, []string{mailboxID})
		}
	}
	return run, err
}

func scanExternalIMAPSyncRun(row externalIMAPScanner) (ExternalIMAPSyncRun, error) {
	var run ExternalIMAPSyncRun
	var started, finished sql.NullString
	if err := row.Scan(&run.ID, &run.AccountID, &run.Folder, &run.Status, &run.Imported, &run.Skipped, &run.Failed, &run.Error, &started, &finished); err != nil {
		return run, err
	}
	if started.Valid && strings.TrimSpace(started.String) != "" {
		run.StartedAt = parseTime(started.String)
	}
	if finished.Valid && strings.TrimSpace(finished.String) != "" {
		t := parseTime(finished.String)
		run.FinishedAt = &t
	}
	return run, nil
}

func trimExternalIMAPError(value string) string {
	value = strings.TrimSpace(value)
	if len(value) > 500 {
		return value[:500]
	}
	return value
}

func (a *App) plaintextIMAPAllowed(host string) bool {
	return a.config().ExternalIMAPAllowInsecure || isLoopbackHost(host)
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// externalIMAPStripFolderPrefix 去掉 Gmail 的 [Gmail]/[Google Mail] 层级前缀。
// 显示名早就在剥，但 Role 判定以前直接拿原名比，导致 [Gmail]/垃圾邮件 被当成
// 普通自定义文件夹，侧栏图标退化成默认图标。
func externalIMAPStripFolderPrefix(name string) string {
	for _, prefix := range []string{"[Gmail]/", "[Google Mail]/"} {
		if strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix)) {
			return strings.TrimSpace(name[len(prefix):])
		}
	}
	return name
}

// externalIMAPFolderRoleFromAttrs 优先用 SPECIAL-USE 属性定角色。
// 属性比名字可靠：中文界面/本地化文件夹名不会影响 \Junk、\Trash 等标记。
func externalIMAPFolderRoleFromAttrs(attrs []imap.MailboxAttr) string {
	for _, attr := range attrs {
		switch attr {
		case imap.MailboxAttrJunk:
			return "Spam"
		case imap.MailboxAttrTrash:
			return "Trash"
		case imap.MailboxAttrSent:
			return "Sent"
		case imap.MailboxAttrDrafts:
			return "Drafts"
		case imap.MailboxAttrArchive:
			return "Archive"
		}
	}
	return ""
}

func normalizeExternalIMAPFolderName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "inbox", "收件箱":
		return "Inbox"
	case "sent", "sent items", "sent messages", "已发送", "已发邮件", "已发送邮件":
		return "Sent"
	case "drafts", "draft", "草稿", "草稿箱":
		return "Drafts"
	case "archive", "archives", "存档", "归档", "已归档":
		return "Archive"
	case "spam", "junk", "junk email", "垃圾邮件", "垃圾箱", "广告邮件":
		return "Spam"
	case "trash", "deleted", "deleted items", "已删除", "已删除邮件", "回收站":
		return "Trash"
	default:
		folder, err := normalizeCustomFolderName(name)
		if err != nil {
			return "Imported"
		}
		return folder
	}
}

func encodeExternalRemoteID(folder string, uid uint32) string {
	return base64.RawURLEncoding.EncodeToString([]byte(folder + "\x00" + strconv.FormatUint(uint64(uid), 10)))
}

func decodeExternalRemoteID(w http.ResponseWriter, raw string) (string, uint32, bool) {
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		respondError(w, http.StatusBadRequest, "invalid remote id")
		return "", 0, false
	}
	parts := strings.SplitN(string(data), "\x00", 2)
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" {
		respondError(w, http.StatusBadRequest, "invalid remote id")
		return "", 0, false
	}
	uid, err := strconv.ParseUint(parts[1], 10, 32)
	if err != nil || uid == 0 {
		respondError(w, http.StatusBadRequest, "invalid remote id")
		return "", 0, false
	}
	return parts[0], uint32(uid), true
}

func externalRemoteMessageToMailMessage(account externalIMAPAccountRecord, msg externalIMAPRemoteMessage, includeBody bool) MailMessage {
	id := encodeExternalRemoteID(msg.Folder, msg.UID)
	// MailboxAddress 是「这封信属于哪个地址」，回复时要拿它排除自己。账号的
	// Name 只是显示名（Gmail/QQ 这类），不是邮箱地址；用 Name 会让回复「已发送」
	// 里的邮件时把收件人填成自己。
	mailboxAddress := strings.TrimSpace(account.Username)
	if mailboxAddress == "" {
		mailboxAddress = account.Name
	}
	messageID := msg.MessageID
	if messageID != "" && !strings.HasPrefix(messageID, "<") {
		messageID = "<" + messageID + ">"
	}
	return MailMessage{
		ID:                id,
		MailboxID:         account.MailboxID,
		MailboxAddress:    mailboxAddress,
		FolderID:          msg.Folder,
		Folder:            msg.Folder,
		MessageUID:        id,
		IMAPUID:           int64(msg.UID),
		MessageID:         messageID,
		Subject:           decodeMIMEHeader(msg.Subject),
		From:              msg.From,
		FromName:          msg.FromName,
		To:                msg.To,
		CC:                msg.CC,
		SentAt:            msg.SentAt,
		ReceivedAt:        msg.ReceivedAt,
		Snippet:           msg.Snippet,
		IsRead:            msg.IsRead,
		IsStarred:         msg.IsStarred,
		SizeBytes:         msg.SizeBytes,
		HasAttachments:    includeBody,
		ExternalAccountID: account.ID,
	}
}

func safeExternalEMLFilename(subject string) string {
	name := strings.TrimSpace(subject)
	if name == "" {
		name = "message"
	}
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`\/:*?"<>|`, r) {
			return '-'
		}
		return r
	}, name)
	if len([]rune(name)) > 80 {
		name = string([]rune(name)[:80])
	}
	return name + ".eml"
}

func externalIMAPAttachmentPartsFromBodyStructure(body imap.BodyStructure) []externalIMAPAttachmentPart {
	now := time.Now().UTC()
	items := []externalIMAPAttachmentPart{}
	body.Walk(func(path []int, part imap.BodyStructure) bool {
		single, ok := part.(*imap.BodyStructureSinglePart)
		if !ok {
			return true
		}
		filename := strings.TrimSpace(single.Filename())
		disposition := ""
		if disp := single.Disposition(); disp != nil {
			disposition = strings.ToLower(strings.TrimSpace(disp.Value))
		}
		contentID := normalizeContentID(single.ID)
		contentType := single.MediaType()
		if contentType == "/" || contentType == "" {
			contentType = "application/octet-stream"
		}
		// 正文部件不是附件：没有文件名、不是显式附件、也没有 Content-ID 的
		// text/* 或空部件直接跳过。以前只认 filename/disposition=attachment，
		// 带 Content-ID 的无名内嵌图被整条丢掉，阅读器永远建不出 cid 映射。
		if filename == "" && disposition != "attachment" && contentID == "" &&
			(strings.HasPrefix(strings.ToLower(contentType), "text/") || single.Size == 0) {
			return true
		}
		if filename == "" {
			// 与本地 Maildir 解析保持同一兜底：无名内嵌资源按附件列表展示，
			// 正文里的 cid: 引用靠 ContentID 映射到 ?inline=1。
			filename = "attachment.bin"
		}
		items = append(items, externalIMAPAttachmentPart{
			Attachment: Attachment{
				ID:          encodeExternalIMAPPartID(path),
				Filename:    filename,
				ContentType: contentType,
				ContentID:   contentID,
				SizeBytes:   int64(single.Size),
				CreatedAt:   now,
			},
			Encoding: strings.ToLower(strings.TrimSpace(single.Encoding)),
		})
		return true
	})
	return items
}

func encodeExternalIMAPPartID(path []int) string {
	parts := make([]string, 0, len(path))
	for _, n := range path {
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, ".")
}

func decodeExternalIMAPPartID(value string) ([]int, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "raw" {
		return nil, errors.New("invalid part id")
	}
	rawParts := strings.Split(value, ".")
	path := make([]int, 0, len(rawParts))
	for _, part := range rawParts {
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 {
			return nil, errors.New("invalid part id")
		}
		path = append(path, n)
	}
	return path, nil
}

func decodeExternalIMAPPartData(data []byte, encoding string) ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		compact := strings.NewReplacer("\r", "", "\n", "", " ", "", "\t", "").Replace(string(data))
		decoded := make([]byte, base64.StdEncoding.DecodedLen(len(compact)))
		n, err := base64.StdEncoding.Decode(decoded, []byte(compact))
		if err != nil {
			return nil, err
		}
		return decoded[:n], nil
	case "quoted-printable":
		return io.ReadAll(quotedprintable.NewReader(strings.NewReader(string(data))))
	default:
		return data, nil
	}
}

func (a *App) openExternalIMAPClient(ctx context.Context, account externalIMAPAccountRecord) (externalIMAPClient, error) {
	if err := a.validateExternalIMAPHost(ctx, account.Host); err != nil {
		return nil, err
	}
	addr := net.JoinHostPort(account.Host, strconv.Itoa(account.Port))
	options := &imapclient.Options{
		Dialer:    a.externalIMAPDialer(),
		TLSConfig: &tls.Config{ServerName: account.Host, MinVersion: tls.VersionTLS12},
	}
	var c *imapclient.Client
	var err error
	switch account.TLSMode {
	case externalIMAPTLS:
		c, err = imapclient.DialTLS(addr, options)
	case externalIMAPStartTLS:
		c, err = imapclient.DialStartTLS(addr, options)
	default:
		c, err = imapclient.DialInsecure(addr, options)
	}
	if err != nil {
		return nil, err
	}
	// 腾讯 QQ 邮箱的 IMAP（QQMail XMIMAP4Server）在 greeting 里已经带 CAPABILITY
	// 时不会响应随后的第一个 LOGIN，连接就那样挂着直到超时；必须显式再发一次
	// CAPABILITY 把命令通道打开。其它服务端多这一问也没坏处，失败就继续。
	if _, capErr := c.Capability().Wait(); capErr != nil {
		a.log.Debug("external imap capability probe failed", "host", account.Host, "error", capErr)
	}
	if account.AuthMode == externalIMAPAuthOAuth2 {
		token, err := a.externalIMAPOAuthAccessToken(ctx, account)
		if err != nil {
			c.Close()
			return nil, err
		}
		if err := c.Authenticate(newExternalIMAPXOAUTH2Client(account.Username, token)); err != nil {
			c.Close()
			return nil, fmt.Errorf("oauth xoauth2 authenticate failed: %w", err)
		}
	} else {
		password, err := a.decryptExternalIMAPPassword(account.PasswordCiphertext)
		if err != nil {
			c.Close()
			return nil, err
		}
		if err := c.Login(account.Username, password).Wait(); err != nil {
			c.Close()
			return nil, err
		}
	}
	return &goExternalIMAPClient{client: c, maxMessageBytes: a.externalIMAPMaxMessageBytes(), headerOnly: externalIMAPNeedsHeaderFetch(account.Host)}, nil
}

type externalIMAPXOAUTH2Client struct {
	username string
	token    string
}

func newExternalIMAPXOAUTH2Client(username, token string) externalIMAPXOAUTH2Client {
	return externalIMAPXOAUTH2Client{username: username, token: token}
}

func (c externalIMAPXOAUTH2Client) Start() (string, []byte, error) {
	return "XOAUTH2", externalIMAPXOAUTH2Response(c.username, c.token), nil
}

func (c externalIMAPXOAUTH2Client) Next(challenge []byte) ([]byte, error) {
	return []byte{}, nil
}

func externalIMAPXOAUTH2Response(username, token string) []byte {
	return []byte("user=" + username + "\x01auth=Bearer " + token + "\x01\x01")
}

func (a *App) externalIMAPOAuthAccessToken(ctx context.Context, account externalIMAPAccountRecord) (string, error) {
	access, err := a.decryptExternalIMAPPassword(account.OAuthAccessTokenCiphertext)
	if err != nil {
		return "", err
	}
	var expiry time.Time
	var expiryRaw sql.NullString
	if err := a.db.QueryRowContext(ctx, `SELECT oauth_expiry FROM external_imap_accounts WHERE id=?`, account.ID).Scan(&expiryRaw); err != nil && !errors.Is(err, sql.ErrNoRows) {
		// 读不到过期时间不能当成「永不过期」：access token 过期后会一直拿旧的
		// 去连，每次失败又不会触发刷新。
		return "", fmt.Errorf("failed to load oauth expiry: %w", err)
	}
	if expiryRaw.Valid && strings.TrimSpace(expiryRaw.String) != "" {
		expiry = parseTime(expiryRaw.String)
	}
	if expiry.IsZero() || expiry.After(a.now().Add(2*time.Minute)) || account.OAuthRefreshTokenCiphertext == "" {
		return access, nil
	}
	refresh, err := a.decryptExternalIMAPPassword(account.OAuthRefreshTokenCiphertext)
	if err != nil {
		return "", err
	}
	conf, _, err := a.externalIMAPOAuthConfig(account.OAuthProvider)
	if err != nil {
		return "", err
	}
	token, err := conf.TokenSource(ctx, &oauth2.Token{AccessToken: access, RefreshToken: refresh, Expiry: expiry}).Token()
	if err != nil {
		// 只有重新授权能修复的失败要带上类型：同步链路据此把账号标成
		// reauth 并停止每 5 分钟重试，UI 也能显示「重新授权」入口。
		if externalIMAPOAuthErrorNeedsReauth(err) {
			return "", &externalIMAPReauthError{err: err}
		}
		return "", err
	}
	accessCipher, err := a.encryptExternalIMAPPassword(token.AccessToken)
	if err != nil {
		return "", err
	}
	refreshCipher := account.OAuthRefreshTokenCiphertext
	if token.RefreshToken != "" && token.RefreshToken != refresh {
		refreshCipher, err = a.encryptExternalIMAPPassword(token.RefreshToken)
		if err != nil {
			return "", err
		}
	}
	expiryText := ""
	if !token.Expiry.IsZero() {
		expiryText = token.Expiry.UTC().Format(time.RFC3339Nano)
	}
	// CAS：只覆盖读到的那份 access token 还没被别人换掉的行，避免并发刷新
	// 交错写回旧值（刷新 token 会轮换，写回旧值等于把账号锁死）。
	res, execErr := a.db.ExecContext(ctx, `UPDATE external_imap_accounts SET oauth_access_token_ciphertext=?,oauth_refresh_token_ciphertext=?,oauth_expiry=?,updated_at=? WHERE id=? AND oauth_access_token_ciphertext=?`,
		accessCipher, refreshCipher, expiryText, a.now().UTC().Format(time.RFC3339Nano), account.ID, account.OAuthAccessTokenCiphertext)
	if execErr != nil {
		// 写不进新 token 不算致命：本次已经拿到可用 token，下一轮会再刷一次。
		a.log.Warn("failed to persist refreshed oauth token", "account", account.ID, "error", execErr)
	} else if affected, affectedErr := res.RowsAffected(); affectedErr == nil && affected == 0 {
		a.log.Info("refreshed oauth token not persisted: account credentials changed concurrently", "account", account.ID)
	}
	return token.AccessToken, nil
}

type goExternalIMAPClient struct {
	client *imapclient.Client
	// headerOnly 为 true 时不再请求 ENVELOPE，改用 BODY.PEEK[HEADER.FIELDS ...]。
	// 腾讯 QQ 的 ENVELOPE 里带未转义的引号/控制字符，go-imap 解析会报
	// "expected ')', got ..." 并直接废掉整条连接。
	headerOnly bool
	// 单封邮件允许整封载入内存的上限。UI 的 FetchRaw/FetchPart 也要走这个闸门：
	// 只给同步循环加限制挡不住「打开一封 2GB 的远端邮件」。
	maxMessageBytes int64
}

func (c *goExternalIMAPClient) Close() error {
	if c.client == nil {
		return nil
	}
	_ = c.client.Logout().Wait()
	return c.client.Close()
}

func (c *goExternalIMAPClient) ListFolders(ctx context.Context) ([]externalIMAPRemoteFolder, error) {
	caps := c.client.Caps()
	var options *imap.ListOptions
	if caps.Has(imap.CapIMAP4rev2) || caps.Has(imap.CapListStatus) {
		options = &imap.ListOptions{ReturnStatus: &imap.StatusOptions{NumMessages: true, NumUnseen: true, UIDValidity: true}}
	}
	list, err := c.client.List("", "*", options).Collect()
	if err != nil && options != nil {
		// Some Outlook/Exchange IMAP deployments advertise extended LIST
		// capabilities but reject LIST RETURN (STATUS ...) with
		// "BAD Command Argument Error. 12". Fall back to a plain LIST and
		// fetch counts with STATUS separately.
		options = nil
		list, err = c.client.List("", "*", nil).Collect()
	}
	if err != nil {
		return nil, err
	}
	folders := []externalIMAPRemoteFolder{}
	for _, item := range list {
		if strings.TrimSpace(item.Mailbox) == "" || mailboxHasNoSelect(item.Attrs) {
			continue
		}
		f := externalIMAPRemoteFolder{Name: item.Mailbox, Role: externalIMAPFolderRoleFromAttrs(item.Attrs)}
		if f.Role == "" {
			// Gmail 的垃圾邮件叫 [Gmail]/垃圾邮件，名字归一化认不出来；先剥前缀。
			f.Role = normalizeExternalIMAPFolderName(externalIMAPStripFolderPrefix(item.Mailbox))
		}
		// Gmail 的 \All（「所有邮件」）把 INBOX/Sent 的邮件再列一遍，
		// 导入时必须跨文件夹按 Message-ID 去重，否则每封本地存两份。
		if mailboxHasAttr(item.Attrs, imap.MailboxAttrAll) || externalIMAPFolderIsAllMail(f) {
			f.Role = externalIMAPFolderRoleAll
		}
		if item.Status != nil {
			if item.Status.NumMessages != nil {
				f.TotalCount = int(*item.Status.NumMessages)
			}
			if item.Status.NumUnseen != nil {
				f.UnreadCount = int(*item.Status.NumUnseen)
			}
			f.UIDValidity = item.Status.UIDValidity
		}
		if strings.EqualFold(item.Mailbox, "INBOX") {
			f.Name = "INBOX"
		}
		folders = append(folders, f)
	}
	if options == nil {
		statusOptions := &imap.StatusOptions{NumMessages: true, NumUnseen: true, UIDValidity: true}
		for i := range folders {
			status, err := c.client.Status(folders[i].Name, statusOptions).Wait()
			if err != nil {
				continue
			}
			if status.NumMessages != nil {
				folders[i].TotalCount = int(*status.NumMessages)
			}
			if status.NumUnseen != nil {
				folders[i].UnreadCount = int(*status.NumUnseen)
			}
			folders[i].UIDValidity = status.UIDValidity
		}
	}
	if len(folders) == 0 {
		folders = append(folders, externalIMAPRemoteFolder{Name: "INBOX", Role: "Inbox"})
	}
	return folders, nil
}

// externalIMAPFolderIsAllMail 判断是不是 Gmail 的「所有邮件」。
// 不能只看 \All：部分服务器（含中文界面的 Gmail）LIST 不带 SPECIAL-USE，
// 只回名字，靠属性判断会退化成普通文件夹，于是每封邮件在本地存两份。
func externalIMAPFolderIsAllMail(folder externalIMAPRemoteFolder) bool {
	if folder.Role == externalIMAPFolderRoleAll {
		return true
	}
	name := strings.ToLower(strings.TrimSpace(externalIMAPFolderDisplayName(folder.Name)))
	switch name {
	case "all mail", "all", "所有邮件", "所有邮件夹", "全部邮件":
		return true
	}
	return false
}

func mailboxHasAttr(attrs []imap.MailboxAttr, want imap.MailboxAttr) bool {
	// 属性值是单个反斜杠加名字，必须和库里的常量比；写成原始字符串里的两个
	// 反斜杠会永远匹配不上。
	for _, attr := range attrs {
		if strings.EqualFold(string(attr), string(want)) {
			return true
		}
	}
	return false
}

func mailboxHasNoSelect(attrs []imap.MailboxAttr) bool {
	return mailboxHasAttr(attrs, imap.MailboxAttrNoSelect) || mailboxHasAttr(attrs, imap.MailboxAttrNonExistent)
}

func (c *goExternalIMAPClient) FetchSummaries(ctx context.Context, folder string, query string, cursor string, limit int, filter string) ([]externalIMAPRemoteMessage, string, int, error) {
	selected, err := c.client.Select(folder, nil).Wait()
	if err != nil {
		return nil, "", 0, err
	}
	if limit != 20 && limit != 30 && limit != 50 {
		limit = externalIMAPMaxFetch
	}
	if selected.NumMessages == 0 {
		return nil, "", 0, nil
	}
	maxUID := uint32(0)
	if strings.TrimSpace(cursor) != "" {
		parsed, _ := strconv.ParseUint(strings.TrimPrefix(cursor, "uid:"), 10, 32)
		maxUID = uint32(parsed)
	}
	if maxUID == 0 {
		if selected.UIDNext == 0 {
			return nil, "", 0, nil
		}
		maxUID = uint32(selected.UIDNext - 1)
	}
	query = strings.TrimSpace(query)
	base := externalIMAPSummarySearchCriteria(query, filter)
	totalCount := int(selected.NumMessages)
	// 计数必须与列表用同一套条件：只看 Text 会让「未读/星标」筛选后的总数
	// 仍是整箱数量，页脚出现不存在的页。
	if query != "" || len(base.Flag) > 0 || len(base.NotFlag) > 0 {
		totalData, err := c.client.UIDSearch(base, c.uidSearchAllOptions()).Wait()
		if err != nil {
			return nil, "", 0, err
		}
		totalCount = staticUIDSetCount(totalData.All)
	}
	criteria := base
	var uidRange imap.UIDSet
	uidRange.AddRange(1, imap.UID(maxUID))
	criteria.UID = []imap.UIDSet{uidRange}
	data, err := c.client.UIDSearch(criteria, c.uidSearchAllOptions()).Wait()
	if err != nil {
		return nil, "", 0, err
	}
	uids := boundedSearchUIDs(data.All, limit+1, true)
	if len(uids) == 0 {
		return nil, "", totalCount, nil
	}
	hasMore := len(uids) > limit
	if hasMore {
		uids = uids[:limit]
	}
	var set imap.UIDSet
	set.AddNum(uids...)
	// headerOnly 的服务商（qq.com/163.com/126.com/yeah.net）的 ENVELOPE 里带
	// 未转义引号与控制字符，go-imap 会报 `expected ')'` 并废掉整条连接，所以
	// 这里和 FetchNew/FetchRaw 一样改取 HEADER.FIELDS，并且把抓回的 header
	// 交给解析器，别再丢掉。
	headerSection := &imap.FetchItemBodySection{Peek: true, Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"From", "To", "Cc", "Subject", "Date", "Message-ID"}}
	fetchOptions := &imap.FetchOptions{UID: true, Flags: true, InternalDate: true, RFC822Size: true}
	if c.headerOnly {
		fetchOptions.BodySection = []*imap.FetchItemBodySection{headerSection}
	} else {
		fetchOptions.Envelope = true
	}
	messages, err := collectFetchBuffersLimited(c.client.Fetch(set, fetchOptions), c.maxMessageBytes)
	if err != nil {
		return nil, "", 0, err
	}
	out := []externalIMAPRemoteMessage{}
	for _, message := range messages {
		if c.headerOnly {
			out = append(out, fetchBufferHeadersToExternalMessage(folder, selected.UIDValidity, message, message.FindBodySection(headerSection)))
			continue
		}
		out = append(out, fetchBufferToExternalMessage(folder, selected.UIDValidity, message, nil))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID > out[j].UID })
	next := ""
	if hasMore {
		last := uint32(uids[len(uids)-1])
		if last > 1 {
			next = "uid:" + strconv.FormatUint(uint64(last-1), 10)
		}
	}
	return out, next, totalCount, nil
}

func staticUIDSetCount(numSet imap.NumSet) int {
	uidSet, ok := numSet.(imap.UIDSet)
	if !ok || uidSet.Dynamic() {
		return 0
	}
	total := uint64(0)
	for _, uidRange := range uidSet {
		if uidRange.Start == 0 || uidRange.Stop < uidRange.Start {
			continue
		}
		total += uint64(uidRange.Stop-uidRange.Start) + 1
	}
	maxInt := uint64(^uint(0) >> 1)
	if total > maxInt {
		return int(maxInt)
	}
	return int(total)
}

func (c *goExternalIMAPClient) FetchNew(ctx context.Context, folder string, afterUID uint32, limit int) ([]externalIMAPRemoteMessage, error) {
	selected, err := c.client.Select(folder, nil).Wait()
	if err != nil {
		return nil, err
	}
	if afterUID == ^uint32(0) {
		return nil, nil
	}
	if selected.NumMessages == 0 || selected.UIDNext <= imap.UID(afterUID+1) {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	var searchRange imap.UIDSet
	searchRange.AddRange(imap.UID(afterUID+1), selected.UIDNext-1)
	data, err := c.client.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{searchRange}}, c.uidSearchAllOptions()).Wait()
	if err != nil {
		return nil, err
	}
	uids := boundedSearchUIDs(data.All, limit, false)
	if len(uids) == 0 {
		return nil, nil
	}
	var set imap.UIDSet
	set.AddNum(uids...)
	// 先只拉元数据（含 RFC822Size），再决定哪些信整封下载。
	// 以前这里对整批 100 封直接 BODY.PEEK[]，碰上大附件就是几百 MB 同时驻留。
	headerSection := &imap.FetchItemBodySection{Peek: true, Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"From", "To", "Cc", "Subject", "Date", "Message-ID"}}
	metaOptions := &imap.FetchOptions{UID: true, Flags: true, InternalDate: true, RFC822Size: true}
	if c.headerOnly {
		metaOptions.BodySection = []*imap.FetchItemBodySection{headerSection}
	} else {
		metaOptions.Envelope = true
	}
	meta, err := c.client.Fetch(set, metaOptions).Collect()
	if err != nil {
		return nil, err
	}
	// 正文内联阈值不能高于单封上限：否则一封超过 maxMessageBytes 的邮件会先被
	// 整封读进内存，再在下面按大小跳过，等于白下载还可能撑爆进程。
	inlineLimit := int64(externalIMAPInlineBodyMaxBytes)
	if c.maxMessageBytes > 0 && c.maxMessageBytes < inlineLimit {
		inlineLimit = c.maxMessageBytes
	}
	inlineUIDs := externalIMAPInlineBodyUIDs(meta, inlineLimit)
	bodies := make(map[imap.UID][]byte, len(meta))
	if staticUIDSetCount(inlineUIDs) > 0 {
		bodySection := &imap.FetchItemBodySection{Peek: true}
		withBody, err := collectFetchBuffersLimited(c.client.Fetch(inlineUIDs, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{bodySection}}), inlineLimit)
		if err != nil {
			return nil, err
		}
		for _, message := range withBody {
			if raw := message.FindBodySection(bodySection); raw != nil {
				bodies[message.UID] = raw
			}
		}
	}
	out := []externalIMAPRemoteMessage{}
	for _, message := range meta {
		// 超过阈值的信这里不带正文，同步循环会用 FetchRaw 一封一封取。
		if c.headerOnly {
			out = append(out, fetchBufferHeadersToExternalMessage(folder, selected.UIDValidity, message, message.FindBodySection(headerSection)))
			continue
		}
		out = append(out, fetchBufferToExternalMessage(folder, selected.UIDValidity, message, bodies[message.UID]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UID < out[j].UID })
	return out, nil
}

// externalIMAPInlineBodyUIDs 挑出体积在阈值内的邮件，允许批量连正文一起取。
// 超过阈值的留给逐封 FetchRaw，避免整批大附件把进程内存顶穿。
func externalIMAPInlineBodyUIDs(meta []*imapclient.FetchMessageBuffer, maxBytes int64) imap.UIDSet {
	var set imap.UIDSet
	for _, message := range meta {
		if message == nil {
			continue
		}
		if maxBytes > 0 && message.RFC822Size > maxBytes {
			continue
		}
		set.AddNum(message.UID)
	}
	return set
}

func (c *goExternalIMAPClient) uidSearchAllOptions() *imap.SearchOptions {
	caps := c.client.Caps()
	if caps.Has(imap.CapIMAP4rev2) || caps.Has(imap.CapESearch) {
		return &imap.SearchOptions{ReturnAll: true}
	}
	return nil
}

// staticSearchUIDSet 取 SEARCH 结果里的静态 UID 集合。
// ESEARCH 服务端（Gmail 等）在零命中时只回 `* ESEARCH (TAG "…") UID`，
// 不带 ALL 数据项，此时 data.All 是 nil——那是「没有一封命中」，不是错误。
func staticSearchUIDSet(data *imap.SearchData, kind string) (imap.UIDSet, error) {
	if data == nil {
		return nil, fmt.Errorf("external imap %s search returned no data", kind)
	}
	if data.All == nil {
		return imap.UIDSet{}, nil
	}
	set, ok := data.All.(imap.UIDSet)
	if !ok || set.Dynamic() {
		return nil, fmt.Errorf("external imap %s search returned non-static uid set", kind)
	}
	return set, nil
}

// boundedSearchUIDs reads only the requested edge of a possibly large,
// range-compressed SEARCH result. SEARCH results are always static UID sets.
func boundedSearchUIDs(numSet imap.NumSet, limit int, newestFirst bool) []imap.UID {
	uidSet, ok := numSet.(imap.UIDSet)
	if !ok || uidSet.Dynamic() || limit <= 0 {
		return nil
	}
	uids := make([]imap.UID, 0, min(limit, len(uidSet)))
	appendRange := func(start, stop imap.UID, descending bool) bool {
		if start == 0 || stop == 0 {
			return false
		}
		if descending {
			for uid := stop; ; uid-- {
				uids = append(uids, uid)
				if len(uids) == limit || uid == start {
					break
				}
			}
		} else {
			for uid := start; ; uid++ {
				uids = append(uids, uid)
				if len(uids) == limit || uid == stop {
					break
				}
			}
		}
		return len(uids) == limit
	}
	if newestFirst {
		for i := len(uidSet) - 1; i >= 0; i-- {
			if appendRange(uidSet[i].Start, uidSet[i].Stop, true) {
				break
			}
		}
	} else {
		for _, uidRange := range uidSet {
			if appendRange(uidRange.Start, uidRange.Stop, false) {
				break
			}
		}
	}
	return uids
}

var errExternalIMAPMessageTooLarge = errors.New("external imap message exceeds size limit")

// collectFetchBuffersLimited 替代 Collect：先看服务器声明的 literal 大小，
// 超过上限立即拒绝，再 LimitReader 读取。恶意 IMAP 服务器可以声明 RFC822.SIZE=1
// 却返回几 GB 的 literal，Collect 会直接 io.ReadAll 把进程打爆。
func collectFetchBuffersLimited(cmd *imapclient.FetchCommand, maxBytes int64) ([]*imapclient.FetchMessageBuffer, error) {
	var out []*imapclient.FetchMessageBuffer
	for msg := cmd.Next(); msg != nil; msg = cmd.Next() {
		buf := &imapclient.FetchMessageBuffer{SeqNum: msg.SeqNum}
		for item := msg.Next(); item != nil; item = msg.Next() {
			switch value := item.(type) {
			case imapclient.FetchItemDataBodySection:
				if value.Literal == nil {
					continue
				}
				if maxBytes > 0 && value.Literal.Size() > maxBytes {
					_ = cmd.Close()
					return nil, errExternalIMAPMessageTooLarge
				}
				reader := io.Reader(value.Literal)
				if maxBytes > 0 {
					reader = io.LimitReader(value.Literal, maxBytes+1)
				}
				data, err := io.ReadAll(reader)
				if err != nil {
					_ = cmd.Close()
					return nil, err
				}
				if maxBytes > 0 && int64(len(data)) > maxBytes {
					_ = cmd.Close()
					return nil, errExternalIMAPMessageTooLarge
				}
				buf.BodySection = append(buf.BodySection, imapclient.FetchBodySectionBuffer{Section: value.Section, Bytes: data})
			case imapclient.FetchItemDataFlags:
				buf.Flags = value.Flags
			case imapclient.FetchItemDataEnvelope:
				buf.Envelope = value.Envelope
			case imapclient.FetchItemDataInternalDate:
				buf.InternalDate = value.Time
			case imapclient.FetchItemDataRFC822Size:
				buf.RFC822Size = value.Size
			case imapclient.FetchItemDataUID:
				buf.UID = value.UID
			case imapclient.FetchItemDataBodyStructure:
				buf.BodyStructure = value.BodyStructure
			}
		}
		out = append(out, buf)
	}
	return out, cmd.Close()
}

func (c *goExternalIMAPClient) FetchRaw(ctx context.Context, folder string, uid uint32) ([]byte, externalIMAPRemoteMessage, error) {
	selected, err := c.client.Select(folder, nil).Wait()
	if err != nil {
		return nil, externalIMAPRemoteMessage{}, err
	}
	if c.maxMessageBytes > 0 {
		// 先只取 RFC822.SIZE，确认体积再用 BODY[]；否则 Collect() 会在返回前
		// 就把整封读进内存，限制写在后面已经来不及。
		metas, err := c.client.Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{UID: true, RFC822Size: true}).Collect()
		if err != nil {
			return nil, externalIMAPRemoteMessage{}, err
		}
		if len(metas) == 0 {
			return nil, externalIMAPRemoteMessage{}, sql.ErrNoRows
		}
		if metas[0].RFC822Size > c.maxMessageBytes {
			return nil, externalIMAPRemoteMessage{}, errExternalIMAPMessageTooLarge
		}
	}
	bodySection := &imap.FetchItemBodySection{Peek: true}
	fetchOptions := &imap.FetchOptions{UID: true, Flags: true, InternalDate: true, RFC822Size: true, BodySection: []*imap.FetchItemBodySection{bodySection}}
	if !c.headerOnly {
		fetchOptions.Envelope = true
	}
	messages, err := collectFetchBuffersLimited(c.client.Fetch(imap.UIDSetNum(imap.UID(uid)), fetchOptions), c.maxMessageBytes)
	if err != nil {
		return nil, externalIMAPRemoteMessage{}, err
	}
	if len(messages) == 0 {
		return nil, externalIMAPRemoteMessage{}, sql.ErrNoRows
	}
	raw := messages[0].FindBodySection(bodySection)
	return raw, fetchBufferToExternalMessage(folder, selected.UIDValidity, messages[0], raw), nil
}

func (c *goExternalIMAPClient) FetchAttachments(ctx context.Context, folder string, uid uint32) ([]Attachment, error) {
	parts, err := c.fetchAttachmentParts(ctx, folder, uid)
	if err != nil {
		return nil, err
	}
	out := make([]Attachment, 0, len(parts))
	for _, part := range parts {
		out = append(out, part.Attachment)
	}
	return out, nil
}

func (c *goExternalIMAPClient) fetchAttachmentParts(ctx context.Context, folder string, uid uint32) ([]externalIMAPAttachmentPart, error) {
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return nil, err
	}
	messages, err := c.client.Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{
		UID:           true,
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
	}).Collect()
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 || messages[0].BodyStructure == nil {
		return nil, sql.ErrNoRows
	}
	return externalIMAPAttachmentPartsFromBodyStructure(messages[0].BodyStructure), nil
}

func (c *goExternalIMAPClient) FetchPart(ctx context.Context, folder string, uid uint32, partID string) ([]byte, Attachment, error) {
	path, err := decodeExternalIMAPPartID(partID)
	if err != nil {
		return nil, Attachment{}, err
	}
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return nil, Attachment{}, err
	}
	attachments, err := c.fetchAttachmentParts(ctx, folder, uid)
	if err != nil {
		return nil, Attachment{}, err
	}
	var att externalIMAPAttachmentPart
	for _, item := range attachments {
		if item.ID == partID {
			att = item
			break
		}
	}
	if att.ID == "" {
		return nil, Attachment{}, sql.ErrNoRows
	}
	if c.maxMessageBytes > 0 && att.SizeBytes > c.maxMessageBytes {
		return nil, Attachment{}, errExternalIMAPMessageTooLarge
	}
	bodySection := &imap.FetchItemBodySection{Part: path, Peek: true}
	messages, err := collectFetchBuffersLimited(c.client.Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{bodySection}}), c.maxMessageBytes)
	if err != nil {
		return nil, Attachment{}, err
	}
	if len(messages) == 0 {
		return nil, Attachment{}, sql.ErrNoRows
	}
	data := messages[0].FindBodySection(bodySection)
	if data == nil {
		return nil, Attachment{}, sql.ErrNoRows
	}
	data, err = decodeExternalIMAPPartData(data, att.Encoding)
	if err != nil {
		return nil, Attachment{}, err
	}
	att.SizeBytes = int64(len(data))
	return data, att.Attachment, nil
}

func (c *goExternalIMAPClient) SetRead(ctx context.Context, folder string, uid uint32, read bool) error {
	return c.SetReadMany(ctx, folder, []uint32{uid}, read)
}

// SetReadMany 在一个远端文件夹里批量设置/清除 \Seen。批量标记已读（勾选、
// 「全部已读」）必须走这里：逐封 SetRead 会每封 SELECT 一次、开一次连接，
// 几十封就超过请求超时。
func (c *goExternalIMAPClient) SetReadMany(ctx context.Context, folder string, uids []uint32, read bool) error {
	if len(uids) == 0 {
		return nil
	}
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return err
	}
	var set imap.UIDSet
	uidNums := make([]imap.UID, len(uids))
	for i, uid := range uids {
		uidNums[i] = imap.UID(uid)
	}
	set.AddNum(uidNums...)
	op := imap.StoreFlagsDel
	if read {
		op = imap.StoreFlagsAdd
	}
	return c.client.Store(set, &imap.StoreFlags{Op: op, Flags: []imap.Flag{imap.FlagSeen}, Silent: true}, nil).Close()
}

// SetStarredMany 在一个远端文件夹里批量设置/清除 \Flagged。网页点星要么单封
// 要么一批，逐封 STORE 每封都要 SELECT 一次。
func (c *goExternalIMAPClient) SetStarredMany(ctx context.Context, folder string, uids []uint32, starred bool) error {
	if len(uids) == 0 {
		return nil
	}
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return err
	}
	uidNums := make([]imap.UID, len(uids))
	for i, uid := range uids {
		uidNums[i] = imap.UID(uid)
	}
	var set imap.UIDSet
	set.AddNum(uidNums...)
	op := imap.StoreFlagsDel
	if starred {
		op = imap.StoreFlagsAdd
	}
	return c.client.Store(set, &imap.StoreFlags{Op: op, Flags: []imap.Flag{imap.FlagFlagged}, Silent: true}, nil).Close()
}

// fetchFlagUIDs 执行一次标志相关的 SEARCH，并把结果展开成 UID 集合。星标
// 与未读两个回写流程只差检索条件与日志标签。
func (c *goExternalIMAPClient) fetchFlagUIDs(ctx context.Context, folder string, criteria *imap.SearchCriteria, label string) (map[uint32]bool, error) {
	selected, err := c.client.Select(folder, nil).Wait()
	if err != nil {
		return nil, err
	}
	if selected.NumMessages == 0 {
		return map[uint32]bool{}, nil
	}
	data, err := c.client.UIDSearch(criteria, c.uidSearchAllOptions()).Wait()
	if err != nil {
		return nil, err
	}
	set, err := staticSearchUIDSet(data, label)
	if err != nil {
		return nil, err
	}
	out := map[uint32]bool{}
	for _, uidRange := range set {
		if uidRange.Start == 0 || uidRange.Stop < uidRange.Start {
			continue
		}
		for uid := uint64(uidRange.Start); uid <= uint64(uidRange.Stop); uid++ {
			out[uint32(uid)] = true
		}
	}
	return out, nil
}

// FetchFlaggedUIDs 返回该文件夹里所有带 \Flagged 的 UID，星标回写用。
func (c *goExternalIMAPClient) FetchFlaggedUIDs(ctx context.Context, folder string) (map[uint32]bool, error) {
	return c.fetchFlagUIDs(ctx, folder, &imap.SearchCriteria{Flag: []imap.Flag{imap.FlagFlagged}}, "flagged")
}

// FetchUnseenUIDs 返回该文件夹里所有未带 \Seen 的 UID。同步回写已读状态用：
// 只拉未读集合比逐封取 FLAGS 便宜，且在 Gmail / QQ 上都支持。
func (c *goExternalIMAPClient) FetchUnseenUIDs(ctx context.Context, folder string) (map[uint32]bool, error) {
	return c.fetchFlagUIDs(ctx, folder, &imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}, "unseen")
}

// MoveMessage 在远端把一封邮件移到 dest，返回新 UID（服务端支持 UIDPLUS 时）。
// go-imap 在不支持 MOVE 的服务端会自动降级 COPY + STORE \Deleted + EXPUNGE。
func (c *goExternalIMAPClient) MoveMessage(ctx context.Context, folder string, uid uint32, dest string) (uint32, uint32, bool, error) {
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return 0, 0, false, err
	}
	data, err := c.client.Move(imap.UIDSetNum(imap.UID(uid)), dest).Wait()
	if err != nil {
		return 0, 0, false, err
	}
	if data != nil {
		if uidSet, ok := data.DestUIDs.(imap.UIDSet); ok {
			if nums, ok := uidSet.Nums(); ok && len(nums) > 0 {
				return uint32(nums[0]), data.UIDValidity, true, nil
			}
		}
	}
	return 0, 0, false, nil
}

// MoveMessages 批量移动同文件夹的多封邮件，返回目标文件夹里的新 UID（顺序与
// 输入一致，服务端给 COPYUID 时才拿得到）。
func (c *goExternalIMAPClient) MoveMessages(ctx context.Context, folder string, uids []uint32, dest string) ([]uint32, uint32, error) {
	if len(uids) == 0 {
		return nil, 0, nil
	}
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return nil, 0, err
	}
	imapUIDs := make([]imap.UID, 0, len(uids))
	for _, uid := range uids {
		imapUIDs = append(imapUIDs, imap.UID(uid))
	}
	data, err := c.client.Move(imap.UIDSetNum(imapUIDs...), dest).Wait()
	if err != nil {
		return nil, 0, err
	}
	if data != nil {
		if uidSet, ok := data.DestUIDs.(imap.UIDSet); ok {
			if nums, ok := uidSet.Nums(); ok {
				out := make([]uint32, 0, len(nums))
				for _, uid := range nums {
					out = append(out, uint32(uid))
				}
				return out, data.UIDValidity, nil
			}
		}
	}
	return nil, 0, nil
}

// deleteRemoteUIDs 彻底删除同文件夹的多封邮件：打 \Deleted 再 EXPUNGE。
// 有 UIDPLUS 就用 UID EXPUNGE，避免把同文件夹里别的客户端标删的邮件一起清掉。
func (c *goExternalIMAPClient) deleteRemoteUIDs(ctx context.Context, folder string, uids []uint32) error {
	if _, err := c.client.Select(folder, nil).Wait(); err != nil {
		return err
	}
	imapUIDs := make([]imap.UID, 0, len(uids))
	for _, uid := range uids {
		imapUIDs = append(imapUIDs, imap.UID(uid))
	}
	set := imap.UIDSetNum(imapUIDs...)
	if err := c.client.Store(set, &imap.StoreFlags{Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagDeleted}}, nil).Close(); err != nil {
		return err
	}
	if c.client.Caps().Has(imap.CapUIDPlus) {
		return c.client.UIDExpunge(set).Close()
	}
	return c.client.Expunge().Close()
}

// DeleteMessages 批量彻底删除同文件夹的多封邮件。
func (c *goExternalIMAPClient) DeleteMessages(ctx context.Context, folder string, uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	return c.deleteRemoteUIDs(ctx, folder, uids)
}

// DeleteMessage 从远端彻底删掉一封邮件。
func (c *goExternalIMAPClient) DeleteMessage(ctx context.Context, folder string, uid uint32) error {
	return c.deleteRemoteUIDs(ctx, folder, []uint32{uid})
}

// externalIMAPMirrorFolderNameForRole 把「Spam/Trash/Archive」这种系统角色换成
// 外部账号镜像出来的本地文件夹名。外部视图里点「移入垃圾邮件」如果直接建一个
// 叫 Spam 的普通文件夹，邮件就会掉进外部视图看不到的地方：列表只认镜像文件夹。
//
// 角色解析复用 externalIMAPRemoteFolderForLocal：它除了读快照 Role，还带 QQ
// 回收站（不带 SPECIAL-USE、名字是 Deleted Messages）的名字回退。以前这里只
// 比 Role，同一台 QQ 账号「删除」能成功（走名字回退），「移入回收站/归档」
// 却报「只能移到镜像文件夹」。
func (a *App) externalIMAPMirrorFolderNameForRole(ctx context.Context, accountID, role string) (string, bool) {
	if strings.TrimSpace(accountID) == "" || strings.TrimSpace(role) == "" {
		return "", false
	}
	remote, ok := a.externalIMAPRemoteFolderForLocal(ctx, accountID, "", role)
	if !ok {
		return "", false
	}
	var localFolderID string
	if err := a.db.QueryRowContext(ctx, `SELECT local_folder_id FROM external_imap_folder_states WHERE account_id=? AND remote_folder=?`, accountID, remote).Scan(&localFolderID); err != nil || strings.TrimSpace(localFolderID) == "" {
		return "", false
	}
	var name string
	if err := a.db.QueryRowContext(ctx, `SELECT name FROM folders WHERE id=?`, localFolderID).Scan(&name); err != nil || strings.TrimSpace(name) == "" {
		return "", false
	}
	return name, true
}

// externalIMAPNeedsHeaderFetch：这些服务端的 ENVELOPE 不可靠，改拉头部字段。
func externalIMAPNeedsHeaderFetch(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	for _, suffix := range []string{"qq.com", "163.com", "126.com", "yeah.net"} {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// externalIMAPMessageFlags 从 FETCH FLAGS 取已读/星标。远端直连列表以前只认
// \\Seen，星标视图与列表上的星号永远是空的。
func externalIMAPMessageFlags(flags []imap.Flag) (isRead, isStarred bool) {
	for _, flag := range flags {
		switch flag {
		case imap.FlagSeen:
			isRead = true
		case imap.FlagFlagged:
			isStarred = true
		}
	}
	return isRead, isStarred
}

// externalIMAPSummarySearchCriteria 把列表筛选翻成 IMAP SEARCH 条件。远端直连
// 模式原来完全不读 filter，星标/附件筛选只能过滤当前页，未读也只过滤当前页。
// 附件数无法用 SEARCH 表达（要 BODYSTRUCTURE），由前端在远端模式不提供该项。
func externalIMAPSummarySearchCriteria(query, filter string) *imap.SearchCriteria {
	criteria := &imap.SearchCriteria{}
	if q := strings.TrimSpace(query); q != "" {
		criteria.Text = []string{q}
	}
	switch strings.ToLower(strings.TrimSpace(filter)) {
	case "unread":
		criteria.NotFlag = []imap.Flag{imap.FlagSeen}
	case "starred":
		criteria.Flag = []imap.Flag{imap.FlagFlagged}
	}
	return criteria
}

func fetchBufferHeadersToExternalMessage(folder string, uidValidity uint32, msg *imapclient.FetchMessageBuffer, header []byte) externalIMAPRemoteMessage {
	out := externalIMAPRemoteMessage{Folder: folder, UIDValidity: uidValidity, UID: uint32(msg.UID), ReceivedAt: time.Now().UTC()}
	if !msg.InternalDate.IsZero() {
		out.ReceivedAt = msg.InternalDate
	}
	out.SizeBytes = msg.RFC822Size
	out.IsRead, out.IsStarred = externalIMAPMessageFlags(msg.Flags)
	if len(header) > 0 {
		if parsed, err := mail.ReadMessage(bytes.NewReader(header)); err == nil {
			decoder := new(mime.WordDecoder)
			if subject, err := decoder.DecodeHeader(parsed.Header.Get("Subject")); err == nil {
				out.Subject = subject
			} else {
				out.Subject = parsed.Header.Get("Subject")
			}
			out.MessageID = strings.Trim(strings.TrimSpace(parsed.Header.Get("Message-ID")), "<>")
			if sent, err := parsed.Header.Date(); err == nil {
				out.SentAt = sent
			}
			if from, err := parsed.Header.AddressList("From"); err == nil && len(from) > 0 {
				out.From = normalizeEmail(from[0].Address)
				out.FromName = from[0].Name
			}
			if to, err := parsed.Header.AddressList("To"); err == nil {
				for _, addr := range to {
					out.To = append(out.To, normalizeEmail(addr.Address))
				}
			}
			if cc, err := parsed.Header.AddressList("Cc"); err == nil {
				for _, addr := range cc {
					out.CC = append(out.CC, normalizeEmail(addr.Address))
				}
			}
		}
	}
	if out.SentAt.IsZero() {
		out.SentAt = out.ReceivedAt
	}
	return out
}

func fetchBufferToExternalMessage(folder string, uidValidity uint32, msg *imapclient.FetchMessageBuffer, raw []byte) externalIMAPRemoteMessage {
	out := externalIMAPRemoteMessage{Folder: folder, UIDValidity: uidValidity, UID: uint32(msg.UID), ReceivedAt: time.Now().UTC(), Raw: raw}
	if msg.Envelope != nil {
		out.MessageID = msg.Envelope.MessageID
		out.Subject = msg.Envelope.Subject
		out.SentAt = msg.Envelope.Date
		out.From, out.FromName = firstIMAPAddress(msg.Envelope.From)
		out.To = imapAddresses(msg.Envelope.To)
		out.CC = imapAddresses(msg.Envelope.Cc)
	}
	if out.SentAt.IsZero() {
		out.SentAt = out.ReceivedAt
	}
	if !msg.InternalDate.IsZero() {
		out.ReceivedAt = msg.InternalDate
	}
	out.SizeBytes = msg.RFC822Size
	out.IsRead, out.IsStarred = externalIMAPMessageFlags(msg.Flags)
	if len(raw) > 0 {
		if stored, attachments, err := parseExternalIMAPRawForSnippet(raw); err == nil {
			out.parsed = &externalIMAPParsedMessage{stored: stored, attachments: attachments}
			if out.Subject == "" {
				out.Subject = stored.Subject
			}
			if out.MessageID == "" {
				out.MessageID = strings.Trim(stored.MessageID, "<>")
			}
			out.Snippet = stored.Snippet
		}
	}
	return out
}

// externalIMAPMessageParts 优先复用取正文时已经完成的解析结果，避免导入再
// 解析一次同一份 MIME。缓存解析用的是空 fallback；Bcc-only 草稿的收件人
// 兜底与 parseMaildirMessage(raw, fallbackTo) 保持一致。
func (a *App) externalIMAPMessageParts(item externalIMAPRemoteMessage, raw []byte, fallbackTo string) (storedMessage, []AttachmentInput, error) {
	if item.parsed != nil {
		stored, attachments := item.parsed.stored, item.parsed.attachments
		if len(stored.BCC) == 0 && len(stored.To) == 1 && stored.To[0] == "" {
			stored.To = []string{fallbackTo}
		}
		return stored, attachments, nil
	}
	return a.parseMaildirMessage(raw, fallbackTo)
}

func parseExternalIMAPRawForSnippet(raw []byte) (storedMessage, []AttachmentInput, error) {
	tmp := &App{policy: NewHTMLPolicy()}
	tmp.setNow(time.Now)
	return tmp.parseMaildirMessage(raw, "")
}

func firstIMAPAddress(addrs []imap.Address) (string, string) {
	for _, addr := range addrs {
		if email := addr.Addr(); email != "" {
			return normalizeEmail(email), addr.Name
		}
	}
	return "", ""
}

func imapAddresses(addrs []imap.Address) []string {
	out := []string{}
	for _, addr := range addrs {
		if email := addr.Addr(); email != "" {
			out = append(out, normalizeEmail(email))
		}
	}
	return out
}

// cleanupExternalIMAPMessageFiles 在 deleteMessage 失败后尽力回收磁盘残留：
// 行一旦被强制删掉，maildir 文件与附件目录就没有任何引用，maildir 扫描也不会
// 认领它们，永远不会再被清理。MIME 文件仍走 removeMaildirPath 做根目录校验。
func (a *App) cleanupExternalIMAPMessageFiles(ctx context.Context, messageID string) {
	var rawPath string
	if err := a.db.QueryRowContext(ctx, `SELECT raw_path FROM messages WHERE id=?`, messageID).Scan(&rawPath); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			a.log.Warn("failed to load external imap message path for cleanup", "message", messageID, "error", err)
		}
	} else if err := a.removeMaildirPath(ctx, rawPath); err != nil {
		a.log.Warn("failed to remove external imap maildir file", "message", messageID, "path", rawPath, "error", err)
	}
	a.deleteMessageFiles(ctx, messageID)
}

// deleteExternalIMAPLocalData 删除某外部账号在本地的全部痕迹：
// 导入的邮件（含 maildir 文件与附件）、对应的本地文件夹、文件夹同步状态。
func (a *App) deleteExternalIMAPLocalData(ctx context.Context, accountID, userID string) error {
	rows, err := a.db.QueryContext(ctx, `SELECT em.local_message_id FROM external_imap_messages em
		JOIN external_imap_accounts ea ON ea.id=em.account_id
		WHERE em.account_id=? AND ea.user_id=? AND em.local_message_id<>''`, accountID, userID)
	if err != nil {
		a.log.Warn("failed to list external imap local messages", "account", accountID, "error", err)
		return err
	}
	messageIDs := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" {
			messageIDs = append(messageIDs, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var deleteErr error
	for _, id := range messageIDs {
		if err := a.deleteMessage(ctx, id); err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				// 文件删不掉（路径不在 maildir 根下、权限不足等）不能拖住整个
				// 账号删除：行仍要清掉，磁盘残留在这里尽力回收。
				a.log.Warn("failed to delete external imap local message, forcing row removal", "message", id, "error", err)
			}
			// deleteMessage 可能在删 maildir 文件时就提前失败，附件目录也没走到
			// deleteMessageFiles。行强制删掉后这些文件再没有任何引用，只能在这里
			// 尽力回收，否则会永久占着磁盘。
			a.cleanupExternalIMAPMessageFiles(ctx, id)
			if _, rowErr := a.db.ExecContext(ctx, `DELETE FROM messages WHERE id=?`, id); rowErr != nil {
				a.log.Warn("failed to force remove external imap message row", "message", id, "error", rowErr)
				if deleteErr == nil {
					deleteErr = rowErr
				}
			}
		}
	}
	// 映射行必须一起清：只删 messages 会留下指向已消失邮件的孤儿映射，
	// 之后同步会认为这些 UID 已经导入而永远跳过（列表空白），删账号时也会
	// 反复在旧引用上失败。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_messages WHERE account_id=? AND EXISTS (SELECT 1 FROM external_imap_accounts ea WHERE ea.id=? AND ea.user_id=?)`, accountID, accountID, userID); err != nil {
		a.log.Warn("failed to clear external imap message mappings", "account", accountID, "error", err)
		if deleteErr == nil {
			deleteErr = err
		}
	}

	folderRows, err := a.db.QueryContext(ctx, `SELECT fs.local_folder_id, COALESCE(f.mailbox_id,''), COALESCE(f.name,'') FROM external_imap_folder_states fs
		JOIN external_imap_accounts ea ON ea.id=fs.account_id
		LEFT JOIN folders f ON f.id=fs.local_folder_id
		WHERE fs.account_id=? AND ea.user_id=? AND fs.local_folder_id<>''`, accountID, userID)
	if err != nil {
		a.log.Warn("failed to list external imap local folders", "account", accountID, "error", err)
		return err
	}
	type externalMirrorFolder struct{ id, mailboxID, name string }
	var mirrorFolders []externalMirrorFolder
	for folderRows.Next() {
		var folder externalMirrorFolder
		if err := folderRows.Scan(&folder.id, &folder.mailboxID, &folder.name); err == nil && folder.id != "" {
			mirrorFolders = append(mirrorFolders, folder)
		}
	}
	folderRows.Close()
	if err := folderRows.Err(); err != nil {
		return err
	}
	for _, folder := range mirrorFolders {
		// 只删空文件夹：里面如果还有用户自己拖进去的邮件，保留更安全。
		result, err := a.db.ExecContext(ctx, `DELETE FROM folders WHERE id=? AND NOT EXISTS (SELECT 1 FROM messages WHERE folder_id=?)`, folder.id, folder.id)
		if err != nil {
			a.log.Warn("failed to delete external imap local folder", "folder", folder.id, "error", err)
			continue
		}
		if removed, _ := result.RowsAffected(); removed == 0 {
			continue
		}
		// 文件夹行删了还要把磁盘目录一起删：maildir 扫描会把残留的
		// `.外部 · Gmail · 收件箱` 目录当成 IMAP 客户端新建的文件夹重新采纳，
		// 侧栏于是出现一个永远空着的幽灵文件夹（账号都删了它还挂在上面）。
		a.removeExternalMirrorMaildirDir(ctx, folder.mailboxID, folder.name)
	}
	// UID 游标必须一起清：换服务器/换账号后如果沿用旧 last_uid，
	// 新服务器 UID 更低的所有邮件都会被永久跳过。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_folder_states WHERE account_id=? AND EXISTS (SELECT 1 FROM external_imap_accounts ea WHERE ea.id=? AND ea.user_id=?)`, accountID, accountID, userID); err != nil {
		a.log.Warn("failed to clear external imap folder state", "account", accountID, "error", err)
		if deleteErr == nil {
			deleteErr = err
		}
	}
	// 墓碑也必须一起清。走「重新接入」（换服务器/换账号/切存储模式）时游标
	// 归零、要整箱重扫；而上面逐封 deleteMessage 会给每一封已导入的邮件写下
	// 远端 UID 墓碑，留着的话重扫会把它们全部当成「用户删过」跳过——用户看到
	// 邮箱被清空、同步状态却还是 ok。删账号路径同样不该把这些行永久留下。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_deleted_messages WHERE account_id=? AND EXISTS (SELECT 1 FROM external_imap_accounts ea WHERE ea.id=? AND ea.user_id=?)`, accountID, accountID, userID); err != nil {
		a.log.Warn("failed to clear external imap tombstones", "account", accountID, "error", err)
		if deleteErr == nil {
			deleteErr = err
		}
	}
	// 待重试的 UID 也属于旧服务器/旧账号，重连后 UID 空间不同，留着会拿错 UID。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_pending_fetches WHERE account_id=? AND EXISTS (SELECT 1 FROM external_imap_accounts ea WHERE ea.id=? AND ea.user_id=?)`, accountID, accountID, userID); err != nil {
		a.log.Warn("failed to clear external imap pending fetches", "account", accountID, "error", err)
		if deleteErr == nil {
			deleteErr = err
		}
	}
	// 文件夹快照是上一台服务器/上一个账号的 LIST 结果，重连后继续用会返回
	// 已经不存在的文件夹（最长 30 分钟，连接失败时更久）。
	if _, err := a.db.ExecContext(ctx, `DELETE FROM external_imap_folder_snapshots WHERE account_id=? AND EXISTS (SELECT 1 FROM external_imap_accounts ea WHERE ea.id=? AND ea.user_id=?)`, accountID, accountID, userID); err != nil {
		a.log.Warn("failed to clear external imap folder snapshot", "account", accountID, "error", err)
	}
	return deleteErr
}

// removeExternalMirrorMaildirDir 删掉某镜像文件夹对应的 Maildir++ 目录。
// 只有文件夹行已经被删掉（没有邮件引用它）时才调用：残留目录会被
// maildir 扫描当成客户端新建的文件夹重新采纳，账号删掉后侧栏仍挂着一个
// 永远空着的「外部 · X · Y」。
func (a *App) removeExternalMirrorMaildirDir(ctx context.Context, mailboxID, folderName string) {
	root := strings.TrimSpace(a.config().MaildirRoot)
	if root == "" || strings.TrimSpace(mailboxID) == "" || strings.TrimSpace(folderName) == "" {
		return
	}
	mb, err := a.maildirMailboxByID(ctx, mailboxID)
	if err != nil {
		a.log.Warn("failed to resolve mailbox for mirror folder cleanup", "mailbox", mailboxID, "error", err)
		return
	}
	base := filepath.Join(root, mb.Domain, mb.LocalPart, "Maildir")
	dir := maildirFolderPath(base, folderName)
	// maildirFolderPath 对收件箱返回 base 本身；pathIsUnderRoot 会拒绝相等路径，
	// 所以共享的邮箱根目录不可能被删。
	if ok, err := pathIsUnderRoot(base, dir); err != nil || !ok {
		return
	}
	if err := os.RemoveAll(dir); err != nil {
		a.log.Warn("failed to remove external mirror maildir directory", "folder", folderName, "dir", dir, "error", err)
		return
	}
	// 远端文件夹名带 "/" 时 dir 是 base/.外部 · Gmail · Work/2026 这样的多级
	// 路径：RemoveAll 只删最里层，留下空的 `.外部 · Gmail · Work`，下一轮扫描
	// 会把它当成客户端新建的文件夹采纳回来（账号都删了侧栏还挂着幽灵文件夹）。
	// 从内往外删空目录，遇到非空就停（可能还放着其它镜像文件夹）。
	for parent := filepath.Dir(dir); parent != base && strings.HasPrefix(parent, base+string(os.PathSeparator)); parent = filepath.Dir(parent) {
		if err := os.Remove(parent); err != nil {
			break
		}
	}
}

// externalIMAPMaxMessageBytes 是单封外部邮件允许整封载入内存的上限。
// 0 表示不限制（不推荐）。默认 50MB。
func (a *App) externalIMAPMaxMessageBytes() int64 {
	mb := a.config().ExternalIMAPMaxMessageMB
	if mb <= 0 {
		return 0
	}
	return int64(mb) << 20
}

// externalIMAPGenericConnectError 不回显 dial/TLS/IMAP 原始错误（IP:端口、refused/timeout、证书、banner），
// 避免被用作端口探测；详细错误只写服务端日志（BUG-012）。
const externalIMAPGenericConnectError = "连接失败：无法连接或登录 IMAP 服务器，请检查主机、端口、加密方式和账号密码"
