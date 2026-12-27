package app

import "time"

type User struct {
	ID                 string                   `json:"id"`
	Email              string                   `json:"email"`
	DisplayName        string                   `json:"displayName"`
	AvatarURL          string                   `json:"avatarUrl,omitempty"`
	Role               string                   `json:"role"`
	Disabled           bool                     `json:"disabled"`
	Protected          bool                     `json:"protected"`
	TwoFactorEnabled   bool                     `json:"twoFactorEnabled"`
	Permissions        []string                 `json:"permissions"`
	Limits             PermissionLimits         `json:"limits"`
	PermissionGroupIDs []string                 `json:"permissionGroupIds"`
	PermissionGroups   []PermissionGroupSummary `json:"permissionGroups"`
	// MailboxesCreatedTotal counts every mailbox ever created for this user,
	// including deleted or reassigned mailboxes. It is historical data, not quota
	// usage. MailboxCount counts currently owned mailboxes, including disabled
	// ones. MailboxQuotaBonus is the extra allowance from quota redemption codes.
	MailboxesCreatedTotal int       `json:"mailboxesCreatedTotal"`
	MailboxCount          int       `json:"mailboxCount"`
	MailboxQuotaBonus     int       `json:"mailboxQuotaBonus"`
	CreatedAt             time.Time `json:"createdAt"`
}

type UserPreferences struct {
	ShowRemoteImages bool `json:"showRemoteImages"`
}

type AdminUser struct {
	User
	Mailboxes []string `json:"mailboxes"`
}

type APIToken struct {
	Revoked    bool       `json:"revoked"`
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	LastUsedAt *time.Time `json:"lastUsedAt,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
	Disabled   bool       `json:"disabled"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
}

type DeliveryEvent struct {
	ID           string    `json:"id"`
	ExternalID   string    `json:"externalId"`
	Provider     string    `json:"provider"`
	QueueID      string    `json:"queueId"`
	MessageID    string    `json:"messageId"`
	RFCMessageID string    `json:"rfcMessageId"`
	Recipient    string    `json:"recipient"`
	Status       string    `json:"status"`
	Reason       string    `json:"reason,omitempty"`
	OccurredAt   time.Time `json:"occurredAt"`
	CreatedAt    time.Time `json:"createdAt"`
}

type Domain struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Status        string     `json:"status"`
	DKIMSelector  string     `json:"dkimSelector"`
	DKIMPublicKey string     `json:"dkimPublicKey,omitempty"`
	DNSStatus     string     `json:"dnsStatus"`
	DNSCheckedAt  *time.Time `json:"dnsCheckedAt,omitempty"`
	CreatedAt     time.Time  `json:"createdAt"`
}

type Mailbox struct {
	ID                     string    `json:"id"`
	UserID                 string    `json:"userId"`
	UserEmail              string    `json:"userEmail,omitempty"`
	DomainID               string    `json:"domainId"`
	LocalPart              string    `json:"localPart"`
	Address                string    `json:"address"`
	DisplayName            string    `json:"displayName"`
	QuotaMB                int       `json:"quotaMb"`
	Status                 string    `json:"status"`
	CreatedAt              time.Time `json:"createdAt"`
	Access                 string    `json:"access,omitempty"`
	SharedBy               string    `json:"sharedBy,omitempty"`
	ShareScope             string    `json:"shareScope,omitempty"`
	ShareIncludesStarred   bool      `json:"shareIncludesStarred,omitempty"`
	ShareAllowsAttachments bool      `json:"shareAllowsAttachments,omitempty"`
}

type MailboxShare struct {
	ID               string     `json:"id"`
	MailboxID        string     `json:"mailboxId"`
	MailboxAddress   string     `json:"mailboxAddress"`
	OwnerUserID      string     `json:"ownerUserId"`
	OwnerEmail       string     `json:"ownerEmail"`
	OwnerName        string     `json:"ownerName"`
	SharedWithUserID string     `json:"sharedWithUserId"`
	SharedWithEmail  string     `json:"sharedWithEmail"`
	SharedWithName   string     `json:"sharedWithName"`
	Scope            string     `json:"scope"`
	IncludeStarred   bool       `json:"includeStarred"`
	FolderIDs        []string   `json:"folderIds"`
	FolderNames      []string   `json:"folderNames"`
	LabelIDs         []string   `json:"labelIds"`
	LabelNames       []string   `json:"labelNames"`
	AllowAttachments bool       `json:"allowAttachments"`
	Version          int        `json:"version"`
	Status           string     `json:"status"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
	LastAccessedAt   *time.Time `json:"lastAccessedAt,omitempty"`
	RevokedAt        *time.Time `json:"revokedAt,omitempty"`
	LeftAt           *time.Time `json:"leftAt,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
}

type MailboxShareAuditEvent struct {
	ID         string         `json:"id"`
	ShareID    string         `json:"shareId"`
	ActorEmail string         `json:"actorEmail"`
	Event      string         `json:"event"`
	Details    map[string]any `json:"details"`
	CreatedAt  time.Time      `json:"createdAt"`
}

type UserNotification struct {
	ID        string         `json:"id"`
	Type      string         `json:"type"`
	Title     string         `json:"title"`
	Body      string         `json:"body"`
	Data      map[string]any `json:"data"`
	ReadAt    *time.Time     `json:"readAt,omitempty"`
	CreatedAt time.Time      `json:"createdAt"`
}

type Alias struct {
	ID          string    `json:"id"`
	DomainID    string    `json:"domainId"`
	Source      string    `json:"source"`
	Destination string    `json:"destination"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"createdAt"`
}

type MailFolder struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Role          string `json:"role"`
	SortOrder     int    `json:"sortOrder"`
	UnreadCount   int    `json:"unreadCount"`
	TotalCount    int    `json:"totalCount"`
	UIDValidity   int64  `json:"uidValidity"`
	UIDNext       int64  `json:"uidNext"`
	HighestModSeq int64  `json:"highestModseq"`
}

type MailLabel struct {
	ID           string `json:"id"`
	MailboxID    string `json:"mailboxId,omitempty"`
	Name         string `json:"name"`
	Color        string `json:"color"`
	SortOrder    int    `json:"sortOrder,omitempty"`
	MessageCount int    `json:"messageCount,omitempty"`
}

type MailMessage struct {
	ID                string             `json:"id"`
	MailboxID         string             `json:"mailboxId,omitempty"`
	MailboxAddress    string             `json:"mailboxAddress,omitempty"`
	OwnerEmail        string             `json:"ownerEmail,omitempty"`
	RecipientAddr     string             `json:"recipientAddress,omitempty"`
	FolderID          string             `json:"folderId"`
	Folder            string             `json:"folder"`
	MessageUID        string             `json:"messageUid"`
	IMAPUID           int64              `json:"imapUid"`
	IMAPModSeq        int64              `json:"imapModseq"`
	MessageID         string             `json:"messageId"`
	ThreadID          string             `json:"threadId,omitempty"`
	ThreadCount       int                `json:"threadCount,omitempty"`
	InReplyTo         string             `json:"inReplyTo,omitempty"`
	References        string             `json:"references,omitempty"`
	Subject           string             `json:"subject"`
	From              string             `json:"from"`
	FromName          string             `json:"fromName,omitempty"`
	ReplyTo           string             `json:"replyTo,omitempty"`
	To                []string           `json:"to"`
	CC                []string           `json:"cc"`
	BCC               []string           `json:"bcc,omitempty"`
	SentAt            time.Time          `json:"sentAt"`
	ReceivedAt        time.Time          `json:"receivedAt"`
	Snippet           string             `json:"snippet"`
	VerificationCode  string             `json:"verificationCode,omitempty"`
	BodyText          string             `json:"bodyText,omitempty"`
	BodyHTML          string             `json:"bodyHtml,omitempty"`
	IsRead            bool               `json:"isRead"`
	IsStarred         bool               `json:"isStarred"`
	HasAttachments    bool               `json:"hasAttachments"`
	SizeBytes         int64              `json:"sizeBytes"`
	Labels            []MailLabel        `json:"labels,omitempty"`
	Attachments       []Attachment       `json:"attachments,omitempty"`
	Authentication    MailAuthentication `json:"authentication"`
	SendQueueID       string             `json:"sendQueueId,omitempty"`
	SendQueueStatus   string             `json:"sendQueueStatus,omitempty"`
	ExternalAccountID string             `json:"externalAccountId,omitempty"`
}

type MailAuthentication struct {
	AuthenticationResults string `json:"authenticationResults"`
	ReceivedSPF           string `json:"receivedSpf"`
	SPF                   string `json:"spf"`
	DKIM                  string `json:"dkim"`
	DMARC                 string `json:"dmarc"`
}

type Attachment struct {
	ID          string    `json:"id"`
	MessageID   string    `json:"messageId"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"contentType"`
	SizeBytes   int64     `json:"sizeBytes"`
	CreatedAt   time.Time `json:"createdAt"`
	// ContentID 非空表示这是正文 cid: 引用的内嵌资源，阅读器用它建立
	// cid→附件 URL 映射。历史附件行的 Content-ID 由启动迁移补齐。
	ContentID string `json:"contentId,omitempty"`
}

type DNSRecord struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Value string `json:"value"`
	TTL   int    `json:"ttl"`
}

type DNSCheckResult struct {
	Domain string                    `json:"domain"`
	Status string                    `json:"status"`
	Checks map[string]DNSCheckStatus `json:"checks"`
}

type DNSCheckStatus struct {
	OK        bool     `json:"ok"`
	Uncertain bool     `json:"uncertain,omitempty"`
	Message   string   `json:"message"`
	Found     []string `json:"found,omitempty"`
}

type Contact struct {
	ID        string    `json:"id"`
	UserID    string    `json:"userId,omitempty"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"createdAt"`
}

type MailSignature struct {
	ID        string    `json:"id"`
	UserID    string    `json:"userId,omitempty"`
	MailboxID string    `json:"mailboxId"`
	Name      string    `json:"name"`
	Content   string    `json:"content"`
	IsDefault bool      `json:"isDefault"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type MailRule struct {
	ID                    string              `json:"id"`
	UserID                string              `json:"userId,omitempty"`
	MailboxID             string              `json:"mailboxId"`
	Name                  string              `json:"name"`
	MatchMode             string              `json:"matchMode"`
	Conditions            []MailRuleCondition `json:"conditions"`
	Actions               []MailRuleAction    `json:"actions"`
	ApplyToExisting       bool                `json:"applyToExisting"`
	StopProcessing        bool                `json:"stopProcessing"`
	FromContains          string              `json:"fromContains"`
	SubjectContains       string              `json:"subjectContains"`
	Action                string              `json:"action"`
	Enabled               bool                `json:"enabled"`
	CreatedAt             time.Time           `json:"createdAt"`
	AppliedExistingCount  int64               `json:"appliedExistingCount,omitempty"`
	AppliedExistingFailed int64               `json:"appliedExistingFailed,omitempty"`
}

type MailRuleCondition struct {
	Field      string              `json:"field,omitempty"`
	Operator   string              `json:"operator,omitempty"`
	Value      string              `json:"value,omitempty"`
	MatchMode  string              `json:"matchMode,omitempty"`
	Conditions []MailRuleCondition `json:"conditions,omitempty"`
}

type MailRuleAction struct {
	Type    string `json:"type"`
	Value   string `json:"value,omitempty"`
	LabelID string `json:"labelId,omitempty"`
}

type BlockedSender struct {
	ID        string    `json:"id"`
	UserID    string    `json:"userId,omitempty"`
	MailboxID string    `json:"mailboxId"`
	Email     string    `json:"email"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"createdAt"`
	// RemovedOpposite 表示加这条规则时顺手删掉了同作用域的冲突条目。
	RemovedOpposite bool `json:"removedOpposite,omitempty"`
}

type AllowedSender struct {
	ID        string    `json:"id"`
	UserID    string    `json:"userId,omitempty"`
	MailboxID string    `json:"mailboxId"`
	Email     string    `json:"email"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"createdAt"`
	// RemovedOpposite 表示加这条规则时顺手删掉了同作用域的冲突条目。
	RemovedOpposite bool `json:"removedOpposite,omitempty"`
}

type MailStats struct {
	TotalMessages   int64                  `json:"totalMessages"`
	UnreadMessages  int64                  `json:"unreadMessages"`
	StarredMessages int64                  `json:"starredMessages"`
	AutoSpamCount   int64                  `json:"autoSpamCount"`
	AttachmentCount int64                  `json:"attachmentCount"`
	AttachmentBytes int64                  `json:"attachmentBytes"`
	StorageBytes    int64                  `json:"storageBytes"`
	QuotaBytes      int64                  `json:"quotaBytes"`
	QuotaUsedPct    float64                `json:"quotaUsedPct"`
	ByFolder        []MailStatsFolderCount `json:"byFolder"`
}

type MailStatsFolderCount struct {
	Folder string `json:"folder"`
	Role   string `json:"role"`
	Count  int64  `json:"count"`
	Unread int64  `json:"unread"`
	Bytes  int64  `json:"bytes"`
}

type ExternalIMAPAccount struct {
	ID              string     `json:"id"`
	UserID          string     `json:"userId,omitempty"`
	MailboxID       string     `json:"mailboxId"`
	Name            string     `json:"name"`
	Host            string     `json:"host"`
	Port            int        `json:"port"`
	TLSMode         string     `json:"tlsMode"`
	Username        string     `json:"username"`
	AuthMode        string     `json:"authMode"`
	OAuthProvider   string     `json:"oauthProvider,omitempty"`
	OAuthEmail      string     `json:"oauthEmail,omitempty"`
	OAuthConfigured bool       `json:"oauthConfigured,omitempty"`
	StorageMode     string     `json:"storageMode"`
	SyncReadState   bool       `json:"syncReadState"`
	Enabled         bool       `json:"enabled"`
	LastSyncAt      *time.Time `json:"lastSyncAt,omitempty"`
	LastStatus      string     `json:"lastStatus"`
	LastError       string     `json:"lastError,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

type ExternalIMAPFolder struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Hidden      bool   `json:"hidden,omitempty"`
	Role        string `json:"role"`
	UnreadCount int    `json:"unreadCount"`
	TotalCount  int    `json:"totalCount"`
}

type ExternalIMAPSyncRun struct {
	ID         string     `json:"id"`
	AccountID  string     `json:"accountId"`
	Folder     string     `json:"folder,omitempty"`
	Status     string     `json:"status"`
	Imported   int        `json:"imported"`
	Skipped    int        `json:"skipped"`
	Failed     int        `json:"failed"`
	Error      string     `json:"error,omitempty"`
	StartedAt  time.Time  `json:"startedAt"`
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

type SendQueueEntry struct {
	ID             string    `json:"id"`
	MailboxID      string    `json:"mailboxId"`
	MailboxAddress string    `json:"mailboxAddress,omitempty"`
	SentMessageID  string    `json:"sentMessageId"`
	MessageID      string    `json:"messageId"`
	Subject        string    `json:"subject"`
	Source         string    `json:"source"`
	MailFrom       string    `json:"mailFrom"`
	HeaderFrom     string    `json:"headerFrom"`
	Recipients     []string  `json:"recipients"`
	Status         string    `json:"status"`
	AttemptCount   int       `json:"attemptCount"`
	MaxAttempts    int       `json:"maxAttempts"`
	NextAttemptAt  time.Time `json:"nextAttemptAt"`
	// RetryState 说明这行还会不会被自动重试：scheduled = 退避重试已排期，
	// terminal = 不会再自动尝试（永久 5xx / 次数耗尽 / 结果未知 / 报文已清理），
	// 非 failed 行为空。
	RetryState string `json:"retryState,omitempty"`
	// Retryable 与手动「重试」接口的守卫一致：failed、报文还在、且上次不是
	// 「结果未知」（那种情况服务器可能已经收下，重发会重复投递）。
	Retryable bool `json:"retryable"`
	// PayloadAvailable 表示原始报文（含附件）是否仍在队列行里。
	PayloadAvailable bool       `json:"payloadAvailable"`
	LastError        string     `json:"lastError"`
	CreatedAt        time.Time  `json:"createdAt"`
	UpdatedAt        time.Time  `json:"updatedAt"`
	DeliveredAt      *time.Time `json:"deliveredAt,omitempty"`
	// RejectedRecipients lists the addresses this send permanently refused
	// (5xx at RCPT). The queue row still reads "delivered" because the other
	// recipients went out, so without this the user never learns who was
	// dropped.
	RejectedRecipients []SendQueueRejection `json:"rejectedRecipients,omitempty"`
}

type SendQueueRejection struct {
	Recipient  string    `json:"recipient"`
	Reason     string    `json:"reason"`
	OccurredAt time.Time `json:"occurredAt"`
}

type SendAuditEvent struct {
	ID             string    `json:"id"`
	QueueID        string    `json:"queueId"`
	MailboxID      string    `json:"mailboxId"`
	MailboxAddress string    `json:"mailboxAddress,omitempty"`
	SentMessageID  string    `json:"sentMessageId"`
	MessageID      string    `json:"messageId,omitempty"`
	Source         string    `json:"source"`
	Event          string    `json:"event"`
	Status         string    `json:"status"`
	MailFrom       string    `json:"mailFrom"`
	HeaderFrom     string    `json:"headerFrom"`
	Recipients     []string  `json:"recipients"`
	Error          string    `json:"error,omitempty"`
	CreatedAt      time.Time `json:"createdAt"`
}
