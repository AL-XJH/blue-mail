package app

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"strings"

	"blue-mail-api/internal/acmedns"
)

type domainCertificatePortStatus struct {
	HTTPPort        int    `json:"httpPort"`
	HTTPSPort       int    `json:"httpsPort"`
	HTTP01Available bool   `json:"http01Available"`
	Reason          string `json:"reason"`
}

func (a *App) handleDomainCertificatePortStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, a.certificatePortStatus(r.Context(), acmedns.CheckHTTP01))
}

// This check only advises the settings UI. It never changes an existing order
// or renewal policy. In particular a proxy may not support hairpin requests.
func (a *App) certificatePortStatus(ctx context.Context, check func(context.Context, string, string, bool) error) domainCertificatePortStatus {
	cfg := a.config()
	status := domainCertificatePortStatus{HTTPPort: cmp.Or(cfg.HTTPPort, 80), HTTPSPort: cmp.Or(cfg.HTTPSPort, 443)}
	host := normalizeHostname(cfg.PublicHostname)
	if publicHostnameProblem(host) != "" || net.ParseIP(host) != nil {
		host = ""
	}
	direct := status.HTTPPort == 80
	if direct {
		status.Reason = "challenge_unreachable"
		host = cmp.Or(host, "localhost")
	} else {
		status.Reason = "port_80_required"
		if !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") {
			return status
		}
	}
	if cfg.DataDir != "" && check(ctx, a.acmeWebroot(), host, direct) == nil {
		status.HTTP01Available = true
		status.Reason = ""
	}
	return status
}
