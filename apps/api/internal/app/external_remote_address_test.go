package app

import "testing"

// MailboxAddress 决定回复时「谁是自己」。外部账号的 Name 只是显示名（Gmail/QQ），
// 不是邮箱地址；必须用账号用户名，空时才回退显示名。
func TestExternalRemoteMessageMailboxAddressUsesAccountUsername(t *testing.T) {
	var account externalIMAPAccountRecord
	account.ID, account.MailboxID = "external-address", "mailbox-address"
	account.Name = "Gmail"
	account.Username = "xjh@gmail.example"
	msg := externalRemoteMessageToMailMessage(account, externalIMAPRemoteMessage{Folder: "INBOX", UID: 7}, false)
	if msg.MailboxAddress != "xjh@gmail.example" {
		t.Fatalf("mailboxAddress=%q, want account username", msg.MailboxAddress)
	}
	account.Username = ""
	msg = externalRemoteMessageToMailMessage(account, externalIMAPRemoteMessage{Folder: "INBOX", UID: 7}, false)
	if msg.MailboxAddress != "Gmail" {
		t.Fatalf("fallback mailboxAddress=%q, want display name", msg.MailboxAddress)
	}
}
