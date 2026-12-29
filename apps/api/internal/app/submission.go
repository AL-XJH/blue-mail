package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	netmail "net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-sasl"
	smtpserver "github.com/emersion/go-smtp"
	"golang.org/x/crypto/bcrypt"
)

const (
	defaultSubmissionMaxRecipients = 200

	// 证书还没申请时使用的本机自签证书，随镜像一起提供。
	snakeoilCertFile = "/etc/ssl/certs/ssl-cert-snakeoil.pem"
	snakeoilKeyFile  = "/etc/ssl/private/ssl-cert-snakeoil.key"
)

type SubmissionServers struct {
	Plain *smtpserver.Server
	TLS   *smtpserver.Server
}

func (s *SubmissionServers) Shutdown(ctx context.Context) error {
	if s == nil {
		return nil
	}
	// 两个监听器都要先停止接入。任一端口的慢连接都可能用完整个停机预算。
	var wg sync.WaitGroup
	var errs [2]error
	for i, server := range []*smtpserver.Server{s.Plain, s.TLS} {
		if server == nil || (i == 1 && server == s.Plain) {
			continue
		}
		wg.Go(func() {
			if err := server.Shutdown(ctx); err != nil && !errors.Is(err, smtpserver.ErrServerClosed) {
				errs[i] = err
			}
		})
	}
	wg.Wait()
	return errors.Join(errs[:]...)
}

func (a *App) NewSubmissionServers(tlsConfig *tls.Config) *SubmissionServers {
	return &SubmissionServers{
		Plain: a.newSubmissionServer(a.config().SubmissionAddr, tlsConfig),
		TLS:   a.newSubmissionServer(a.config().SubmissionTLSAddr, tlsConfig),
	}
}

func (a *App) newSubmissionServer(addr string, tlsConfig *tls.Config) *smtpserver.Server {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return nil
	}
	s := smtpserver.NewServer(submissionBackend{app: a})
	s.Addr = addr
	s.Domain = a.config().PublicHostname
	s.TLSConfig = tlsConfig
	s.AllowInsecureAuth = false
	s.MaxRecipients = defaultSubmissionMaxRecipients
	s.MaxMessageBytes = outboundMessageSizeLimit(*a.config())
	s.ReadTimeout = smtpSessionTimeout
	s.WriteTimeout = smtpSessionTimeout
	s.ErrorLog = log.New(submissionLogWriter{log: a.log}, "smtp/submission ", 0)
	return s
}

func LoadServerTLSConfig(cfg Config) (*tls.Config, error) {
	certFile, keyFile := strings.TrimSpace(cfg.TLSCertFile), strings.TrimSpace(cfg.TLSKeyFile)
	if certFile == "" || keyFile == "" {
		return nil, errors.New("BLUE_MAIL_TLS_CERT_FILE and BLUE_MAIL_TLS_KEY_FILE are required when SMTP submission is enabled")
	}
	// 这两条路径是从头到尾盯着的目标：证书写进来后握手就用它。
	watchCert, watchKey := certFile, keyFile
	// 首次安装或还没在 /admin 申请证书时目标文件并不存在，先用镜像自带的 snakeoil
	// 保证 465/587 仍在监听；证书写进 /data/tls 后下面的 GetCertificate 自动换新的。
	certMissing := false
	if _, err := os.Stat(certFile); err != nil {
		certMissing = true
	}
	if _, err := os.Stat(keyFile); err != nil {
		certMissing = true
	}
	certInfo, certStatErr := os.Stat(certFile)
	keyInfo, keyStatErr := os.Stat(keyFile)
	if certMissing {
		fmt.Fprintf(os.Stderr, "warning: TLS certificate %s is not readable yet; using snakeoil until a certificate is issued\n", certFile)
		certFile, keyFile = snakeoilCertFile, snakeoilKeyFile
		certInfo, certStatErr = os.Stat(certFile)
		keyInfo, keyStatErr = os.Stat(keyFile)
	}
	if certStatErr != nil {
		return nil, certStatErr
	}
	if keyStatErr != nil {
		return nil, keyStatErr
	}
	// GetCertificate 每次 TLS 握手都会调用。证书启动时先读一次，之后只在
	// 证书或私钥文件的 mtime/大小变化时重新读取，避免每个连接都解析一遍。
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		// 文件存在但损坏/不配对时不能让整个 API 启动失败：bootstrap 阶段
		// 还会启动 587/465，否则会卡死 entrypoint，tls-apply 也永远没机会
		// 回退。这里先退回 snakeoil，后台仍可登录修复证书。
		fmt.Fprintf(os.Stderr, "warning: TLS certificate %s is invalid (%v); using snakeoil until a valid certificate is installed\n", certFile, err)
		snakeCert, snakeErr := tls.LoadX509KeyPair(snakeoilCertFile, snakeoilKeyFile)
		if snakeErr != nil {
			return nil, snakeErr
		}
		cert = snakeCert
		certFile, keyFile = snakeoilCertFile, snakeoilKeyFile
		// 保留原证书文件的 stat 作为热载基线：修复后的文件 mtime 变化会触发重载。
		certInfo, certStatErr = os.Stat(watchCert)
		keyInfo, keyStatErr = os.Stat(watchKey)
		if certStatErr != nil {
			certInfo, _ = os.Stat(snakeoilCertFile)
		}
		if keyStatErr != nil {
			keyInfo, _ = os.Stat(snakeoilKeyFile)
		}
	}
	var certMu sync.Mutex
	cachedCert := cert
	certModTime, keyModTime := certInfo.ModTime(), keyInfo.ModTime()
	certSize, keySize := certInfo.Size(), keyInfo.Size()
	getCertificate := func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		certMu.Lock()
		defer certMu.Unlock()
		nextCertInfo, err := os.Stat(watchCert)
		if err != nil {
			// 证书暂时读不到（还没签发、正在被替换、或被误删）时继续用上一份。
			cert := cachedCert
			return &cert, nil
		}
		nextKeyInfo, err := os.Stat(watchKey)
		if err != nil {
			cert := cachedCert
			return &cert, nil
		}
		if nextCertInfo.ModTime().Equal(certModTime) && nextCertInfo.Size() == certSize &&
			nextKeyInfo.ModTime().Equal(keyModTime) && nextKeyInfo.Size() == keySize {
			cert := cachedCert
			return &cert, nil
		}
		next, err := tls.LoadX509KeyPair(watchCert, watchKey)
		if err != nil {
			cert := cachedCert
			return &cert, nil
		}
		cachedCert = next
		certModTime, keyModTime = nextCertInfo.ModTime(), nextKeyInfo.ModTime()
		certSize, keySize = nextCertInfo.Size(), nextKeyInfo.Size()
		cert := cachedCert
		return &cert, nil
	}
	// 故意不填 Certificates：crypto/tls 的 getCertificate 只在
	// len(Certificates)==0 或客户端带了 SNI 时才调用 GetCertificate。
	// 走 465 隐式 TLS 的邮件客户端几乎都不发 SNI，一旦预置 Certificates，
	// 握手就会永远返回启动时那一份（通常还是 snakeoil），热载失效。
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: getCertificate,
	}, nil
}

type submissionLogWriter struct {
	log slogLogger
}

func (w submissionLogWriter) Write(p []byte) (int, error) {
	if w.log != nil {
		w.log.Warn(strings.TrimSpace(string(p)))
	}
	return len(p), nil
}

type slogLogger interface {
	Warn(msg string, args ...any)
}

type submissionBackend struct {
	app *App
}

func (b submissionBackend) NewSession(conn *smtpserver.Conn) (smtpserver.Session, error) {
	remoteIP := ""
	var raw net.Conn
	if conn != nil && conn.Conn() != nil {
		raw = conn.Conn()
		remoteIP = raw.RemoteAddr().String()
		if host, _, err := net.SplitHostPort(remoteIP); err == nil {
			remoteIP = host
		}
	}
	return &submissionSession{app: b.app, remoteIP: remoteIP, conn: raw}, nil
}

type submissionSession struct {
	app        *App
	remoteIP   string
	conn       net.Conn
	user       *User
	mailbox    *Mailbox
	mailFrom   string
	recipients []string
	// authHash 是 AUTH 成功时邮箱的口令哈希；后续命令复查时对比，改密即失效。
	authHash string
}

// errSubmissionSessionRevoked 表示 AUTH 之后账号/邮箱/域状态或口令已变化。
var errSubmissionSessionRevoked = errors.New("submission session revoked")

// 每条 SMTP 命令同时复核邮箱归属、地址、域和用户状态，避免按收件人重复
// 加载用户资料、邮箱创建额度和名下邮箱总数。
func (a *App) submissionMailboxAuthState(ctx context.Context, mb *Mailbox, name string) (hash, role string, domain deliveryDomain, err error) {
	const authFrom = ` FROM mailboxes m
 JOIN domains d ON d.id=m.domain_id JOIN users u ON u.id=m.user_id
 WHERE m.id=? AND m.user_id=? AND m.address=? AND m.status='active' AND d.status='active' AND u.disabled=0`
	if name == "" {
		err = a.db.QueryRowContext(ctx, "SELECT m.password_hash,u.role"+authFrom, mb.ID, mb.UserID, mb.Address).Scan(&hash, &role)
	} else {
		// 外域返回 NULL，本地域无统一收件时返回空字符串。与会话复核合并一次往返。
		var target sql.NullString
		err = a.db.QueryRowContext(ctx, `SELECT m.password_hash,u.role,
 (SELECT `+deliveryCollectionSQL+` FROM domains s WHERE s.status='active' AND s.name=?)`+authFrom,
			name, mb.ID, mb.UserID, mb.Address).Scan(&hash, &role, &target)
		domain = deliveryDomain{active: target.Valid, collection: target.String}
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = errSubmissionSessionRevoked
	}
	return hash, role, domain, err
}

// recheck 在每条事务命令前复查 AUTH 时的前提是否仍然成立：
// 管理员禁用用户、收回发信权限、停用邮箱或域、修改口令后，已建立的会话不能继续发信。
func (s *submissionSession) recheck(ctx context.Context, domainName string) (deliveryDomain, error) {
	if s.user == nil || s.mailbox == nil {
		return deliveryDomain{}, smtpserver.ErrAuthRequired
	}
	hash, role, domain, err := s.app.submissionMailboxAuthState(ctx, s.mailbox, domainName)
	if err == nil && (s.user.ID != s.mailbox.UserID || s.authHash == "" || hash != s.authHash) {
		err = errSubmissionSessionRevoked
	}
	if err == nil {
		// 权限和发送、附件限额必须每次重取，尤其不能沿用上传 DATA 前的角色。
		user := &User{ID: s.user.ID, Role: role}
		if role != "admin" {
			var auth userAuthorization
			auth, err = s.app.authorizationForUser(ctx, user.ID, role)
			user.Permissions, user.Limits = auth.Permissions, auth.Limits
		}
		if err == nil && !userHasPermission(user, PermissionMailSend) {
			err = errSubmissionSessionRevoked
		}
		if err == nil {
			s.user = user
		}
	}
	if errors.Is(err, errSubmissionSessionRevoked) {
		s.Reset()
		s.user, s.mailbox, s.authHash = nil, nil, ""
		return deliveryDomain{}, smtpError(535, smtpserver.EnhancedCode{5, 7, 8}, "authentication no longer valid")
	}
	if err != nil {
		return deliveryDomain{}, smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "session check failed")
	}
	return domain, nil
}

// go-smtp 只在读命令行时设置一次 ReadTimeout（45s），DATA 期间逐字节读取不再续期。
// 于是那 45 秒成了整封报文的传输窗口：35 MiB 需要持续 6.5 Mbit/s 上行，家用宽带
// 或手机上稍慢一点，合法的 10–20 MB 附件就会被 451 掐断。这里按「每次读」续期，
// 用空闲超时替代整体超时，同时保留一个总上限，避免慢速连接长期占住提交槽位。
const (
	submissionDataIdleTimeout  = time.Minute
	submissionDataTotalTimeout = 15 * time.Minute
)

type submissionDeadlineReader struct {
	r        io.Reader
	conn     net.Conn
	idle     time.Duration
	deadline time.Time
}

func (d submissionDeadlineReader) Read(p []byte) (int, error) {
	if d.conn != nil && d.idle > 0 {
		limit := time.Now().Add(d.idle)
		if !d.deadline.IsZero() && d.deadline.Before(limit) {
			limit = d.deadline
		}
		if err := d.conn.SetReadDeadline(limit); err != nil {
			return 0, err
		}
		// go-smtp 在 DATA 结束前会尽量填满 p。io.ReadAll 扩容后一次
		// 可能要求数 MiB，慢速上传即使持续收包也来不及刷新空闲期限。
		p = p[:min(len(p), 8<<10)]
	}
	return d.r.Read(p)
}

// SMTP 会话本身没有 context，但每个命令背后都是数据库查询和网络往返。
// 给每条命令一个上限，避免一个卡住的查询把会话（和它的 goroutine）永久占住；
// 客户端断开时 go-smtp 会关掉连接，命令超时后这里也会自己收尾。
const submissionCommandTimeout = 90 * time.Second

func submissionContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), submissionCommandTimeout)
}

func (s *submissionSession) AuthMechanisms() []string {
	return []string{sasl.Plain}
}

func (s *submissionSession) Auth(mech string) (sasl.Server, error) {
	if !strings.EqualFold(mech, sasl.Plain) {
		return nil, smtpserver.ErrAuthUnknownMechanism
	}
	return sasl.NewPlainServer(func(identity, username, password string) error {
		ctx, cancel := submissionContext()
		defer cancel()
		account := normalizeEmail(username)
		// SMTP 提交口是公网可达的，必须和网页登录共用同一套限速：
		// 否则这里就是一个不限次数、也不进审计的密码校验接口。
		if retryAfter, err := s.app.checkLoginRateLimit(ctx, account, s.remoteIP); err != nil {
			return smtpserver.ErrAuthFailed
		} else if retryAfter > 0 {
			s.app.auditLoginAttempt("smtp", "rate_limited", account, s.remoteIP)
			return smtpserver.ErrAuthFailed
		}
		user, mailbox, verifiedHash, err := s.app.verifySubmissionPassword(ctx, username, password)
		if err != nil {
			if _, recordErr := s.app.recordLoginFailure(ctx, account, s.remoteIP); recordErr == nil {
				s.app.auditLoginAttempt("smtp", "failed", account, s.remoteIP)
			}
			return smtpserver.ErrAuthFailed
		}
		// bcrypt 已验证首次读到的哈希。复查期间若密码发生变化，拒绝本次 AUTH，
		// 防止旧凭据建立绑定新密码的会话。
		hash, _, _, err := s.app.submissionMailboxAuthState(ctx, mailbox, "")
		if err != nil || hash != verifiedHash {
			return smtpserver.ErrAuthFailed
		}
		_ = s.app.clearLoginAccountFailures(ctx, account)
		s.app.auditLoginAttempt("smtp", "success", account, s.remoteIP)
		s.user, s.mailbox, s.authHash = user, mailbox, hash
		return nil
	}), nil
}

func (s *submissionSession) Mail(from string, _ *smtpserver.MailOptions) error {
	if s.user == nil || s.mailbox == nil {
		return smtpserver.ErrAuthRequired
	}
	// 每个 MAIL FROM 都开始一个新事务。以前只有授权成功才清空，被拒的
	// MAIL 会把上一封信的 envelope 留在会话里，随后 DATA 仍能发出去。
	s.Reset()
	from, err := normalizeEmailStrict(from)
	if err != nil {
		return smtpError(553, smtpserver.EnhancedCode{5, 7, 1}, "sender must match authenticated mailbox")
	}
	ctx, cancel := submissionContext()
	defer cancel()
	if _, err := s.recheck(ctx, ""); err != nil {
		return err
	}
	authorized, _, err := s.app.authorizedSender(ctx, s.mailbox, from)
	if err != nil {
		// 只有「这个身份没被授权」是永久错误；数据库/上下文故障重试可能成功，
		// 回 553 会让客户端把信直接退掉。
		if errors.Is(err, errSenderNotAuthorized) {
			return smtpError(553, smtpserver.EnhancedCode{5, 7, 1}, "sender must match authenticated mailbox")
		}
		return smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "sender authorization check failed")
	}
	if from == "" || from != authorized {
		return smtpError(553, smtpserver.EnhancedCode{5, 7, 1}, "sender must match authenticated mailbox")
	}
	s.mailFrom = from
	return nil
}

func (s *submissionSession) Rcpt(to string, _ *smtpserver.RcptOptions) error {
	if s.user == nil || s.mailbox == nil {
		return smtpserver.ErrAuthRequired
	}
	// 外域收件人的 local part 原样保留（只归一化域）；无效地址在 RCPT 就拒绝，
	// 不能 250 收下再让队列把它丢掉——那等于告诉客户端「已接受」然后静默丢信。
	if strings.ContainsAny(to, "\r\n") {
		return smtpError(501, smtpserver.EnhancedCode{5, 1, 3}, "invalid recipient")
	}
	to = normalizeRecipientAddress(to)
	if to == "" || !validRecipientAddress(to) {
		return smtpError(501, smtpserver.EnhancedCode{5, 1, 3}, "invalid recipient")
	}
	// 去重也会返回成功，必须先复核会话，撤权后及时清空已接受的信封。
	ctx, cancel := submissionContext()
	defer cancel()
	name := deliveryDomainName(to)
	domain, err := s.recheck(ctx, name)
	if err != nil {
		return err
	}
	// SMTP clients may repeat RCPT after retries or address-book expansion. Treat a
	// duplicate as already accepted so it does not consume recipient quota or rate.
	for _, existing := range s.recipients {
		if strings.EqualFold(existing, to) {
			return nil
		}
	}
	// The same cap the compose paths apply, refused at RCPT so the client never gets
	// to stream a message that would only be rejected afterwards.
	if len(s.recipients) >= maxRecipientsPerMessage {
		// 这是确定性的策略上限，必须回 5xx：回 4xx 会让客户端把它当成临时错误
		// 反复重试，前 100 个收件人也一直收不到信，最后只剩一封延迟退信。
		// go-smtp 自己的 MaxRecipients 上限（452）在 200，永远轮不到它。
		return smtpError(552, smtpserver.EnhancedCode{5, 5, 3}, fmt.Sprintf("too many recipients: max %d", maxRecipientsPerMessage))
	}
	// 已校验的外域地址无需再展开别名。DATA 仍重新解析所有收件人。
	plan := localDeliveryPlan{External: []string{to}}
	if domain.active {
		plan, err = s.app.resolveLocalDeliveryWithDomains(ctx, []string{to}, map[string]deliveryDomain{name: domain})
		if err != nil {
			return smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "recipient lookup failed")
		}
	}
	if len(plan.Missing) > 0 {
		return smtpError(550, smtpserver.EnhancedCode{5, 1, 1}, "no such recipient")
	}
	if strings.TrimSpace(s.app.config().SMTPHost) == "" && len(plan.External) > 0 {
		// 没配中继时不能假装接受外域收件人：以前会回 250，然后静默丢掉。
		return smtpError(550, smtpserver.EnhancedCode{5, 7, 1}, "relay not configured for this domain")
	}
	if len(plan.Targets) == 0 && len(plan.Unknown) == 0 && len(plan.External) == 0 {
		return smtpError(550, smtpserver.EnhancedCode{5, 1, 1}, "no such recipient")
	}
	s.recipients = append(s.recipients, to)
	return nil
}

// 每封提交都要 io.ReadAll 进内存（上限 35MB）；不限并发时几十个连接就能把
// 进程顶到 OOM，连带 webmail/IMAP/发信 worker 一起挂掉。
var submissionSlots = make(chan struct{}, 8)

// 一个已认证账号再单独限流，避免同一客户端开多个慢连接占满全局提交槽位。
const submissionUserSlotLimit = 2

var (
	submissionUserSlotsMu sync.Mutex
	submissionUserSlots   = map[string]int{}
)

func acquireSubmissionSlot(userID string) bool {
	select {
	case submissionSlots <- struct{}{}:
	default:
		return false
	}
	submissionUserSlotsMu.Lock()
	if submissionUserSlots[userID] >= submissionUserSlotLimit {
		submissionUserSlotsMu.Unlock()
		<-submissionSlots
		return false
	}
	submissionUserSlots[userID]++
	submissionUserSlotsMu.Unlock()
	return true
}

func releaseSubmissionSlot(userID string) {
	submissionUserSlotsMu.Lock()
	if submissionUserSlots[userID] <= 1 {
		delete(submissionUserSlots, userID)
	} else {
		submissionUserSlots[userID]--
	}
	submissionUserSlotsMu.Unlock()
	<-submissionSlots
}

func (s *submissionSession) Data(r io.Reader) error {
	if s.user == nil || s.mailbox == nil {
		return smtpserver.ErrAuthRequired
	}
	if s.mailFrom == "" || len(s.recipients) == 0 {
		return smtpError(503, smtpserver.EnhancedCode{5, 5, 1}, "missing sender or recipients")
	}
	{
		ctx, cancel := submissionContext()
		_, err := s.recheck(ctx, "")
		cancel()
		if err != nil {
			return err
		}
	}
	if !acquireSubmissionSlot(s.user.ID) {
		return smtpError(452, smtpserver.EnhancedCode{4, 7, 0}, "too many concurrent submissions, retry later")
	}
	defer releaseSubmissionSlot(s.user.ID)
	body := io.Reader(r)
	if s.conn != nil {
		body = submissionDeadlineReader{
			r:        r,
			conn:     s.conn,
			idle:     submissionDataIdleTimeout,
			deadline: time.Now().Add(submissionDataTotalTimeout),
		}
	}
	raw, err := s.app.readSubmissionBody(body)
	// 上传最长可持续 15 分钟，读完后用新的命令预算确认口令与发信权限仍有效。
	if err == nil {
		ctx, cancel := submissionContext()
		defer cancel()
		if _, err := s.recheck(ctx, ""); err != nil {
			return err
		}
		err = s.app.submitSMTPBytes(ctx, s.user, s.mailbox, s.mailFrom, s.recipients, raw)
	}
	if err != nil {
		var smtpErr *smtpserver.SMTPError
		if errors.As(err, &smtpErr) {
			return smtpErr
		}
		// 发件人自己的邮箱满了是永久失败：以前落到 451 4.0.0，客户端会把
		// 整封（最多 35MB）反复重传，还永远不知道原因是配额。552 5.2.2
		// 与收件方「mailbox full」语义一致，客户端会直接退信。
		if errors.Is(err, errMailboxQuotaExceeded) {
			return smtpError(552, smtpserver.EnhancedCode{5, 2, 2}, "mailbox quota exceeded")
		}
		return smtpError(451, smtpserver.EnhancedCode{4, 0, 0}, "message submission failed")
	}
	s.Reset()
	return nil
}

func (s *submissionSession) Reset() {
	s.mailFrom = ""
	s.recipients = nil
}

func (s *submissionSession) Logout() error {
	s.Reset()
	return nil
}

func (a *App) authenticateSubmission(ctx context.Context, username, password string) (*User, *Mailbox, error) {
	user, mb, _, err := a.verifySubmissionPassword(ctx, username, password)
	return user, mb, err
}

func (a *App) verifySubmissionPassword(ctx context.Context, username, password string) (*User, *Mailbox, string, error) {
	address := normalizeEmail(username)
	if address == "" {
		return nil, nil, "", errors.New("missing username")
	}
	var mb Mailbox
	var passwordHash, created string
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,status,created_at
		FROM mailboxes WHERE address=? AND status='active' AND EXISTS (SELECT 1 FROM domains d WHERE d.id=mailboxes.domain_id AND d.status='active')`, address)
	if err := row.Scan(&mb.ID, &mb.UserID, &mb.DomainID, &mb.LocalPart, &mb.Address, &mb.DisplayName, &passwordHash, &mb.QuotaMB, &mb.Status, &created); err != nil {
		// #32：不存在的邮箱也做一次 bcrypt，消除按响应时间枚举有效邮箱的时序差。
		_ = bcrypt.CompareHashAndPassword(dummyLoginPasswordHash, []byte(password))
		return nil, nil, "", err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil {
		return nil, nil, "", err
	}
	mb.CreatedAt = parseTime(created)
	user, err := a.userByID(ctx, mb.UserID)
	if err != nil {
		return nil, nil, "", err
	}
	if user.Disabled {
		return nil, nil, "", errors.New("user disabled")
	}
	if !userHasPermission(user, PermissionMailSend) {
		return nil, nil, "", errors.New("send permission required")
	}
	return user, &mb, passwordHash, nil
}

func (a *App) readSubmissionBody(r io.Reader) ([]byte, error) {
	cfg := *a.config()
	raw, err := io.ReadAll(io.LimitReader(r, outboundMessageSizeLimit(cfg)+1))
	if err != nil {
		return nil, err
	}
	// 限流读取与超限判断必须使用同一配置，避免上传中调高上限后接受截断报文。
	if err := validateOutboundMessageSize(cfg, int64(len(raw))); err != nil {
		return nil, smtpError(552, smtpserver.EnhancedCode{5, 3, 4}, err.Error())
	}
	return raw, nil
}

func (a *App) submitSMTPMessage(ctx context.Context, user *User, mb *Mailbox, mailFrom string, recipients []string, r io.Reader) error {
	raw, err := a.readSubmissionBody(r)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), submissionCommandTimeout)
	defer cancel()
	return a.submitSMTPBytes(ctx, user, mb, mailFrom, recipients, raw)
}

func (a *App) submitSMTPBytes(ctx context.Context, user *User, mb *Mailbox, mailFrom string, recipients []string, raw []byte) error {
	if err := validateOutboundMessageSize(*a.config(), int64(len(raw))); err != nil {
		return smtpError(552, smtpserver.EnhancedCode{5, 3, 4}, err.Error())
	}
	prepared, msg, attachments, err := a.prepareSubmittedMessage(ctx, user, raw, mb, mailFrom, recipients)
	if err != nil {
		return err
	}
	msg.MailboxID = mb.ID
	// 同一封邮件（Message-ID 相同）再次提交、且上一轮已经入队/投递成功，属于
	// 客户端没收到 250 后的重投，不能扣配额：日限额 1 的用户重投会直接吃 452，
	// 而队列里其实已经有那封信。新邮件与失败重发仍照常计费。
	duplicateSubmission := false
	resubmitSentCopyID := ""
	var priorRelay submissionRelayVersion
	var history submissionPreflight
	if msg.MessageID != "" {
		// Sent、额度和投递任务分步写入。复用按键计数的进程内锁，
		// 同一信箱的并发重投等首轮交接完成后再判重。独立前缀避免
		// 与后续按实际 mail ID 加锁的 Maildir 写入互锁。
		defer a.lockMaildirMessage("submission\x00" + mb.ID + "\x00" + msg.MessageID)()
		if err := ctx.Err(); err != nil {
			return err
		}
		history, err = a.submissionHistory(ctx, mb.ID, msg.MessageID)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err = a.ensureFolder(ctx, mb.ID, "Sent"); err != nil {
				return err
			}
			history, err = a.submissionHistory(ctx, mb.ID, msg.MessageID)
		}
		if err != nil {
			return err
		}
		sentCopyID, queuedID := history.sentID, history.queuedID
		if queuedID == "" && history.hasKey && !history.envelope.Valid {
			history.envelope, duplicateSubmission, err = a.clearedSubmissionReceipt(ctx, mb.ID, msg.MessageID)
			if err != nil {
				return err
			}
		}
		if queuedID == "" && (history.envelope.Valid || duplicateSubmission) {
			// 本地交接或已清理中继的成功、部分成功、结果未知记录仍然有效。
			duplicateSubmission = true
		} else if queuedID != "" || sentCopyID != "" {
			switch {
			case queuedID == "":
				needRequeue, err := a.localDeliveryNeedsRequeue(ctx, sentCopyID)
				if err != nil {
					return err
				}
				duplicateSubmission = !needRequeue
			case history.status == sendQueueStatusFailed || history.status == sendQueueStatusCanceled:
				previous, handled, err := scanSubmissionQueueState(a.db.QueryRowContext(ctx, `SELECT `+a.submissionQueueStateColumns()+`
					FROM send_queue WHERE mailbox_id=? AND source=? AND message_id=?`, mb.ID, sendSourceSubmission, msg.MessageID), &priorRelay)
				if err != nil {
					return err
				}
				if previous != queuedID {
					return errSendQueueInFlight
				}
				duplicateSubmission = handled
			default:
				// 已交接的任务无需读取失败审计。原信封和队列状态来自同一快照。
				duplicateSubmission = true
			}
			// 上一轮失败/取消、这次会真正重发：Sent 副本必须换成这次提交的
			// 收件人与正文。放在限额检查之后再改，避免被 452 拒绝的重发
			// 也把已归档的旧内容覆盖掉。
			if !duplicateSubmission && sentCopyID != "" {
				resubmitSentCopyID = sentCopyID
			}
		} else if history.hasKey {
			// 配置中继时也会有纯本地信封，移动 Sent 后仍需按本地任务去重。
			handled, lerr := a.localDeliveryForDedupeKey(ctx, a.db, mb.ID, msg.MessageID)
			if lerr != nil {
				return lerr
			}
			duplicateSubmission = handled
		}
	}
	// #13/#38：同一 Message-ID 的重投只能是「同一封信」。新增收件人时，本地侧会
	// 绕过额度投递、外部侧会被静默丢弃却回 250；两者都不可接受，直接 554 让
	// 客户端换新的 Message-ID。只在按去重处理（上一轮已投递/仍在队列）时检查：
	// 上一轮失败/取消后改收件人重发会刷新 Sent 副本并重新入队、重新计费，属合法路径。
	if duplicateSubmission {
		prior := map[string]bool{}
		found := history.envelope.Valid
		if found {
			addSubmissionRecipients(prior, history.envelope.String)
		} else {
			prior, found, err = a.priorSubmissionRecipients(ctx, mb.ID, msg.MessageID)
			if err != nil {
				return err
			}
		}
		if found {
			for _, rcpt := range recipients {
				if !prior[strings.ToLower(normalizeRecipientAddress(rcpt))] {
					return smtpError(554, smtpserver.EnhancedCode{5, 6, 0}, "Message-ID reused with different recipients; use a new Message-ID")
				}
			}
		}
		// 原提交已交接。别名、统一收件配置或任务状态变化后，
		// 重放也不能生成新的本地任务或覆盖原队列内容。
		return nil
	}
	// RCPT 与 DATA 之间中继配置和别名都可能变化。扣额度、写 Sent 前重新解析，
	// 外发和本地投递使用同一份结果，避免分开查询时漏掉或重复投递某个目标。
	deliveryPlan, err := a.resolveLocalDelivery(ctx, recipients)
	if err != nil {
		return err
	}
	if len(deliveryPlan.Missing) > 0 {
		return fmt.Errorf("%w: 收件人无有效去处 (%s)", errInvalidRecipient, strings.Join(deliveryPlan.Missing, ", "))
	}
	externalRcpts := deliveryPlan.External
	if len(externalRcpts) > 0 && strings.TrimSpace(a.config().SMTPHost) == "" {
		return smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "relay unavailable")
	}
	if len(externalRcpts) == 0 && len(deliveryPlan.Targets) == 0 && len(deliveryPlan.Unknown) == 0 {
		return smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "no delivery targets available")
	}
	// 配额只在内容真的可发送之后才扣：以前先扣再解析，From 不匹配/超限的
	// 反复重试会把一天额度烧光，正常发信全被 452。
	chargeID, chargeErr := a.recordSMTPRate(ctx, user, mb, len(recipients))
	if chargeErr != nil {
		if errors.Is(chargeErr, errSMTPRateLimited) {
			return smtpError(452, smtpserver.EnhancedCode{4, 7, 0}, chargeErr.Error())
		}
		return chargeErr
	}
	handoffDone := false
	defer func() {
		if !handoffDone {
			a.releaseSMTPRateCharge(context.WithoutCancel(ctx), chargeID)
		}
	}()
	// Keep the existing Sent copy untouched until the replacement relay and local
	// jobs have been accepted together. A failed queue handoff must not archive
	// content that was never accepted for delivery.
	sentID := resubmitSentCopyID
	insertedSent := false
	if sentID == "" {
		sentCopy := msg
		sentCopy.FolderID = history.folderID
		sentID, insertedSent, err = a.insertSentMessageOnce(ctx, sentCopy, attachments)
		if err != nil {
			return err
		}
	}
	if insertedSent {
		// 未完成交接的 Sent 副本会让下次提交被误判为已投递，纯本地重试还会跳过计费。
		defer func() {
			if handoffDone {
				return
			}
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := a.rollbackSubmissionCopy(cleanup, sentID, mb.ID, history.folderID, msg.MessageID); err != nil {
				a.log.Warn("failed to remove unqueued sent copy", "message_id", sentID, "error", err)
			}
		}()
		if err := a.rewriteMessageMaildir(ctx, sentID); err != nil {
			return err
		}
	}
	// 预检后有其他进程抢先写入 Sent，不能沿用过期的判重结果继续交接。
	if !insertedSent && resubmitSentCopyID == "" {
		return errSendQueueInFlight
	}
	if resubmitSentCopyID != "" {
		priorRelay.adoptFolderID = history.folderID
	}
	jobs, err := prepareLocalJobs(sentID, deliveryPlan, msg, attachments)
	if err != nil {
		return err
	}
	var relay *sendQueueInput
	if len(externalRcpts) > 0 {
		relay = &sendQueueInput{UserID: user.ID, MailboxID: mb.ID, SentMessageID: sentID, MessageID: msg.MessageID, Source: sendSourceSubmission, MailFrom: mailFrom, HeaderFrom: msg.From, Recipients: externalRcpts, MIMEBytes: prepared, Now: a.now().UTC()}
		relay.expectedRelay = &priorRelay
		relay.submissionRecipients = recipients
		relay.batchSubmissionAudit = resubmitSentCopyID == "" && a.config().DBDriver == databaseDriverSQLite
	}
	var queueID string
	if relay == nil {
		err = a.enqueueLocalSubmission(ctx, priorRelay, jobs, mb.ID, msg.MessageID, recipients)
	} else {
		queueID, err = a.enqueueDelivery(ctx, relay, jobs)
	}
	if errors.Is(err, errSendRelayUnavailable) {
		return smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "relay unavailable")
	}
	if err != nil {
		return err
	}
	handoffDone = true
	if resubmitSentCopyID != "" {
		if err := a.refreshSentCopyForResubmission(ctx, resubmitSentCopyID, msg, attachments); err != nil {
			// Delivery has already been committed. Returning an SMTP error here
			// would invite another submission even though the replacement is queued.
			a.log.Warn("failed to refresh Sent copy after accepted resubmission", "message_id", msg.MessageID, "error", err)
		}
	}
	if relay != nil && !relay.batchSubmissionAudit {
		a.recordSendAudit(ctx, sendAuditAccepted, sendQueueStatusQueued, sendAuditInput{QueueID: queueID, UserID: user.ID, MailboxID: mb.ID, SentMessageID: sentID, Source: sendSourceSubmission, MailFrom: mailFrom, HeaderFrom: msg.From, Recipients: recipients})
	}
	a.processLocalJobs(ctx, jobs)
	return nil
}

func (a *App) prepareSubmittedMessage(ctx context.Context, user *User, raw []byte, mb *Mailbox, mailFrom string, recipients []string) ([]byte, storedMessage, []AttachmentInput, error) {
	header, body, err := readMessageHeader(raw)
	if err != nil {
		return nil, storedMessage{}, nil, smtpError(554, smtpserver.EnhancedCode{5, 6, 0}, "invalid message")
	}
	// textproto 接受冒号前含空格的字段名，但 Get/Del 匹配不到这些字段。
	for key := range header {
		if strings.ContainsAny(key, " \t") {
			return nil, storedMessage{}, nil, smtpError(554, smtpserver.EnhancedCode{5, 6, 0}, "invalid message header name")
		}
	}
	fromAddress, fromName, ok := singleHeaderAddress(header.Get("From"))
	// serializeMessage 会把同名字段的所有值都写出来，只检查第一个值等于放行
	// 第二个任意 From 地址（Postfix 不会重写）。
	if !ok || fromAddress == "" || len(header.Values("From")) != 1 {
		return nil, storedMessage{}, nil, smtpError(550, smtpserver.EnhancedCode{5, 7, 1}, "From header must contain exactly one address")
	}
	authAddress, fromName, err := a.authorizedSender(ctx, mb, fromAddress)
	if err != nil {
		if errors.Is(err, errSenderNotAuthorized) {
			return nil, storedMessage{}, nil, smtpError(553, smtpserver.EnhancedCode{5, 7, 1}, "sender must match authenticated mailbox")
		}
		return nil, storedMessage{}, nil, smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "sender authorization check failed")
	}
	envelopeFrom, err := normalizeEmailStrict(mailFrom)
	if err != nil || envelopeFrom != authAddress || fromAddress != authAddress {
		return nil, storedMessage{}, nil, smtpError(553, smtpserver.EnhancedCode{5, 7, 1}, "sender must match authenticated mailbox")
	}
	// Sender / Resent-* 同样是发件身份头，客户端会显示「X 代表…发送」，必须与认证邮箱一致（BUG-028）。
	for _, name := range []string{"Sender", "Resent-From", "Resent-Sender"} {
		values := header.Values(name)
		for i, value := range values {
			addr, _, ok := singleHeaderAddress(value)
			if !ok || addr != authAddress {
				return nil, storedMessage{}, nil, smtpError(553, smtpserver.EnhancedCode{5, 7, 1}, "sender must match authenticated mailbox")
			}
			// 保留字段数量，避免代发头带出未经核实的显示名或原始地址表示。
			values[i] = formatAddressHeader(fromName, authAddress)
		}
	}
	now := a.now().UTC()
	messageID := strings.TrimSpace(header.Get("Message-Id"))
	// Message-ID 同时决定 Sent 去重和投递重放。不能只取第一项，否则
	// 首项恰好是旧 ID 时会返回成功却没有交接新邮件。相同值仍合并为一个字段。
	for i, value := range header.Values("Message-Id") {
		if i > 0 && strings.TrimSpace(value) != messageID {
			return nil, storedMessage{}, nil, smtpError(554, smtpserver.EnhancedCode{5, 6, 0}, "conflicting Message-ID headers; supply a single Message-ID")
		}
	}
	if messageID == "" {
		messageID = fmt.Sprintf("<%s@%s>", newID("msg"), domainPart(authAddress))
	}
	header.Set("Message-ID", messageID)
	sentAt := parseMailDate(header.Get("Date"))
	if sentAt.IsZero() {
		sentAt = now
		header.Set("Date", sentAt.Format(time.RFC1123Z))
	}
	header.Del("Bcc")
	header.Del("Resent-Bcc")
	// 显示名也换成邮箱/域名上的名字：客户端写什么就发什么，等于允许
	// 「From: PayPal Security <me@example.com>」这种伪造，而落库的
	// msg.FromName 用的是真名，收件人看到的和 Sent 里存的、审计记的三份不一致。
	header.Set("From", formatAddressHeader(fromName, authAddress))
	prepared := serializeMessage(header, body)
	if err := validateOutboundMessageSize(*a.config(), int64(len(prepared))); err != nil {
		return nil, storedMessage{}, nil, smtpError(552, smtpserver.EnhancedCode{5, 3, 4}, err.Error())
	}
	// SMTP 的实际收件人来自信封。纯密送或空地址组不能用发件人填充 To。
	msg, attachments, err := a.parseMaildirMessage(prepared, "")
	if err != nil {
		return nil, storedMessage{}, nil, smtpError(554, smtpserver.EnhancedCode{5, 6, 0}, "invalid message")
	}
	if msg.MessageID == "" {
		msg.MessageID = messageID
	}
	// SMTP 提交以前只受整封 35MB 限制，权限组的单附件/总附件额度完全绕过。
	if err := validateAttachmentLimit(attachments, userLimits(user)); err != nil {
		return nil, storedMessage{}, nil, smtpError(552, smtpserver.EnhancedCode{5, 3, 4}, "attachment limit exceeded")
	}
	msg.InReplyTo = strings.TrimSpace(header.Get("In-Reply-To"))
	msg.References = strings.TrimSpace(header.Get("References"))
	if msg.SentAt.IsZero() {
		msg.SentAt = sentAt
	}
	if msg.ReceivedAt.IsZero() {
		msg.ReceivedAt = sentAt
	}
	msg.From = authAddress
	msg.FromName = fromName
	// parseMaildirMessage 已经解析了第一个字段。补齐其余可见地址后再推断密送，
	// 避免重复解析长列表，也不要把仅出现在后续字段的收件人归入 Bcc。
	msg.To = submissionVisibleAddresses(msg.To, header.Values("To"))
	msg.CC = submissionVisibleAddresses(msg.CC, header.Values("Cc"))
	msg.BCC = deduceBCCRecipients(recipients, msg.To, msg.CC)
	msg.IsRead = true
	msg.RawPath = ""
	if msg.Subject == "" {
		msg.Subject = "(no subject)"
	}
	if msg.Snippet == "" {
		msg.Snippet = snippetFrom(msg.BodyText, msg.BodyHTML)
	}
	return prepared, msg, attachments, nil
}

func (a *App) insertSentMessageOnce(ctx context.Context, msg storedMessage, attachments []AttachmentInput) (string, bool, error) {
	sentFolderID := msg.FolderID
	if sentFolderID == "" {
		var err error
		sentFolderID, err = a.ensureFolder(ctx, msg.MailboxID, "Sent")
		if err != nil {
			return "", false, err
		}
		msg.FolderID = sentFolderID
	}
	if msg.MessageUID == "" {
		msg.MessageUID = newID("uid")
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	committed := false
	messageIDForCleanup := ""
	defer func() {
		if !committed {
			_ = tx.Rollback()
			if messageIDForCleanup != "" {
				a.deleteMessageFiles(ctx, messageIDForCleanup)
			}
		}
	}()
	if msg.MessageID != "" {
		existing, err := sentMessageIDByMessageID(ctx, tx, msg.MailboxID, sentFolderID, msg.MessageID)
		if err == nil {
			if err := a.insertSentDedupeKeyWithDB(ctx, tx, msg.MailboxID, sentFolderID, msg.MessageID); err != nil && !errors.Is(err, errSentDedupeExists) {
				return "", false, err
			}
			if err := tx.Commit(); err != nil {
				return "", false, err
			}
			committed = true
			return existing, false, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", false, err
		}
		if err := a.insertSentDedupeKeyWithDB(ctx, tx, msg.MailboxID, sentFolderID, msg.MessageID); err != nil {
			if !errors.Is(err, errSentDedupeExists) {
				return "", false, err
			}
			existing, qerr := sentMessageIDByMessageID(ctx, tx, msg.MailboxID, sentFolderID, msg.MessageID)
			if qerr == nil {
				if err := tx.Commit(); err != nil {
					return "", false, err
				}
				committed = true
				return existing, false, nil
			}
			if !errors.Is(qerr, sql.ErrNoRows) {
				return "", false, qerr
			}
			// 去重键还在、对应的已发邮件已经被移走或删掉（去重键不会跟着删）。
			// 队列里已有这封信的 delivered/queued/sending 行（或「结果未知」
			// 的失败行）时，它确实已经发出/正在发出（Sent 副本只是被移动或
			// 删除）：再插一份 Sent 会让调用方重新入队，收件人收到第二封。
			if sentID, handled, serr := a.sendQueueStateForMessage(ctx, tx, msg.MailboxID, msg.MessageID); serr != nil {
				return "", false, serr
			} else if sentID != "" && handled {
				if err := tx.Commit(); err != nil {
					return "", false, err
				}
				committed = true
				return sentID, false, nil
			} else if sentID == "" {
				// 没有外发任务时，单独按去重键查本地投递。
				handled, lerr := a.localDeliveryForDedupeKey(ctx, tx, msg.MailboxID, msg.MessageID)
				if lerr != nil {
					return "", false, lerr
				}
				if handled {
					if err := tx.Commit(); err != nil {
						return "", false, err
					}
					committed = true
					return "", false, nil
				}
			}
			// 队列里也没有：把孤儿键刷新后继续，否则这个 Message-ID
			// 会永久返回 451，用户再也发不出这封信。
			if _, insErr := tx.ExecContext(ctx, `INSERT INTO sent_message_dedupe_keys(mailbox_id,folder_id,message_id,created_at) VALUES(?,?,?,?)
				ON CONFLICT(mailbox_id,folder_id,message_id) DO UPDATE SET created_at=excluded.created_at`,
				msg.MailboxID, sentFolderID, msg.MessageID, a.now().UTC().Format(time.RFC3339Nano)); insErr != nil {
				return "", false, insErr
			}
		}
	}
	id, err := a.insertMessageWithDB(ctx, tx, msg, attachments)
	if err != nil {
		return "", false, err
	}
	messageIDForCleanup = id
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	committed = true
	return id, true, nil
}

var errSentDedupeExists = errors.New("sent message already exists")

// refreshSentCopyForResubmission 用这次提交的内容覆盖同一 Message-ID 的 Sent
// 副本。只在上一轮队列行失败/取消、即将重新入队时调用：客户端编辑失败的
// 草稿后用同一 Message-ID 重发，enqueueSend 会把队列载荷换成新正文与新
// 收件人；Sent 若继续复用旧行，归档里就会是第一次的收件人与正文。
func (a *App) refreshSentCopyForResubmission(ctx context.Context, sentID string, msg storedMessage, attachments []AttachmentInput) error {
	var oldSize int64
	var folderID string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(size_bytes,0),COALESCE(folder_id,'') FROM messages WHERE id=?`, sentID).Scan(&oldSize, &folderID); err != nil {
		return err
	}
	if folderID == "" {
		return fmt.Errorf("sent copy %s has no folder", sentID)
	}
	newSize := int64(len(msg.BodyText) + len(msg.BodyHTML))
	for i := range attachments {
		data, err := attachments[i].contentBytes()
		if err != nil {
			return err
		}
		newSize += int64(len(data))
	}
	if newSize > oldSize {
		if err := a.ensureMailboxQuotaAvailable(ctx, a.db, msg.MailboxID, newSize-oldSize); err != nil {
			return err
		}
	}

	type storedAttachment struct{ id, path string }
	oldAttachments := []storedAttachment{}
	rows, err := a.db.QueryContext(ctx, `SELECT id,COALESCE(storage_path,'') FROM attachments WHERE message_id=?`, sentID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var item storedAttachment
		if err := rows.Scan(&item.id, &item.path); err != nil {
			rows.Close()
			return err
		}
		oldAttachments = append(oldAttachments, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	written := make([]string, 0, len(attachments))
	defer func() {
		if committed {
			return
		}
		_ = tx.Rollback()
		for _, path := range written {
			if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				a.log.Warn("failed to remove attachment file during resubmit rollback", "path", path, "error", rmErr)
			}
		}
	}()
	if _, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE message_id=?`, sentID); err != nil {
		return err
	}
	for _, att := range attachments {
		path, storeErr := a.storeAttachmentWithDB(ctx, tx, sentID, att)
		if path != "" {
			written = append(written, path)
		}
		if storeErr != nil {
			return storeErr
		}
	}
	threadID, err := a.resolveThreadIDWithDB(ctx, tx, msg.MailboxID, msg.MessageID, msg.InReplyTo, msg.References)
	if err != nil {
		return err
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `UPDATE messages SET subject=?,from_addr=?,from_name=?,to_addrs=?,cc_addrs=?,bcc_addrs=?,sent_at=?,received_at=?,snippet=?,body_text=?,body_html=?,has_attachments=?,size_bytes=?,reply_to=?,in_reply_to=?,msg_references=?,thread_id=?,is_read=1,updated_at=? WHERE id=?`,
		validUTF8(msg.Subject), validUTF8(msg.From), validUTF8(msg.FromName), jsonEncode(msg.To), jsonEncode(msg.CC), jsonEncode(msg.BCC),
		msg.SentAt.UTC().Format(time.RFC3339Nano), messageTimestamp(msg.ReceivedAt),
		validUTF8(msg.Snippet), validUTF8(msg.BodyText), validUTF8(msg.BodyHTML), boolInt(len(attachments) > 0), newSize,
		validUTF8(msg.ReplyTo), validUTF8(msg.InReplyTo), validUTF8(msg.References), threadID, now, sentID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	// 旧附件行已在事务里删除，这些文件不再被任何行引用：先删文件再重建 raw。
	// 反过来的话 rewrite 失败会返回错误，而旧文件留在磁盘上成为无主副本。
	attachmentsRoot := filepath.Join(a.config().DataDir, "attachments")
	for _, item := range oldAttachments {
		if item.path == "" {
			continue
		}
		ok, pathErr := pathIsUnderRoot(attachmentsRoot, item.path)
		if pathErr != nil || !ok {
			a.log.Warn("refusing to delete replaced attachment outside data dir", "path", item.path, "message_id", sentID)
			continue
		}
		if rmErr := os.Remove(item.path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			a.log.Warn("failed to remove replaced attachment file", "path", item.path, "error", rmErr)
		}
	}
	// 重建 raw 邮件：rewrite 会顺带更新 raw_path/imap_modseq。失败时库里已是
	// 新内容、maildir 还是旧信，返回错误让客户端重试（下一次 refresh 重写）。
	return a.rewriteMessageMaildir(ctx, sentID)
}

func (a *App) insertSentDedupeKeyWithDB(ctx context.Context, db dbExecutor, mailboxID, folderID, messageID string) error {
	if strings.TrimSpace(messageID) == "" {
		return nil
	}
	query := insertIgnoreSQL(databaseDriverSQLite, `INSERT INTO sent_message_dedupe_keys(mailbox_id,folder_id,message_id,created_at) VALUES(?,?,?,?)`, `(mailbox_id,folder_id,message_id)`)
	res, err := db.ExecContext(ctx, query, mailboxID, folderID, messageID, a.now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if rows, err := res.RowsAffected(); err == nil && rows == 0 {
		return errSentDedupeExists
	}
	return nil
}

func addSubmissionRecipients(set map[string]bool, raw string) {
	var items []any
	if json.Unmarshal([]byte(raw), &items) != nil {
		return
	}
	for _, item := range items {
		switch v := item.(type) {
		case string:
			set[strings.ToLower(normalizeRecipientAddress(v))] = true
		case map[string]any:
			for _, key := range []string{"address", "Address", "email", "Email"} {
				if s, ok := v[key].(string); ok {
					set[strings.ToLower(normalizeRecipientAddress(s))] = true
				}
			}
		}
	}
}

// 先查别名展开前的原信封。只有旧任务缺少交接记录时才回退到副本与队列。
func (a *App) priorSubmissionRecipients(ctx context.Context, mailboxID, messageID string) (map[string]bool, bool, error) {
	set := map[string]bool{}
	found := false

	var accepted sql.NullString
	// 新任务直接读同事务写入的原信封。旧任务和外部数据库沿用审计回退。
	envelope := `(SELECT e.recipients_json FROM send_audit_events e WHERE e.queue_id=sq.id
    AND e.sent_message_id=sq.sent_message_id AND e.event=? ORDER BY e.created_at DESC,e.id DESC LIMIT 1)`
	if a.config().DBDriver == databaseDriverSQLite {
		envelope = `COALESCE((SELECT r.recipients_json FROM relay_submission_envelopes r WHERE r.queue_id=sq.id),` + envelope + `)`
	}
	query := `SELECT ` + envelope + ` FROM send_queue sq WHERE sq.mailbox_id=? AND sq.source=? AND sq.message_id=? AND sq.message_id<>''`
	args := []any{sendAuditAccepted, mailboxID, sendSourceSubmission, messageID}
	if a.config().DBDriver == databaseDriverSQLite {
		// 失败的本地任务可用同一 Message-ID 改投中继，外发队列存在时以其为准。
		query += ` UNION ALL SELECT recipients_json FROM local_submission_envelopes l
    WHERE mailbox_id=? AND message_id=? AND NOT EXISTS (SELECT 1 FROM send_queue sq
    WHERE sq.mailbox_id=l.mailbox_id AND sq.message_id=l.message_id AND sq.source=?)`
		args = append(args, mailboxID, messageID, sendSourceSubmission)
	}
	err := a.db.QueryRowContext(ctx, query, args...).Scan(&accepted)
	if err == nil && accepted.Valid {
		addSubmissionRecipients(set, accepted.String)
		return set, true, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	// 旧记录可能只剩收件副本或队列，合并读取以保持同一快照。
	rows, err := a.db.QueryContext(ctx, `SELECT to_addrs,cc_addrs,bcc_addrs FROM messages WHERE mailbox_id=? AND message_id=? AND message_id<>''
        UNION ALL SELECT recipients_json,'[]','[]' FROM send_queue WHERE mailbox_id=? AND message_id=? AND message_id<>'' AND source=?`, mailboxID, messageID, mailboxID, messageID, sendSourceSubmission)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var to, cc, bcc string
		if err := rows.Scan(&to, &cc, &bcc); err != nil {
			return nil, false, err
		}
		found = true
		addSubmissionRecipients(set, to)
		addSubmissionRecipients(set, cc)
		addSubmissionRecipients(set, bcc)
	}
	return set, found, rows.Err()
}

type submissionPreflight struct {
	folderID, sentID, queuedID, status string
	hasKey                             bool
	envelope                           sql.NullString
}

// 同一快照读取 Sent、去重键和原信封。失败或取消的任务仍需检查审计和版本，
// 真正写入时仍在事务里复核去重键和队列状态。
func (a *App) submissionHistory(ctx context.Context, mailboxID, messageID string) (submissionPreflight, error) {
	var h submissionPreflight
	envelope := "NULL"
	if a.config().DBDriver == databaseDriverSQLite {
		// 失败和取消需要二次检查，不能沿用可能已被并发替换的旧信封。
		envelope = `CASE WHEN sq.sent_message_id<>'' AND sq.status NOT IN ('failed','canceled') THEN
      (SELECT r.recipients_json FROM relay_submission_envelopes r WHERE r.queue_id=sq.id)
    WHEN sq.id IS NULL AND k.message_id IS NOT NULL THEN
      (SELECT l.recipients_json FROM local_submission_envelopes l
       WHERE l.mailbox_id=k.mailbox_id AND l.message_id=k.message_id AND (m.id IS NULL OR l.source_id=m.id)
       AND EXISTS (SELECT 1 FROM local_delivery_jobs j WHERE j.source_id=l.source_id AND j.status NOT IN ('failed','canceled')))
    END`
	}
	err := a.db.QueryRowContext(ctx, `SELECT f.id,COALESCE(m.id,''),k.message_id IS NOT NULL,
    COALESCE(sq.sent_message_id,''),COALESCE(sq.status,''),`+envelope+`
    FROM folders f
    LEFT JOIN messages m ON m.mailbox_id=f.mailbox_id AND m.folder_id=f.id AND m.message_id=? AND m.message_id<>''
    LEFT JOIN sent_message_dedupe_keys k ON k.mailbox_id=f.mailbox_id AND k.folder_id=f.id AND k.message_id=?
    LEFT JOIN send_queue sq ON sq.mailbox_id=f.mailbox_id AND sq.source=? AND sq.message_id=? AND sq.message_id<>''
    WHERE f.mailbox_id=? AND lower(f.name)='sent' LIMIT 1`, messageID, messageID, sendSourceSubmission, messageID, mailboxID).Scan(&h.folderID, &h.sentID, &h.hasKey, &h.queuedID, &h.status, &h.envelope)
	return h, err
}

func sentMessageIDByMessageID(ctx context.Context, db dbQueryer, mailboxID, folderID, messageID string) (string, error) {
	var existing string
	err := db.QueryRowContext(ctx, `SELECT id FROM messages WHERE mailbox_id=? AND folder_id=? AND message_id=? AND message_id <> '' LIMIT 1`, mailboxID, folderID, messageID).Scan(&existing)
	return existing, err
}

const submissionUnsafeFailureSQL = `e.status='failed' AND (e.error LIKE 'recipients deferred: %'
 OR e.error LIKE '%delivery outcome unknown%' OR e.error LIKE '%send attempt interrupted after the last allowed attempt%')`

const clearedSubmissionAuditSQL = `e.source='` + sendSourceSubmission + `' AND e.queue_id<>''
 AND (e.event='delivered' OR (` + submissionUnsafeFailureSQL + `))`

func (a *App) clearedSubmissionReceiptSQL() string {
	join := "JOIN"
	if a.config().DBDriver == databaseDriverSQLite {
		// ORDER BY + LIMIT 会诱使 SQLite 从邮箱的最新审计倒扫。先按 Message-ID
		// 找到发件副本，再按副本和邮箱查审计，只对匹配的交接记录排序。
		join = "CROSS JOIN"
	}
	return `SELECT (SELECT orig.recipients_json FROM send_audit_events orig
   WHERE orig.queue_id=e.queue_id AND orig.sent_message_id=e.sent_message_id AND orig.event='accepted'
   ORDER BY orig.created_at DESC,orig.id DESC LIMIT 1)
 FROM messages m ` + join + ` send_audit_events e ON e.sent_message_id=m.id AND e.mailbox_id=m.mailbox_id
 WHERE m.mailbox_id=? AND m.message_id=? AND m.message_id<>'' AND ` + clearedSubmissionAuditSQL + `
 ORDER BY e.created_at DESC,e.id DESC LIMIT 1`
}

// 清空队列会删除原中继和信封，但仍保留审计。通过发件副本定位交付结果，
// 包括已移到其他文件夹的副本。仅排队、取消或明确拒收都允许重新提交。
func (a *App) clearedSubmissionReceipt(ctx context.Context, mailboxID, messageID string) (sql.NullString, bool, error) {
	var envelope sql.NullString
	err := a.db.QueryRowContext(ctx, a.clearedSubmissionReceiptSQL(), mailboxID, messageID).Scan(&envelope)
	if errors.Is(err, sql.ErrNoRows) {
		return envelope, false, nil
	}
	return envelope, err == nil, err
}

// 旧队列可能只有失败审计保留了部分成功或投递结果未知的记录。
const submissionUnsafeAuditSQL = `EXISTS (SELECT 1 FROM send_audit_events e WHERE e.queue_id=send_queue.id
 AND e.sent_message_id=send_queue.sent_message_id AND ` + submissionUnsafeFailureSQL + `)`

// 预检和实际替换都要核对投递状态，即使并发重试后状态和时间戳又与预检相同。
func (a *App) submissionReplayGuard() string {
	// 混合信封中，外发失败不代表整封失败。按原中继的 sent_message_id
	// 核对本地任务，即使 Sent 已移动，重投也不能再创建一份收件副本。
	guard := `delivered_at IS NULL AND NOT EXISTS (SELECT 1 FROM local_delivery_jobs j
     WHERE j.source_id=send_queue.sent_message_id AND j.status NOT IN ('failed','canceled'))`
	if a.config().DBDriver == databaseDriverSQLite {
		// 本地任务可能比仍在重试的中继更早过期。SQLite 的成功回执
		// 与本地交付同事务写入，清理任务后仍能按原副本 ID 判重。
		guard += ` AND submission_replay_blocked=0 AND NOT EXISTS (
        SELECT 1 FROM delivery_events e WHERE e.sent_message_id=send_queue.sent_message_id
          AND e.sent_message_id<>'' AND e.provider='local' AND e.status='delivered')`
	}
	// 旧任务可能没有持久化重放标记。审计可在预检之后单独提交，
	// 必须让实际 UPDATE / DELETE 与预检使用同一套不可重放条件。
	return guard + " AND NOT " + submissionUnsafeAuditSQL + " AND NOT " + a.sendQueueOutcomeSQL(sendQueueUnknownSQL) +
		" AND COALESCE(last_error,'') NOT LIKE 'recipients deferred: %'"
}

func (a *App) submissionQueueStateColumns() string {
	return `send_queue.id,send_queue.updated_at,send_queue.sent_message_id,send_queue.status,
 CASE WHEN ` + a.submissionReplayGuard() + ` THEN 0 ELSE 1 END`
}

type submissionRelayVersion struct {
	id, updatedAt, status string
	adoptFolderID         string // Recheck an existing Sent copy before adopting it.
}

// SQLite rejects a write that would upgrade a stale read snapshot. Lock the
// row explicitly on other databases to serialize adoption and rollback.
func (a *App) lockSubmissionCopy(ctx context.Context, tx *sql.Tx, id, mailboxID, folderID, messageID string) (string, error) {
	query := `SELECT COALESCE(raw_path,'') FROM messages WHERE id=? AND mailbox_id=? AND folder_id=? AND message_id=?`
	if a.config().DBDriver != databaseDriverSQLite {
		query += " FOR UPDATE"
	}
	var path string
	err := tx.QueryRowContext(ctx, query, id, mailboxID, folderID, messageID).Scan(&path)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errSendQueueInFlight
	}
	return path, err
}

// 预检没看到中继时，写入前还要复核本地交付和并发清理的中继回执。
// 原信封可定位移动或删除 Sent 后的任务。最后一条任务被清理后，
// 原信封也会被触发器删除，此时按提交时的副本 ID 检查成功回执。
const submissionLocalHandoffGuard = `NOT EXISTS (
 SELECT 1 FROM (
   SELECT ? AS source_id UNION ALL
   SELECT source_id FROM local_submission_envelopes WHERE mailbox_id=? AND message_id=?
 ) src WHERE EXISTS (SELECT 1 FROM local_delivery_jobs j
   WHERE j.source_id=src.source_id AND j.status NOT IN ('failed','canceled'))
 OR EXISTS (SELECT 1 FROM delivery_events e WHERE e.sent_message_id=src.source_id
   AND e.sent_message_id<>'' AND e.provider='local' AND e.status='delivered')
 OR EXISTS (SELECT 1 FROM send_audit_events e WHERE e.sent_message_id=src.source_id
   AND e.sent_message_id<>'' AND ` + clearedSubmissionAuditSQL + `))`

func (a *App) enqueueLocalSubmission(ctx context.Context, prior submissionRelayVersion, jobs []localDeliveryJob, mailboxID, messageID string, recipients []string) error {
	if len(jobs) == 0 {
		return errors.New("no local delivery jobs")
	}

	// 原中继可能仍在退避。撤销旧任务和建立本地任务必须一起提交，且不能覆盖并发重试。
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if prior.adoptFolderID != "" {
		if _, err := a.lockSubmissionCopy(ctx, tx, jobs[0].sourceID, mailboxID, prior.adoptFolderID, messageID); err != nil {
			return err
		}
	}
	if prior.id != "" {
		res, err := tx.ExecContext(ctx, `DELETE FROM send_queue WHERE id=? AND source=? AND status=? AND status IN ('failed','canceled')
		AND updated_at=? AND (lease_until IS NULL OR lease_until<=?) AND `+a.submissionReplayGuard(), prior.id, sendSourceSubmission, prior.status, prior.updatedAt, queueTimestamp(a.now()))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return errSendQueueInFlight
		}
	}
	if a.config().DBDriver == databaseDriverSQLite && messageID != "" {
		// 旧中继已在上面按版本撤销。此时仍有同键中继，说明另一进程已抢先交接。
		query := `INSERT INTO local_submission_envelopes(mailbox_id,message_id,source_id,recipients_json)
   SELECT ?,?,?,? WHERE NOT EXISTS (SELECT 1 FROM send_queue
    WHERE mailbox_id=? AND source=? AND message_id=? AND message_id<>'')`
		args := []any{mailboxID, messageID, jobs[0].sourceID, jsonEncode(recipients), mailboxID, sendSourceSubmission, messageID}
		if prior.id == "" {
			query += " AND " + submissionLocalHandoffGuard
			args = append(args, jobs[0].sourceID, mailboxID, messageID)
		}
		query += ` ON CONFLICT(mailbox_id,message_id) DO UPDATE SET
   source_id=excluded.source_id,recipients_json=excluded.recipients_json`
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return errSendQueueInFlight
		}
	}
	if err := a.enqueueLocalJobs(ctx, tx, jobs); err != nil {
		return err
	}
	return tx.Commit()
}

func scanSubmissionQueueState(row *sql.Row, version *submissionRelayVersion) (sentID string, handled bool, err error) {
	var unsafeReplay int
	if err := row.Scan(&version.id, &version.updatedAt, &sentID, &version.status, &unsafeReplay); err != nil {
		return "", false, err
	}
	if version.status == sendQueueStatusFailed || version.status == sendQueueStatusCanceled {
		return sentID, unsafeReplay != 0, nil
	}
	return sentID, true, nil
}

// 移动或删除 Sent 副本后，按提交来源和 Message-ID 找回之前的任务。
func (a *App) sendQueueStateForMessage(ctx context.Context, db dbQueryer, mailboxID, messageID string) (string, bool, error) {
	if strings.TrimSpace(messageID) == "" {
		return "", false, nil
	}
	sentID, handled, err := scanSubmissionQueueState(db.QueryRowContext(ctx, `SELECT `+a.submissionQueueStateColumns()+`
		FROM send_queue WHERE mailbox_id=? AND source=? AND message_id=?`, mailboxID, sendSourceSubmission, messageID), &submissionRelayVersion{})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return sentID, handled, err
}

// 调用方已在预检或插入冲突时确认去重键存在。孤儿键本身不能证明邮件已交付。
func (a *App) localDeliveryForDedupeKey(ctx context.Context, db dbQueryer, mailboxID, messageID string) (bool, error) {
	// 已清空的 catch-all 任务没有收件副本 ID，普通任务的副本也可能被删除。
	// 优先按原邮箱和交接时的 source_id 查找，避免跨邮箱匹配同名 Message-ID。
	if a.config().DBDriver == databaseDriverSQLite {
		var handled bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM local_delivery_jobs j
    WHERE j.source_id=l.source_id AND j.status NOT IN ('failed','canceled'))
    OR EXISTS (SELECT 1 FROM delivery_events e WHERE e.sent_message_id=l.source_id AND e.provider='local' AND e.status='delivered')
    FROM local_submission_envelopes l WHERE l.mailbox_id=? AND l.message_id=?`, mailboxID, messageID).Scan(&handled)
		if !errors.Is(err, sql.ErrNoRows) {
			return handled, err
		}
		// 最后一条任务清理时原信封也随之删除。已移动的 Sent 仍可按副本 ID
		// 与本地成功回执关联，不能只凭相同的 RFC Message-ID 跨邮箱判重。
		err = db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM messages m
          JOIN delivery_events e ON e.sent_message_id=m.id
          WHERE m.mailbox_id=? AND m.message_id=? AND m.message_id<>''
          AND e.provider='local' AND e.status='delivered')`, mailboxID, messageID).Scan(&handled)
		if err != nil || handled {
			return handled, err
		}
	}
	// 已移动的副本仍能通过 source_id 精确定位任务。数据库里已有
	// 对应副本时避免扫描全部本地任务的附件载荷。
	var active, total int
	err := db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN j.status IN ('failed','canceled') THEN 0 ELSE 1 END),0), COUNT(*)
		FROM messages m JOIN local_delivery_jobs j ON j.source_id=m.id
		WHERE m.mailbox_id=? AND m.message_id=? AND m.message_id<>'' `, mailboxID, messageID).Scan(&active, &total)
	if err != nil || total > 0 {
		return active > 0, err
	}
	// Sent 已删除时，收件副本单凭 Message-ID 无法区分发件邮箱。
	// 已知原信封或混合投递中继属于其他邮箱的任务不能作为本次交接证据。
	query := `SELECT 1 FROM local_delivery_jobs j
 WHERE j.status NOT IN ('failed','canceled') AND (
   EXISTS (SELECT 1 FROM messages m WHERE m.id=j.message_id AND m.message_id=?
     AND m.mailbox_id=j.target_mailbox_id AND NOT EXISTS (SELECT 1 FROM messages src WHERE src.id=j.source_id)
     AND NOT EXISTS (SELECT 1 FROM send_queue sq WHERE sq.sent_message_id=j.source_id AND sq.mailbox_id<>?)`
	args := []any{messageID, mailboxID}
	if a.config().DBDriver == databaseDriverSQLite {
		query += ` AND NOT EXISTS (SELECT 1 FROM local_submission_envelopes l WHERE l.source_id=j.source_id))
 OR (json_extract(CASE WHEN json_valid(j.payload) THEN j.payload ELSE '{}' END,'$.Message.MailboxID')=?
 AND json_extract(CASE WHEN json_valid(j.payload) THEN j.payload ELSE '{}' END,'$.Message.MessageID')=?)`
		args = append(args, mailboxID, messageID)
	} else {
		query += ")"
	}
	var exists int
	err = db.QueryRowContext(ctx, query+") LIMIT 1", args...).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Keep adopted copies even when only delivery history remains. Remove a
// provisional copy and its dedupe key together, then clean up its files.
func (a *App) rollbackSubmissionCopy(ctx context.Context, id, mailboxID, folderID, messageID string) error {
	defer a.lockMaildirMessage(id)()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	path, err := a.lockSubmissionCopy(ctx, tx, id, mailboxID, folderID, messageID)
	if errors.Is(err, errSendQueueInFlight) {
		return nil
	}
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE id=?
 AND NOT EXISTS (SELECT 1 FROM send_queue WHERE sent_message_id=?)
 AND NOT EXISTS (SELECT 1 FROM local_delivery_jobs WHERE source_id=?)
 AND NOT EXISTS (SELECT 1 FROM delivery_events WHERE sent_message_id=?)
 AND NOT EXISTS (SELECT 1 FROM send_audit_events WHERE sent_message_id=? AND mailbox_id=? AND source='submission')
 AND NOT EXISTS (SELECT 1 FROM external_imap_messages WHERE local_message_id=?)
 AND NOT EXISTS (SELECT 1 FROM scheduled_sends WHERE draft_id=?)`, id, id, id, id, id, mailboxID, id, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sent_message_dedupe_keys WHERE mailbox_id=? AND folder_id=? AND message_id=?`, mailboxID, folderID, messageID); err != nil {
		return err
	}
	if _, err := a.bumpFolderModSeqWithDB(ctx, tx, folderID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.removeMessageAttachmentDir(id)
	if path != "" {
		return a.removeMaildirPath(context.WithoutCancel(ctx), path)
	}
	return nil
}

func readMessageHeader(raw []byte) (textproto.MIMEHeader, []byte, error) {
	// 用 bufio 精确记录头结束位置，正文直接切片复用 raw 的底层数组，
	// 避免再把整封正文复制一份（大附件时这一份就是几十 MB）。
	//
	// 偏移必须同时减掉「reader 里还没读的」和「bufio 缓冲里还没交出去的」：
	// 只看 br.Buffered() 的话，凡是超过一个 bufio 缓冲区（4096 字节）的邮件，
	// 切出来的正文会变成末尾那一小段，整封信的内容就没了。
	rd := bytes.NewReader(raw)
	br := bufio.NewReader(rd)
	header, err := textproto.NewReader(br).ReadMIMEHeader()
	if err != nil {
		return nil, nil, err
	}
	consumed := len(raw) - rd.Len() - br.Buffered()
	body := raw[consumed:]
	return header, body, nil
}

func serializeMessage(header textproto.MIMEHeader, body []byte) []byte {
	// 普通邮件一次分配。长字段折行会增加 CRLF，先单独写完头部，再按实际
	// 长度追加正文，避免为多出的几字节再分配两倍附件大小的缓冲区。
	const lineLimit = 998
	size := len("\r\n")
	mayFold := false
	keys := make([]string, 0, len(header))
	for key, values := range header {
		keys = append(keys, key)
		for _, value := range values {
			line := len(key) + len(": ") + len(value)
			mayFold = mayFold || line > lineLimit
			size += line + len("\r\n")
		}
	}
	if !mayFold {
		size += len(body)
	}
	var buf bytes.Buffer
	buf.Grow(size)
	sort.SliceStable(keys, func(i, j int) bool {
		return textproto.CanonicalMIMEHeaderKey(keys[i]) < textproto.CanonicalMIMEHeaderKey(keys[j])
	})
	for _, key := range keys {
		values := header[key]
		canonical := textproto.CanonicalMIMEHeaderKey(key)
		for _, value := range values {
			value = strings.ReplaceAll(strings.ReplaceAll(value, "\r", ""), "\n", " ")
			// ReadMIMEHeader 已经展开客户端折行。只对超过 SMTP 行长限制的字段
			// 重新折行，短字段保留原有空白和编码，避免重复编码 Subject。
			if len(canonical)+len(": ")+len(value) > lineLimit {
				writeFoldedMIMEHeader(&buf, canonical, value)
				continue
			}
			buf.WriteString(canonical)
			buf.WriteString(": ")
			buf.WriteString(value)
			buf.WriteString("\r\n")
		}
	}
	buf.WriteString("\r\n")
	buf.Write(body)
	return buf.Bytes()
}

func singleHeaderAddress(value string) (string, string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", "", false
	}
	items, err := netmail.ParseAddressList(value)
	if err != nil || len(items) != 1 {
		decoded := decodeMIMEHeader(value)
		items, err = netmail.ParseAddressList(decoded)
		if err != nil || len(items) != 1 {
			return "", "", false
		}
	}
	item := items[0]
	address, err := normalizeEmailStrict(item.Address)
	if err != nil {
		return "", "", false
	}
	return address, strings.TrimSpace(decodeMIMEHeader(item.Name)), true
}

func submissionVisibleAddresses(first, fields []string) []string {
	for i := 1; i < len(fields); i++ {
		first = append(first, addressList(fields[i])...)
	}
	return dedupeEmails(first)
}

func deduceBCCRecipients(envelope, to, cc []string) []string {
	visible := map[string]bool{}
	for _, item := range append(to, cc...) {
		if email := normalizeRecipientAddress(item); email != "" {
			visible[strings.ToLower(email)] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range envelope {
		email := normalizeRecipientAddress(item)
		key := strings.ToLower(email)
		if email == "" || visible[key] || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, email)
	}
	return out
}

func domainPart(email string) string {
	parts := strings.SplitN(normalizeEmail(email), "@", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "blue-mail.local"
	}
	return parts[1]
}

func smtpError(code int, enhanced smtpserver.EnhancedCode, message string) *smtpserver.SMTPError {
	return &smtpserver.SMTPError{Code: code, EnhancedCode: enhanced, Message: message}
}

// 已有本地任务时以任务状态为准。全部失败或取消才重新计费并投递。
func (a *App) localDeliveryNeedsRequeue(ctx context.Context, sourceID string) (bool, error) {
	// Stop at the first job that prevents replay, without passing each target's
	// status through the SQL driver. Unknown states must also block replay.
	const job = `SELECT 1 FROM local_delivery_jobs WHERE source_id=? AND status NOT IN ('failed','canceled')`
	const receipt = ` UNION ALL SELECT 1 FROM delivery_events
 WHERE sent_message_id=? AND provider='local' AND status='delivered'`
	query := "SELECT NOT EXISTS(" + job + ")"
	args := []any{sourceID}
	// 成功回执与本地交付在同一事务中写入，保留期可长于任务本身。
	if a.config().DBDriver == databaseDriverSQLite && sourceID != "" {
		query = "SELECT NOT EXISTS(" + job + receipt + ")"
		args = append(args, sourceID)
	}
	// Local-only installations may already have pruned the jobs. Only
	// requeue there if the failed or canceled jobs still exist.
	if strings.TrimSpace(a.config().SMTPHost) == "" {
		query += ` AND EXISTS(SELECT 1 FROM local_delivery_jobs WHERE source_id=?)`
		args = append(args, sourceID)
	}
	var requeue bool
	err := a.db.QueryRowContext(ctx, query, args...).Scan(&requeue)
	return requeue, err
}

func (a *App) smtpResubmitNeedsRequeue(ctx context.Context, sentMessageID string) (bool, error) {
	_, handled, err := scanSubmissionQueueState(a.db.QueryRowContext(ctx, `SELECT `+a.submissionQueueStateColumns()+`
		FROM send_queue WHERE sent_message_id=? ORDER BY created_at DESC LIMIT 1`, sentMessageID), &submissionRelayVersion{})
	if errors.Is(err, sql.ErrNoRows) {
		return a.localDeliveryNeedsRequeue(ctx, sentMessageID)
	}
	if err != nil {
		return false, err
	}
	return !handled, nil
}
