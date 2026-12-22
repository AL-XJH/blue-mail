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
	var errs []error
	if s.Plain != nil {
		if err := s.Plain.Shutdown(ctx); err != nil && !errors.Is(err, smtpserver.ErrServerClosed) {
			errs = append(errs, err)
		}
	}
	if s.TLS != nil {
		if err := s.TLS.Shutdown(ctx); err != nil && !errors.Is(err, smtpserver.ErrServerClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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

// submissionMailboxAuthState 读取邮箱当前口令哈希；邮箱或域已停用时返回 errSubmissionSessionRevoked。
func (a *App) submissionMailboxAuthState(ctx context.Context, mailboxID string) (string, error) {
	var hash string
	err := a.db.QueryRowContext(ctx, `SELECT password_hash FROM mailboxes WHERE id=? AND status='active' AND EXISTS (SELECT 1 FROM domains d WHERE d.id=mailboxes.domain_id AND d.status='active')`, mailboxID).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errSubmissionSessionRevoked
	}
	return hash, err
}

// recheckSubmissionSession 在每条事务命令前复查 AUTH 时的前提是否仍然成立：
// 管理员禁用用户、收回发信权限、停用邮箱或域、修改口令后，已建立的会话不能继续发信。
func (s *submissionSession) recheck(ctx context.Context) error {
	if s.user == nil || s.mailbox == nil {
		return smtpserver.ErrAuthRequired
	}
	hash, err := s.app.submissionMailboxAuthState(ctx, s.mailbox.ID)
	if err == nil && (s.authHash == "" || hash != s.authHash) {
		err = errSubmissionSessionRevoked
	}
	if err == nil {
		var user *User
		user, err = s.app.userByID(ctx, s.user.ID)
		if errors.Is(err, errNotFound) || (err == nil && (user.Disabled || !userHasPermission(user, PermissionMailSend))) {
			err = errSubmissionSessionRevoked
		}
		if err == nil {
			s.user = user
		}
	}
	if errors.Is(err, errSubmissionSessionRevoked) {
		s.Reset()
		s.user, s.mailbox, s.authHash = nil, nil, ""
		return smtpError(535, smtpserver.EnhancedCode{5, 7, 8}, "authentication no longer valid")
	}
	if err != nil {
		return smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "session check failed")
	}
	return nil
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
		_ = d.conn.SetReadDeadline(limit)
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
		user, mailbox, err := s.app.authenticateSubmission(ctx, username, password)
		if err != nil {
			if _, recordErr := s.app.recordLoginFailure(ctx, account, s.remoteIP); recordErr == nil {
				s.app.auditLoginAttempt("smtp", "failed", account, s.remoteIP)
			}
			return smtpserver.ErrAuthFailed
		}
		hash, err := s.app.submissionMailboxAuthState(ctx, mailbox.ID)
		if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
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
	from = normalizeEmail(from)
	ctx, cancel := submissionContext()
	defer cancel()
	if err := s.recheck(ctx); err != nil {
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
	to = normalizeRecipientAddress(to)
	if to == "" || !validRecipientAddress(to) {
		return smtpError(501, smtpserver.EnhancedCode{5, 1, 3}, "invalid recipient")
	}
	// The same cap the compose paths apply, refused at RCPT so the client never gets
	// to stream a message that would only be rejected afterwards.
	if len(s.recipients) >= maxRecipientsPerMessage {
		// 这是确定性的策略上限，必须回 5xx：回 4xx 会让客户端把它当成临时错误
		// 反复重试，前 100 个收件人也一直收不到信，最后只剩一封延迟退信。
		// go-smtp 自己的 MaxRecipients 上限（452）在 200，永远轮不到它。
		return smtpError(552, smtpserver.EnhancedCode{5, 5, 3}, fmt.Sprintf("too many recipients: max %d", maxRecipientsPerMessage))
	}
	{
		ctx, cancel := submissionContext()
		err := s.recheck(ctx)
		cancel()
		if err != nil {
			return err
		}
	}
	{
		ctx, cancel := submissionContext()
		defer cancel()
		plan, err := s.app.resolveLocalDelivery(ctx, []string{to})
		if err != nil {
			return smtpError(451, smtpserver.EnhancedCode{4, 3, 0}, "recipient lookup failed")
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
		err := s.recheck(ctx)
		cancel()
		if err != nil {
			return err
		}
	}
	if !acquireSubmissionSlot(s.user.ID) {
		return smtpError(452, smtpserver.EnhancedCode{4, 7, 0}, "too many concurrent submissions, retry later")
	}
	defer releaseSubmissionSlot(s.user.ID)
	ctx, cancel := submissionContext()
	defer cancel()
	body := io.Reader(r)
	if s.conn != nil {
		body = submissionDeadlineReader{
			r:        r,
			conn:     s.conn,
			idle:     submissionDataIdleTimeout,
			deadline: time.Now().Add(submissionDataTotalTimeout),
		}
	}
	if err := s.app.submitSMTPMessage(ctx, s.user, s.mailbox, s.mailFrom, s.recipients, body); err != nil {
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
	address := normalizeEmail(username)
	if address == "" {
		return nil, nil, errors.New("missing username")
	}
	var mb Mailbox
	var passwordHash, created string
	row := a.db.QueryRowContext(ctx, `SELECT id,user_id,domain_id,local_part,address,display_name,password_hash,quota_mb,status,created_at
		FROM mailboxes WHERE address=? AND status='active' AND EXISTS (SELECT 1 FROM domains d WHERE d.id=mailboxes.domain_id AND d.status='active')`, address)
	if err := row.Scan(&mb.ID, &mb.UserID, &mb.DomainID, &mb.LocalPart, &mb.Address, &mb.DisplayName, &passwordHash, &mb.QuotaMB, &mb.Status, &created); err != nil {
		// #32：不存在的邮箱也做一次 bcrypt，消除按响应时间枚举有效邮箱的时序差。
		_ = bcrypt.CompareHashAndPassword(dummyLoginPasswordHash, []byte(password))
		return nil, nil, err
	}
	if err := bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)); err != nil {
		return nil, nil, err
	}
	mb.CreatedAt = parseTime(created)
	user, err := a.userByID(ctx, mb.UserID)
	if err != nil {
		return nil, nil, err
	}
	if user.Disabled {
		return nil, nil, errors.New("user disabled")
	}
	if !userHasPermission(user, PermissionMailSend) {
		return nil, nil, errors.New("send permission required")
	}
	return user, &mb, nil
}

func (a *App) submitSMTPMessage(ctx context.Context, user *User, mb *Mailbox, mailFrom string, recipients []string, r io.Reader) error {
	raw, err := io.ReadAll(io.LimitReader(r, outboundMessageSizeLimit(*a.config())+1))
	if err != nil {
		return err
	}
	// DATA 的正文是客户端上传的，可能持续几分钟（deadline reader 允许空闲 1
	// 分钟、总计 15 分钟），而调用方给的命令上下文只有 90 秒。整封读完之后
	// 再拿原 ctx 查库必然 deadline exceeded：客户端把 20MB 传完才收到 451。
	// 正文读完后重新起一个命令预算（保留 ctx 里的值），数据库与入队阶段
	// 才拿到完整的 90 秒。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), submissionCommandTimeout)
	defer cancel()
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
	refreshedSentID := ""
	resubmitSentCopyID := ""
	if msg.MessageID != "" {
		existingID := ""
		sentCopyID := ""
		sentFolderID := ""
		if id, ferr := a.ensureFolder(ctx, mb.ID, "Sent"); ferr == nil {
			sentFolderID = id
			if id, qerr := sentMessageIDByMessageID(ctx, a.db, mb.ID, sentFolderID, msg.MessageID); qerr == nil {
				existingID = id
				sentCopyID = id
			}
		}
		if existingID == "" {
			// Sent 副本可能已经被用户移动到别的文件夹或删除；队列行才是
			// 「这封信是否已经发出/正在发出」的权威记录。只看 Sent 目录会让
			// 丢失 250 的重投在移动 Sent 后重新入队，收件人收到两封。
			if id, status, _, serr := sendQueueStateForMessage(ctx, a.db, mb.ID, msg.MessageID); serr == nil && status != "" {
				existingID = id
			}
		}
		if existingID != "" {
			needRequeue, rerr := a.smtpResubmitNeedsRequeue(ctx, existingID)
			if rerr != nil {
				return rerr
			}
			duplicateSubmission = !needRequeue
			// 上一轮失败/取消、这次会真正重发：Sent 副本必须换成这次提交的
			// 收件人与正文。放在限额检查之后再改，避免被 452 拒绝的重发
			// 也把已归档的旧内容覆盖掉。
			if needRequeue && sentCopyID != "" {
				resubmitSentCopyID = sentCopyID
			}
		} else if strings.TrimSpace(a.config().SMTPHost) == "" {
			// 纯本地投递不写 send_queue：Sent 副本被移动/删除后，只能查
			// local_delivery_jobs，否则重投会重复扣额度和重复投递。
			handled, lerr := localDeliveryAlreadySentForMessage(ctx, a.db, mb.ID, sentFolderID, msg.MessageID)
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
	if duplicateSubmission && msg.MessageID != "" {
		prior, found, perr := a.priorSubmissionRecipients(ctx, mb.ID, msg.MessageID)
		if perr != nil {
			return perr
		}
		if found {
			for _, rcpt := range recipients {
				if !prior[strings.ToLower(normalizeRecipientAddress(rcpt))] {
					return smtpError(554, smtpserver.EnhancedCode{5, 6, 0}, "Message-ID reused with different recipients; use a new Message-ID")
				}
			}
		}
	}
	// 配额只在内容真的可发送之后才扣：以前先扣再解析，From 不匹配/超限的
	// 反复重试会把一天额度烧光，正常发信全被 452。
	chargeID := ""
	// 额度已扣但信还没交出去时，任何失败分支都要退回去：重试几次就会把当天
	// 额度烧光（把扣减挪到「内容可发送之后」只解决了一半）。
	chargeKept := true
	if !duplicateSubmission {
		var chargeErr error
		chargeID, chargeErr = a.recordSMTPRate(ctx, user, mb, len(recipients))
		if chargeErr != nil {
			if errors.Is(chargeErr, errSMTPRateLimited) {
				return smtpError(452, smtpserver.EnhancedCode{4, 7, 0}, chargeErr.Error())
			}
			return chargeErr
		}
		chargeKept = false
		defer func() {
			if !chargeKept {
				a.releaseSMTPRateCharge(context.WithoutCancel(ctx), chargeID)
			}
		}()
	}
	if resubmitSentCopyID != "" {
		if err := a.refreshSentCopyForResubmission(ctx, resubmitSentCopyID, msg, attachments); err != nil {
			return err
		}
		refreshedSentID = resubmitSentCopyID
	}
	sentID := refreshedSentID
	insertedSent := false
	if sentID == "" {
		sentID, insertedSent, err = a.insertSentMessageOnce(ctx, msg, attachments)
		if err != nil {
			return err
		}
	}
	if insertedSent {
		if err := a.rewriteMessageMaildir(ctx, sentID); err != nil {
			a.deleteMessage(ctx, sentID)
			if sentFolderID, ferr := a.ensureFolder(ctx, mb.ID, "Sent"); ferr == nil {
				a.deleteSentDedupeKey(ctx, mb.ID, sentFolderID, msg.MessageID)
			}
			return err
		}
	}
	// 同一封邮件（Message-ID 相同）在 SMTP 上再来一次，常见原因是客户端没收到
	// 250 响应后的自动重投，而不是用户想重发。已经投递成功/还在队列里的，
	// 直接当成功处理；只有上一轮失败或被取消才真的重新入队。
	requeue := insertedSent
	if !requeue && sentID != "" {
		requeue, err = a.smtpResubmitNeedsRequeue(ctx, sentID)
		if err != nil {
			return err
		}
	}
	// 决策5：本站地址本地投递；外域及别名指向的外域目的地入外发队列。
	deliveryPlan, err := a.resolveLocalDelivery(ctx, recipients)
	if err != nil {
		return err
	}
	if len(deliveryPlan.Missing) > 0 {
		return fmt.Errorf("%w: 收件人无有效去处 (%s)", errInvalidRecipient, strings.Join(deliveryPlan.Missing, ", "))
	}
	localRcpts := []string{}
	for _, addr := range recipients {
		local, classifyErr := a.localDomainIsActive(ctx, addr)
		if classifyErr != nil {
			return classifyErr
		}
		if local {
			localRcpts = append(localRcpts, addr)
		}
	}
	externalRcpts := deliveryPlan.External
	if sentID != "" && requeue && len(externalRcpts) > 0 {
		if _, err := a.enqueueSend(ctx, sendQueueInput{UserID: user.ID, MailboxID: mb.ID, SentMessageID: sentID, MessageID: msg.MessageID, Source: sendSourceSubmission, MailFrom: mailFrom, HeaderFrom: msg.From, Recipients: externalRcpts, MIMEBytes: prepared, Now: a.now().UTC()}); err != nil {
			if insertedSent {
				a.deleteMessage(ctx, sentID)
				if sentFolderID, ferr := a.ensureFolder(ctx, mb.ID, "Sent"); ferr == nil {
					a.deleteSentDedupeKey(ctx, mb.ID, sentFolderID, msg.MessageID)
				}
			}
			return err
		}
		// 审计只在真的入队后写：以前写在 enqueue 之前，入队失败会留下一条
		// 从未进过队列的 accepted 记录，重复提交还会重复计数。
		a.recordSendAudit(ctx, sendAuditAccepted, sendQueueStatusQueued, sendAuditInput{UserID: user.ID, MailboxID: mb.ID, SentMessageID: sentID, Source: sendSourceSubmission, MailFrom: mailFrom, HeaderFrom: msg.From, Recipients: recipients})
	}
	if sentID != "" && len(localRcpts) > 0 && (len(deliveryPlan.Targets) > 0 || len(deliveryPlan.Unknown) > 0) {
		chargeKept = true
		if err := a.deliverLocalRecipients(ctx, sentID, localRcpts, msg, attachments); err != nil {
			chargeKept = false
			return err
		}
		return nil
	}
	// 已入队（或重复提交）：这次额度就算数了。
	chargeKept = true
	return nil
}

func (a *App) prepareSubmittedMessage(ctx context.Context, user *User, raw []byte, mb *Mailbox, mailFrom string, recipients []string) ([]byte, storedMessage, []AttachmentInput, error) {
	header, body, err := readMessageHeader(raw)
	if err != nil {
		return nil, storedMessage{}, nil, smtpError(554, smtpserver.EnhancedCode{5, 6, 0}, "invalid message")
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
	if normalizeEmail(mailFrom) != authAddress || normalizeEmail(fromAddress) != authAddress {
		return nil, storedMessage{}, nil, smtpError(553, smtpserver.EnhancedCode{5, 7, 1}, "sender must match authenticated mailbox")
	}
	// Sender / Resent-* 同样是发件身份头，客户端会显示「X 代表…发送」，必须与认证邮箱一致（BUG-028）。
	for _, name := range []string{"Sender", "Resent-From", "Resent-Sender"} {
		for _, value := range header.Values(name) {
			addr, _, ok := singleHeaderAddress(value)
			if !ok || normalizeEmail(addr) != authAddress {
				return nil, storedMessage{}, nil, smtpError(553, smtpserver.EnhancedCode{5, 7, 1}, "sender must match authenticated mailbox")
			}
		}
	}
	now := a.now().UTC()
	messageID := strings.TrimSpace(header.Get("Message-Id"))
	if messageID == "" {
		messageID = fmt.Sprintf("<%s@%s>", newID("msg"), domainPart(authAddress))
		header.Set("Message-ID", messageID)
	} else {
		header.Set("Message-ID", messageID)
	}
	sentAt := parseMailDate(header.Get("Date"))
	if sentAt.IsZero() {
		sentAt = now
		header.Set("Date", sentAt.Format(time.RFC1123Z))
	}
	header.Del("Bcc")
	// 显示名也换成邮箱/域名上的名字：客户端写什么就发什么，等于允许
	// 「From: PayPal Security <me@example.com>」这种伪造，而落库的
	// msg.FromName 用的是真名，收件人看到的和 Sent 里存的、审计记的三份不一致。
	header.Set("From", formatAddressHeader(fromName, authAddress))
	prepared := serializeMessage(header, body)
	if err := validateOutboundMessageSize(*a.config(), int64(len(prepared))); err != nil {
		return nil, storedMessage{}, nil, smtpError(552, smtpserver.EnhancedCode{5, 3, 4}, err.Error())
	}
	msg, attachments, err := a.parseMaildirMessage(prepared, authAddress)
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
	msg.To = dedupeEmails(msg.To)
	msg.CC = dedupeEmails(msg.CC)
	msg.BCC = deduceBCCRecipients(recipients, addressList(header.Get("To")), addressList(header.Get("Cc")))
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
	sentFolderID, err := a.ensureFolder(ctx, msg.MailboxID, "Sent")
	if err != nil {
		return "", false, err
	}
	msg.FolderID = sentFolderID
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
			if sentID, status, lastError, serr := sendQueueStateForMessage(ctx, tx, msg.MailboxID, msg.MessageID); serr != nil {
				return "", false, serr
			} else if sentID != "" && (status != sendQueueStatusFailed || sendQueueFailureOutcomeUnknown(lastError)) {
				if err := tx.Commit(); err != nil {
					return "", false, err
				}
				committed = true
				return sentID, false, nil
			}
			if strings.TrimSpace(a.config().SMTPHost) == "" {
				// 本地投递没有 send_queue 行：已投递/排队中的 job 说明这封信
				// 已经发出，不能再插一份 Sent 并让调用方重新投递。
				handled, lerr := localDeliveryAlreadySentForMessage(ctx, tx, msg.MailboxID, sentFolderID, msg.MessageID)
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

// priorSubmissionRecipients 汇总该信箱里同一 Message-ID 之前提交过的收件人
// （任意文件夹里的副本 to/cc/bcc + send_queue.recipients_json）。found=false
// 表示没有任何先前记录，调用方按新邮件处理。
func (a *App) priorSubmissionRecipients(ctx context.Context, mailboxID, messageID string) (map[string]bool, bool, error) {
	set := map[string]bool{}
	found := false
	add := func(raw string) {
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
	rows, err := a.db.QueryContext(ctx, `SELECT to_addrs,cc_addrs,bcc_addrs FROM messages WHERE mailbox_id=? AND message_id=? AND message_id<>''`, mailboxID, messageID)
	if err != nil {
		return nil, false, err
	}
	for rows.Next() {
		var to, cc, bcc string
		if err := rows.Scan(&to, &cc, &bcc); err != nil {
			rows.Close()
			return nil, false, err
		}
		found = true
		add(to)
		add(cc)
		add(bcc)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, false, err
	}
	rows.Close()
	qrows, err := a.db.QueryContext(ctx, `SELECT recipients_json FROM send_queue WHERE mailbox_id=? AND message_id=? AND message_id<>''`, mailboxID, messageID)
	if err != nil {
		return nil, false, err
	}
	defer qrows.Close()
	for qrows.Next() {
		var raw string
		if err := qrows.Scan(&raw); err != nil {
			return nil, false, err
		}
		found = true
		add(raw)
	}
	return set, found, qrows.Err()
}

func sentMessageIDByMessageID(ctx context.Context, db dbQueryer, mailboxID, folderID, messageID string) (string, error) {
	var existing string
	err := db.QueryRowContext(ctx, `SELECT id FROM messages WHERE mailbox_id=? AND folder_id=? AND message_id=? AND message_id <> '' LIMIT 1`, mailboxID, folderID, messageID).Scan(&existing)
	return existing, err
}

// sendQueueStateForMessage 返回该信箱里这个 Message-ID 的队列行。
// status 为空表示没有这样的行；sentID 可能为空（规则转发等没有 Sent 副本）。
// 客户端没收到 250 的重投会走这里：Sent 副本可能已被移动或删除，队列行才是
// 「这封信是否已经发出/正在发出」的权威记录。
func sendQueueStateForMessage(ctx context.Context, db dbQueryer, mailboxID, messageID string) (string, string, string, error) {
	if strings.TrimSpace(messageID) == "" {
		return "", "", "", nil
	}
	var sentID, status, lastError string
	err := db.QueryRowContext(ctx, `SELECT COALESCE(sent_message_id,''),status,COALESCE(last_error,'') FROM send_queue WHERE mailbox_id=? AND message_id=? AND status IN ('delivered','queued','sending','failed') ORDER BY created_at DESC LIMIT 1`, mailboxID, messageID).Scan(&sentID, &status, &lastError)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	return sentID, status, lastError, nil
}

// localDeliveryAlreadySentForMessage 判断纯本地投递部署下这个 Message-ID
// 是否已经有投递任务（已投递/排队/发送中）。没有任务按已发出处理：与
// localDeliveryNeedsRequeue 的口径一致，重复投递比丢一次重投更糟。
func localDeliveryAlreadySentForMessage(ctx context.Context, db dbQueryer, mailboxID, folderID, messageID string) (bool, error) {
	if strings.TrimSpace(messageID) == "" || strings.TrimSpace(folderID) == "" {
		return false, nil
	}
	var exists int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM sent_message_dedupe_keys WHERE mailbox_id=? AND folder_id=? AND message_id=? LIMIT 1`, mailboxID, folderID, messageID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var active, total int
	err = db.QueryRowContext(ctx, `SELECT
			COALESCE(SUM(CASE WHEN status IN ('failed','canceled') THEN 0 ELSE 1 END),0),
			COUNT(*)
		FROM local_delivery_jobs
		WHERE source_id IN (SELECT id FROM messages WHERE mailbox_id=? AND message_id=?)
		   OR EXISTS (SELECT 1 FROM messages m WHERE m.id=local_delivery_jobs.message_id AND m.message_id=? AND m.mailbox_id=local_delivery_jobs.target_mailbox_id)
		   OR (json_extract(CASE WHEN json_valid(payload) THEN payload ELSE '{}' END,'$.Message.MailboxID')=?
		       AND json_extract(CASE WHEN json_valid(payload) THEN payload ELSE '{}' END,'$.Message.MessageID')=?)`,
		mailboxID, messageID, messageID, mailboxID, messageID).Scan(&active, &total)
	if err != nil {
		return false, err
	}
	// 队列/本地投递里没有任何行：说明这封信没有发出过（只有孤儿去重键），
	// 应当让调用方重新存下 Sent 副本，否则这个 Message-ID 永久 451。
	return active > 0, nil
}

func (a *App) deleteSentDedupeKey(ctx context.Context, mailboxID, folderID, messageID string) {
	if strings.TrimSpace(messageID) == "" {
		return
	}
	if _, err := a.db.ExecContext(ctx, `DELETE FROM sent_message_dedupe_keys WHERE mailbox_id=? AND folder_id=? AND message_id=?`, mailboxID, folderID, messageID); err != nil {
		a.log.Warn("delete sent dedupe key failed", "mailbox", mailboxID, "error", err)
	}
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
	var buf bytes.Buffer
	buf.Grow(len(body) + 512)
	keys := make([]string, 0, len(header))
	for key := range header {
		keys = append(keys, key)
	}
	sort.SliceStable(keys, func(i, j int) bool {
		return textproto.CanonicalMIMEHeaderKey(keys[i]) < textproto.CanonicalMIMEHeaderKey(keys[j])
	})
	for _, key := range keys {
		values := header[key]
		canonical := textproto.CanonicalMIMEHeaderKey(key)
		for _, value := range values {
			fmt.Fprintf(&buf, "%s: %s\r\n", canonical, strings.ReplaceAll(strings.ReplaceAll(value, "\r", ""), "\n", " "))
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
	return normalizeEmail(item.Address), strings.TrimSpace(decodeMIMEHeader(item.Name)), true
}

func deduceBCCRecipients(envelope, to, cc []string) []string {
	visible := map[string]bool{}
	for _, item := range append(to, cc...) {
		if email := normalizeEmail(item); email != "" {
			visible[email] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range envelope {
		email := normalizeEmail(item)
		if email == "" || visible[email] || seen[email] {
			continue
		}
		seen[email] = true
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

// smtpResubmitNeedsRequeue 判断同一 Message-ID 再次通过 SMTP 提交时要不要重新入队。
// 队列里没有记录、或上一轮失败/被取消 → 需要；已投递或还在排队/发送中 → 不需要。
// localDeliveryNeedsRequeue 判断本地投递部署下「这封信还需要再投一次吗」。
// 只要还有 queued/sending 的 job（在队列里）或已经 delivered，这次重复提交
// 就按成功处理；全部终态失败（或压根没有 job）才允许重投。
func (a *App) localDeliveryNeedsRequeue(ctx context.Context, sourceID string) (bool, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT status FROM local_delivery_jobs WHERE source_id=?`, sourceID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	needsRequeue := false
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			return false, err
		}
		switch status {
		case "queued", "sending", "delivered":
			return false, nil
		case "failed", "canceled":
			needsRequeue = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	// 一条 job 都没有：要么已投递并被保留期清掉，要么这封信压根没有本地
	// 收件人。两种情况都按「已发出」处理——重复投递比丢一次重投更糟，
	// 与 send_queue 里「结果未知」的处理口径保持一致。
	return needsRequeue, nil
}

func (a *App) smtpResubmitNeedsRequeue(ctx context.Context, sentMessageID string) (bool, error) {
	var status, lastError string
	err := a.db.QueryRowContext(ctx, `SELECT status, COALESCE(last_error,'') FROM send_queue WHERE sent_message_id=? ORDER BY created_at DESC LIMIT 1`, sentMessageID).Scan(&status, &lastError)
	if errors.Is(err, sql.ErrNoRows) {
		// 纯本地投递（没配 SMTPHost）根本不写 send_queue 行，去重要看
		// local_delivery_jobs：否则重复提交判定恒假，同一封会被再投一遍。
		if strings.TrimSpace(a.config().SMTPHost) == "" {
			return a.localDeliveryNeedsRequeue(ctx, sentMessageID)
		}
		return true, nil
	}
	if err != nil {
		return false, err
	}
	switch status {
	case sendQueueStatusFailed:
		// 「结果未知」意味着服务器大概率已经收下：再投一次就是重复邮件。
		// 这时按成功处理（不重发），比冒重复投递的风险安全。
		if sendQueueFailureOutcomeUnknown(lastError) {
			return false, nil
		}
		return true, nil
	case sendQueueStatusCanceled:
		return true, nil
	default:
		return false, nil
	}
}
