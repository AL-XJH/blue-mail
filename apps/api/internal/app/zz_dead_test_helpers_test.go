package app

import (
	"context"
	"golang.org/x/net/html"
	"golang.org/x/oauth2"
	"time"
)

// Test-only helpers kept out of the production binary.

func (a *App) deleteMailboxWithFiles(ctx context.Context, mailboxID, expectedUserID string) error {
	removeFiles, err := a.deleteMailboxRecord(ctx, mailboxID, expectedUserID)
	if err != nil {
		return err
	}
	removeFiles()
	return nil
}

func (a *App) purgeUserMailData(ctx context.Context, userID string) error {
	removeFiles, err := a.purgeUserMailDataRecord(ctx, userID)
	if err != nil {
		return err
	}
	removeFiles()
	return nil
}

func (a *App) backupCaptureCapability() (string, string) {
	return a.backupCaptureCapabilityFor(context.Background())
}

func buildBackupDestination(id string, req backupDestinationRequest, old *backupDestinationRecord) (backupDestinationRecord, error) {
	return buildBackupDestinationWithNetworkPolicy(id, req, old, nil)
}

func (a *App) backupDriveOAuthConfig() (*oauth2.Config, error) {
	config, _, err := a.backupDriveOAuthConfigFor(context.Background())
	return config, err
}

func (a *App) dnsRecordsFor(d *Domain) []DNSRecord {
	return a.dnsRecordsForContext(context.Background(), d)
}

func (a *App) moveExternalIMAPMessagesToFolder(ctx context.Context, accountID, mailboxID, remoteFolder, targetFolderID string) error {
	rows, err := a.db.QueryContext(ctx, `SELECT m.id FROM messages m JOIN external_imap_messages em ON em.local_message_id=m.id
		WHERE em.account_id=? AND em.remote_folder=? AND m.mailbox_id=? AND m.folder_id<>?`, accountID, remoteFolder, mailboxID, targetFolderID)
	if err != nil {
		return err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range ids {
		if err := a.moveMessageMaildir(ctx, id, targetFolderID); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) insertSentDedupeKey(ctx context.Context, mailboxID, folderID, messageID string) error {
	return a.insertSentDedupeKeyWithDB(ctx, a.db, mailboxID, folderID, messageID)
}

func draftMIMESizeEstimate(subject string, to, cc, bcc []string, bodyText, bodyHTML string, attachmentBytes int64, attachmentCount int) int64 {
	return draftMIMESizeEstimateWithReferences("", "", subject, to, cc, bcc, bodyText, bodyHTML, attachmentBytes, attachmentCount)
}

func draftMIMESizeEstimateWithReferences(inReplyTo, references, subject string, to, cc, bcc []string, bodyText, bodyHTML string, attachmentBytes int64, attachmentCount int) int64 {
	return draftMIMESizeEstimateWithAttachmentHeaders(inReplyTo, references, subject, to, cc, bcc, bodyText, bodyHTML, attachmentBytes, attachmentCount, 0)
}

func generateTOTP(secret string, now time.Time) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil {
		return "", err
	}
	counter := now.Unix() / 30
	return generateTOTPForCounter(key, counter), nil
}

func (a *App) syncMaildirOnce(ctx context.Context) (int, error) {
	counts, err := a.syncMaildirOnceDetailed(ctx)
	return counts.total(), err
}

func telegramVisibleRuneLen(value string) int {
	plain := telegramHTMLTagPattern.ReplaceAllString(value, "")
	return len([]rune(html.UnescapeString(plain)))
}
