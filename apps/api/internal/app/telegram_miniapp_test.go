package app

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// signTelegramInitData 按 Telegram 的算法给测试数据签名。
func signTelegramInitData(t *testing.T, botToken string, values map[string]string) string {
	t.Helper()
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, key := range keys {
		lines = append(lines, key+"="+values[key])
	}
	secret := hmac.New(sha256.New, []byte("WebAppData"))
	secret.Write([]byte(botToken))
	mac := hmac.New(sha256.New, secret.Sum(nil))
	mac.Write([]byte(strings.Join(lines, "\n")))
	values["hash"] = hex.EncodeToString(mac.Sum(nil))
	query := url.Values{}
	for key, value := range values {
		query.Set(key, value)
	}
	return query.Encode()
}

func TestVerifyTelegramInitData(t *testing.T) {
	const token = "123456:test-token"
	now := time.Unix(1_800_000_000, 0)
	base := map[string]string{
		"auth_date": strconv.FormatInt(now.Unix(), 10),
		"query_id":  "AAH-test",
		"user":      `{"id":636769525,"first_name":"XJH","username":"alxjh"}`,
	}

	user, err := verifyTelegramInitData(signTelegramInitData(t, token, cloneStringMap(base)), token, now)
	if err != nil {
		t.Fatalf("valid init data rejected: %v", err)
	}
	if user.ID != 636769525 || user.Username != "alxjh" {
		t.Fatalf("unexpected user: %+v", user)
	}

	if _, err := verifyTelegramInitData(signTelegramInitData(t, token, cloneStringMap(base)), "999:other-token", now); err == nil {
		t.Fatal("signature from another bot token accepted")
	}

	tampered := cloneStringMap(base)
	signed := signTelegramInitData(t, token, tampered)
	if _, err := verifyTelegramInitData(strings.Replace(signed, "636769525", "636769526", 1), token, now); err == nil {
		t.Fatal("tampered user accepted")
	}

	expired := cloneStringMap(base)
	expired["auth_date"] = strconv.FormatInt(now.Add(-2*time.Hour).Unix(), 10)
	if _, err := verifyTelegramInitData(signTelegramInitData(t, token, expired), token, now); err == nil {
		t.Fatal("expired init data accepted")
	}

	if _, err := verifyTelegramInitData("auth_date="+strconv.FormatInt(now.Unix(), 10), token, now); err == nil {
		t.Fatal("init data without hash accepted")
	}
}

func cloneStringMap(source map[string]string) map[string]string {
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
