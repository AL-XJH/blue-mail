package app

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

type contextKey string

const userContextKey contextKey = "user"
const apiTokenScopesContextKey contextKey = "api_token_scopes"

// errAuthenticationFailed marks requests whose credentials are absent, expired,
// ambiguous, or belong to a disabled account. Middleware maps it to 401; any
// other error means authentication could not be evaluated and must not be
// reported to the client as an expired session.
var errAuthenticationFailed = errors.New("authentication failed")

func (a *App) Router() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(a.clientIPMiddleware())
	r.Use(backupOAuthSafeLogger)
	r.Use(middleware.Recoverer)
	r.Use(a.corsMiddleware)
	r.Use(a.crossSiteRequestGuard)

	r.Post("/auth-policy", a.handleAuthPolicy)
	r.Get("/livez", a.handleLiveness)
	r.Get("/readyz", a.handleReadiness)
	// Keep the historical endpoint as a readiness alias for existing deployments.
	r.Get("/healthz", a.handleReadiness)

	r.Route("/api", func(r chi.Router) {
		r.Get("/favicon.ico", a.handleGetFavicon)
		r.Get("/public/settings", a.handlePublicSettings)
		// Bot API 回调：鉴权靠 URL 里的随机串与 secret_token 头，不走会话。
		r.Post("/telegram/webhook/{secret}", a.handleTelegramWebhook)
		// Mini App 用 initData 签名换会话 Cookie，同样不走已有会话。
		r.Post("/telegram/miniapp/session", a.handleTelegramMiniAppSession)
		r.Post("/auth/register", a.handleRegister)
		r.Post("/auth/login", a.handleLogin)
		r.Post("/auth/logout", a.handleLogout)
		r.Get("/auth/linuxdo/start", a.handleLinuxDoLoginStart)
		r.Get("/auth/linuxdo/callback", a.handleLinuxDoCallback)
		r.Get("/auth/linuxdo/pending-registration", a.handleLinuxDoPendingRegistration)
		r.Post("/auth/linuxdo/register", a.handleLinuxDoRegister)
		r.Post("/auth/linuxdo/2fa", a.handleLinuxDoTwoFactor)
		r.With(a.requireAuth).Get("/me", a.handleMe)
		r.With(a.requireAuth).Get("/me/sessions", a.handleListSessions)
		r.With(a.requireAuth).Post("/me/sessions/revoke", a.handleRevokeSessions)
		r.With(a.requireAuth).Get("/me/auth/linuxdo", a.handleLinuxDoIdentity)
		r.With(a.requireAuth).Post("/me/auth/linuxdo/link", a.handleLinuxDoLinkStart)
		r.With(a.requireAuth).Delete("/me/auth/linuxdo", a.handleLinuxDoUnlink)
		r.With(a.requireAuth).Post("/me/profile", a.handleUpdateProfile)
		r.With(a.requireAuth).Get("/me/avatar", a.handleGetAvatar)
		r.With(a.requireAuth).Post("/me/avatar", a.handleUploadAvatar)
		r.With(a.requireAuth).Delete("/me/avatar", a.handleDeleteAvatar)
		r.With(a.requireAuth).Post("/me/preferences", a.handleUpdatePreferences)
		r.Group(func(r chi.Router) {
			r.Use(a.requireAuth, a.requireAllPermissions(PermissionMailAccess, PermissionMailRead))
			saved := r.With(a.initSearchCollection(savedSearches))
			saved.Get("/me/saved-searches", a.handleListSavedSearches)
			saved.Post("/me/saved-searches", a.handleSaveSearch)
			saved.Post("/me/saved-searches/{id}", a.handleSaveSearch)
			saved.Delete("/me/saved-searches/{id}", a.handleDeleteSavedSearch)
			history := r.With(a.initSearchCollection(searchHistory))
			history.Get("/me/search-history", a.handleListSearchHistory)
			history.Post("/me/search-history", a.handleRecordSearch)
			history.Delete("/me/search-history/{id}", a.handleDeleteSearchHistoryItem)
			history.Delete("/me/search-history", a.handleClearSearchHistory)
		})
		r.With(a.requireAuth).Post("/me/password", a.handleChangePassword)
		r.With(a.requireAuth).Get("/me/api-tokens", a.handleListAPITokens)
		r.With(a.requireAuth).Post("/me/api-tokens", a.handleCreateAPIToken)
		r.With(a.requireAuth).Post("/me/api-tokens/revoke", a.handleRevokeAPITokens)
		r.With(a.requireAuth).Post("/me/api-tokens/{id}/rotate", a.handleRotateAPIToken)
		r.With(a.requireAuth).Post("/me/api-tokens/{id}", a.handleUpdateAPIToken)
		r.With(a.requireAuth).Delete("/me/api-tokens/{id}", a.handleDeleteAPIToken)
		r.With(a.requireAuth, a.requirePermission(PermissionMailboxApply)).Get("/me/mailbox-apply-options", a.handleMailboxApplyOptions)
		r.With(a.requireAuth, a.requirePermission(PermissionMailboxApply)).Post("/me/mailboxes/apply", a.handleApplyMailbox)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Get("/me/share-users", a.handleSearchShareUsers)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Get("/me/mailbox-shares", a.handleListMailboxShares)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Get("/me/mailbox-shares/received", a.handleListReceivedMailboxShares)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Post("/me/mailbox-shares", a.handleCreateMailboxShare)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Post("/me/mailbox-shares/{id}", a.handleUpdateMailboxShare)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Delete("/me/mailbox-shares/{id}", a.handleDeleteMailboxShare)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Delete("/me/mailbox-shares/{id}/leave", a.handleLeaveMailboxShare)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Get("/me/mailbox-shares/{id}/audit", a.handleMailboxShareAudit)
		r.With(a.requireAuth).Get("/me/notifications", a.handleListNotifications)
		r.With(a.requireAuth).Post("/me/notifications/read", a.handleReadNotifications)
		r.With(a.requireAuth).Post("/me/notifications/{id}/read", a.handleReadNotification)
		r.With(a.requireAuth).Post("/me/2fa/setup", a.handleTwoFactorSetup)
		r.With(a.requireAuth).Post("/me/2fa/enable", a.handleTwoFactorEnable)
		r.With(a.requireAuth).Post("/me/2fa/disable", a.handleTwoFactorDisable)
		r.With(a.requireAuth, a.requirePermission(PermissionMailContacts)).Get("/me/contacts", a.handleListContacts)
		r.With(a.requireAuth, a.requirePermission(PermissionMailContacts)).Post("/me/contacts", a.handleCreateContact)
		r.With(a.requireAuth, a.requirePermission(PermissionMailContacts)).Delete("/me/contacts/{id}", a.handleDeleteContact)
		contacts := r.With(a.requireAuth, a.requirePermission(PermissionMailContacts), a.initContactGroups())
		contacts.Get("/me/contact-groups", a.handleContactGroups)
		contacts.Get("/me/contact-groups/{id}", a.handleContactGroups)
		contacts.Post("/me/contact-groups", a.handleSaveContactGroup)
		contacts.Post("/me/contact-groups/{id}", a.handleSaveContactGroup)
		contacts.Delete("/me/contact-groups/{id}", a.handleDeleteContactGroup)
		contacts.Post("/me/contacts/import", a.handleImportContacts)
		r.With(a.requireAuth, a.requirePermission(PermissionMailSignatures)).Get("/me/signatures", a.handleListSignatures)
		r.With(a.requireAuth, a.requirePermission(PermissionMailSignatures)).Post("/me/signatures", a.handleCreateSignature)
		r.With(a.requireAuth, a.requirePermission(PermissionMailSignatures)).Post("/me/signatures/{id}", a.handleUpdateSignature)
		r.With(a.requireAuth, a.requirePermission(PermissionMailSignatures)).Post("/me/signatures/{id}/default", a.handleSetDefaultSignature)
		r.With(a.requireAuth, a.requirePermission(PermissionMailSignatures)).Delete("/me/signatures/{id}", a.handleDeleteSignature)
		r.With(a.requireAuth, a.requirePermission(PermissionMailSignatures)).Get("/me/signatures/default", a.handleDefaultSignature)
		quickReplies := r.With(a.requireAuth, a.requireAllPermissions(PermissionMailAccess, PermissionMailSend), a.initQuickReplies())
		quickReplies.Get("/me/quick-replies", a.handleListQuickReplies)
		quickReplies.Post("/me/quick-replies", a.handleSaveQuickReply)
		quickReplies.Get("/me/quick-replies/{id}", a.handleGetQuickReply)
		quickReplies.Post("/me/quick-replies/{id}", a.handleSaveQuickReply)
		quickReplies.Delete("/me/quick-replies/{id}", a.handleDeleteQuickReply)
		r.With(a.requireAuth, a.requirePermission(PermissionMailRules)).Get("/me/rules", a.handleListRules)
		r.With(a.requireAuth, a.requirePermission(PermissionMailRules)).Post("/me/rules", a.handleCreateRule)
		r.With(a.requireAuth, a.requirePermission(PermissionMailRules)).Delete("/me/rules/{id}", a.handleDeleteRule)
		vacation := r.With(a.requireAuth, a.requireAllPermissions(PermissionMailRules, PermissionMailAccess, PermissionMailRead, PermissionMailSend))
		vacation.Get("/me/vacation", a.handleGetVacation)
		vacation.Post("/me/vacation", a.handleSaveVacation)
		r.With(a.requireAuth, a.requirePermission(PermissionMailRules)).Get("/me/telegram", a.handleGetTelegramSettings)
		r.With(a.requireAuth, a.requirePermission(PermissionMailRules)).Post("/me/telegram", a.handleSaveTelegramSettings)
		r.With(a.requireAuth, a.requirePermission(PermissionMailRules)).Delete("/me/telegram", a.handleDeleteTelegramSettings)
		r.With(a.requireAuth, a.requirePermission(PermissionMailRules)).Post("/me/telegram/test", a.handleTestTelegramSettings)
		r.With(a.requireAuth, a.requireAllPermissions(PermissionMailRules, PermissionMailSend, PermissionMailAccess)).Get("/me/forward-addresses", a.handleListForwardAddresses)
		r.With(a.requireAuth, a.requireAllPermissions(PermissionMailRules, PermissionMailSend, PermissionMailAccess)).Post("/me/forward-addresses/request", a.handleRequestForwardAddressVerification)
		r.With(a.requireAuth, a.requireAllPermissions(PermissionMailRules, PermissionMailSend, PermissionMailAccess)).Post("/me/forward-addresses/{id}/verify", a.handleVerifyForwardAddress)
		r.With(a.requireAuth, a.requireAllPermissions(PermissionMailRules, PermissionMailSend, PermissionMailAccess)).Delete("/me/forward-addresses/{id}", a.handleDeleteForwardAddress)
		r.With(a.requireAuth, a.requirePermission(PermissionMailBlocked)).Get("/me/blocked-senders", a.handleListBlockedSenders)
		r.With(a.requireAuth, a.requirePermission(PermissionMailBlocked)).Post("/me/blocked-senders", a.handleCreateBlockedSender)
		r.With(a.requireAuth, a.requirePermission(PermissionMailBlocked)).Delete("/me/blocked-senders/{id}", a.handleDeleteBlockedSender)
		r.With(a.requireAuth, a.requirePermission(PermissionMailBlocked)).Get("/me/allowed-senders", a.handleListAllowedSenders)
		r.With(a.requireAuth, a.requirePermission(PermissionMailBlocked)).Post("/me/allowed-senders", a.handleCreateAllowedSender)
		r.With(a.requireAuth, a.requirePermission(PermissionMailBlocked)).Delete("/me/allowed-senders/{id}", a.handleDeleteAllowedSender)
		r.With(a.requireAuth, a.requirePermission(PermissionMailStats)).Get("/me/stats", a.handleMailStats)
		r.With(a.requireAuth, a.requirePermission(PermissionMailStats)).Get("/me/stats/summary", a.handleMailStatsSummary)
		r.With(a.requireAuth, a.requirePermission(PermissionMailOrganize)).Post("/me/cleanup", a.handleMailCleanup)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Get("/me/external-imap-accounts", a.handleListExternalIMAPAccounts)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-account-order", a.handleSetExternalIMAPAccountOrder)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-accounts", a.handleCreateExternalIMAPAccount)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-accounts/{id}", a.handleUpdateExternalIMAPAccount)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Delete("/me/external-imap-accounts/{id}", a.handleDeleteExternalIMAPAccount)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-accounts/{id}/test", a.handleTestExternalIMAPAccount)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Get("/me/external-imap-accounts/{id}/runs", a.handleExternalIMAPSyncRuns)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-accounts/{id}/sync", a.handleSyncExternalIMAPAccount)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-accounts/{id}/sync-folder", a.handleSyncExternalIMAPFolder)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-accounts/{id}/hidden-folders", a.handleSetExternalIMAPHiddenFolders)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-accounts/{id}/folder-order", a.handleSetExternalIMAPFolderOrder)
		r.With(a.requireAuth, a.requirePermission(PermissionMailAccess), a.requireExternalIMAPEnabled).Post("/me/external-imap-oauth/{provider}/start", a.handleStartExternalIMAPOAuth)
		r.With(a.requireExternalIMAPEnabled).Get("/external-imap-oauth/{provider}/callback", a.handleExternalIMAPOAuthCallback)
		r.With(a.requireAuth).Get("/events", a.handleEvents)

		r.Post("/open/v1/delivery-events", a.handleOpenAPIDeliveryWebhook)
		r.Route("/open", func(r chi.Router) { a.registerOpenAPIRoutes(r) })
		r.Route("/open/v1", func(r chi.Router) { a.registerOpenAPIRoutes(r) })

		r.Group(func(r chi.Router) {
			r.Use(a.requireAuth)
			r.With(a.requirePermission(PermissionMailAccess)).Get("/mail/mailboxes", a.handleMyMailboxes)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/folders", a.handleMailFolders)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/folders", a.handleCreateMailFolder)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/folders/reorder", a.handleReorderMailFolders)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/folders/{id}", a.handleRenameMailFolder)
			r.With(a.requirePermission(PermissionMailOrganize)).Delete("/mail/folders/{id}", a.handleDeleteMailFolder)
			r.With(a.requireAnyPermission(PermissionMailRead, PermissionMailLabels)).Get("/mail/labels", a.handleMailLabels)
			r.With(a.requirePermission(PermissionMailLabels)).Post("/mail/labels", a.handleCreateMailLabel)
			r.With(a.requirePermission(PermissionMailLabels)).Post("/mail/labels/reorder", a.handleReorderMailLabels)
			r.With(a.requirePermission(PermissionMailLabels)).Post("/mail/labels/{id}", a.handleUpdateMailLabel)
			r.With(a.requirePermission(PermissionMailLabels)).Delete("/mail/labels/{id}", a.handleDeleteMailLabel)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/messages", a.handleMailMessages)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/messages-all", a.handleAllMailMessages)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/folders-all", a.handleAllMailFolders)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/labels-all", a.handleAllMailLabels)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/starred-all", a.handleAllStarredMessages)
			r.With(a.requirePermission(PermissionMailAccess), a.requirePermission(PermissionMailRead)).Get("/mail/sender-avatar", a.handleMailSenderAvatar)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/threads", a.handleMailThreads)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/starred", a.handleStarredMessages)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/messages/{id}", a.handleMailMessage)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/messages/{id}/thread", a.handleMailMessageThread)
			r.With(a.requirePermission(PermissionMailRead)).Post("/mail/messages/{id}/translate", a.handleTranslateMailMessage)
			r.With(a.requirePermission(PermissionMailRules)).Post("/mail/messages/{id}/telegram", a.handleResendTelegramNotification)
			r.With(a.requirePermission(PermissionMailRead), a.requireExternalIMAPEnabled).Get("/mail/external-accounts", a.handleMailExternalAccounts)
			r.With(a.requirePermission(PermissionMailRead), a.requireExternalIMAPEnabled).Get("/mail/external-accounts/{id}/folders", a.handleExternalIMAPFolders)
			r.With(a.requirePermission(PermissionMailRead), a.requireExternalIMAPEnabled).Get("/mail/external-accounts/{id}/messages", a.handleExternalIMAPMessages)
			r.With(a.requirePermission(PermissionMailRead), a.requireExternalIMAPEnabled).Get("/mail/external-accounts/{id}/messages/{remoteId}", a.handleExternalIMAPMessage)
			r.With(a.requirePermission(PermissionMailRead), a.requireExternalIMAPEnabled).Post("/mail/external-accounts/{id}/messages/{remoteId}/translate", a.handleTranslateExternalIMAPMessage)
			r.With(a.requirePermission(PermissionMailAttachments), a.requireExternalIMAPEnabled).Get("/mail/external-accounts/{id}/attachments/{remoteId}/{partId}", a.handleExternalIMAPAttachment)
			r.With(a.requirePermission(PermissionMailAttachments), a.requireExternalIMAPEnabled).Head("/mail/external-accounts/{id}/attachments/{remoteId}/{partId}", a.handleExternalIMAPAttachment)
			r.With(a.requirePermission(PermissionMailOrganize), a.requireExternalIMAPEnabled).Post("/mail/external-accounts/{id}/messages/{remoteId}/mark-read", a.handleExternalIMAPMarkRead)
			r.With(a.requirePermission(PermissionMailOrganize), a.requireExternalIMAPEnabled).Post("/mail/external-accounts/{id}/messages/{remoteId}/star", a.handleExternalIMAPStar)
			r.With(a.requirePermission(PermissionMailSend)).Post("/mail/send", a.handleMailSend)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/send-queue", a.handleSendQueue)
			r.With(a.requirePermission(PermissionMailRead)).Get("/mail/send-queue/{id}/audit", a.handleSendQueueAudit)
			r.With(a.requirePermission(PermissionMailSend)).Post("/mail/send-queue/clear", a.handleClearSendQueue)
			r.With(a.requirePermission(PermissionMailSend)).Post("/mail/send-queue/{id}/retry", a.handleRetrySendQueue)
			r.With(a.requirePermission(PermissionMailSend)).Delete("/mail/send-queue/{id}", a.handleCancelSendQueue)
			r.With(a.requirePermission(PermissionMailSchedule)).Get("/mail/scheduled-sends", a.handleScheduledSends)
			r.With(a.requirePermission(PermissionMailSchedule), a.requirePermission(PermissionMailSend)).Post("/mail/schedule-send", a.handleScheduleSend)
			r.With(a.requirePermission(PermissionMailSchedule)).Delete("/mail/schedule-send/{id}", a.handleCancelScheduledSend)
			r.With(a.requirePermission(PermissionMailDrafts)).Post("/mail/drafts", a.handleSaveDraft)
			r.With(a.requirePermission(PermissionMailDrafts)).Post("/mail/drafts/{id}", a.handleSaveDraft)
			r.With(a.requirePermission(PermissionMailDrafts)).Delete("/mail/drafts/{id}", a.handleDeleteDraft)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/messages/bulk", a.handleBulkMessageAction)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/read-all", a.handleReadAllFolder)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/clear-folder", a.handleClearMailFolder)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/messages/{id}/mark-read", a.handleMarkRead)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/messages/{id}/star", a.handleStar)
			a.registerSnoozeRoutes(r)
			r.With(a.requirePermission(PermissionMailLabels)).Post("/mail/messages/{id}/labels", a.handleAddMessageLabel)
			r.With(a.requirePermission(PermissionMailLabels)).Delete("/mail/messages/{id}/labels/{labelID}", a.handleRemoveMessageLabel)
			r.With(a.requirePermission(PermissionMailOrganize)).Post("/mail/messages/{id}/move", a.handleMove)
			r.With(a.requirePermission(PermissionMailOrganize)).Delete("/mail/messages/{id}", a.handleDeleteMessage)
			r.With(a.requirePermission(PermissionMailAttachments)).Get("/mail/attachments/{id}", a.handleAttachment)
			// HEAD 走同一 handler：http.ServeContent 会只发头不发体，下载管理器/预览探测不再拿到 405。
			r.With(a.requirePermission(PermissionMailAttachments)).Head("/mail/attachments/{id}", a.handleAttachment)
		})

		r.Group(func(r chi.Router) {
			r.Use(a.requireAuth)
			r.Use(a.requireAdminAccess)
			r.With(a.requirePermission(PermissionAdminOverview)).Get("/admin/overview", a.handleAdminOverview)
			r.With(a.requireSuperAdmin).Get("/admin/audit-logs", a.handleAdminAuditLogs)
			r.With(a.requireAnyPermission(PermissionUsersView, PermissionMailboxesView)).Get("/admin/users", a.handleListUsers)
			r.With(a.requirePermission(PermissionUsersCreate)).Post("/admin/users", a.handleCreateUser)
			r.With(a.requirePermission(PermissionUsersUpdate), a.collectionMutationLock).Post("/admin/users/{id}", a.handleUpdateUser)
			r.With(a.requirePermission(PermissionUsersResetPassword)).Post("/admin/users/{id}/password", a.handleResetUserPassword)
			r.With(a.requirePermission(PermissionUsersResetPassword)).Post("/admin/users/{id}/two-factor/reset", a.handleAdminResetTwoFactor)
			r.With(a.requirePermission(PermissionUsersDelete)).Delete("/admin/users/{id}", a.handleDeleteUser)
			r.With(a.requireAnyPermission(PermissionGroupsView, PermissionUsersView)).Get("/admin/permission-limits/defaults", a.handleDefaultPermissionLimits)
			r.With(a.requireAnyPermission(PermissionGroupsView, PermissionUsersView)).Get("/admin/permissions", a.handlePermissionCatalog)
			r.With(a.requireAnyPermission(PermissionGroupsView, PermissionUsersView)).Get("/admin/permission-groups", a.handleListPermissionGroups)
			r.With(a.requirePermission(PermissionGroupsCreate)).Post("/admin/permission-groups", a.handleCreatePermissionGroup)
			r.With(a.requirePermission(PermissionGroupsUpdate)).Post("/admin/permission-groups/{id}", a.handleUpdatePermissionGroup)
			r.With(a.requirePermission(PermissionGroupsDelete)).Delete("/admin/permission-groups/{id}", a.handleDeletePermissionGroup)
			r.With(a.requireAnyPermission(PermissionDomainsView, PermissionDNSView, PermissionMailboxesView, PermissionAliasesView, PermissionSettingsView, PermissionTemplatesView)).Get("/admin/domains", a.handleListDomains)
			r.With(a.requireSuperAdmin, a.requirePermission(PermissionDomainsView)).Get("/admin/domain-collection-targets", a.handleCollectionTargets)
			r.With(a.requireSuperAdmin, a.requirePermission(PermissionDomainsView)).Get("/admin/domains/{id}/collection", a.handleGetDomainCollection)
			r.With(a.requireSuperAdmin, a.requirePermission(PermissionDomainsUpdate), a.collectionMutationLock).Post("/admin/domains/{id}/collection", a.handleSetDomainCollection)
			r.With(a.requireSuperAdmin, a.requirePermission(PermissionDomainsView)).Get("/admin/local-delivery-jobs", a.handleLocalDeliveryJobs)
			r.With(a.requirePermission(PermissionDomainsCreate)).Post("/admin/domains", a.handleCreateDomain)
			r.With(a.requirePermission(PermissionDomainsUpdate), a.collectionMutationLock).Post("/admin/domains/{id}", a.handleUpdateDomain)
			r.With(a.requirePermission(PermissionDomainsDelete), a.collectionMutationLock).Delete("/admin/domains/{id}", a.handleDeleteDomain)
			r.With(a.requireAnyPermission(PermissionMailboxesView, PermissionMessagesView)).Get("/admin/mailboxes", a.handleListMailboxes)
			r.With(a.requirePermission(PermissionMailboxesCreate)).Post("/admin/mailboxes", a.handleCreateMailbox)
			r.With(a.requirePermission(PermissionMailboxesUpdate)).Get("/admin/mailboxes/{id}/transfer-impact", a.handleMailboxTransferImpact)
			r.With(a.requirePermission(PermissionMailboxesUpdate)).Post("/admin/mailboxes/{id}", a.handleUpdateMailbox)
			r.With(a.requirePermission(PermissionMailboxesDelete)).Delete("/admin/mailboxes/{id}", a.handleDeleteMailbox)
			r.With(a.requirePermission(PermissionAliasesView)).Get("/admin/aliases", a.handleListAliases)
			r.With(a.requirePermission(PermissionAliasesCreate), a.collectionMutationLock).Post("/admin/aliases", a.handleCreateAlias)
			r.With(a.requirePermission(PermissionAliasesUpdate), a.collectionMutationLock).Post("/admin/aliases/{id}", a.handleUpdateAlias)
			r.With(a.requirePermission(PermissionAliasesDelete)).Delete("/admin/aliases/{id}", a.handleDeleteAlias)
			r.With(a.requirePermission(PermissionMessagesView)).Get("/admin/messages", a.handleAdminMessages)
			r.With(a.requirePermission(PermissionMessagesView)).Get("/admin/send-audit", a.handleAdminSendAudit)
			r.With(a.requirePermission(PermissionMessagesRead)).Get("/admin/messages/{id}", a.handleAdminMessage)
			r.With(a.requirePermission(PermissionMessagesAttachment)).Get("/admin/attachments/{id}", a.handleAdminAttachment)
			r.With(a.requirePermission(PermissionMessagesAttachment)).Head("/admin/attachments/{id}", a.handleAdminAttachment)
			r.With(a.requirePermission(PermissionSettingsView)).Get("/admin/settings", a.handleGetSystemSettings)
			r.With(a.requirePermission(PermissionSettingsView)).Get("/admin/settings/sender-logos", a.handleGetSenderLogoPack)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Post("/admin/settings/sender-logos", a.handleUpdateSenderLogoPack)
			// Invite codes can grant permission groups, which makes creating one an
			// authorization decision rather than a settings tweak. They are therefore
			// restricted to actual super administrators: leaving them on
			// admin.settings.update would let a settings operator mint a code bound to
			// a high-privilege group and register into it.
			r.With(a.requireSuperAdmin).Get("/admin/registration-invites", a.handleListRegistrationInvites)
			r.With(a.requireSuperAdmin).Post("/admin/registration-invites", a.handleCreateRegistrationInvite)
			r.With(a.requireSuperAdmin).Post("/admin/registration-invites/batch", a.handleBatchCreateRegistrationInvites)
			r.With(a.requireSuperAdmin).Post("/admin/registration-invites/revoke", a.handleRevokeRegistrationInvites)
			r.With(a.requireSuperAdmin).Post("/admin/registration-invites/{id}", a.handleUpdateRegistrationInvite)
			r.With(a.requireSuperAdmin).Post("/admin/registration-invites/{id}/groups", a.handleUpdateRegistrationInviteGroups)
			r.With(a.requireSuperAdmin).Delete("/admin/registration-invites/{id}", a.handleDeleteRegistrationInvite)
			r.With(a.requireSuperAdmin).Get("/admin/backups/destinations", a.handleBackupDestinations)
			r.With(a.requireSuperAdmin).Get("/admin/backups/schedules", a.handleBackupSchedules)
			r.With(a.requireSuperAdmin).Post("/admin/backups/destinations/{id}/schedule", a.handleSaveBackupSchedule)
			r.With(a.requireSuperAdmin).Post("/admin/backups/destinations/{id}/schedule/preview", a.handlePreviewBackupSchedule)
			r.With(a.requireSuperAdmin).Post("/admin/backups/destinations/{id}/retention", a.handleSaveBackupRetention)
			r.With(a.requireSuperAdmin).Post("/admin/backups/destinations/{id}/retention/preview", a.handlePreviewBackupRetention)
			r.With(a.requireSuperAdmin).Post("/admin/backups/destinations/{id}/drive/authorize", a.handleBackupDriveAuthorize)
			r.With(a.requireSuperAdmin).Get("/admin/backups/drive/client", a.handleBackupDriveClient)
			r.With(a.requireSuperAdmin).Post("/admin/backups/drive/client", a.handleBackupDriveClient)
			r.With(a.requireSuperAdmin).Get("/admin/backups/drive/oauth/callback", a.handleBackupDriveCallback)
			r.With(a.requireSuperAdmin).Post("/admin/backups/destinations", a.handleCreateBackupDestination)
			r.With(a.requireSuperAdmin).Post("/admin/backups/destinations/{id}", a.handleUpdateBackupDestination)
			r.With(a.requireSuperAdmin).Delete("/admin/backups/destinations/{id}", a.handleDeleteBackupDestination)
			r.With(a.requireSuperAdmin).Get("/admin/backups/artifacts", a.handleBackupArtifacts)
			r.With(a.requireSuperAdmin).Get("/admin/backups/capabilities", a.handleBackupCapabilities)
			r.With(a.requireSuperAdmin).Get("/admin/backups/encryption", a.handleBackupEncryption)
			r.With(a.requireSuperAdmin).Post("/admin/backups/encryption", a.handleBackupEncryption)
			r.With(a.requireSuperAdmin).Post("/admin/backups/snapshots", a.handleCreateBackupSnapshot)
			r.With(a.requireSuperAdmin).Post("/admin/backups/restores", a.handleCreateBackupRestore)
			r.With(a.requireSuperAdmin).Post("/admin/backups/restores/preflight", a.handleBackupRestorePreflight)
			r.With(a.requireSuperAdmin).Get("/admin/backups/maintenance/plans", a.handleBackupMaintenancePlans)
			r.With(a.requireSuperAdmin).Post("/admin/backups/maintenance/requests/preflight", a.handleBackupMaintenancePreflight)
			r.With(a.requireSuperAdmin).Post("/admin/backups/maintenance/requests", a.handleCreateBackupMaintenanceRequest)
			r.With(a.requireSuperAdmin).Get("/admin/backups/maintenance/requests/{id}", a.handleBackupMaintenanceStatus)
			r.With(a.requireSuperAdmin).Post("/admin/backups/discoveries", a.handleCreateBackupDiscovery)
			r.With(a.requireSuperAdmin).Get("/admin/backups/queue", a.handleBackupQueue)
			r.With(a.requireSuperAdmin).Get("/admin/backups/jobs", a.handleListBackupUploads)
			r.With(a.requireSuperAdmin).Post("/admin/backups/jobs", a.handleCreateBackupUpload)
			r.With(a.requireSuperAdmin).Get("/admin/backups/jobs/{id}", a.handleGetBackupUpload)
			r.With(a.requireSuperAdmin).Get("/admin/backups/jobs/{id}/discovery", a.handleBackupDiscoveryResults)
			r.With(a.requireSuperAdmin).Get("/admin/backups/jobs/{id}/discovery/index", a.handleBackupDiscoveryIndex)
			r.With(a.requireSuperAdmin).Post("/admin/backups/jobs/{id}/cancel", a.handleCancelBackupUpload)
			r.With(a.requireSuperAdmin).Post("/admin/backups/jobs/{id}/resume", a.handleResumeBackupUpload)
			r.With(a.requireSuperAdmin).Post("/admin/backups/jobs/{id}/resume/preflight", a.handleBackupResumePreflight)
			r.With(a.requireSuperAdmin).Get("/admin/backups/jobs/{id}/delete/preview", a.handlePreviewBackupDeletion)
			r.With(a.requireSuperAdmin).Delete("/admin/backups/jobs/{id}", a.handleDeleteBackupUpload)
			r.With(a.requirePermission(PermissionSettingsView)).Get("/admin/maildir-sync/health", a.handleMaildirSyncHealth)
			r.With(a.requirePermission(PermissionSettingsView)).Get("/admin/delivery-queue", a.handleAdminDeliveryQueue)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Post("/admin/delivery-queue/{queueType}/{id}/retry", a.handleAdminDeliveryQueueRetry)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Delete("/admin/delivery-queue/{queueType}/{id}", a.handleAdminDeliveryQueueCancel)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Post("/admin/settings", a.handleUpdateSystemSettings)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Post("/admin/settings/favicon", a.handleUploadFavicon)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Delete("/admin/settings/favicon", a.handleDeleteFavicon)
			r.With(a.requirePermission(PermissionSettingsTestSMTP)).Post("/admin/settings/test-smtp", a.handleTestSMTP)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Post("/admin/settings/test-translate", a.handleTestTranslate)
			r.With(a.requirePermission(PermissionSettingsView)).Get("/admin/domain-certificate", a.handleGetDomainCertificate)
			r.With(a.requirePermission(PermissionSettingsView)).Get("/admin/domain-certificate/port-status", a.handleDomainCertificatePortStatus)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Post("/admin/domain-certificate", a.handleUpdateDomainCertificate)
			r.With(a.requirePermission(PermissionSettingsUpdate)).Post("/admin/domain-certificate/renew", a.handleRenewDomainCertificate)
			r.With(a.requireSuperAdmin).Post("/admin/domain-certificate/restore-files", a.handleRestoreDomainCertificateFiles)
			r.With(a.requirePermission(PermissionTemplatesView)).Get("/admin/mail-templates", a.handleListMailTemplates)
			r.With(a.requirePermission(PermissionTemplatesView)).Post("/admin/mail-templates/{key}/preview", a.handlePreviewMailTemplate)
			r.With(a.requirePermission(PermissionTemplatesUpdate)).Post("/admin/mail-templates/{key}", a.handleUpdateMailTemplate)
			r.With(a.requirePermission(PermissionTemplatesReset)).Post("/admin/mail-templates/{key}/reset", a.handleResetMailTemplate)
			r.With(a.requirePermission(PermissionDNSView)).Get("/admin/domains/{id}/dns-records", a.handleDNSRecords)
			r.With(a.requirePermission(PermissionDNSCheck)).Post("/admin/domains/{id}/check-dns", a.handleDNSCheck)
		})
	})

	return r
}

func (a *App) registerOpenAPIRoutes(r chi.Router) {
	r.Use(a.requireAPIToken)
	r.With(a.requireAPITokenScope("domains:read"), a.requireAdminAccess, a.requireAnyPermission(PermissionDomainsView, PermissionDNSView, PermissionMailboxesView, PermissionAliasesView, PermissionSettingsView, PermissionTemplatesView)).Get("/domains", a.handleOpenAPIListDomains)
	r.With(a.requireAPITokenScope("domains:read"), a.requireSuperAdmin, a.requirePermission(PermissionDomainsView)).Get("/domain-collection-targets", a.handleCollectionTargets)
	r.With(a.requireAPITokenScope("domains:read"), a.requireSuperAdmin, a.requirePermission(PermissionDomainsView)).Get("/domains/{id}/collection", a.handleGetDomainCollection)
	r.With(a.requireAPITokenScope("domains:write"), a.requireSuperAdmin, a.requirePermission(PermissionDomainsUpdate), a.collectionMutationLock).Post("/domains/{id}/collection", a.handleSetDomainCollection)
	r.With(a.requireAPITokenScope("domains:read"), a.requireSuperAdmin, a.requirePermission(PermissionDomainsView)).Get("/local-delivery-jobs", a.handleLocalDeliveryJobs)
	r.With(a.requireAPITokenScope("domains:write"), a.requireAdminAccess, a.requirePermission(PermissionDomainsCreate)).Post("/domains", a.handleCreateDomain)
	r.With(a.requireAPITokenScope("domains:read"), a.requireAdminAccess, a.requireAnyPermission(PermissionDomainsView, PermissionDNSView, PermissionMailboxesView, PermissionAliasesView, PermissionSettingsView, PermissionTemplatesView)).Get("/domains/{id}", a.handleOpenAPIGetDomain)
	r.With(a.requireAPITokenScope("domains:write"), a.requireAdminAccess, a.requirePermission(PermissionDomainsUpdate), a.collectionMutationLock).Post("/domains/{id}", a.handleUpdateDomain)
	r.With(a.requireAPITokenScope("domains:write"), a.requireAdminAccess, a.requirePermission(PermissionDomainsDelete), a.collectionMutationLock).Delete("/domains/{id}", a.handleDeleteDomain)
	r.With(a.requireAPITokenScope("dns:read"), a.requireAdminAccess, a.requirePermission(PermissionDNSView)).Get("/domains/{id}/dns-records", a.handleDNSRecords)
	r.With(a.requireAPITokenScope("dns:check"), a.requireAdminAccess, a.requirePermission(PermissionDNSCheck)).Post("/domains/{id}/dns-check", a.handleDNSCheck)
	r.With(a.requireAPITokenScope("mailboxes:read"), a.requireAdminAccess, a.requireAnyPermission(PermissionMailboxesView, PermissionMessagesView)).Get("/mailboxes", a.handleOpenAPIListMailboxes)
	r.With(a.requireAPITokenScope("mailboxes:write"), a.requireAdminAccess, a.requirePermission(PermissionMailboxesCreate)).Post("/mailboxes", a.handleOpenAPICreateMailbox)
	r.With(a.requireAPITokenScope("mailboxes:read"), a.requireAdminAccess, a.requireAnyPermission(PermissionMailboxesView, PermissionMessagesView)).Get("/mailboxes/{id}", a.handleOpenAPIGetMailbox)
	r.With(a.requireAPITokenScope("mailboxes:write"), a.requireAdminAccess, a.requirePermission(PermissionMailboxesUpdate)).Post("/mailboxes/{id}", a.handleOpenAPIUpdateMailbox)
	r.With(a.requireAPITokenScope("users:reset-password"), a.requireAdminAccess, a.requirePermission(PermissionUsersResetPassword)).Post("/mailboxes/{id}/password", a.handleOpenAPIResetMailboxPassword)
	r.With(a.requireAPITokenScope("mailboxes:write"), a.requireAdminAccess, a.requirePermission(PermissionMailboxesDelete)).Delete("/mailboxes/{id}", a.handleOpenAPIDeleteMailbox)
	r.With(a.requireAPITokenScope("messages:send"), a.requirePermission(PermissionMailSend)).Post("/send", a.handleOpenAPISendMail)
	r.With(a.requireAPITokenScope("messages:read"), a.requirePermission(PermissionMailRead)).Get("/send", a.handleOpenAPIListSends)
	r.With(a.requireAPITokenScope("messages:read"), a.requirePermission(PermissionMailRead)).Get("/send/{id}", a.handleOpenAPISendStatus)
	r.With(a.requireAPITokenScope("messages:read"), a.requirePermission(PermissionMailRead)).Get("/send/{id}/events", a.handleOpenAPISendEvents)
	r.With(a.requireAPITokenScope("messages:manage"), a.requirePermission(PermissionMailSend)).Post("/send/{id}/retry", a.handleOpenAPIRetrySend)
	r.With(a.requireAPITokenScope("messages:manage"), a.requirePermission(PermissionMailSend)).Post("/send/{id}/cancel", a.handleOpenAPICancelSend)
	r.With(a.requireAPITokenScope("messages:read"), a.requirePermission(PermissionMailRead)).Get("/mailboxes/{id}/messages", a.handleOpenAPIMailboxMessages)
	r.With(a.requireAPITokenScope("messages:read"), a.requirePermission(PermissionMailRead)).Get("/messages/{id}", a.handleOpenAPIMessage)
	r.With(a.requireAPITokenScope("messages:read"), a.requirePermission(PermissionMailAttachments)).Get("/attachments/{id}", a.handleAttachment)
	r.With(a.requireAPITokenScope("messages:read"), a.requirePermission(PermissionMailAttachments)).Head("/attachments/{id}", a.handleAttachment)
	r.With(a.requireAPITokenScope("aliases:read"), a.requireAdminAccess, a.requirePermission(PermissionAliasesView)).Get("/aliases", a.handleOpenAPIListAliases)
	r.With(a.requireAPITokenScope("aliases:write"), a.requireAdminAccess, a.requirePermission(PermissionAliasesCreate), a.collectionMutationLock).Post("/aliases", a.handleCreateAlias)
	r.With(a.requireAPITokenScope("aliases:read"), a.requireAdminAccess, a.requirePermission(PermissionAliasesView)).Get("/aliases/{id}", a.handleOpenAPIGetAlias)
	r.With(a.requireAPITokenScope("aliases:write"), a.requireAdminAccess, a.requirePermission(PermissionAliasesUpdate), a.collectionMutationLock).Post("/aliases/{id}", a.handleUpdateAlias)
	r.With(a.requireAPITokenScope("aliases:write"), a.requireAdminAccess, a.requirePermission(PermissionAliasesDelete)).Delete("/aliases/{id}", a.handleDeleteAlias)
}

// clientIPMiddleware records the client IP and rewrites RemoteAddr to match.
//
// middleware.RealIP is deprecated precisely because it trusts True-Client-IP,
// X-Real-IP and X-Forwarded-For unconditionally, so any client could dictate the
// address used for rate limiting and audit logs. Here the source is chosen from
// configuration instead:
//
//   - TrustedProxyCount > 0: take the Nth-from-right X-Forwarded-For entry, which
//     is the value the closest trusted proxy appended and a client cannot mismatch.
//   - otherwise: use the TCP peer address and ignore headers entirely.
//
// RemoteAddr is overwritten so existing callers keep working; new code may also
// read middleware.GetClientIP(ctx).
func (a *App) clientIPMiddleware() func(http.Handler) http.Handler {
	source := middleware.ClientIPFromRemoteAddr
	if a.config().TrustedProxyCount > 0 {
		source = middleware.ClientIPFromXFFTrustedProxies(a.config().TrustedProxyCount)
	}
	return func(next http.Handler) http.Handler {
		return source(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ip := middleware.GetClientIP(r.Context()); ip != "" {
				r.RemoteAddr = ip
			}
			next.ServeHTTP(w, r)
		}))
	}
}

func (a *App) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if a.allowedCORSOrigin(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Expose-Headers", "X-BlueMail-Session")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Idempotency-Key")
			w.Header().Set("Access-Control-Allow-Methods", "GET,POST,DELETE,OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// allowedCORSOrigin is the single definition of "our own frontend". The CORS
// response headers and the cross-site request guard must agree, otherwise a
// browser either loses cookie access or gets a false rejection.
func (a *App) allowedCORSOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return false
	}
	if origin == a.config().PublicBaseURL {
		return true
	}
	// 历史配置（或手改 .env）里的 publicBaseUrl 可能带结尾斜杠，而浏览器
	// Origin 永远只有 scheme://host。按源地址比较，避免把管理员锁在门外。
	if base := strings.TrimSpace(a.config().PublicBaseURL); base != "" {
		if originMatchesHTTPOrigin(origin, base) {
			return true
		}
	} else if host := strings.TrimSpace(a.config().PublicHostname); host != "" {
		// publicBaseUrl 为空（老配置、或 DB 里被写成空串）时不能一律拒绝：
		// 那会把登录在内的所有写请求都挡成 403。退回到约定的对外主机名。
		if originMatchesHTTPOrigin(origin, "https://"+host) {
			return true
		}
		if a.config().AllowInsecureHTTP && originMatchesHTTPOrigin(origin, "http://"+host) {
			return true
		}
	}
	// The localhost allowance is a development affordance: a page on the user's
	// own machine would otherwise be unable to talk to the API. In production it
	// only widens the attack surface, so it is tied to insecure-HTTP mode.
	if a.config().AllowInsecureHTTP {
		return strings.HasPrefix(origin, "http://localhost:") || strings.HasPrefix(origin, "http://127.0.0.1:")
	}
	return false
}

// originMatchesHTTPOrigin compares a browser Origin against a configured base
// URL by scheme and host only. Both sides must carry no path/query/fragment;
// the base may keep a trailing slash from older configurations.
//
// 比较前按 scheme 补齐默认端口：老配置/手改 .env 里可能存着
// https://host:443，而浏览器 Origin 永远写作 https://host，逐字比较会把管理员
// 锁在门外（所有带 Origin 的写请求 403）。
func originMatchesHTTPOrigin(origin, base string) bool {
	parsedBase, err := url.Parse(strings.TrimSpace(base))
	if err != nil || parsedBase.Host == "" {
		return false
	}
	parsedOrigin, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || parsedOrigin.Host == "" {
		return false
	}
	if parsedOrigin.Path != "" && parsedOrigin.Path != "/" {
		return false
	}
	if parsedOrigin.RawQuery != "" || parsedOrigin.Fragment != "" {
		return false
	}
	if !strings.EqualFold(parsedOrigin.Scheme, parsedBase.Scheme) {
		return false
	}
	scheme := strings.ToLower(parsedBase.Scheme)
	baseHost, basePort := splitOriginHost(parsedBase.Host)
	originHost, originPort := splitOriginHost(parsedOrigin.Host)
	return baseHost == originHost && originEffectivePort(scheme, basePort) == originEffectivePort(scheme, originPort)
}

// splitOriginHost 把 URL.Host（可能带端口、IPv6 方括号）拆成小写主机名与显式端口。
func splitOriginHost(host string) (string, string) {
	host = strings.TrimSpace(host)
	if h, p, err := net.SplitHostPort(host); err == nil {
		return strings.ToLower(strings.Trim(h, "[]")), p
	}
	return strings.ToLower(strings.Trim(host, "[]")), ""
}

// originEffectivePort 把缺失端口补成 scheme 默认值，让 host 与 host:443 视为同源。
func originEffectivePort(scheme, port string) string {
	if port != "" {
		return port
	}
	switch strings.ToLower(scheme) {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// crossSiteRequestGuard blocks state-changing requests that a browser marks as
// cross-site. SameSite=Lax cookies are still sent by sibling subdomains (they
// are same-site even though they are cross-origin), so a compromised
// www.example.com page could POST to mail.example.com with the session cookie.
// Origin/Sec-Fetch-Site are the only signals that distinguish those requests.
//
// Non-browser clients (curl, API tokens, SMTP bridges) send neither header and
// stay allowed; the cookie was never their credential anyway.
func (a *App) crossSiteRequestGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
			next.ServeHTTP(w, r)
			return
		}
		if site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site != "" && site != "same-origin" && site != "none" {
			respondError(w, http.StatusForbidden, "cross-site request rejected")
			return
		}
		if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && !a.allowedCORSOrigin(origin) && !originHostMatchesRequest(origin, r.Host) {
			respondError(w, http.StatusForbidden, "cross-site request rejected")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// originHostMatchesRequest reports whether a browser Origin names the same host
// as the request. A page served by this instance sends exactly that Origin, so
// it is not a cross-site write. Without this, login fails with 403 whenever the
// configured publicBaseUrl differs from the address the browser uses (IP access,
// or a hostname other than the one entered at install time). Only the host is
// compared, because the reverse proxy sets Host from $host, which has no port.
// Sibling subdomains and other hosts still fail and stay rejected.
func originHostMatchesRequest(origin, requestHost string) bool {
	parsed, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || parsed.Host == "" {
		return false
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}
	if (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return false
	}
	originHost := strings.ToLower(parsed.Hostname())
	host := strings.TrimSpace(requestHost)
	if h, _, splitErr := net.SplitHostPort(host); splitErr == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	return originHost != "" && originHost == host
}

func (a *App) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := a.authenticateRequest(r)
		if err != nil {
			if !errors.Is(err, errAuthenticationFailed) {
				a.log.Error("failed to authenticate request", "error", err)
				respondError(w, http.StatusInternalServerError, "authentication unavailable")
				return
			}
			w.Header().Set("X-BlueMail-Session", "expired")
			respondError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		// A handler may return 401 for a wrong current password or verification
		// code while this cookie is still authenticated. Let the UI distinguish
		// business reauthentication errors from a genuinely expired session.
		w.Header().Set("X-BlueMail-Session", "valid")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userContextKey, user)))
	})
}

func (a *App) requireAPIToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, scopes, err := a.authenticateAPIToken(r)
		if err != nil {
			if !errors.Is(err, errAuthenticationFailed) {
				a.log.Error("failed to authenticate api token", "error", err)
				respondError(w, http.StatusInternalServerError, "authentication unavailable")
				return
			}
			respondError(w, http.StatusUnauthorized, "api token required")
			return
		}
		ctx := context.WithValue(r.Context(), userContextKey, user)
		ctx = context.WithValue(ctx, apiTokenScopesContextKey, scopes)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *App) requireAPITokenScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scopes, _ := r.Context().Value(apiTokenScopesContextKey).(map[string]bool)
			if !scopes["*"] && !scopes[scope] {
				respondError(w, http.StatusForbidden, "api token scope required: "+scope)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func currentUser(r *http.Request) *User {
	user, _ := r.Context().Value(userContextKey).(*User)
	return user
}

// sessionCookieValue returns the request's single, non-empty session cookie.
// A browser sends every cookie whose name matches, oldest creation first.
// A sibling subdomain can plant a Domain=example.com cookie with the same
// name; r.Cookie would return that one and silently put the user in the
// attacker's session. Refuse ambiguous requests instead of guessing.
func (a *App) sessionCookieValue(r *http.Request) (*http.Cookie, error) {
	var sessionCookie *http.Cookie
	for _, cookie := range r.Cookies() {
		if cookie.Name != a.config().CookieName {
			continue
		}
		if sessionCookie != nil {
			return nil, errAuthenticationFailed
		}
		sessionCookie = cookie
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		return nil, errAuthenticationFailed
	}
	return sessionCookie, nil
}

// Keep the user and per-user counters in the same lookup. Each query uses
// the users alias u and appends any credential-specific fields last.
const authUserColumns = `u.id,u.email,u.display_name,u.role,u.disabled,u.two_factor_enabled,u.created_at,` + mailboxQuotaColumns

func scanAuthUser(row *sql.Row, extra ...any) (*User, error) {
	var u User
	var disabled, twoFactorEnabled int
	var created string
	fields := make([]any, 0, 10+len(extra))
	fields = append(fields, &u.ID, &u.Email, &u.DisplayName, &u.Role, &disabled, &twoFactorEnabled, &created,
		&u.MailboxesCreatedTotal, &u.MailboxQuotaBonus, &u.MailboxCount)
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return nil, err
	}
	u.Disabled = intBool(disabled)
	u.TwoFactorEnabled = intBool(twoFactorEnabled)
	u.CreatedAt = parseTime(created)
	return &u, nil
}

func (a *App) authenticateRequest(r *http.Request) (*User, error) {
	sessionCookie, err := a.sessionCookieValue(r)
	if err != nil {
		return nil, err
	}
	row := a.db.QueryRowContext(r.Context(), `SELECT `+authUserColumns+`,s.expires_at
		FROM sessions s JOIN users u ON u.id=s.user_id
		WHERE s.token_hash=?`, hashToken(sessionCookie.Value))
	var expiresAt string
	u, err := scanAuthUser(row, &expiresAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errAuthenticationFailed
		}
		return nil, err
	}
	// expires_at is TEXT and stored with RFC3339Nano, which omits trailing
	// fractional zeros. Comparing those strings puts "...:45Z" after
	// "...:45.5Z", so parse the timestamp and compare actual instants instead.
	expires := parseTime(expiresAt)
	if expires.IsZero() || !expires.After(a.now().UTC()) {
		return nil, errAuthenticationFailed
	}
	if u.Disabled {
		return nil, errAuthenticationFailed
	}
	if err := a.attachUserGrants(r.Context(), a.db, u); err != nil {
		return nil, err
	}
	// Grant resolution can wait for a database connection or a group update.
	if !expires.After(a.now()) {
		return nil, errAuthenticationFailed
	}
	return u, nil
}

func (a *App) authenticateAPIToken(r *http.Request) (*User, map[string]bool, error) {
	token := bearerToken(r)
	if token == "" {
		return nil, nil, errAuthenticationFailed
	}
	tokenHash := hashToken(token)
	row := a.db.QueryRowContext(r.Context(), `SELECT `+authUserColumns+`,at.id,at.scopes_json,at.last_used_at,at.expires_at
		FROM api_tokens at JOIN users u ON u.id=at.user_id
		WHERE at.token_hash=? AND at.disabled=0`, tokenHash)
	var tokenID, scopesJSON, expiresAt string
	var lastUsedAt sql.NullString
	u, err := scanAuthUser(row, &tokenID, &scopesJSON, &lastUsedAt, &expiresAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, errAuthenticationFailed
		}
		return nil, nil, err
	}
	// 与 sessions.expires_at 相同：RFC3339Nano 文本的字典序不等于时间顺序。
	expires := parseTime(expiresAt)
	if expires.IsZero() || !expires.After(a.now()) {
		return nil, nil, errAuthenticationFailed
	}
	if u.Disabled {
		return nil, nil, errAuthenticationFailed
	}
	if err := a.attachUserGrants(r.Context(), a.db, u); err != nil {
		return nil, nil, err
	}
	// Only mark a use if the token survived both the lookup and grant load.
	nowTime := a.now().UTC()
	if !expires.After(nowTime) {
		return nil, nil, errAuthenticationFailed
	}
	lastUsed, lastUsedErr := time.Parse(time.RFC3339Nano, lastUsedAt.String)
	cutoff := nowTime.Add(-time.Minute)
	if !lastUsedAt.Valid || lastUsedErr != nil || lastUsed.Before(cutoff) {
		now := nowTime.Format(time.RFC3339Nano)
		if err := a.refreshAPITokenLastUsed(r.Context(), tokenID, tokenHash, now, lastUsedAt); err != nil {
			a.log.Warn("failed to update API token last used timestamp", "token", tokenID, "error", err)
		}
		if !expires.After(a.now()) {
			return nil, nil, errAuthenticationFailed
		}
	}
	scopes := map[string]bool{}
	for _, scope := range jsonDecodeSlice(scopesJSON) {
		scopes[scope] = true
	}
	return u, scopes, nil
}

func bearerToken(r *http.Request) string {
	fields := strings.Fields(strings.TrimSpace(r.Header.Get("Authorization")))
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return ""
	}
	return fields[1]
}

func (a *App) userByEmail(ctx context.Context, email string) (*User, string, error) {
	row := a.db.QueryRowContext(ctx, `SELECT `+authUserColumns+`,u.password_hash FROM users u WHERE u.email=?`, email)
	var passwordHash string
	u, err := scanAuthUser(row, &passwordHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", errNotFound
		}
		return nil, "", err
	}
	if err := a.attachUserGrants(ctx, a.db, u); err != nil {
		return nil, "", err
	}
	return u, passwordHash, nil
}

func (a *App) userByID(ctx context.Context, id string) (*User, error) {
	return a.userByIDWith(ctx, a.db, id)
}

func (a *App) userByIDWith(ctx context.Context, db userQueryer, id string) (*User, error) {
	row := db.QueryRowContext(ctx, `SELECT `+authUserColumns+` FROM users u WHERE u.id=?`, id)

	u, err := scanAuthUser(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errNotFound
		}
		return nil, err
	}
	if err := a.attachUserGrants(ctx, db, u); err != nil {
		return nil, err
	}
	return u, nil
}

// Match the credential and last use read during authentication so an in-flight
// request cannot mark a rotated token as used. Text ordering fails for offsets
// and trimmed fractions. A separate NULL branch also avoids an untyped
// parameter in PostgreSQL's IS NULL expression on a token's first use.
func (a *App) refreshAPITokenLastUsed(ctx context.Context, id, tokenHash, now string, previous sql.NullString) error {
	const update = "UPDATE api_tokens SET last_used_at=? WHERE id=? AND token_hash=? AND "
	if !previous.Valid {
		_, err := a.db.ExecContext(ctx, update+"last_used_at IS NULL", now, id, tokenHash)
		return err
	}
	_, err := a.db.ExecContext(ctx, update+"last_used_at=?", now, id, tokenHash, previous.String)
	return err
}
