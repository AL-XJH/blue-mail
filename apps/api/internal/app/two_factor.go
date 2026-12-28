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
	return a.insertLoginChallenge(ctx, a.db, userID)
}

func (a *App) insertLoginChallenge(ctx context.Context, db sqlExecer, userID string) (string, error) {
	token := randomToken()
	now := a.now().UTC()
	expires := now.Add(5 * time.Minute)
	_, err := db.ExecContext(ctx, `INSERT INTO login_challenges(id,user_id,token_hash,expires_at,created_at) VALUES(?,?,?,?,?)`,
		newID("lch"), userID, hashToken(token), messageTimestamp(expires), messageTimestamp(now))
	if err != nil {
		return "", err
	}
	return token, nil
}

func (a *App) loginChallengeByToken(ctx context.Context, token string) (*loginChallenge, error) {
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,expires_at FROM login_challenges WHERE token_hash=? AND attempts<?`, hashToken(token), loginChallengeMaxAttempts)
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

// Persist the final attempt before reporting a rate limit. Both lookup and
// consumption reject exhausted challenges even if best-effort cleanup fails.
func (a *App) recordChallengeFailure(w http.ResponseWriter, r *http.Request, stage, email, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	result, err := a.db.ExecContext(ctx, "UPDATE login_challenges SET attempts=attempts+1 WHERE id=? AND attempts<?", id, loginChallengeMaxAttempts)
	var changed int64
	if err == nil {
		changed, err = result.RowsAffected()
	}
	if err != nil {
		a.log.Warn("failed to record two-factor attempt", "stage", stage, "error", err)
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	if changed == 0 {
		respondError(w, http.StatusUnauthorized, "验证已过期，请重新登录")
		return
	}
	var removed int64
	result, err = a.db.ExecContext(ctx, "DELETE FROM login_challenges WHERE id=? AND attempts>=?", id, loginChallengeMaxAttempts)
	if err == nil {
		removed, err = result.RowsAffected()
	}
	if err != nil {
		a.log.Warn("failed to clean up exhausted challenge", "stage", stage, "error", err)
	}
	retryAfter, err := a.recordLoginFailure(ctx, email, r.RemoteAddr)
	if err != nil {
		a.log.Warn("failed to record authentication failure", "stage", stage, "error", err)
		respondError(w, http.StatusInternalServerError, "登录失败，请稍后重试")
		return
	}
	a.auditLoginAttempt(stage, "failed", email, r.RemoteAddr)
	switch {
	case retryAfter > 0:
		respondLoginRateLimited(w, retryAfter)
	case removed > 0:
		respondError(w, http.StatusUnauthorized, "验证码错误次数过多，请重新登录")
	default:
		respondError(w, http.StatusUnauthorized, "验证码错误")
	}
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
	u, secret, _, err := a.loadUserAuthWithStoredSecret(ctx, id)
	return u, secret, err
}

// Keep the exact stored representation for conditional updates. Re-encrypting
// the verified secret would generate a different nonce.
func (a *App) loadUserAuthWithStoredSecret(ctx context.Context, id string) (*User, string, string, error) {
	u, stored, err := a.loadUserAuthRecordByID(ctx, id)
	return a.decryptUserAuthSecret(u, stored, err)
}

// The challenge preflight only needs to check account status and decrypt the
// seed. Response grants must be loaded with the final, locked account state.
func (a *App) loadUserAuthForChallenge(ctx context.Context, id string) (*User, string, string, error) {
	var stored string
	user, err := scanAuthUser(a.db.QueryRowContext(ctx, "SELECT "+authUserColumns+",u.two_factor_secret FROM users u WHERE u.id=?", id), &stored)
	if errors.Is(err, sql.ErrNoRows) {
		err = errNotFound
	}
	return a.decryptUserAuthSecret(user, stored, err)
}

func (a *App) decryptUserAuthSecret(u *User, stored string, err error) (*User, string, string, error) {
	if err != nil {
		return nil, "", "", err
	}
	plainSecret, err := a.decryptTOTPSecret(stored)
	if err != nil {
		if !u.TwoFactorEnabled {
			// 2FA 已关闭但库里还留着旧密钥加密的废弃 seed（换过通知密钥后很常见）：
			// 它已经不会参与任何校验，不能因此把再认证/签发 token 这类无关流程打成 500。
			// 2FA 开启时仍然必须失败封闭，绝不把密文当 seed。
			return u, "", stored, nil
		}
		return nil, "", "", err
	}
	return u, plainSecret, stored, nil
}

// loadUserAuthRecordByID 只读取用户及其存储中的 seed，不解密。
// 重新设置二次验证会直接覆盖旧 seed，因此不能被「旧 seed 无法解密」挡住。
func (a *App) loadUserAuthRecordByID(ctx context.Context, id string) (*User, string, error) {
	row := a.db.QueryRowContext(ctx, `SELECT `+authUserColumns+`,u.two_factor_secret FROM users u WHERE u.id=?`, id)
	var secret string
	u, err := scanAuthUser(row, &secret)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", errNotFound
	}
	if err != nil {
		return nil, "", err
	}
	if err := a.attachUserGrants(ctx, a.db, u); err != nil {
		return nil, "", err
	}
	return u, secret, nil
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
			a.respondReauthRateLimited(w, r, user.Email)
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
	verifiedHash, err := a.verifiedPasswordHash(r.Context(), user.ID, req.CurrentPassword)
	if err != nil {
		a.respondReauthPasswordFailure(w, r, user, err)
		return
	}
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
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	session, ok := a.saveTwoFactorState(w, r, tx, current, verifiedHash, storedSecret, stored, false)
	if !ok {
		return
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save two-factor setup") {
		return
	}
	a.auditAdmin(r, "auth.two_factor.setup", user.ID)
	_ = a.clearLoginAccountFailures(r.Context(), user.Email)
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
			a.respondReauthRateLimited(w, r, user.Email)
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return
	}
	defer a.releaseReauthAttempt(user.Email, clientIP)
	verifiedHash, err := a.verifiedPasswordHash(r.Context(), user.ID, req.CurrentPassword)
	if err != nil {
		a.respondReauthPasswordFailure(w, r, user, err)
		return
	}
	current, secret, storedSecret, err := a.loadUserAuthWithStoredSecret(r.Context(), user.ID)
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
	session, ok := a.saveTwoFactorState(w, r, tx, current, verifiedHash, storedSecret, storedSecret, true)
	if !ok {
		return
	}
	// 开启 2FA 之前就已存在的会话不能再继续用：如果其中一个是攻击者的，
	// 他在用户启用第二因子后仍然握着有效 Cookie，2FA 就只防住了新登录。
	// 保留当前会话，避免把正在操作的用户踢下线。
	if err := revokeUserSessionsTx(r.Context(), tx, user.ID, session.tokenHash); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to revoke other sessions")
		return
	}
	if a.commitTwoFactorChange(w, r, tx, session, user.ID, true) {
		a.auditAdmin(r, "auth.two_factor.enable", user.ID)
	}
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
			a.respondReauthRateLimited(w, r, user.Email)
			return
		}
		respondError(w, http.StatusInternalServerError, "failed to check rate limit")
		return
	}
	defer a.releaseReauthAttempt(user.Email, clientIP)
	current, secret, storedSecret, err := a.loadUserAuthWithStoredSecret(r.Context(), user.ID)
	if err != nil {
		a.log.Warn("failed to load user for two-factor disable", "user", user.ID, "error", err)
		respondError(w, http.StatusInternalServerError, "failed to load user")
		return
	}
	if !current.TwoFactorEnabled && strings.TrimSpace(secret) == "" {
		a.respondMePayload(w, r, current)
		return
	}
	verifiedHash, err := a.verifiedPasswordHash(r.Context(), user.ID, req.CurrentPassword)
	if err != nil {
		a.respondReauthPasswordFailure(w, r, user, err)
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
				a.respondReauthRateLimited(w, r, user.Email)
				return
			}
			respondError(w, http.StatusUnauthorized, "invalid verification code")
			return
		}
	}
	session, ok := a.saveTwoFactorState(w, r, tx, current, verifiedHash, storedSecret, "", false)
	if !ok {
		return
	}
	if !a.commitTwoFactorChange(w, r, tx, session, user.ID, false) {
		return
	}
	a.auditAdmin(r, "auth.two_factor.disable", user.ID)
	if err := a.clearLoginAccountFailures(r.Context(), user.Email); err != nil {
		a.log.Warn("failed to clear reauthentication failures", "error", err)
	}
}

// Build the account response while a read failure can still roll back the
// two-factor change, consumed code and any revoked sessions.
func (a *App) commitTwoFactorChange(w http.ResponseWriter, r *http.Request, tx *sql.Tx, session lockedSession, userID string, enabled bool) bool {
	updated, err := a.userByIDWith(r.Context(), tx, userID)
	if err != nil || updated.TwoFactorEnabled != enabled {
		respondError(w, http.StatusInternalServerError, "failed to verify two-factor authentication")
		return false
	}
	preferences, err := a.userPreferencesWith(r.Context(), tx, userID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load preferences")
		return false
	}
	if !a.commitSessionWrite(w, tx, session, "failed to save two-factor authentication") {
		return false
	}
	updated.AvatarURL = a.userAvatarURL(userID)
	respondJSON(w, http.StatusOK, map[string]any{"user": updated, "preferences": preferences})
	return true
}

// Match the state that was verified before writing. Enable and disable run
// in the same transaction as counter consumption, so a conflict rolls it back.
func (a *App) saveTwoFactorState(w http.ResponseWriter, r *http.Request, tx *sql.Tx, current *User, hash, previous, next string, enabled bool) (lockedSession, bool) {
	result, err := tx.ExecContext(r.Context(), `UPDATE users SET two_factor_secret=?,two_factor_enabled=?,
		two_factor_last_counter=CASE WHEN ?=1 THEN two_factor_last_counter ELSE 0 END,updated_at=?
		WHERE id=? AND disabled=0 AND password_hash=? AND two_factor_enabled=? AND two_factor_secret=?`,
		next, boolInt(enabled), boolInt(enabled), a.now().UTC().Format(time.RFC3339Nano),
		current.ID, hash, boolInt(current.TwoFactorEnabled), previous)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update two-factor authentication")
		return lockedSession{}, false
	}
	if n, err := result.RowsAffected(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to update two-factor authentication")
		return lockedSession{}, false
	} else if n != 1 {
		respondError(w, http.StatusConflict, "账户或双因素设置已变化，请刷新后重试")
		return lockedSession{}, false
	}
	return a.requireLockedSessionTx(w, r, tx, current.ID)
}

var errCurrentPasswordRequired = errors.New("current password is required")

// Only a rejected credential consumes an attempt. A canceled query or a
// malformed stored hash is a server failure, even after client disconnect.
func (a *App) respondReauthPasswordFailure(w http.ResponseWriter, r *http.Request, user *User, err error) {
	if !errors.Is(err, errCurrentPasswordRequired) && !errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) && !errors.Is(err, bcrypt.ErrPasswordTooLong) {
		respondError(w, http.StatusInternalServerError, "failed to verify current password")
		return
	}
	if recordErr := a.recordReauthFailure(r.Context(), user.Email, r.RemoteAddr); errors.Is(recordErr, errReauthRateLimited) {
		a.respondReauthRateLimited(w, r, user.Email)
		return
	}
	respondError(w, http.StatusUnauthorized, "当前密码错误")
}

// verifyCurrentPassword re-authenticates the signed-in user.
//
// Used by operations that weaken account security, where holding a session should not
// be sufficient on its own.
func (a *App) verifyCurrentPassword(ctx context.Context, userID, password string) error {
	_, err := a.verifiedPasswordHash(ctx, userID, password)
	return err
}

func (a *App) verifiedPasswordHash(ctx context.Context, userID, password string) (string, error) {
	if strings.TrimSpace(password) == "" {
		return "", errCurrentPasswordRequired
	}
	var hash string
	if err := a.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=?`, userID).Scan(&hash); err != nil {
		return "", err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return "", err
	}
	return hash, nil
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
	verifiedHash, ok := a.adminReauthHash(w, r, req.CurrentPassword)
	if !ok {
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to start transaction")
		return
	}
	defer tx.Rollback()
	if !a.guardAdminResetReauthTx(w, r, tx, id, "", verifiedHash) {
		return
	}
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
	a.auditAdmin(r, "user.two_factor.reset", id)
	a.log.Info("administrator reset two-factor authentication", "target", id, "actor", actorID(r))
	respondJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func actorID(r *http.Request) string {
	if user := currentUser(r); user != nil {
		return user.ID
	}
	return ""
}
