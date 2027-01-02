package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
)

const smtpTestTemplateKey = "smtp_test"
const maxMailTemplateBytes = 256 << 10

type MailTemplate struct {
	Key       string     `json:"key"`
	Name      string     `json:"name"`
	Subject   string     `json:"subject"`
	BodyText  string     `json:"bodyText"`
	BodyHTML  string     `json:"bodyHtml"`
	UpdatedAt *time.Time `json:"updatedAt"`
}

type mailTemplateView struct {
	MailTemplate
	Revision   string `json:"revision"`
	Customized bool   `json:"customized"`
}

func templateView(tpl MailTemplate) mailTemplateView {
	// Include content in the revision even when two edits share a timestamp.
	revision := hashToken(jsonEncode(tpl))
	tpl = withDefaultMailLayout(tpl)
	view := mailTemplateView{MailTemplate: tpl, Revision: revision, Customized: true}
	for _, base := range defaultMailTemplates() {
		if base.Key == tpl.Key {
			view.Customized = base.Name != tpl.Name || base.Subject != tpl.Subject || base.BodyText != tpl.BodyText || base.BodyHTML != tpl.BodyHTML
			break
		}
	}
	return view
}

type mailTemplateUpdate struct {
	Revision *string `json:"revision,omitempty"`
	Subject  string  `json:"subject"`
	BodyText string  `json:"bodyText"`
	BodyHTML string  `json:"bodyHtml"`
}

type templateRenderData struct {
	To             string
	From           string
	Subject        string
	PublicHostname string
	PublicBaseURL  string
	Time           time.Time
}

// The envelope is decorative. Empty spans keep the wordmark readable in
// text extracts and draw the flap even when a client strips the stylesheet.
const noticeEmblem = `<span class="bm-emblem" style="display: inline-block; width: 32px; height: 32px; margin-right: 10px; vertical-align: middle; border-radius: 10px; background-color: #1d56d3; box-shadow: 0 2px 5px rgba(29,86,211,0.2)">` +
	`<span style="display: block; margin: 9px 6px; height: 14px; border-radius: 3px; background-color: #ffffff">` +
	`<span style="display: block; width: 0; border-style: solid; border-width: 8px 10px 0; border-color: #1d56d3 transparent transparent">` +
	`<span style="display: block; width: 0; margin: -8px 0 0 -8px; border-style: solid; border-width: 6px 8px 0; border-color: #ffffff transparent transparent"></span></span></span></span>`

// Inline styles provide the light fallback. Keep responsive and dark styles
// scoped and free of media rules for the sanitizer. The explicit body keeps
// the stylesheet in the reader's document mode.
const noticeStart = `<style type="text/css">body.bm-mail, html:has(> body.bm-mail) { color-scheme: light dark; background-color: light-dark(#f3f7fd, #0d1626) !important; }
.bm-notice { color-scheme: light dark; overflow-wrap: anywhere; padding: clamp(12px, 4vw, 32px) clamp(8px, 2.5vw, 20px) !important; }
.bm-notice .bm-card { box-sizing: border-box; padding: clamp(20px, 5vw, 32px) clamp(12px, 4vw, 32px) !important; background-color: light-dark(#ffffff, #162438) !important; color: light-dark(#132e50, #f1f6ff) !important; border-color: light-dark(#d7e3f2, #364c67) !important; }
.bm-notice .bm-brand { color: light-dark(#1d56d3, #5593f7) !important; }
.bm-notice strong, .bm-notice caption { color: light-dark(#1d56d3, #bcd5ff) !important; }
.bm-notice .bm-emblem { background-image: linear-gradient(145deg, #3574e5, #1d56d3); }
.bm-notice h1 { font-size: clamp(24px, 4vw, 28px) !important; }
.bm-notice .bm-intro { color: light-dark(#405a78, #c3d5ec) !important; text-wrap: balance; }
.bm-notice .bm-panel { background-color: light-dark(#edf4ff, #203758) !important; padding-inline: clamp(10px, 3vw, 18px) !important; }
.bm-notice .bm-advice { border-color: light-dark(#1d56d3, #5593f7) !important; text-wrap: balance; }
.bm-notice table { table-layout: fixed; font-variant-numeric: tabular-nums; }
.bm-notice tr { border-color: light-dark(#cfdef1, #425d7c) !important; }
.bm-notice th { width: clamp(3.8em, 15vw, 5.5em) !important; color: light-dark(#405c7e, #b7cde7) !important; }
.bm-notice td { text-wrap: balance; unicode-bidi: isolate; }</style>
<body class="bm-mail" lang="zh-CN" style="margin: 0; background-color: #f3f7fd">
<div class="bm-notice" lang="zh-CN" dir="ltr" style="padding: 16px 8px; font-family: system-ui, Segoe UI, Arial, sans-serif; font-size: 16px; line-height: 1.65; text-align: left">
  <div class="bm-card" style="max-width: 560px; margin: 0 auto; padding: 20px 12px; border: 1px solid #d7e3f2; border-radius: 20px; background-color: #ffffff; color: #132e50; box-shadow: 0 8px 24px rgba(21,49,85,0.08)">
    <p class="bm-brand" lang="en" style="margin: 0 0 20px; color: #1d56d3; font-size: 15px; font-weight: 700; letter-spacing: 0.2px; line-height: 32px">` + noticeEmblem + ProductName + `</p>
    <h1 style="margin: 0 0 6px; font-size: 24px; line-height: 1.35">`

const noticeEnd = `
  </div>
</div>
</body>`

const welcomeHTML = noticeStart + `欢迎使用</h1>
    <p class="bm-intro" style="margin: 0; color: #405a78">你的自建邮箱 <span lang="en">Webmail</span> 已经初始化完成。</p>
    <p class="bm-panel bm-advice" style="margin: 20px 0 0; padding: 14px 10px; border: 1px solid #1d56d3; border-width: 0 0 0 4px; border-radius: 12px; background-color: #edf4ff">请尽快<span style="display: inline-block"><strong>修改默认管理员密码</strong>，</span><span style="display: inline-block">并配置 <span lang="en" style="font-size: 15px; font-weight: 500">MX/<wbr>SPF/<wbr>DKIM/<wbr>DMARC</span>。</span></p>` + noticeEnd

const smtpTestIntro = noticeStart + `SMTP 测试</h1>
    <p class="bm-intro" style="margin: 0; color: #405a78">这是一封 SMTP 测试邮件。</p>`

const smtpRowStart = `<tr style="border: 1px solid #cfdef1; border-width: 1px 0 0"><th scope="row" style="width: 3.8em; padding: 10px 0; text-align: left; vertical-align: top; color: #405c7e">`
const smtpRowValue = `</th><td dir="ltr" style="padding: 10px 0; vertical-align: top">`

const smtpTestHTML = smtpTestIntro + `
    <div class="bm-panel" style="margin: 20px 0 0; padding: 4px 6px; border-radius: 14px; background-color: #edf4ff">
      <table width="100%" cellpadding="0" cellspacing="0" style="width: 100%; border-collapse: collapse; font-size: 15px; line-height: 1.6; color: inherit">
        <caption style="padding: 10px 0; text-align: left; font-size: 16px; font-weight: 700; color: #1d56d3">投递信息</caption>
        <tbody>
          ` + smtpRowStart + "发件人" + smtpRowValue + `{{from}}</td></tr>
          ` + smtpRowStart + "收件人" + smtpRowValue + `{{to}}</td></tr>
          ` + smtpRowStart + "时间" + smtpRowValue + `{{time}}</td></tr>
          ` + smtpRowStart + "主机" + smtpRowValue + `{{publicHostname}}</td></tr>
        </tbody>
      </table>
    </div>` + noticeEnd

// Existing installations seed templates with INSERT IGNORE. Display the new
// layout only for untouched defaults, keeping stored content and revisions intact.
func withDefaultMailLayout(tpl MailTemplate) MailTemplate {
	const oldSMTP = "<p>这是一封 SMTP 测试邮件。</p><p>发件人：{{from}}<br>收件人：{{to}}<br>时间：{{time}}<br>主机：{{publicHostname}}</p>"
	// These fingerprints identify exact built-in HTML from earlier releases.
	var original, legacySubject, previousPalette string
	var legacyCards []string
	switch tpl.Key {
	case "welcome":
		original, legacySubject = originalWelcomeHTML, "欢迎使用 BlueMail Email"
		previousPalette = "1f5e98415d631b009da510dd4dedb3f2d31efd9a9ad9ca51f600ed2b085b9df9"
		legacyCards = []string{
			"96e0007d8a8caa0a753d3cfb494c3336bd516b51b792c3f1d1ba5407a407238c",
			"292842212eef9ae3c8e44dfa9dd4f39699335a07116ea80be252471594f49e89",
			"5fc03995c9402cc0ab8dea8fe97e089fdb14349535b641e632ffc8f4ff86abb2",
		}
	case smtpTestTemplateKey:
		original, legacySubject = oldSMTP, "BlueMail Email SMTP 测试"
		previousPalette = "cb31535357a9ff36df7ba3d4bb25c236c56e8caea2213a854cdf34bb8a36bc79"
		legacyCards = []string{
			"56949d5b503e02adce73ebc3edbaee0a01a32c33a96d863a51c1e2c1e686cd27",
			"4e85cc2c43ba464f5be9ecbb5281232d291675c18f1a15e7c249a7cad7d33186",
			"47bc5017a932b900a71d734f8737e5a7b83fe6d12ce9251697186c85c006b8d1",
		}
	default:
		return tpl
	}
	for _, base := range defaultMailTemplates() {
		if tpl.Key != base.Key || tpl.Name != base.Name || tpl.BodyText != base.BodyText {
			continue
		}
		if tpl.Subject != legacySubject && tpl.Subject != base.Subject {
			break
		}
		fingerprint := hashToken(tpl.BodyHTML)
		if (tpl.Subject == legacySubject && (tpl.BodyHTML == original || slices.Contains(legacyCards, fingerprint))) ||
			(tpl.Subject == base.Subject && fingerprint == previousPalette) {
			tpl.Subject = base.Subject
			tpl.BodyHTML = base.BodyHTML
		}
		break
	}
	return tpl
}

func defaultMailTemplates() []MailTemplate {
	now := time.Unix(0, 0).UTC()
	return []MailTemplate{
		{
			Key:       "welcome",
			Name:      "欢迎邮件",
			Subject:   "欢迎使用 " + ProductName,
			BodyText:  "你的自建邮箱 Webmail 已经初始化完成。\n\n请尽快修改默认管理员密码，并配置 MX/SPF/DKIM/DMARC。",
			BodyHTML:  welcomeHTML,
			UpdatedAt: &now,
		},
		{
			Key:       smtpTestTemplateKey,
			Name:      "SMTP 测试",
			Subject:   ProductName + " SMTP 测试",
			BodyText:  "这是一封 SMTP 测试邮件。\n\n发件人：{{from}}\n收件人：{{to}}\n时间：{{time}}\n主机：{{publicHostname}}",
			BodyHTML:  smtpTestHTML,
			UpdatedAt: &now,
		},
	}
}

func (a *App) ensureDefaultMailTemplates(ctx context.Context) error {
	now := a.now().UTC().Format(time.RFC3339Nano)
	keyColumn := keyColumnSQL(a.config().DBDriver)
	for _, tpl := range defaultMailTemplates() {
		query := insertIgnoreSQL(a.config().DBDriver, `INSERT INTO mail_templates(`+keyColumn+`,name,subject,body_text,body_html,updated_at)
			VALUES(?,?,?,?,?,?)`, `(`+keyColumn+`)`)
		if _, err := a.db.ExecContext(ctx, query,
			tpl.Key, tpl.Name, tpl.Subject, tpl.BodyText, tpl.BodyHTML, now); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) handleListMailTemplates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	keyColumn := keyColumnSQL(a.config().DBDriver)
	rows, err := a.db.QueryContext(r.Context(), `SELECT `+keyColumn+`,name,subject,body_text,body_html,updated_at FROM mail_templates ORDER BY name`)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list templates")
		return
	}
	defer rows.Close()
	items := []mailTemplateView{}
	for rows.Next() {
		item, err := scanMailTemplate(rows)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "failed to scan templates")
			return
		}
		items = append(items, templateView(item))
	}
	if err := rows.Err(); err != nil {
		respondError(w, http.StatusInternalServerError, "failed to list templates")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *App) handleUpdateMailTemplate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	var req mailTemplateUpdate
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	tpl, err := a.normalizeMailTemplate(key, req)
	if err != nil {
		badRequest(w, err)
		return
	}
	a.saveMailTemplate(w, r, tpl, req.Revision, PermissionTemplatesUpdate)
}

func (a *App) normalizeMailTemplate(key string, req mailTemplateUpdate) (MailTemplate, error) {
	subject := strings.TrimSpace(normalizeMailSubject(req.Subject))
	if subject == "" {
		return MailTemplate{}, errors.New("subject is required")
	}
	rawBodyHTML := strings.TrimSpace(req.BodyHTML)
	bodyText := strings.TrimSpace(req.BodyText)
	bodyHTML := a.policy.Sanitize(rawBodyHTML)
	if bodyText == "" {
		// 与阅读器一致，保留段落、列表编号和图片替代文字，不展开链接地址。
		bodyText = mailHTMLText(bodyHTML, false)
	}
	if strings.TrimSpace(bodyHTML) == "" && bodyText == "" {
		// 客户端确实提交了 HTML、只是被净化器清空（例如只有 <script>）时，
		// 报「未填写正文」会误导排查，这里区分两种空正文。
		if rawBodyHTML != "" {
			return MailTemplate{}, errors.New("template body is empty after sanitization")
		}
		return MailTemplate{}, errors.New("template body is required")
	}
	if strings.TrimSpace(bodyHTML) == "" {
		bodyHTML = plainTemplateHTML(bodyText)
	}
	return MailTemplate{Key: key, Subject: subject, BodyText: bodyText, BodyHTML: bodyHTML}, nil
}

func validateMailTemplateSize(tpl MailTemplate) error {
	size := len(tpl.Subject) + len(tpl.BodyText) + len(tpl.BodyHTML)
	if size > maxMailTemplateBytes {
		return fmt.Errorf("template too large: %d bytes (limit %d bytes)", size, maxMailTemplateBytes)
	}
	return nil
}

// Keep plainMailHTML's direction and wrapping in a scoped stylesheet too.
// Preview and incoming mail strip those two inline properties. An explicit
// body also keeps the reader from dropping the stylesheet as a fragment.
func plainTemplateHTML(text string) string {
	// The reader turns bare URLs into links after sanitization. Keep them
	// legible on the same surface without changing the outgoing text.
	const start = `<style type="text/css">body.bm-plain, html:has(> body.bm-plain) { color-scheme: light dark; background-color: light-dark(#ffffff, #162438); color: light-dark(#132e50, #f1f6ff); }
body.bm-plain { padding: clamp(12px, 4vw, 28px) !important; }
body.bm-plain > p { unicode-bidi: plaintext; overflow-wrap: anywhere; }
body.bm-plain > p a[href] { color: light-dark(#1d56d3, #5593f7); text-decoration: underline; text-underline-offset: 0.18em; }
body.bm-plain > p a[href]:focus-visible { outline: 2px solid currentColor; outline-offset: 2px; }</style>
<body class="bm-plain" style="margin: 0; padding: 12px">`
	return start + plainMailHTML(text) + "</body>"
}

// Preview the saved version, built-in defaults, or an unsaved draft without
// persisting changes or contacting an SMTP server.
func (a *App) handlePreviewMailTemplate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	var req struct {
		To       string              `json:"to"`
		Defaults bool                `json:"defaults"`
		Draft    *mailTemplateUpdate `json:"draft"`
	}
	// Match updates: JSON escaping and trimmed content can make a valid draft
	// larger than its normalized template. Both paths check that size below.
	if err := decodeJSON(r, &req); err != nil {
		badRequest(w, err)
		return
	}
	if req.Defaults && req.Draft != nil {
		badRequest(w, errors.New("choose either defaults or draft"))
		return
	}
	to := strings.TrimSpace(req.To)
	if to == "" {
		to = currentUser(r).Email
	} else if !validRecipientAddress(to) {
		badRequest(w, errors.New("收件邮箱无效"))
		return
	}
	tpl, err := a.mailTemplate(r.Context(), key)
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "template not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load template")
		return
	}
	revision := templateView(tpl).Revision
	switch {
	case req.Defaults:
		found := false
		for _, base := range defaultMailTemplates() {
			if base.Key == key {
				tpl = base
				found = true
				break
			}
		}
		if !found {
			respondError(w, http.StatusNotFound, "default template not found")
			return
		}
	case req.Draft != nil:
		if req.Draft.Revision != nil && *req.Draft.Revision != revision {
			respondError(w, http.StatusConflict, "邮件模板已更改，请刷新后重试")
			return
		}
		tpl, err = a.normalizeMailTemplate(key, *req.Draft)
		if err != nil {
			badRequest(w, err)
			return
		}
	}
	// Include templates saved before normalized content sizes were checked.
	if err := validateMailTemplateSize(tpl); err != nil {
		respondError(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	}
	cfg := a.config()
	from := currentUser(r).Email
	if key == "welcome" {
		from = "system@blue-mail.local"
	}
	rendered := renderMailTemplate(tpl, templateRenderData{To: to, From: from, PublicHostname: cfg.PublicHostname, PublicBaseURL: cfg.PublicBaseURL, Time: a.now().UTC()})
	respondJSON(w, http.StatusOK, map[string]any{
		"key": key, "revision": revision, "from": from, "to": to, "subject": rendered.Subject,
		"bodyText": rendered.Text, "bodyHtml": a.policy.Sanitize(rendered.HTML),
	})
}

func (a *App) handleResetMailTemplate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	var req struct {
		Revision *string `json:"revision"`
	}
	// Older clients reset with an empty POST, including chunked requests.
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeAuthJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
			badRequest(w, err)
			return
		}
	}
	for _, tpl := range defaultMailTemplates() {
		if tpl.Key == key {
			a.saveMailTemplate(w, r, tpl, req.Revision, PermissionTemplatesReset)
			return
		}
	}
	respondError(w, http.StatusNotFound, "template not found")
}

func (a *App) saveMailTemplate(w http.ResponseWriter, r *http.Request, tpl MailTemplate, revision *string, permission string) {
	tx, _ := a.beginAdminSessionWrite(w, r, permission)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	ctx := r.Context()
	driver := a.config().DBDriver
	query := mailTemplateSelectSQL(driver)
	if driver == databaseDriverMySQL || driver == databaseDriverPostgres {
		query += " FOR UPDATE"
	}
	current, err := scanMailTemplate(tx.QueryRowContext(ctx, query, tpl.Key))
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, http.StatusNotFound, "template not found")
		return
	}
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to load template")
		return
	}
	if revision != nil && *revision != templateView(current).Revision {
		respondError(w, http.StatusConflict, "邮件模板已更改，请刷新后重试")
		return
	}
	if err := validateMailTemplateSize(tpl); err != nil {
		respondError(w, http.StatusRequestEntityTooLarge, err.Error())
		return
	}
	tpl.Key = current.Key
	if permission == PermissionTemplatesUpdate {
		tpl.Name = current.Name
	}
	now := a.now().UTC()
	// Monotonic timestamps distinguish a reset back to the original content.
	if current.UpdatedAt != nil && !now.After(*current.UpdatedAt) && current.UpdatedAt.Year() < 9999 {
		now = current.UpdatedAt.UTC().Add(time.Nanosecond)
	}
	tpl.UpdatedAt = &now
	result, err := tx.ExecContext(ctx, `UPDATE mail_templates SET name=?,subject=?,body_text=?,body_html=?,updated_at=? WHERE `+keyColumnSQL(driver)+`=?`, tpl.Name, tpl.Subject, tpl.BodyText, tpl.BodyHTML, now.Format(time.RFC3339Nano), tpl.Key)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "failed to save template")
		return
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		respondError(w, http.StatusInternalServerError, "failed to save template")
		return
	}
	// A successful UPDATE can still leave a different revision after triggers
	// or column conversion. Compare raw fields before applying layouts.
	saved, err := scanMailTemplate(tx.QueryRowContext(ctx, query, tpl.Key))
	if err != nil || saved.Key != tpl.Key || saved.Name != tpl.Name || saved.Subject != tpl.Subject ||
		saved.BodyText != tpl.BodyText || saved.BodyHTML != tpl.BodyHTML || saved.UpdatedAt == nil ||
		!saved.UpdatedAt.Equal(now) || tx.Commit() != nil {
		respondError(w, http.StatusInternalServerError, "failed to save template")
		return
	}
	respondJSON(w, http.StatusOK, templateView(saved))
}

func mailTemplateSelectSQL(driver string) string {
	key := keyColumnSQL(driver)
	return `SELECT ` + key + `,name,subject,body_text,body_html,updated_at FROM mail_templates WHERE ` + key + `=?`
}

func (a *App) mailTemplate(ctx context.Context, key string) (MailTemplate, error) {
	return scanMailTemplate(a.db.QueryRowContext(ctx, mailTemplateSelectSQL(a.config().DBDriver), key))
}

func scanMailTemplate(row interface{ Scan(...any) error }) (MailTemplate, error) {
	var tpl MailTemplate
	var updated string
	if err := row.Scan(&tpl.Key, &tpl.Name, &tpl.Subject, &tpl.BodyText, &tpl.BodyHTML, &updated); err != nil {
		return MailTemplate{}, err
	}
	tpl.UpdatedAt = mailTemplateUpdatedAt(updated)
	return tpl, nil
}

// mailTemplateUpdatedAt 把库里的 updated_at 转成可空时间。
//
// parseTime 吞错返回零值：库里若有非 RFC3339 的历史或手改数据，直接返回
// 0001-01-01T00:00:00Z 会让客户端把它当成真实更新时间。与 nullableTime 一致，
// 解析不出（含零值）的时间按缺失处理，用 JSON null 暴露数据不一致。
func mailTemplateUpdatedAt(v string) *time.Time {
	t := parseTime(v)
	if t.IsZero() {
		return nil
	}
	return &t
}

func renderMailTemplate(tpl MailTemplate, data templateRenderData) MIMEMessage {
	tpl = withDefaultMailLayout(tpl)
	smtpDetails := tpl.Key == smtpTestTemplateKey && tpl.BodyHTML == smtpTestHTML
	values := map[string]string{
		"to":             data.To,
		"from":           data.From,
		"subject":        data.Subject,
		"publicHostname": data.PublicHostname,
		"publicBaseUrl":  data.PublicBaseURL,
		"time":           data.Time.Format("2006-01-02 15:04:05 MST"),
	}
	textReplacements := make([]string, 0, len(values)*2)
	htmlReplacements := make([]string, 0, len(values)*2)
	for key, value := range values {
		placeholder := "{{" + key + "}}"
		textReplacements = append(textReplacements, placeholder, value)
		var escaped string
		if smtpDetails && (key == "from" || key == "to" || key == "publicHostname") {
			escaped = smtpDetailHTML(value)
		} else {
			escaped = html.EscapeString(value)
		}
		htmlReplacements = append(htmlReplacements, placeholder, escaped)
	}
	textReplacer := strings.NewReplacer(textReplacements...)
	subject := normalizeMailSubject(textReplacer.Replace(tpl.Subject))
	// Resolve the title once before inserting it into either body format.
	// Replacer does not expand placeholders inside replacement values again.
	if subject != data.Subject && (strings.Contains(tpl.BodyText, "{{subject}}") || strings.Contains(tpl.BodyHTML, "{{subject}}")) {
		for i := 0; i < len(textReplacements); i += 2 {
			if textReplacements[i] == "{{subject}}" {
				textReplacements[i+1] = subject
				htmlReplacements[i+1] = html.EscapeString(subject)
				break
			}
		}
		textReplacer = strings.NewReplacer(textReplacements...)
	}
	htmlReplacer := strings.NewReplacer(htmlReplacements...)
	return MIMEMessage{
		Subject: subject,
		Text:    textReplacer.Replace(tpl.BodyText),
		HTML:    htmlReplacer.Replace(tpl.BodyHTML),
	}
}

// Some mail clients discard the style block, including overflow-wrap. Give
// long address and host labels optional breaks without inserting characters
// into copied text. Only use this in the built-in table's text nodes.
func smtpDetailHTML(value string) string {
	// Preserve automatic address detection for short values.
	if len(value) <= 16 {
		return html.EscapeString(value)
	}
	var out strings.Builder
	start, run := 0, 0
	afterSeparator := false
	for i, r := range value {
		// Never break between a letter and its combining accents.
		// Leave scripts with contextual shaping to the client's line breaker.
		if unicode.IsMark(r) {
			continue
		}
		separator := strings.ContainsRune("@.-_+", r)
		if (afterSeparator || run >= 8 && !separator) && (r < 128 || unicode.In(r, unicode.Latin, unicode.Greek, unicode.Cyrillic)) {
			out.WriteString(html.EscapeString(value[start:i]))
			out.WriteString("<wbr>")
			start, run = i, 0
		}
		afterSeparator = separator
		run++
	}
	out.WriteString(html.EscapeString(value[start:]))
	return out.String()
}
