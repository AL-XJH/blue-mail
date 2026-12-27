package app

import (
	"context"
	"database/sql"
	"errors"
	"html"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const smtpTestTemplateKey = "smtp_test"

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
	view := mailTemplateView{MailTemplate: tpl, Revision: hashToken(jsonEncode(tpl)), Customized: true}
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

func defaultMailTemplates() []MailTemplate {
	now := time.Unix(0, 0).UTC()
	return []MailTemplate{
		{
			Key:       "welcome",
			Name:      "欢迎邮件",
			Subject:   "欢迎使用 BlueMail Email",
			BodyText:  "你的自建邮箱 Webmail 已经初始化完成。\n\n请尽快修改默认管理员密码，并配置 MX/SPF/DKIM/DMARC。",
			BodyHTML:  "<p>你的自建邮箱 Webmail 已经初始化完成。</p><p>请尽快修改默认管理员密码，并配置 MX/SPF/DKIM/DMARC。</p>",
			UpdatedAt: &now,
		},
		{
			Key:       smtpTestTemplateKey,
			Name:      "SMTP 测试",
			Subject:   "BlueMail Email SMTP 测试",
			BodyText:  "这是一封 SMTP 测试邮件。\n\n发件人：{{from}}\n收件人：{{to}}\n时间：{{time}}\n主机：{{publicHostname}}",
			BodyHTML:  "<p>这是一封 SMTP 测试邮件。</p><p>发件人：{{from}}<br>收件人：{{to}}<br>时间：{{time}}<br>主机：{{publicHostname}}</p>",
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
		// stripTags 只去标签、不还原 HTML 实体，直接落库会让 text/plain 部分
		// 原样出现 &amp;、&nbsp; 这类字面量，因此兜底文本要再 unescape 一次。
		bodyText = html.UnescapeString(stripTags(bodyHTML))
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
		bodyHTML = "<p>" + htmlEscape(bodyText) + "</p>"
	}
	return MailTemplate{Key: key, Subject: subject, BodyText: bodyText, BodyHTML: bodyHTML}, nil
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
	if err := decodeJSONWithLimit(r, &req, 128<<10); err != nil {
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
	// Stored templates predate the preview size limit. Bound placeholder
	// expansion for those templates too, without changing the save limit.
	if len(tpl.Subject)+len(tpl.BodyText)+len(tpl.BodyHTML) > 256<<10 {
		respondError(w, http.StatusRequestEntityTooLarge, "template too large to preview")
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
	if n, err := result.RowsAffected(); err != nil || n != 1 || tx.Commit() != nil {
		respondError(w, http.StatusInternalServerError, "failed to save template")
		return
	}
	respondJSON(w, http.StatusOK, templateView(tpl))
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
		htmlReplacements = append(htmlReplacements, placeholder, html.EscapeString(value))
	}
	textReplacer := strings.NewReplacer(textReplacements...)
	htmlReplacer := strings.NewReplacer(htmlReplacements...)
	return MIMEMessage{
		Subject: normalizeMailSubject(textReplacer.Replace(tpl.Subject)),
		Text:    textReplacer.Replace(tpl.BodyText),
		HTML:    htmlReplacer.Replace(tpl.BodyHTML),
	}
}
