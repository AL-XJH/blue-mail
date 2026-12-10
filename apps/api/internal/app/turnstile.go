package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	errTurnstileRequired    = errors.New("turnstile verification required")
	errTurnstileRejected    = errors.New("turnstile verification rejected")
	errTurnstileUnavailable = errors.New("turnstile verification unavailable")

	// siteverify 只回几十字节 JSON。限制响应体大小，避免异常上游撑爆解码器；
	// 禁用重定向，防止含 secret 的表单体在 307/308 时被重放到别的主机。
	turnstileHTTPClient = &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
)

const turnstileResponseLimit = 16 << 10

type turnstileVerifyResponse struct {
	Success    bool     `json:"success"`
	ErrorCodes []string `json:"error-codes"`
}

func (a *App) verifyTurnstile(ctx context.Context, token, remoteIP string) error {
	cfg := a.config()
	if !cfg.TurnstileEnabled {
		return nil
	}
	token = strings.TrimSpace(token)
	secret := strings.TrimSpace(cfg.TurnstileSecretKey)
	if secret == "" || strings.TrimSpace(cfg.TurnstileSiteKey) == "" {
		err := fmt.Errorf("%w: site key or secret key is not configured", errTurnstileUnavailable)
		if a.log != nil {
			a.log.Warn("turnstile verification misconfigured", "error", err)
		}
		return err
	}
	if token == "" {
		return errTurnstileRequired
	}
	form := url.Values{}
	form.Set("secret", secret)
	form.Set("response", token)
	if ip := normalizeRemoteIP(remoteIP); ip != "" {
		form.Set("remoteip", ip)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://challenges.cloudflare.com/turnstile/v0/siteverify", strings.NewReader(form.Encode()))
	if err != nil {
		return fmt.Errorf("%w: %v", errTurnstileUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := turnstileHTTPClient.Do(req)
	if err != nil {
		err = fmt.Errorf("%w: %v", errTurnstileUnavailable, err)
		if a.log != nil {
			a.log.Warn("turnstile verification request failed", "error", err)
		}
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		err := fmt.Errorf("%w: upstream returned HTTP %d", errTurnstileUnavailable, res.StatusCode)
		if a.log != nil {
			a.log.Warn("turnstile verification upstream failed", "error", err)
		}
		return err
	}
	var out turnstileVerifyResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, turnstileResponseLimit)).Decode(&out); err != nil {
		err = fmt.Errorf("%w: invalid response: %v", errTurnstileUnavailable, err)
		if a.log != nil {
			a.log.Warn("turnstile verification response failed", "error", err)
		}
		return err
	}
	if !out.Success {
		detail := strings.Join(out.ErrorCodes, ", ")
		if detail == "" {
			detail = "no error codes"
		}
		rejected := false
		for _, code := range out.ErrorCodes {
			switch code {
			case "missing-input-response", "invalid-input-response", "timeout-or-duplicate":
				rejected = true
			default:
				err := fmt.Errorf("%w: %s", errTurnstileUnavailable, detail)
				if a.log != nil {
					a.log.Warn("turnstile verification upstream failed", "error", err)
				}
				return err
			}
		}
		if rejected {
			return fmt.Errorf("%w: %s", errTurnstileRejected, detail)
		}
		err := fmt.Errorf("%w: %s", errTurnstileUnavailable, detail)
		if a.log != nil {
			a.log.Warn("turnstile verification upstream failed", "error", err)
		}
		return err
	}
	return nil
}

func respondTurnstileError(w http.ResponseWriter, err error) {
	if errors.Is(err, errTurnstileUnavailable) {
		respondError(w, http.StatusServiceUnavailable, "人机验证服务暂时不可用，请稍后重试")
		return
	}
	respondError(w, http.StatusUnauthorized, "人机验证失败，请重试")
}

func normalizeRemoteIP(value string) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(value))
	if err == nil {
		return host
	}
	return strings.TrimSpace(value)
}
