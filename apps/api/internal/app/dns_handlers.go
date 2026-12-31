package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func respondDNSDomainError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "domain not found")
	} else {
		respondError(w, http.StatusInternalServerError, "failed to load domain")
	}
}

func (a *App) handleDNSRecords(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	domain, err := a.domainByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		respondDNSDomainError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": a.dnsRecordsForContext(r.Context(), domain)})
}

func (a *App) handleDNSCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	domain, err := a.domainByID(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		respondDNSDomainError(w, err)
		return
	}
	host := a.config().PublicHostname
	result := checkDNS(r.Context(), domain, host)
	a.saveDNSCheck(w, r, domain, host, result)
}

// Resolve outside the transaction. After the network wait, revalidate the
// caller and lock the live configuration before publishing this result.
func (a *App) saveDNSCheck(w http.ResponseWriter, r *http.Request, domain *Domain, host string, result DNSCheckResult) {
	tx := a.beginAdminMutation(w, r, PermissionDNSCheck, "dns:check")
	if tx == nil {
		return
	}
	defer tx.Rollback()
	query := "SELECT id,name,status,dkim_selector,dkim_public_key,dns_status,dns_checked_at,created_at FROM domains WHERE id=?"
	switch a.config().DBDriver {
	case databaseDriverMySQL, databaseDriverPostgres:
		query += " FOR UPDATE"
	}
	current, err := scanDomain(tx.QueryRowContext(r.Context(), query, domain.ID))
	if err != nil {
		respondDNSDomainError(w, err)
		return
	}
	sameCheck := current.DNSCheckedAt == nil && domain.DNSCheckedAt == nil || current.DNSCheckedAt != nil && domain.DNSCheckedAt != nil && current.DNSCheckedAt.Equal(*domain.DNSCheckedAt)
	if current.Name != domain.Name || current.DKIMSelector != domain.DKIMSelector || current.DKIMPublicKey != domain.DKIMPublicKey || host != a.config().PublicHostname || !sameCheck || current.DNSStatus != domain.DNSStatus {
		respondError(w, http.StatusConflict, "域名配置或 DNS 检查结果已更新，请刷新后重试")
		return
	}
	now := a.now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(r.Context(), `UPDATE domains SET dns_status=?, dns_checked_at=?, updated_at=? WHERE id=?`, result.Status, now, now, domain.ID); err != nil {
		if a.log != nil {
			a.log.Warn("failed to save dns check result", "domain", domain.ID, "error", err)
		}
		respondError(w, http.StatusInternalServerError, "failed to save dns check result")
		return
	}
	if err := tx.Commit(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save dns check result")
		return
	}
	respondJSON(w, http.StatusOK, struct {
		DNSCheckResult
		CheckedAt string `json:"checkedAt"`
	}{result, now})
}

func (a *App) dnsRecordsForContext(ctx context.Context, d *Domain) []DNSRecord {
	name := strings.TrimSuffix(d.Name, ".")
	host := strings.TrimSuffix(a.config().PublicHostname, ".")
	records := []DNSRecord{
		{Type: "MX", Name: name, Value: fmt.Sprintf("10 %s.", host), TTL: 300},
		{Type: "TXT", Name: name, Value: "v=spf1 mx -all", TTL: 300},
	}
	if !strings.EqualFold(host, name) {
		records = append(records, DNSRecord{Type: "TXT", Name: host, Value: "v=spf1 a -all", TTL: 300})
	}
	return append(records,
		DNSRecord{Type: "TXT", Name: d.DKIMSelector + "._domainkey." + name, Value: "v=DKIM1; k=rsa; p=" + d.DKIMPublicKey, TTL: 300},
		DNSRecord{Type: "TXT", Name: "_dmarc." + name, Value: "v=DMARC1; p=quarantine; rua=mailto:" + a.dmarcReportAddressContext(ctx, d), TTL: 300},
	)
}

// dmarcReportAddressContext 用请求的 ctx：这个函数在 DNS 记录生成路径上，
// 客户端断开后不值得再占着一条查询。
func (a *App) dmarcReportAddressContext(ctx context.Context, d *Domain) string {
	name := strings.TrimSuffix(d.Name, ".")
	rows, err := a.db.QueryContext(ctx, `SELECT address FROM mailboxes WHERE domain_id=? AND status='active' ORDER BY CASE WHEN local_part='postmaster' THEN 0 ELSE 1 END, created_at LIMIT 1`, d.ID)
	if err == nil {
		defer rows.Close()
		if rows.Next() {
			var address string
			if rows.Scan(&address) == nil && strings.TrimSpace(address) != "" {
				return strings.TrimSpace(address)
			}
		}
		// 游标中途出错时不能当成「没有可用邮箱」静默回退。
		if err := rows.Err(); err != nil && a.log != nil {
			a.log.Warn("failed to scan dmarc report address", "domain", d.ID, "error", err)
		}
	} else if a.log != nil {
		// #43：查询失败不能无痕回退，至少留下日志供排查。
		a.log.Warn("failed to query dmarc report address", "domain", d.ID, "error", err)
	}
	return "postmaster@" + name
}

func checkDNS(ctx context.Context, d *Domain, host string) DNSCheckResult {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resolver := net.DefaultResolver
	resolve := func(ctx context.Context) *spfLookup {
		return &spfLookup{
			txt: func(c context.Context, name string) ([]string, error) { return resolver.LookupTXT(c, name) },
			mx:  func(c context.Context, name string) ([]*net.MX, error) { return resolver.LookupMX(c, name) },
			ips: func(c context.Context, name string) ([]net.IP, error) { return resolver.LookupIP(c, "ip", name) },
		}
	}
	checks := map[string]DNSCheckStatus{}

	mx, err := resolver.LookupMX(ctx, d.Name)
	switch {
	case err != nil && !dnsNotFound(err):
		// 解析器超时／SERVFAIL 与「没有记录」是两回事：报成后者会让人去改一条
		// 本来正确的配置，还把 error 状态写进 dns_status。
		checks["mx"] = DNSCheckStatus{OK: false, Uncertain: true, Message: "MX 查询失败，未能判定，请稍后重试"}
	case err != nil || len(mx) == 0:
		checks["mx"] = DNSCheckStatus{OK: false, Message: "未找到 MX 记录"}
	default:
		found := make([]string, 0, len(mx))
		ok := false
		for _, item := range mx {
			entry := fmt.Sprintf("%d %s", item.Pref, strings.TrimSuffix(item.Host, "."))
			found = append(found, entry)
			if strings.EqualFold(strings.TrimSuffix(item.Host, "."), strings.TrimSuffix(host, ".")) {
				ok = true
			}
		}
		checks["mx"] = DNSCheckStatus{OK: ok, Message: boolMessage(ok, "MX 指向正确", "MX 未指向当前邮件主机"), Found: found}
	}

	heloName := strings.TrimSuffix(host, ".")
	// 本机发信出口：公网主机名解析出的地址。SPF 必须授权它，否则自己发出的
	// 邮件会在接收方 SPF 校验失败——只判断「有没有 SPF 记录」等于没检查。
	hostIPs, hostIPsErr := resolver.LookupIP(ctx, "ip", heloName)
	hostIPsUncertain := hostIPsErr != nil && !dnsNotFound(hostIPsErr)
	hostIPsMessage := ""
	if hostIPsUncertain {
		// 地址查询失败时不能把空结果交给 SPF 判定：否则瞬时故障会被报成
		// 「发信主机不可解析」，并同时污染域名 SPF 与 HELO SPF。
		hostIPsMessage = "发信主机 " + heloName + " 的 A/AAAA 查询失败，未能判定，请稍后重试"
	}

	// 域名 SPF 与 HELO SPF 各用一份查询预算：SPF 的 10 次上限是每次求值独立的，
	// 共用一份会让第二次检查带着第一次的消耗，正确的 HELO 记录被判 unresolved。
	rootTXT, rootErr := resolver.LookupTXT(ctx, d.Name)
	if rootErr != nil && !dnsNotFound(rootErr) {
		checks["spf"] = DNSCheckStatus{OK: false, Uncertain: true, Message: "域名 SPF 查询失败，未能判定，请稍后重试"}
	} else if hostIPsUncertain && hasSPFRecord(rootTXT) {
		checks["spf"] = DNSCheckStatus{OK: false, Uncertain: true, Message: hostIPsMessage, Found: append([]string{}, rootTXT...)}
	} else {
		checks["spf"] = spfCheckStatus(ctx, resolve(ctx), rootTXT, "域名 SPF", d.Name, heloName, hostIPs)
	}

	heloTXT := rootTXT
	heloErr := rootErr
	if !strings.EqualFold(strings.TrimSuffix(d.Name, "."), heloName) {
		heloTXT, heloErr = resolver.LookupTXT(ctx, heloName)
	}
	switch {
	case heloErr != nil && !dnsNotFound(heloErr):
		checks["helo_spf"] = DNSCheckStatus{OK: false, Uncertain: true, Message: "HELO 主机 " + heloName + " 的 SPF 查询失败，未能判定，请稍后重试"}
	case heloErr != nil:
		checks["helo_spf"] = DNSCheckStatus{OK: false, Message: "未找到 HELO 主机 " + heloName + " 的 SPF 记录"}
	case hostIPsUncertain && hasSPFRecord(heloTXT):
		checks["helo_spf"] = DNSCheckStatus{OK: false, Uncertain: true, Message: hostIPsMessage, Found: append([]string{}, heloTXT...)}
	default:
		checks["helo_spf"] = spfCheckStatus(ctx, resolve(ctx), heloTXT, "HELO 主机 "+heloName+" 的 SPF", heloName, heloName, hostIPs)
	}

	dkimName := d.DKIMSelector + "._domainkey." + d.Name
	dkimTXT, dkimErr := resolver.LookupTXT(ctx, dkimName)
	if dkimErr != nil && !dnsNotFound(dkimErr) {
		checks["dkim"] = DNSCheckStatus{OK: false, Uncertain: true, Message: "DKIM 查询失败，未能判定，请稍后重试"}
	} else {
		checks["dkim"] = dkimCheckStatus(dkimTXT, d.DKIMPublicKey)
	}

	dmarcTXT, dmarcErr := resolver.LookupTXT(ctx, "_dmarc."+d.Name)
	if dmarcErr != nil && !dnsNotFound(dmarcErr) {
		checks["dmarc"] = DNSCheckStatus{OK: false, Uncertain: true, Message: "DMARC 查询失败，未能判定，请稍后重试"}
	} else {
		checks["dmarc"] = dmarcCheckStatus(dmarcTXT)
	}

	status := "ok"
	uncertain := false
	for _, c := range checks {
		if c.OK {
			continue
		}
		if c.Uncertain {
			uncertain = true
			continue
		}
		status = "error"
		break
	}
	if status == "ok" && uncertain {
		status = "unknown"
	}
	return DNSCheckResult{Domain: d.Name, Status: status, Checks: checks}
}

// dnsNotFound 区分「记录不存在」与「解析器本身故障」：前者该去改配置，后者只是
// 瞬时故障。都报「未找到」会把运维引向错误结论。
func dnsNotFound(err error) bool {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.IsNotFound
	}
	return false
}

func hasSPFRecord(records []string) bool {
	for _, item := range records {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(item)), "v=spf1") {
			return true
		}
	}
	return false
}

// spfLookup 是 SPF 授权检查要用的那三个查询，抽成函数字段好在测试里喂假数据。
// budget 记累计 DNS 查询次数，按 SPF 规范上限 10 次，防止 include 链互相引用时死循环。
type spfLookup struct {
	txt    func(ctx context.Context, name string) ([]string, error)
	mx     func(ctx context.Context, name string) ([]*net.MX, error)
	ips    func(ctx context.Context, name string) ([]net.IP, error)
	budget int
}

const spfLookupLimit = 10

func (s *spfLookup) spend() bool {
	if s == nil {
		return false
	}
	if s.budget >= spfLookupLimit {
		return false
	}
	s.budget++
	return true
}

// domain 是该 SPF 记录所属的域：裸 a/mx 必须按它展开（RFC 7208 §5.3/5.4），
// heloName 只用于提示文案。
func spfCheckStatus(ctx context.Context, lookups *spfLookup, records []string, label, domain, heloName string, localIPs []net.IP) DNSCheckStatus {
	found := append([]string{}, records...)
	spfRecords := make([]string, 0, 1)
	for _, item := range records {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(item)), "v=spf1") {
			spfRecords = append(spfRecords, item)
		}
	}
	if len(spfRecords) == 0 {
		return DNSCheckStatus{OK: false, Message: "未找到" + label + "记录", Found: found}
	}
	if len(spfRecords) > 1 {
		return DNSCheckStatus{OK: false, Message: label + "存在多条记录，会导致 SPF 校验错误", Found: found}
	}
	if len(localIPs) == 0 {
		return DNSCheckStatus{OK: false, Message: label + "记录存在，但无法解析发信主机 " + heloName + " 的地址，无法确认是否授权本机", Found: found}
	}
	authorized, unresolved := spfAuthorizes(ctx, lookups, spfRecords[0], strings.TrimSuffix(domain, "."), localIPs)
	if authorized {
		return DNSCheckStatus{OK: true, Message: label + "记录有效，已授权本机发信", Found: found}
	}
	if unresolved {
		return DNSCheckStatus{OK: false, Uncertain: true, Message: label + "记录未能确认授权本机发信（含无法静态判定的机制或非法掩码，如 ptr/exists/redirect、a/33），请人工核对", Found: found}
	}
	return DNSCheckStatus{OK: false, Message: label + "记录没有授权本机发信地址 " + joinIPs(localIPs) + "，发出的邮件可能被对方判为来源不符", Found: found}
}

// spfAuthorizes 顺着 include/redirect 链判断本机地址是否被授权。
// 限定符（+ - ~ ?）必须参与判定：`-ip4:1.2.3.4` 的意思是「命中即 Fail」，
// 剥掉限定符只按机制类型判授权，会把一条本该判来源不符的记录当成已授权。
// unresolved=true 表示遇到了无法静态求值的机制，结论只能算「不知道」。
func spfAuthorizes(ctx context.Context, lookups *spfLookup, record, domain string, localIPs []net.IP) (bool, bool) {
	unresolved := false
	for _, term := range strings.Fields(record) {
		lower := strings.ToLower(term)
		if strings.HasPrefix(lower, "v=spf1") {
			continue
		}
		qualified := term
		qualifier := byte('+')
		if len(qualified) > 0 && strings.ContainsRune("+-~?", rune(qualified[0])) {
			qualifier = qualified[0]
			qualified = qualified[1:]
		}
		lower = strings.ToLower(qualified)
		matched := false
		evaluated := true
		switch {
		case lower == "all" || strings.HasSuffix(lower, ":all"):
			matched = true
		case strings.HasPrefix(lower, "include:"):
			target := strings.TrimSpace(qualified[len("include:"):])
			if target == "" {
				unresolved = true
				evaluated = false
				break
			}
			if !lookups.spend() {
				unresolved = true
				evaluated = false
				break
			}
			txt, err := lookups.txt(ctx, target)
			if err != nil {
				unresolved = true
				evaluated = false
				break
			}
			for _, item := range txt {
				if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(item)), "v=spf1") {
					continue
				}
				ok, bad := spfAuthorizes(ctx, lookups, item, target, localIPs)
				if ok {
					matched = true
					break
				}
				unresolved = unresolved || bad
			}
		case strings.HasPrefix(lower, "ip4:") || strings.HasPrefix(lower, "ip6:"):
			var maskUnresolved bool
			matched, maskUnresolved = spfIPMatches(qualified[4:], strings.HasPrefix(lower, "ip4:"), localIPs)
			if maskUnresolved {
				unresolved = true
				evaluated = false
			}
		case lower == "a" || strings.HasPrefix(lower, "a:") || strings.HasPrefix(lower, "a/"):
			rest := ""
			if strings.HasPrefix(lower, "a:") {
				rest = qualified[2:]
			} else if strings.HasPrefix(lower, "a/") {
				rest = qualified[1:]
			}
			// a/24、a:host/24 的掩码必须参与比对：忽略掩码只查域名的单个 A
			// 记录，会把覆盖同网段的正确 SPF 报成「无权限」。
			host, mask, maskOK := spfSplitHostMask(rest, domain)
			if !maskOK {
				unresolved = true
				evaluated = false
				break
			}
			if !lookups.spend() {
				unresolved = true
				evaluated = false
				break
			}
			ips, err := lookups.ips(ctx, host)
			if err != nil {
				unresolved = true
				evaluated = false
				break
			}
			var maskUnresolved bool
			matched, maskUnresolved = spfIPsMatchMask(ips, localIPs, mask)
			if maskUnresolved {
				unresolved = true
				evaluated = false
			}
		case lower == "mx" || strings.HasPrefix(lower, "mx:") || strings.HasPrefix(lower, "mx/"):
			rest := ""
			if strings.HasPrefix(lower, "mx:") {
				rest = qualified[3:]
			} else if strings.HasPrefix(lower, "mx/") {
				rest = qualified[2:]
			}
			host, mask, maskOK := spfSplitHostMask(rest, domain)
			if !maskOK {
				unresolved = true
				evaluated = false
				break
			}
			if !lookups.spend() {
				unresolved = true
				evaluated = false
				break
			}
			mxs, err := lookups.mx(ctx, host)
			if err != nil {
				unresolved = true
				evaluated = false
				break
			}
			maskUnresolved := false
			for _, entry := range mxs {
				if !lookups.spend() {
					unresolved = true
					break
				}
				ips, err := lookups.ips(ctx, strings.TrimSuffix(entry.Host, "."))
				if err != nil {
					unresolved = true
					continue
				}
				hit, bad := spfIPsMatchMask(ips, localIPs, mask)
				if bad {
					maskUnresolved = true
					continue
				}
				if hit {
					matched = true
					break
				}
			}
			if maskUnresolved {
				matched = false
				unresolved = true
				evaluated = false
			}
		case strings.HasPrefix(lower, "redirect="):
			// redirect 没有限定符，命中即等于子记录的结果。
			target := strings.TrimSpace(qualified[len("redirect="):])
			if !lookups.spend() || target == "" {
				unresolved = true
				evaluated = false
				break
			}
			txt, err := lookups.txt(ctx, target)
			if err != nil {
				unresolved = true
				evaluated = false
				break
			}
			for _, item := range txt {
				if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(item)), "v=spf1") {
					continue
				}
				if ok, _ := spfAuthorizes(ctx, lookups, item, target, localIPs); ok {
					matched = true
					break
				}
			}
			if !matched {
				// redirect 未命中按 permerror 处理：结论仍是「不知道」。
				unresolved = true
				evaluated = false
			}
		default:
			// exists:/ptr/exp= 这类机制无法在不查真实解析器的情况下求值。
			unresolved = true
			evaluated = false
		}
		if !evaluated {
			continue
		}
		if !matched {
			continue
		}
		switch qualifier {
		case '+':
			return !unresolved, unresolved
		case '-':
			// Fail：明确不授权。但前面若有无法求值的机制（例如查询失败或
			// 非法掩码），整条记录仍是 permError，不能给出确定结论。
			return false, unresolved
		default:
			// ~ softfail / ? neutral：首个命中即定论（RFC 7208 §4.6.2），不能继续看后续机制。
			return false, unresolved
		}
	}
	return false, unresolved
}

func spfIPMatches(entry string, ipv4 bool, localIPs []net.IP) (bool, bool) {
	entry = strings.TrimSpace(entry)
	if strings.Contains(entry, "/") {
		ip, network, err := net.ParseCIDR(entry)
		if err != nil {
			return false, true
		}
		if (ip.To4() != nil) != ipv4 {
			return false, true
		}
		for _, ip := range localIPs {
			if network.Contains(ip) {
				return true, false
			}
		}
		return false, false
	}
	ip := net.ParseIP(entry)
	if ip == nil || (ip.To4() != nil) != ipv4 {
		return false, true
	}
	for _, local := range localIPs {
		if local.Equal(ip) {
			return true, false
		}
	}
	return false, false
}

func spfIPsIntersect(left, right []net.IP) bool {
	for _, a := range left {
		for _, b := range right {
			if a.Equal(b) {
				return true
			}
		}
	}
	return false
}

// spfSplitHostMask 拆出 SPF 机制里的「域名 + 双栈掩码」：a、a/24、a:host、
// a:host/24（mx 同理）。rest 为空表示沿用默认域名、无掩码；以 "/" 开头表示只有
// 掩码。掩码非法时 ok=false，调用方按「无法静态判定」处理，不猜。
func spfSplitHostMask(rest, defaultHost string) (string, int, bool) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return defaultHost, -1, true
	}
	if strings.HasPrefix(rest, "/") {
		mask, ok := spfParseMask(rest[1:])
		return defaultHost, mask, ok
	}
	if index := strings.LastIndexByte(rest, '/'); index >= 0 {
		mask, ok := spfParseMask(rest[index+1:])
		if !ok {
			return "", 0, false
		}
		host := strings.TrimSpace(rest[:index])
		if host == "" {
			return "", 0, false
		}
		return host, mask, true
	}
	return rest, -1, true
}

func spfParseMask(raw string) (int, bool) {
	mask, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || mask < 0 || mask > 128 {
		return 0, false
	}
	return mask, true
}

// spfIPsMatchMask 在两个集合里找「按掩码同网段」的一对。mask<0 表示无掩码，
// 退化成精确比对。第二个返回值表示掩码与地址族不符：这是 SPF 的 permError，
// 只能算「无法判定」，不能当成确定的不匹配。
func spfIPsMatchMask(ips, localIPs []net.IP, mask int) (bool, bool) {
	if mask < 0 {
		return spfIPsIntersect(ips, localIPs), false
	}
	// 单个 /N 只是 ip4-cidr-length（RFC 7208 §5.6），>32 即 permerror；
	// IPv6 需用 //N 指定，单掩码时 IPv6 地址按 /128 精确比对。
	if mask > 32 {
		return false, true
	}
	unresolved := false
	matched := false
	for _, left := range ips {
		left4 := left.To4()
		if left4 != nil {
			if mask > 32 {
				unresolved = true
				continue
			}
			for _, right := range localIPs {
				right4 := right.To4()
				if right4 == nil {
					continue
				}
				if (&net.IPNet{IP: left4.Mask(net.CIDRMask(mask, 32)), Mask: net.CIDRMask(mask, 32)}).Contains(right4) {
					matched = true
				}
			}
			continue
		}
		for _, right := range localIPs {
			if right.To4() != nil {
				continue
			}
			if left.Equal(right) {
				matched = true
			}
		}
	}
	return matched && !unresolved, unresolved
}

func joinIPs(ips []net.IP) string {
	parts := make([]string, 0, len(ips))
	for _, ip := range ips {
		parts = append(parts, ip.String())
	}
	return strings.Join(parts, "、")
}

// dmarcCheckStatus 不只看「有没有 DMARC」：p=none 只收集报告、不拦来源未验证邮件，
// 等于对外宣称「我知道自己被冒名了」，标成失败让用户改。
func dmarcCheckStatus(records []string) DNSCheckStatus {
	found := append([]string{}, records...)
	for _, item := range records {
		tags := dnsTagValues(item)
		if !strings.EqualFold(tags["v"], "DMARC1") {
			continue
		}
		policy := strings.ToLower(strings.TrimSpace(tags["p"]))
		switch policy {
		case "quarantine", "reject":
			return DNSCheckStatus{OK: true, Message: "DMARC 策略为 p=" + policy, Found: found}
		case "none":
			return DNSCheckStatus{OK: false, Message: "DMARC 策略为 p=none，只收集报告不拦截来源未验证邮件；建议改为 quarantine 或 reject", Found: found}
		case "":
			return DNSCheckStatus{OK: false, Message: "DMARC 记录缺少 p= 策略", Found: found}
		default:
			return DNSCheckStatus{OK: false, Message: "DMARC 策略 p=" + policy + " 无效", Found: found}
		}
	}
	return DNSCheckStatus{OK: false, Message: "未找到 DMARC 记录", Found: found}
}

func dkimCheckStatus(records []string, publicKey string) DNSCheckStatus {
	found := append([]string{}, records...)
	for _, item := range records {
		tags := dnsTagValues(item)
		if strings.EqualFold(tags["v"], "DKIM1") && tags["p"] == strings.Join(strings.Fields(publicKey), "") {
			return DNSCheckStatus{OK: true, Message: "DKIM 公钥匹配", Found: found}
		}
	}
	if txtContains(records, "v=DKIM1", "", "").OK {
		return DNSCheckStatus{OK: false, Message: "DKIM 记录存在，但公钥与当前域名配置不匹配", Found: found}
	}
	return DNSCheckStatus{OK: false, Message: "未找到 DKIM 记录", Found: found}
}

func dnsTagValues(record string) map[string]string {
	tags := map[string]string{}
	for _, part := range strings.Split(record, ";") {
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		tags[strings.ToLower(strings.TrimSpace(key))] = strings.Join(strings.Fields(value), "")
	}
	return tags
}

func txtContains(records []string, needle, okMsg, failMsg string) DNSCheckStatus {
	found := append([]string{}, records...)
	for _, item := range records {
		if strings.Contains(strings.ToLower(item), strings.ToLower(needle)) {
			return DNSCheckStatus{OK: true, Message: okMsg, Found: found}
		}
	}
	return DNSCheckStatus{OK: false, Message: failMsg, Found: found}
}

func boolMessage(ok bool, yes, no string) string {
	if ok {
		return yes
	}
	return no
}
