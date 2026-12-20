package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"
)

type loginChallenge struct {
	ID        string
	UserID    string
	ExpiresAt time.Time
}

// errLoginChallengeInvalid 表示挑战不存在、已过期或已被消费，属于可预期的
// 验证失败；数据库故障不应归入这一类，否则会被当成验证过期并计入失败次数。
var errLoginChallengeInvalid = errors.New("login challenge invalid")

func newTOTPSecret() (string, error) {
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf), nil
}

func totpProvisioningURI(issuer, account, secret string) string {
	issuer = strings.TrimSpace(issuer)
	account = strings.TrimSpace(account)
	secret = strings.TrimSpace(secret)
	label := url.PathEscape(issuer + ":" + account)
	return fmt.Sprintf("otpauth://totp/%s?secret=%s&issuer=%s&digits=6&period=30", label, url.QueryEscape(secret), url.QueryEscape(issuer))
}

// matchTOTPCounter returns the 30-second step a code belongs to.
//
// The step is what makes replay detectable: a code stays valid for the whole
// acceptance window, so without remembering the last accepted step the same six
// digits can be presented repeatedly for about 90 seconds.
func matchTOTPCounter(secret, code string, now time.Time) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return 0, false
	}
	for _, r := range code {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return 0, false
	}
	counter := now.Unix() / 30
	for delta := int64(-1); delta <= 1; delta++ {
		// 常量时间比较：普通 == 会在第一个不同的字节短路，泄漏「前几位对了」。
		if subtle.ConstantTimeCompare([]byte(generateTOTPForCounter(key, counter+delta)), []byte(code)) == 1 {
			return counter + delta, true
		}
	}
	return 0, false
}

// sqlExecer 是 *sql.DB 与 *sql.Tx 的交集：需要「和在同一个事务里」的写入
// 可以直接把 tx 传进来。
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// consumeTOTP verifies a code and burns the step it belongs to.
//
// The conditional UPDATE is the whole point: it both records the step and rejects
// any code from a step already used, including two concurrent requests carrying the
// same code, since only one can move the column forward.
func (a *App) consumeTOTP(ctx context.Context, userID, secret, code string) (bool, error) {
	return a.consumeTOTPIn(ctx, a.db, userID, secret, code)
}

func (a *App) consumeTOTPIn(ctx context.Context, db sqlExecer, userID, secret, code string) (bool, error) {
	counter, ok := matchTOTPCounter(secret, code, a.now().UTC())
	if !ok {
		return false, nil
	}
	result, err := db.ExecContext(ctx,
		`UPDATE users SET two_factor_last_counter=? WHERE id=? AND two_factor_last_counter<?`,
		counter, userID, counter)
	if err != nil {
		a.log.Warn("failed to record TOTP counter", "error", err)
		// 不能把「写库失败」折成「验证码错误」：那会把一次基础设施故障记成
		// 一次暴破尝试（重验锁定、审计里都是失败），真正的错误也查不出来。
		return false, fmt.Errorf("failed to consume totp counter: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to read totp update result: %w", err)
	}
	return affected == 1, nil
}

func decodeTOTPSecret(secret string) ([]byte, error) {
	secret = strings.ToUpper(strings.TrimSpace(secret))
	if secret == "" {
		return nil, errors.New("empty secret")
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
}

func generateTOTPForCounter(key []byte, counter int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(counter))
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(msg[:])
	sum := mac.Sum(nil)
	offset := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[offset : offset+4])
	value &= 0x7fffffff
	return fmt.Sprintf("%06d", value%1000000)
}

func (a *App) createLoginChallenge(ctx context.Context, userID string) (string, error) {
	token := randomToken()
	now := a.now().UTC()
	expires := now.Add(5 * time.Minute)
	_, err := a.db.ExecContext(ctx, `INSERT INTO login_challenges(id,user_id,token_hash,expires_at,created_at) VALUES(?,?,?,?,?)`,
		newID("lch"), userID, hashToken(token), messageTimestamp(expires), messageTimestamp(now))
	if err != nil {
		return "", err
	}
	return token, nil
}

func (a *App) loginChallengeByToken(ctx context.Context, token string) (*loginChallenge, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,expires_at FROM login_challenges WHERE token_hash=?`, hashToken(token))
	var challenge loginChallenge
	var expires string
	if err := row.Scan(&challenge.ID, &challenge.UserID, &expires); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errLoginChallengeInvalid
		}
		return nil, err
	}
	challenge.ExpiresAt = parseTime(expires)
	// 无法解析的 expires_at（空值或脏数据）必须按已过期处理：零值若被当成
	// 「尚未过期」，这条挑战就永远不会失效，与过期检查的目的正好相反。
	if challenge.ExpiresAt.IsZero() || !challenge.ExpiresAt.After(a.now().UTC()) {
		_, _ = a.db.ExecContext(ctx, `DELETE FROM login_challenges WHERE id=?`, challenge.ID)
		return nil, errLoginChallengeInvalid
	}
	return &challenge, nil
}

func (a *App) deleteLoginChallenge(ctx context.Context, id string) {
	_, _ = a.db.ExecContext(ctx, `DELETE FROM login_challenges WHERE id=?`, id)
}

// loginChallengeMaxAttempts 限制同一个二次验证挑战能被试错的次数：
// 挑战在密码通过后签发，5 分钟内一直有效；不设上限时错误验证码可以无限试。
const loginChallengeMaxAttempts = 5

// bumpLoginChallengeAttempts 记一次失败并返回挑战是否已被作废。
// 写入失败按「未超限」处理（限流仍在外层兜底），不因为记录失败把用户挡在门外。
func (a *App) bumpLoginChallengeAttempts(ctx context.Context, id string) bool {
	result, err := a.db.ExecContext(ctx, `UPDATE login_challenges SET attempts=attempts+1 WHERE id=? AND attempts+1<?`, id, loginChallengeMaxAttempts)
	if err != nil {
		a.log.Warn("failed to record two-factor attempt", "challenge", id, "error", err)
		return false
	}
	affected, err := result.RowsAffected()
	if err != nil {
		a.log.Warn("failed to read two-factor attempt result", "challenge", id, "error", err)
		return false
	}
	if affected == 0 {
		// 已达上限（或挑战已被删除）：条件更新不会越过上限，直接作废。
		a.deleteLoginChallenge(ctx, id)
		return true
	}
	return false
}

// totpSecretEncryptionPrefix marks a stored seed as ciphertext.
//
// An explicit marker is used rather than sniffing the encoding: a base32 seed can be
// valid base64, so guessing would eventually misread a plaintext seed as ciphertext.
const totpSecretEncryptionPrefix = "enc:v1:"

// encryptTOTPSecret protects a seed at rest when a root key is configured.
//
// TOTP is core authentication and predates both root keys, so a missing key must not
// break it: the seed is then stored as it always was. Deployments that do set a key get
// encryption for seeds written from then on, and existing plaintext rows keep working
// because decryptTOTPSecret falls back on the absence of the marker.
//
// Losing a configured key makes those seeds unreadable. That is recoverable rather than
// terminal only because an administrator can clear a user's second factor
// (handleAdminResetTwoFactor); do not remove that entry point while this exists.
func (a *App) encryptTOTPSecret(secret string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", nil
	}
	key, ok := a.totpSecretEncryptionKey()
	if !ok {
		return secret, nil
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
	out := append(nonce, gcm.Seal(nil, nonce, []byte(secret), nil)...)
	return totpSecretEncryptionPrefix + base64.StdEncoding.EncodeToString(out), nil
}

// decryptTOTPSecret reverses encryptTOTPSecret. Values without the marker are returned
// unchanged: that is both a pre-encryption row and a deployment with no key set.
func (a *App) decryptTOTPSecret(stored string) (string, error) {
	if !strings.HasPrefix(stored, totpSecretEncryptionPrefix) {
		return stored, nil
	}
	key, ok := a.totpSecretEncryptionKey()
	if !ok {
		// Refusing here is the point: treating ciphertext as a seed would silently
		// reject every correct code instead of naming the missing key.
		return "", errors.New("two-factor secret is encrypted but no encryption key is configured")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, totpSecretEncryptionPrefix))
	if err != nil {
		return "", errors.New("invalid encrypted two-factor secret")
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
		return "", errors.New("invalid encrypted two-factor secret")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", errors.New("invalid encrypted two-factor secret")
	}
	return string(plain), nil
}

// totpSecretEncryptionKey derives the seed-encryption key from exactly one root key.
//
// BLUE_MAIL_NOTIFICATION_SECRET_KEY is the only accepted source, and there is no fallback
// to the other root key on purpose. A key that can change identity is worse than no key
// at all here: a deployment holding only the IMAP key that later added a notification
// key would start deriving a different key, and every seed written under the old one
// would stop decrypting — locking those users out with no signal beforehand.
//
// The value is domain-separated so this key cannot coincide with the one protecting
// Telegram tokens even though both derive from the same secret.
func (a *App) totpSecretEncryptionKey() ([]byte, bool) {
	trimmed := strings.TrimSpace(a.config().NotificationSecretKey)
	if trimmed == "" {
		return nil, false
	}
	sum := sha256.Sum256([]byte("blue-mail-totp-seed\x00" + trimmed))
	return sum[:], true
}

func (a *App) loadUserAuthByID(ctx context.Context, id string) (*User, string, error) {
	u, stored, err := a.loadUserAuthRecordByID(ctx, id)
	if err != nil {
		return nil, "", err
	}
	plainSecret, err := a.decryptTOTPSecret(stored)
	if err != nil {
		if !u.TwoFactorEnabled {
			// 2FA 已关闭但库里还留着旧密钥加密的废弃 seed（换过通知密钥后很常见）：
			// 它已经不会参与任何校验，不能因此把再认证/签发 token 这类无关流程打成 500。
			// 2FA 开启时仍然必须失败封闭，绝不把密文当 seed。
			return u, "", nil
		}
		return nil, "", err
	}
	return u, plainSecret, nil
}

// loadUserAuthRecordByID 只读取用户及其存储中的 seed，不解密。
// 重新设置二次验证会直接覆盖旧 seed，因此不能被「旧 seed 无法解密」挡住。
func (a *App) loadUserAuthRecordByID(ctx context.Context, id string) (*User, string, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,email,display_name,role,disabled,two_factor_enabled,two_factor_secret,created_at FROM users WHERE id=?`, id)
	var u User
	var disabled, twoFactorEnabled int
	var secret, created string
	if err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &u.Role, &disabled, &twoFactorEnabled, &secret, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", errNotFound
		}
		return nil, "", err
	}
	u.Disabled = intBool(disabled)
	u.TwoFactorEnabled = intBool(twoFactorEnabled)
	u.CreatedAt = parseTime(created)
	if err := a.attachUserAuthorization(ctx, &u); err != nil {
		return nil, "", err
	}
	return &u, secret, nil
}

func (a *App) handleTwoFactorSetup(w http.ResponseWriter, r *http.Request) {
	if !a.config().TwoFactorEnabled {
		respondError(w, http.StatusBadRequest, "双因素认证已关闭")
		return
	}
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "需要登录后才能操作")
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	clientIP := r.RemoteAddr
	if err := a.beginReauth(r.Context(), user.Email, clientIP); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return
	}
	defer a.releaseReauthAttempt(user.Email, clientIP)
	current, storedSecret, err := a.loadUserAuthRecordByID(r.Context(), user.ID)
	if err != nil {
		a.log.Warn("failed to load user for two-factor setup", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	// 旧 seed 已无法解密（密钥轮换或丢失）时允许继续覆盖：此时没有可用的
	// 第二因子，重新设置是账号持有人的自助恢复路径，管理员重置仍是最后手段。
	seedUnreadable := false
	if _, err := a.decryptTOTPSecret(storedSecret); err != nil {
		a.log.Warn("stored two-factor secret cannot be decrypted; setup will replace it", "user", user.ID, "error", err)
		seedUnreadable = true
	}
	if current.TwoFactorEnabled && !seedUnreadable {
		respondError(w, http.StatusBadRequest, "two-factor authentication is already enabled")
		return
	}
	// 只凭会话就能生成新 secret，会让被盗会话直接把账号锁死；开启 2FA
	// 与关闭一样要求当前密码，并共用再认证限速。
	if err := a.verifyCurrentPassword(r.Context(), user.ID, req.CurrentPassword); err != nil {
		if recordErr := a.recordReauthFailure(r.Context(), user.Email, clientIP); errors.Is(recordErr, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return
		}
		respondError(w, http.StatusUnauthorized, "当前密码错误")
		return
	}
	_ = a.clearLoginAccountFailures(r.Context(), user.Email)
	secret, err := newTOTPSecret()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to generate secret")
		return
	}
	stored, err := a.encryptTOTPSecret(secret)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to protect secret")
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := a.db.ExecContext(r.Context(), `UPDATE users SET two_factor_secret=?, two_factor_enabled=0, updated_at=? WHERE id=?`, stored, now, user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save secret")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{
		"secret":     secret,
		"otpauthUrl": totpProvisioningURI("BlueMail Email", current.Email, secret),
	})
}

func (a *App) handleTwoFactorEnable(w http.ResponseWriter, r *http.Request) {
	if !a.config().TwoFactorEnabled {
		respondError(w, http.StatusBadRequest, "双因素认证已关闭")
		return
	}
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "需要登录后才能操作")
		return
	}
	var req struct {
		Code            string `json:"code"`
		CurrentPassword string `json:"currentPassword"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	clientIP := r.RemoteAddr
	if err := a.beginReauth(r.Context(), user.Email, clientIP); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return
	}
	defer a.releaseReauthAttempt(user.Email, clientIP)
	if err := a.verifyCurrentPassword(r.Context(), user.ID, req.CurrentPassword); err != nil {
		if recordErr := a.recordReauthFailure(r.Context(), user.Email, clientIP); errors.Is(recordErr, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return
		}
		respondError(w, http.StatusUnauthorized, "当前密码错误")
		return
	}
	current, secret, err := a.loadUserAuthByID(r.Context(), user.ID)
	if err != nil {
		a.log.Warn("failed to load user for two-factor enable", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	if current.TwoFactorEnabled {
		a.respondMePayload(w, r, current)
		return
	}
	if strings.TrimSpace(secret) == "" {
		badRequest(w, errors.New("two-factor secret not set"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	// 验证在同一事务里：后面任一语句失败整体回滚，防重放计数不会被烧掉
	// （以前先烧计数再开事务，一次写失败就要等下一个 30 秒窗口才能重试）。
	totpOK, totpErr := a.consumeTOTPIn(r.Context(), tx, user.ID, secret, req.Code)
	if totpErr != nil {
		a.log.Warn("failed to verify two-factor code", "stage", "enable", "error", totpErr)
		respondError(w, http.StatusInternalServerError, "failed to verify verification code")
		return
	}
	if !totpOK {
		respondError(w, http.StatusUnauthorized, "invalid verification code")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE users SET two_factor_enabled=1, updated_at=? WHERE id=?`, a.now().UTC().Format(time.RFC3339Nano), user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to enable two-factor authentication")
		return
	}
	// 开启 2FA 之前就已存在的会话不能再继续用：如果其中一个是攻击者的，
	// 他在用户启用第二因子后仍然握着有效 Cookie，2FA 就只防住了新登录。
	// 保留当前会话，避免把正在操作的用户踢下线。
	keep := ""
	if cookie, err := a.sessionCookieValue(r); err == nil {
		keep = hashToken(cookie.Value)
	}
	if err := revokeUserSessionsTx(r.Context(), tx, user.ID, keep); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke other sessions")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to enable two-factor authentication")
		return
	}
	updated, _, err := a.loadUserAuthByID(r.Context(), user.ID)
	if err != nil {
		a.log.Warn("failed to load user after enabling two-factor", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	a.respondMePayload(w, r, updated)
}

func (a *App) handleTwoFactorDisable(w http.ResponseWriter, r *http.Request) {
	user := currentUser(r)
	if user == nil {
		respondError(w, http.StatusUnauthorized, "需要登录后才能操作")
		return
	}
	var req struct {
		Code            string `json:"code"`
		CurrentPassword string `json:"currentPassword"`
	}
	if err := decodeAuthJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	clientIP := r.RemoteAddr
	if err := a.beginReauth(r.Context(), user.Email, clientIP); err != nil {
		if errors.Is(err, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return
	}
	defer a.releaseReauthAttempt(user.Email, clientIP)
	current, secret, err := a.loadUserAuthByID(r.Context(), user.ID)
	if err != nil {
		a.log.Warn("failed to load user for two-factor disable", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	if !current.TwoFactorEnabled && strings.TrimSpace(secret) == "" {
		a.respondMePayload(w, r, current)
		return
	}
	if err := a.verifyCurrentPassword(r.Context(), user.ID, req.CurrentPassword); err != nil {
		if recordErr := a.recordReauthFailure(r.Context(), user.Email, clientIP); errors.Is(recordErr, errReauthRateLimited) {
			respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
			return
		}
		respondError(w, http.StatusUnauthorized, "当前密码错误")
		return
	}
	// 验证与清空放在同一事务里：否则计数先提交、后面 UPDATE 失败时，
	// 用户会拿到 500 却已经被烧掉当前 30 秒窗口。与开启 2FA 的处理一致。
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	if strings.TrimSpace(secret) != "" && current.TwoFactorEnabled {
		totpOK, totpErr := a.consumeTOTPIn(r.Context(), tx, user.ID, secret, req.Code)
		if totpErr != nil {
			a.log.Warn("failed to verify two-factor code", "stage", "disable", "error", totpErr)
			respondError(w, http.StatusInternalServerError, "failed to verify verification code")
			return
		}
		if !totpOK {
			// recordReauthFailure 自己开事务：必须先放开当前事务，否则 SQLite
			// 单写连接会被自己占死，请求永远挂住。
			_ = tx.Rollback()
			if recordErr := a.recordReauthFailure(r.Context(), user.Email, clientIP); errors.Is(recordErr, errReauthRateLimited) {
				respondError(w, http.StatusTooManyRequests, "尝试次数过多，请稍后再试")
				return
			}
			respondError(w, http.StatusUnauthorized, "invalid verification code")
			return
		}
	}
	if _, err := tx.ExecContext(r.Context(), `UPDATE users SET two_factor_secret='', two_factor_enabled=0, two_factor_last_counter=0, updated_at=? WHERE id=?`, a.now().UTC().Format(time.RFC3339Nano), user.ID); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to disable two-factor authentication")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to disable two-factor authentication")
		return
	}
	if err := a.clearLoginAccountFailures(r.Context(), user.Email); err != nil {
		a.log.Warn("failed to clear reauthentication failures", "error", err)
	}
	updated, _, err := a.loadUserAuthByID(r.Context(), user.ID)
	if err != nil {
		a.log.Warn("failed to load user after disabling two-factor", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	a.respondMePayload(w, r, updated)
}

// verifyCurrentPassword re-authenticates the signed-in user.
//
// Used by operations that weaken account security, where holding a session should not
// be sufficient on its own.
func (a *App) verifyCurrentPassword(ctx context.Context, userID, password string) error {
	if strings.TrimSpace(password) == "" {
		return errors.New("current password is required")
	}
	var hash string
	if err := a.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=?`, userID).Scan(&hash); err != nil {
		return err
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password))
}

// handleAdminResetTwoFactor clears another user's second factor.
//
// Without this there is no recovery path at all: only the account holder can disable
// their own 2FA, so a lost authenticator means a permanently locked account that
// requires direct database access to fix.
//
// It carries the same containment semantics as an administrator password reset — the
// action is taken because the account is in trouble, so every session and API token of
// the target goes with it. It deliberately requires PermissionUsersResetPassword rather
// than the broader update permission: stripping somebody's second factor is the same
// class of act as resetting their password.
func (a *App) handleAdminResetTwoFactor(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if id == "" {
		respondError(w, http.StatusNotFound, "user not found")
		return
	}
	// 清掉别人的第二因子 = 以后只凭口令就能登录那个账号，
	// 所以对管理员账号必须同样是管理员才能操作。
	if !a.adminTargetGuard(w, r, id) {
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
	}
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if !a.requireAdminReauth(w, r, req.CurrentPassword) {
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `UPDATE users SET two_factor_secret='', two_factor_enabled=0, two_factor_last_counter=0, updated_at=? WHERE id=?`, now, id)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset two-factor authentication")
		return
	}
	affected, err := res.RowsAffected()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset two-factor authentication")
		return
	}
	if affected == 0 {
		respondError(w, http.StatusNotFound, "user not found")
		return
	}
	if err := a.containUserAfterAdminResetTx(r.Context(), tx, id, now); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke sessions")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to reset two-factor authentication")
		return
	}
	a.log.Info("administrator reset two-factor authentication", "target", id, "actor", actorID(r))
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func actorID(r *http.Request) string {
	if user := currentUser(r); user != nil {
		return user.ID
	}
	return ""
}
