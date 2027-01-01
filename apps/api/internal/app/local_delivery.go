package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// localDeliveryPayload 是队列里的待投递副本。CatchAll 保存解析不到具体邮箱、
// 只能作为 catch-all 副本落库的收件人。
type localDeliveryPayload = localDeliveryEnvelope[AttachmentInput]

type localDeliveryEnvelope[T any] struct {
	Message     storedMessage
	Attachments []T
	CatchAll    []string
	// AttachmentInput 对外不接受 ContentID，仅在内部任务中按附件下标保存。
	ContentIDs []string `json:"contentIDs,omitempty"`
}

// localCatchAllJobTarget 是 catch-all 副本在 local_delivery_jobs 里的占位目标。
// 这类副本没有目标邮箱，但同样需要 worker 重试，不能只做一次内联插入。
const localCatchAllJobTarget = "catchall"

// 工作线程落库和诊断接口筛选共用相同的脱敏错误码。
const (
	localDeliveryErrorFailed = "local_delivery_failed"
	localDeliveryErrorQuota  = "mailbox_quota_exceeded"
)

// localDeliveryTimestamp 使用固定宽度 UTC 时间：这些值存放在 VARCHAR 列里并按
// 字符串比较，RFC3339Nano 的可变小数字段会破坏时间顺序。
func localDeliveryTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

// baseRecipient takes a normalized local address.
func baseRecipient(address string) string {
	at := strings.LastIndex(address, "@")
	if at < 0 {
		return address
	}
	if plus := strings.Index(address[:at], "+"); plus >= 0 {
		return address[:plus] + address[at:]
	}
	return address
}

const maxDeliveryAliasDepth = 20

type localDeliveryAlias struct {
	raw          string
	destinations []string
	invalid      bool
}

type localDeliveryRoute struct {
	mailboxID string
	alias     *localDeliveryAlias // An alias with an empty destination still shadows catch-all.
}

type localDeliveryRoutes map[string]localDeliveryRoute

// 完整地址优先，邮箱和别名分别回退到去掉 +tag 的地址。
func (routes localDeliveryRoutes) lookup(address string) localDeliveryRoute {
	route, base := routes[address], routes[baseRecipient(address)]
	if route.mailboxID == "" {
		route.mailboxID = base.mailboxID
	}
	if route.alias == nil {
		route.alias = base.alias
	}
	return route
}

// 同一层所有别名的目的地一起查。预读只负责加载，每个原始收件人的遍历顺序、
// 环路和深度判断仍由 resolve 决定。最深一层的外域目的地也要查域名。
func (a *App) loadDeliveryRoutes(ctx context.Context, domains map[string]deliveryDomain, routes localDeliveryRoutes, recipients []string) error {
	for depth := 0; len(recipients) > 0; depth++ {
		if err := a.loadDeliveryDomains(ctx, domains, recipients); err != nil {
			return err
		}
		if depth > maxDeliveryAliasDepth {
			break
		}
		var addresses []any
		var local []string
		for _, raw := range recipients {
			if !domains[deliveryDomainName(raw)].active {
				continue
			}
			address, err := normalizeEmailStrict(raw)
			if err != nil {
				continue
			}
			local = append(local, address)
			for _, key := range []string{address, baseRecipient(address)} {
				if _, known := routes[key]; !known {
					routes[key] = localDeliveryRoute{}
					addresses = append(addresses, key)
				}
			}
		}
		if err := a.loadDeliveryRouteBatch(ctx, routes, addresses); err != nil {
			return err
		}
		var next []string
		for _, address := range local {
			alias := routes.lookup(address).alias
			if alias == nil || alias.destinations != nil {
				continue
			}
			// 同一别名可由多个 +tag 或共享路径命中，只解析和加载一次。
			alias.destinations = strings.Split(alias.raw, ",")
			for i, raw := range alias.destinations {
				dest := normalizeRecipientAddress(raw)
				if strings.ContainsAny(raw, "\r\n") || !validRecipientAddress(dest) {
					alias.invalid = true
					alias.destinations[i] = ""
					continue
				}
				alias.destinations[i] = dest
				next = append(next, dest)
			}
		}
		recipients = next
	}
	return nil
}

func (a *App) loadDeliveryRouteBatch(ctx context.Context, routes localDeliveryRoutes, addresses []any) error {
	// Each address is bound twice. Keep the statement below 999 parameters.
	for batch := range slices.Chunk(addresses, 400) {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := a.db.QueryContext(ctx, `SELECT m.address,m.id,NULL FROM mailboxes m
			JOIN domains d ON d.id=m.domain_id JOIN users u ON u.id=m.user_id
			WHERE m.status='active' AND d.status='active' AND u.disabled=0 AND m.address IN (`+marks+`)
			UNION ALL SELECT source,'',destination FROM aliases WHERE enabled=1 AND source IN (`+marks+`)`, append(batch, batch...)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var address, id string
			var alias sql.NullString
			if err := rows.Scan(&address, &id, &alias); err != nil {
				rows.Close()
				return err
			}
			route := routes[address]
			if alias.Valid {
				route.alias = &localDeliveryAlias{raw: alias.String}
			} else {
				route.mailboxID = id
			}
			routes[address] = route
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

type localDeliveryPlan struct {
	Targets  map[string]bool
	Unknown  []string
	External []string
	Missing  []string
}

// resolveLocalDelivery 按原始收件人展开本地邮箱、别名、统一收件与 catch-all：
// 别名指向外域时记录到 External（由调用方入外发队列），指向不存在/停用地址
// 时记录到 Missing；不再把一个别名里未解析的目的地静默吞掉。
func (a *App) resolveLocalDelivery(ctx context.Context, recipients []string) (localDeliveryPlan, error) {
	return a.resolveLocalDeliveryWithDomains(ctx, recipients, make(map[string]deliveryDomain))
}

// domains 只在这次解析内复用，RCPT 预读的域不能沿用到下一条命令或 DATA。
func (a *App) resolveLocalDeliveryWithDomains(ctx context.Context, recipients []string, domains map[string]deliveryDomain) (localDeliveryPlan, error) {
	plan := localDeliveryPlan{Targets: map[string]bool{}, Unknown: []string{}, External: []string{}, Missing: []string{}}
	routes := make(localDeliveryRoutes)
	if err := a.loadDeliveryRoutes(ctx, domains, routes, recipients); err != nil {
		return localDeliveryPlan{}, err
	}
	seenUnknown := map[string]bool{}
	seenExternal := map[string]bool{}
	seenMissing := map[string]bool{}
	addExternal := func(addr string) {
		raw := normalizeRecipientAddress(addr)
		key := strings.ToLower(raw)
		if key != "" && !seenExternal[key] {
			seenExternal[key] = true
			plan.External = append(plan.External, raw)
		}
	}
	addMissing := func(addr string) {
		addr = strings.ToLower(normalizeRecipientAddress(addr))
		if addr != "" && !seenMissing[addr] {
			seenMissing[addr] = true
			plan.Missing = append(plan.Missing, addr)
		}
	}
	var resolve func(string, map[string]bool, int) bool
	resolve = func(address string, seen map[string]bool, depth int) bool {
		// 宽松清洗会删除撇号等字符，不能据此把收件人改投到另一个真实邮箱。
		original := address
		address, err := normalizeEmailStrict(address)
		if err != nil {
			addMissing(original)
			return false
		}
		if depth > maxDeliveryAliasDepth {
			return false
		}
		// 递归中的节点仍为 false（环路），已解析的共享分支复用结果。
		if matched, visited := seen[address]; visited {
			return matched
		}
		seen[address] = false
		route := routes.lookup(address)
		matched := route.mailboxID != ""
		if matched {
			plan.Targets[route.mailboxID] = true
		}
		if alias := route.alias; alias != nil {
			matched = true
			// 无效的外域分支会在写队列时被过滤掉，必须在接受信封前报告。
			if alias.invalid {
				addMissing(address)
			}
			for _, dest := range alias.destinations {
				if dest == "" {
					continue
				}
				if !domains[deliveryDomainName(dest)].active {
					addExternal(dest)
					continue
				}
				if !resolve(dest, seen, depth+1) {
					addMissing(dest)
				}
			}
		}
		if !matched {
			// Alias destinations can themselves be unknown local addresses. Resolve
			// their fallback, but never generate a domain BCC for an existing alias target.
			if target := domains[deliveryDomainName(address)].collection; target != "" {
				plan.Targets[target] = true
				matched = true
			} else if seenUnknown[address] {
				matched = true
			} else if a.config().CatchAllEnabled {
				plan.Unknown = append(plan.Unknown, address)
				seenUnknown[address] = true
				matched = true
			} else {
				addMissing(address)
			}
		}
		seen[address] = matched
		return matched
	}
	for _, raw := range recipients {
		domain := domains[deliveryDomainName(raw)]
		if !domain.active {
			addExternal(raw)
			continue
		}
		resolve(raw, map[string]bool{}, 0)
		if domain.collection != "" {
			plan.Targets[domain.collection] = true
		}
	}
	return plan, nil
}

func (a *App) localRecipientTargets(ctx context.Context, recipients []string) (map[string]bool, []string, error) {
	plan, err := a.resolveLocalDelivery(ctx, recipients)
	if err != nil {
		return nil, nil, err
	}
	return plan.Targets, plan.Unknown, nil
}

// validateLocalRecipientsDeliverable 在真正保存 Sent/扣额度前确认本域收件人
// 有邮箱、别名去处、统一收件或 catch-all；否则配了中继也会静默丢信。
func (a *App) validateLocalRecipientsDeliverable(ctx context.Context, recipients []string) error {
	plan, err := a.resolveLocalDelivery(ctx, recipients)
	if err != nil {
		return err
	}
	if len(plan.Missing) > 0 {
		return fmt.Errorf("%w: 收件人无有效去处 (%s)", errInvalidRecipient, strings.Join(plan.Missing, ", "))
	}
	if strings.TrimSpace(a.config().SMTPHost) == "" && len(plan.External) > 0 {
		return fmt.Errorf("%w: 未配置中继，无法投递外域收件人 (%s)", errInvalidRecipient, strings.Join(plan.External, ", "))
	}
	return nil
}

func (a *App) deliverLocalRecipients(ctx context.Context, sourceID string, recipients []string, base storedMessage, attachments []AttachmentInput) error {
	plan, err := a.resolveLocalDelivery(ctx, recipients)
	if err != nil {
		return err
	}
	if len(plan.Missing) > 0 {
		return fmt.Errorf("%w: 本地收件人无有效去处 (%s)", errInvalidRecipient, strings.Join(plan.Missing, ", "))
	}
	jobs, err := prepareLocalJobs(sourceID, plan, base, attachments)
	if err != nil {
		return err
	}
	if _, err := a.enqueueDelivery(ctx, nil, jobs); err != nil {
		return err
	}
	a.processLocalJobs(ctx, jobs)
	return nil
}

type localDeliveryJob struct {
	id, sourceID, target, payload string
}

// 写入时由 JSON 编码器直接将字节编码为 base64，避免再分配整份附件字符串。
// 字段顺序和标签与 AttachmentInput 保持一致，重投时会按载荷字节比较。
type localSnapshotAttachment struct {
	Filename    string               `json:"filename"`
	ContentType string               `json:"contentType"`
	Content     localAttachmentBytes `json:"contentBase64"`
}

// 写入仍按 []byte 编码。读取时直接解码 JSON 已解转义的文本，避免先复制
// 一整份 base64 字符串。TextUnmarshaler 与旧字符串字段一样拒绝数字数组。
type localAttachmentBytes []byte

func (data *localAttachmentBytes) UnmarshalText(text []byte) error {
	text = bytes.TrimSpace(text)
	decoded := make([]byte, base64.StdEncoding.DecodedLen(len(text)))
	n, err := base64.StdEncoding.Decode(decoded, text)
	if err != nil {
		return err
	}
	*data = decoded[:n]
	return nil
}

func decodeLocalSnapshot(raw []byte) (localDeliveryPayload, error) {
	var snapshot localDeliveryEnvelope[localSnapshotAttachment]
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return localDeliveryPayload{}, err
	}
	if len(snapshot.ContentIDs) > 0 && len(snapshot.ContentIDs) != len(snapshot.Attachments) {
		return localDeliveryPayload{}, errors.New("inconsistent local attachment metadata")
	}
	payload := localDeliveryPayload{Message: snapshot.Message, CatchAll: snapshot.CatchAll, Attachments: make([]AttachmentInput, len(snapshot.Attachments))}
	for i, att := range snapshot.Attachments {
		payload.Attachments[i] = AttachmentInput{Filename: att.Filename, ContentType: att.ContentType, decodedContent: att.Content, contentDecoded: true}
		if len(snapshot.ContentIDs) > 0 {
			payload.Attachments[i].ContentID = snapshot.ContentIDs[i]
		}
	}
	return payload, nil
}

func encodeLocalSnapshot(payload localDeliveryEnvelope[localSnapshotAttachment]) (string, error) {
	var body strings.Builder
	if err := json.NewEncoder(&body).Encode(payload); err != nil {
		return "", err
	}
	// Encode 末尾多一个换行，去掉后与历史 json.Marshal 载荷一致。
	return strings.TrimSuffix(body.String(), "\n"), nil
}

// 在事务外读取附件并序列化，全部本地目标共用同一份载荷。
func prepareLocalJobs(sourceID string, plan localDeliveryPlan, base storedMessage, attachments []AttachmentInput) ([]localDeliveryJob, error) {
	if sourceID == "" || (len(plan.Targets) == 0 && len(plan.Unknown) == 0) {
		return nil, nil
	}
	targets, unknown := plan.Targets, plan.Unknown
	// Snapshot attachment bytes because the sender can delete the sent message.
	inputs := make([]localSnapshotAttachment, len(attachments))
	var contentIDs []string
	for i, att := range attachments {
		data, err := att.contentBytes()
		if err != nil {
			return nil, err
		}
		if att.ContentID != "" {
			if contentIDs == nil {
				contentIDs = make([]string, len(attachments))
			}
			contentIDs[i] = att.ContentID
		}
		if data == nil {
			data = []byte{}
		} // 空附件仍编码为空字符串，不能写成 null。
		inputs[i] = localSnapshotAttachment{Filename: att.Filename, ContentType: att.ContentType, Content: data}
	}
	base.BCC = nil // Bcc is envelope-only on recipient copies, including local delivery.
	base.IsRead = false
	base.IsStarred = false
	base.RawPath = ""
	base.ThreadID = ""
	snapshot := localDeliveryEnvelope[localSnapshotAttachment]{Message: base, Attachments: inputs, ContentIDs: contentIDs}
	jobs := make([]localDeliveryJob, 0, len(targets)+1)
	if len(targets) > 0 {
		body, err := encodeLocalSnapshot(snapshot)
		if err != nil {
			return nil, err
		}
		for target := range targets {
			jobs = append(jobs, localDeliveryJob{sourceID: sourceID, target: target, payload: body})
		}
	}
	if len(unknown) > 0 {
		// catch-all 副本同样入队：内联 insertMessage 一旦失败（配额、DB、请求
		// ctx 取消），调用方只记一条 Warn，这个收件人的副本就永久丢失了。
		// base 是发件人 Sent 副本，必须先把归属清空，否则 catch-all 落库会被
		// 「不得指向邮箱」的校验挡掉，重试到失败也永远进不了列表。
		snapshot.Message.MailboxID = ""
		snapshot.Message.FolderID = ""
		snapshot.CatchAll = unknown
		catchAll, err := encodeLocalSnapshot(snapshot)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, localDeliveryJob{sourceID: sourceID, target: localCatchAllJobTarget, payload: catchAll})
	}
	return jobs, nil
}

func (a *App) enqueueLocalJobs(ctx context.Context, tx *sql.Tx, jobs []localDeliveryJob) error {
	now := localDeliveryTimestamp(a.now())
	mysql := a.config().DBDriver == databaseDriverMySQL
	// 同一个 (source, target) 之前失败过时，重投必须能复活这条 job：
	// 原样 upsert 只会更新 source_id（等于没改），队列里永远是一条 failed。
	// 限制绑定参数和同批复制的正文总量。单封超出预算时仍可独立入队。
	for len(jobs) > 0 {
		n, size := 1, len(jobs[0].payload)
		for n < len(jobs) && n < 100 && size+len(jobs[n].payload) <= 1<<20 {
			size += len(jobs[n].payload)
			n++
		}
		if err := enqueueLocalJobBatch(ctx, tx, jobs[:n], now, mysql); err != nil {
			return err
		}
		jobs = jobs[n:]
	}
	return nil
}

func enqueueLocalJobBatch(ctx context.Context, tx *sql.Tx, jobs []localDeliveryJob, now string, mysql bool) error {
	// 只有失败或取消的任务开始新一轮尝试。重复交接其余任务时，
	// 保留原来的退避、租约和更新时间，避免延长已交付任务的保留期。
	const values = `(?,?,?,?,'queued',?,?,?)`
	conflict := " ON CONFLICT(source_id,target_mailbox_id) DO UPDATE SET "
	newPayload := "excluded.payload"
	if mysql {
		// 复用相同的更新表达式。MySQL 逐列赋值，必须先比较旧载荷，最后更新状态。
		conflict = " AS excluded ON DUPLICATE KEY UPDATE "
		newPayload = "CAST(excluded.payload AS BINARY)"
	}
	query := `INSERT INTO local_delivery_jobs(id,source_id,target_mailbox_id,payload,status,next_attempt_at,created_at,updated_at)
 VALUES ` + values + strings.Repeat(","+values, len(jobs)-1) + conflict + `
				message_id=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') AND local_delivery_jobs.payload<>` + newPayload + ` THEN '' ELSE local_delivery_jobs.message_id END,
				payload=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN excluded.payload ELSE local_delivery_jobs.payload END,
				attempts=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN 0 ELSE local_delivery_jobs.attempts END,
				next_attempt_at=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN excluded.next_attempt_at ELSE local_delivery_jobs.next_attempt_at END,
				last_error=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN '' ELSE local_delivery_jobs.last_error END,
				lease_token=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN '' ELSE local_delivery_jobs.lease_token END,
				lease_until=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN '' ELSE local_delivery_jobs.lease_until END,
				updated_at=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN excluded.updated_at ELSE local_delivery_jobs.updated_at END,
				status=CASE WHEN local_delivery_jobs.status IN ('failed','canceled') THEN 'queued' ELSE local_delivery_jobs.status END`
	args := make([]any, 0, 7*len(jobs))
	for _, job := range jobs {
		args = append(args, newID("ldj"), job.sourceID, job.target, job.payload, now, now, now)
	}
	if mysql {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
		// MySQL 不支持 RETURNING。在同一事务中按唯一键批量读取本次写入或保留的 ID。
		query = `SELECT source_id,target_mailbox_id,id FROM local_delivery_jobs
 WHERE (source_id,target_mailbox_id) IN ((?,?)` + strings.Repeat(",(?,?)", len(jobs)-1) + ") FOR UPDATE"
		args = args[:0]
		for _, job := range jobs {
			args = append(args, job.sourceID, job.target)
		}
	} else {
		query += " RETURNING source_id,target_mailbox_id,id"
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	// RETURNING 不保证行序。冲突时还会返回旧任务 ID，按唯一键回填。
	type key struct{ source, target string }
	ids := make(map[key]string, len(jobs))
	for rows.Next() {
		var k key
		var id string
		if err := rows.Scan(&k.source, &k.target, &id); err != nil {
			return err
		}
		ids[k] = id
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i, job := range jobs {
		id, ok := ids[key{job.sourceID, job.target}]
		if !ok {
			return sql.ErrNoRows
		}
		jobs[i].id = id
	}
	return nil
}

func (a *App) processLocalJobs(ctx context.Context, jobs []localDeliveryJob) {
	// The ordinary local development path remains immediately visible; any failed
	// recipient remains independently queued, even when another recipient succeeds.
	// 队列行已经提交，内联投递不能因为 HTTP 请求或 SMTP 会话断开而中断，
	// 否则任务会停在 sending 并占着租约直到过期。
	inlineCtx := context.WithoutCancel(ctx)
	for _, job := range jobs {
		a.processLocalDelivery(inlineCtx, job.id)
	}
}

const localDeliveryMaxAttempts = 8
const localDeliveryLeaseDuration = 5 * time.Minute
const localDeliveryLeaseRenewInterval = localDeliveryLeaseDuration / 3
const localDeliveryScanInterval = 5 * time.Second

const localDeliveryPollSQL = `SELECT id FROM (
 SELECT id,created_at FROM (SELECT id,created_at FROM local_delivery_jobs WHERE status='queued' AND next_attempt_at<=? ORDER BY created_at LIMIT 50) AS ready
 UNION ALL
 SELECT id,created_at FROM (SELECT id,created_at FROM local_delivery_jobs WHERE status='sending' AND lease_until<=? ORDER BY created_at LIMIT 50) AS expired
) AS due ORDER BY created_at LIMIT 50`
const localDeliveryCleanupSQL = `DELETE FROM local_delivery_jobs WHERE status IN ('delivered','failed') AND updated_at<?`

func (a *App) localDeliveryWorker(ctx context.Context) {
	ticker := time.NewTicker(localDeliveryScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.processDueLocalDeliveries(ctx)
			if ctx.Err() != nil {
				return
			}
			// Terminal jobs keep metadata for diagnostics, never indefinite message bodies.
			cutoff := localDeliveryTimestamp(a.now().UTC().Add(-30 * 24 * time.Hour))
			_, _ = a.db.ExecContext(ctx, localDeliveryCleanupSQL, cutoff)
		}
	}
}

func (a *App) processDueLocalDeliveries(ctx context.Context) {
	started := time.Now()
	for ctx.Err() == nil {
		// Finish the batch before yielding. Failed claims must not spin on the
		// same candidates while another worker or the database makes no progress.
		if !a.processLocalDeliveryBatch(ctx) || time.Since(started) >= localDeliveryScanInterval {
			return
		}
	}
}

func (a *App) processLocalDeliveryBatch(ctx context.Context) bool {
	now := localDeliveryTimestamp(a.now())
	rows, err := a.db.QueryContext(ctx, localDeliveryPollSQL, now, now)
	if err != nil {
		if ctx.Err() == nil {
			a.log.Warn("failed to load local delivery jobs", "error", err)
		}
		return false
	}
	ids := []string{}
	var scanErr error
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			if scanErr == nil {
				scanErr = err
			}
			continue
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil && scanErr == nil {
		scanErr = err
	}
	rows.Close()
	if scanErr != nil {
		a.log.Warn("failed to scan local delivery jobs", "error", scanErr)
	}
	claimed := false
	for _, id := range ids {
		if ctx.Err() != nil {
			return false
		}
		if a.processLocalDelivery(ctx, id) {
			claimed = true
		}
	}
	return scanErr == nil && len(ids) == 50 && claimed
}

// Report whether the claim succeeded so a scan can stop on an unchanged batch.
func (a *App) processLocalDelivery(ctx context.Context, id string) bool {
	token := newID("lease")
	now := a.now().UTC()
	stamp := localDeliveryTimestamp(now)
	res, err := a.db.ExecContext(ctx, "UPDATE local_delivery_jobs SET status='sending',lease_token=?,lease_until=?,attempts=attempts+1,updated_at=? WHERE id=? AND ((status='queued' AND next_attempt_at<=?) OR (status='sending' AND lease_until<=?))", token, localDeliveryTimestamp(now.Add(localDeliveryLeaseDuration)), stamp, id, stamp, stamp)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false
	}
	deliveryCtx, cancelDelivery := context.WithCancel(ctx)
	stopRenewal := make(chan struct{})
	renewalDone := make(chan struct{})
	go func() {
		defer close(renewalDone)
		ticker := time.NewTicker(localDeliveryLeaseRenewInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopRenewal:
				return
			case <-deliveryCtx.Done():
				return
			case <-ticker.C:
				if err := a.renewLocalDeliveryLease(deliveryCtx, id, token); err != nil {
					a.log.Warn("local delivery lease renewal failed", "job_id", id, "error", err)
					cancelDelivery()
					return
				}
			}
		}
	}()
	var attempt localDeliveryAttempt
	err = a.completeLocalDelivery(deliveryCtx, id, token, &attempt)
	close(stopRenewal)
	cancelDelivery()
	<-renewalDone
	if err == nil {
		return true
	}
	// 停机也要在有限时间内写回明确的失败。只有父上下文取消导致的中断
	// 才退还本次尝试，续租失败仍按正常退避处理。已提交的副本保留 message_id。
	parentErr := ctx.Err()
	ctx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancelPersist()
	if parentErr != nil && errors.Is(err, parentErr) {
		finished := localDeliveryTimestamp(a.now())
		if _, releaseErr := a.db.ExecContext(ctx, `UPDATE local_delivery_jobs SET status='queued',attempts=attempts-1,
    next_attempt_at=?,updated_at=?,lease_token='',lease_until=''
    WHERE id=? AND status='sending' AND lease_token=? AND attempts>0`, finished, finished, id, token); releaseErr != nil {
			a.log.Warn("failed to release interrupted local delivery", "job_id", id, "error", releaseErr)
		}
		return true
	}
	// Never persist raw errors containing addresses, message bodies, or file paths.
	code := localDeliveryErrorFailed
	if errors.Is(err, errMailboxQuotaExceeded) {
		code = localDeliveryErrorQuota
	}
	attempts := attempt.attempts
	if !attempt.loaded {
		// 读取信封本身失败时仍需执行退避并限制重试次数。
		if e := a.db.QueryRowContext(ctx, "SELECT attempts FROM local_delivery_jobs WHERE id=? AND lease_token=?", id, token).Scan(&attempts); e != nil {
			// #37：不能静默返回让作业卡在 sending 直到租约过期；记日志并尽力释放租约。
			a.log.Warn("failed to read local delivery attempts", "job_id", id, "error", e)
			retryAt := a.now().UTC().Add(30 * time.Second)
			if _, ue := a.db.ExecContext(ctx, "UPDATE local_delivery_jobs SET status='queued',next_attempt_at=?,last_error=?,lease_token='',lease_until='',updated_at=? WHERE id=? AND lease_token=?", localDeliveryTimestamp(retryAt), code, localDeliveryTimestamp(a.now().UTC()), id, token); ue != nil {
				a.log.Warn("failed to release local delivery lease", "job_id", id, "error", ue)
			}
			return true
		}
	}
	status := "queued"
	if attempts >= localDeliveryMaxAttempts {
		status = "failed"
	}
	delay := time.Duration(30*(1<<min(attempts, 7))) * time.Second
	// 建 MIME、写 Maildir、落附件可能耗时很久，退避时间必须从失败回写这一刻
	// 起算：沿用开始投递时的 now/stamp 会让 next_attempt_at 已经过期，退避被
	// 跳过、worker 5 秒后又跑一遍；终态行的 updated_at 也会早于实际操作时间。
	finished := a.now().UTC()
	// 保留 payload：这是收件人最后一份副本，清掉就真的没了。清理任务会按保留期删掉终态行。
	next := localDeliveryTimestamp(finished.Add(delay))
	stamp = localDeliveryTimestamp(finished)
	if err := a.persistLocalDeliveryFailure(ctx, id, token, status, code, next, stamp, attempt); err != nil {
		a.log.Warn("failed to persist local delivery failure", "job_id", id, "error", err)
		if status == "failed" && !errors.Is(err, sql.ErrNoRows) {
			// 终态和回执未能提交时保留最后一次机会。提交结果不明或已被接管时
			// 原租约条件不会命中，不能覆盖新状态。
			if _, releaseErr := a.db.ExecContext(ctx, `UPDATE local_delivery_jobs SET status='queued',attempts=attempts-1,
 next_attempt_at=?,updated_at=?,last_error=?,lease_token='',lease_until=''
 WHERE id=? AND status='sending' AND lease_token=? AND attempts>0`, next, stamp, code, id, token); releaseErr != nil {
				a.log.Warn("failed to release local delivery after receipt error", "job_id", id, "error", releaseErr)
			}
		}
		return true
	}
	a.log.Warn("local delivery deferred", "job_id", id, "status", status, "reason", code)
	return true
}

// 与成功路径一致，SQLite 上所有失败回执和任务终态在同一事务内写入。
// 普通退避仍只需一次 UPDATE。外部数据库的 queue_id 外键不允许纯本地任务。
func (a *App) persistLocalDeliveryFailure(ctx context.Context, id, token, status, code, next, stamp string, attempt localDeliveryAttempt) error {
	var db deliveryEventDB = a.db
	var tx *sql.Tx
	if status == "failed" && a.config().DBDriver == databaseDriverSQLite {
		var err error
		tx, err = a.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		db = tx
	}
	res, err := db.ExecContext(ctx, `UPDATE local_delivery_jobs SET status=?,next_attempt_at=?,last_error=?,lease_token='',lease_until='',updated_at=?
 WHERE id=? AND status='sending' AND lease_token=?`, status, next, code, stamp, id, token)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return sql.ErrNoRows
	}
	if status != "failed" {
		return nil
	}
	err = a.insertFailedLocalDeliveryEvents(ctx, db, id, code, attempt)
	if tx != nil {
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	if err != nil {
		a.log.Warn("failed to record local delivery events", "job_id", id, "error", err)
	}
	return nil
}

func (a *App) renewLocalDeliveryLease(ctx context.Context, id, token string) error {
	now := a.now().UTC()
	res, err := a.db.ExecContext(ctx, `UPDATE local_delivery_jobs SET lease_until=?
		WHERE id=? AND status='sending' AND lease_token=? AND lease_until>?`,
		localDeliveryTimestamp(now.Add(localDeliveryLeaseDuration)), id, token, localDeliveryTimestamp(now))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	return nil
}

// 失败写回只保留回执元数据，避免再次读取包含正文和全部附件的信封。
type localDeliveryAttempt struct {
	loaded                         bool
	attempts                       int
	target, sourceID, rfcMessageID string
	catchAll                       []string
}

func (a *App) completeLocalDelivery(ctx context.Context, id, token string, attempt *localDeliveryAttempt) error {
	var raw []byte
	// 兜底任务没有目标邮箱。使用左连接保留信封，普通任务同时取得活跃邮箱和已有收件箱。
	var address, owner, inbox string
	if err := a.db.QueryRowContext(ctx, `SELECT j.payload,j.target_mailbox_id,j.source_id,j.attempts,COALESCE(m.address,''),COALESCE(m.user_id,''),
        COALESCE((SELECT f.id FROM folders f WHERE f.mailbox_id=m.id AND lower(f.name)='inbox' LIMIT 1),'')
        FROM local_delivery_jobs j LEFT JOIN mailboxes m ON m.id=j.target_mailbox_id AND m.status='active'
        AND EXISTS (SELECT 1 FROM domains d WHERE d.id=m.domain_id AND d.status='active')
        AND EXISTS (SELECT 1 FROM users u WHERE u.id=m.user_id AND u.disabled=0)
        WHERE j.id=? AND j.lease_token=? AND j.status='sending'`, id, token).Scan(&raw, &attempt.target, &attempt.sourceID, &attempt.attempts, &address, &owner, &inbox); err != nil {
		return err
	}
	attempt.loaded = true
	target, sourceID := attempt.target, attempt.sourceID
	payload, err := decodeLocalSnapshot(raw)
	if err != nil {
		attempt.readReceiptFields(raw)
		return err
	}
	attempt.rfcMessageID, attempt.catchAll = payload.Message.MessageID, payload.CatchAll
	if len(payload.CatchAll) > 0 {
		return a.completeCatchAllDelivery(ctx, id, token, sourceID, payload)
	}
	if address == "" || owner == "" {
		return sql.ErrNoRows
	}
	if inbox == "" {
		inbox, err = a.ensureFolder(ctx, target, "Inbox")
		if err != nil {
			return err
		}
	}
	msg := payload.Message
	msg.MailboxID = target
	msg.FolderID = inbox
	msg.RecipientAddr = address
	msg.MessageUID = newID("uid")
	msg.ThreadID, err = a.resolveThreadID(ctx, target, msg.MessageID, msg.InReplyTo, msg.References)
	if err != nil {
		return err
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	createdMessageID := ""
	committed := false
	defer func() {
		if !committed && createdMessageID != "" {
			_ = tx.Rollback()
			// Only this transaction's newly generated attachment directory.
			_ = os.RemoveAll(filepath.Join(a.config().DataDir, "attachments", createdMessageID))
		}
	}()
	// Row lock protects insertion and its durable id from concurrent lease recovery.
	res, err := tx.ExecContext(ctx, "UPDATE local_delivery_jobs SET lease_until=? WHERE id=? AND status='sending' AND lease_token=? AND lease_until>?", localDeliveryTimestamp(a.now().UTC().Add(localDeliveryLeaseDuration)), id, token, localDeliveryTimestamp(a.now().UTC()))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return sql.ErrNoRows
	}
	// Serialize quota consumption for distinct jobs targeting the same mailbox.
	// Acquire this lock before any transactional reads establish a MySQL snapshot.
	if _, err = tx.ExecContext(ctx, "UPDATE mailboxes SET quota_mb=quota_mb WHERE id=?", target); err != nil {
		return err
	}
	var messageID string
	// 解码附件期间，邮箱可能被转交或停用。取得写锁后复核目标，再决定是否插入或续写 Maildir。
	if err = tx.QueryRowContext(ctx, `SELECT j.message_id FROM local_delivery_jobs j
 JOIN mailboxes m ON m.id=j.target_mailbox_id JOIN domains d ON d.id=m.domain_id JOIN users u ON u.id=m.user_id
 WHERE j.id=? AND j.status='sending' AND j.lease_token=? AND m.id=? AND m.user_id=? AND m.address=?
 AND m.status='active' AND d.status='active' AND u.disabled=0`, id, token, target, owner, address).Scan(&messageID); err != nil {
		return err
	}
	finishDelivery := func(tx *sql.Tx) error {
		recipients := []string{address}
		if err := a.finishLocalDelivery(ctx, tx, id, token, sourceID, msg.MessageID, recipients); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		if a.config().DBDriver != databaseDriverSQLite {
			a.recordLocalDeliveryEvent(ctx, id, sourceID, msg.MessageID, recipients, "delivered", "")
		}
		return nil
	}
	if messageID != "" {
		var exists int
		qerr := tx.QueryRowContext(ctx, "SELECT 1 FROM messages WHERE id=?", messageID).Scan(&exists)
		if errors.Is(qerr, sql.ErrNoRows) {
			// 副本和任务中的 ID 同事务提交。副本已被删除时只补交终态和回执，不能重新投递。
			return finishDelivery(tx)
		}
		if qerr != nil {
			return qerr
		}
	} else {
		// 正文和附件一次核算总配额，首条 INSERT 即写入完整大小和附件标志。
		messageID, err = a.insertMessageWithDB(ctx, tx, msg, payload.Attachments)
		if err != nil {
			return err
		}
		createdMessageID = messageID
		if _, err = tx.ExecContext(ctx, "UPDATE local_delivery_jobs SET message_id=? WHERE id=? AND lease_token=?", messageID, id, token); err != nil {
			return err
		}
	}
	// A failed COMMIT acknowledgement can still mean the database committed.
	// Do not remove attachment files in that uncertain state.
	committed = true
	if err = tx.Commit(); err != nil {
		return err
	}
	// The inserted message ID survives a crash or Maildir write failure: retry only
	// finishes filesystem delivery instead of inserting another database message.
	if err = a.writeStoredMessageToMaildir(ctx, messageID, msg, payload.Attachments, "local-"+messageID); err != nil {
		return err
	}
	finish, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer finish.Rollback()
	if err := finishDelivery(finish); err != nil {
		return err
	}
	a.applyInboundControls(ctx, messageID, target, msg.From, msg.Subject)
	a.maybeReplyVacation(ctx, messageID, msg, address, owner)
	return nil
}

// 清空信封和落完所有批次回执必须一起提交。外部数据库的 queue_id
// 带 send_queue 外键，纯本地任务没有父行，维持提交后尽力写入的行为。
func (a *App) finishLocalDelivery(ctx context.Context, tx *sql.Tx, id, token, sourceID, messageID string, recipients []string) error {
	res, err := tx.ExecContext(ctx, "UPDATE local_delivery_jobs SET status='delivered',payload='',last_error='',lease_token='',lease_until='',updated_at=? WHERE id=? AND status='sending' AND lease_token=?", localDeliveryTimestamp(a.now()), id, token)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return sql.ErrNoRows
	}
	if a.config().DBDriver == databaseDriverSQLite {
		return a.insertLocalDeliveryEvents(ctx, tx, id, sourceID, messageID, recipients, "delivered", "")
	}
	return nil
}

// 在持有任务行锁的事务内批量查重。保留信封顺序，同一地址在不同批次出现也只交付一次。
func missingCatchAllRecipients(ctx context.Context, tx *sql.Tx, messageID, sender string, recipients []string) ([]string, error) {
	addresses := make([]string, 0, len(recipients))
	seen := make(map[string]bool, len(recipients))
	for _, raw := range recipients {
		address := normalizeEmail(raw)
		if address != "" && !seen[address] {
			addresses = append(addresses, address)
			seen[address] = true
		}
	}
	for batch := range slices.Chunk(addresses, 400) {
		args := make([]any, 2, len(batch)+2)
		args[0], args[1] = messageID, sender
		for _, address := range batch {
			args = append(args, address)
		}
		marks := strings.Repeat("?,", len(batch)-1) + "?"
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT recipient_addr FROM messages WHERE mailbox_id IS NULL AND message_id=? AND from_addr=? AND recipient_addr IN (`+marks+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var address string
			if err := rows.Scan(&address); err != nil {
				rows.Close()
				return nil, err
			}
			delete(seen, address)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return slices.DeleteFunc(addresses, func(address string) bool { return !seen[address] }), nil
}

// completeCatchAllDelivery 保存 catch-all 副本。这些地址没有目标邮箱，无法像
// 普通收件人那样按 job.message_id 断点续投，所以在事务里先按
// 发件地址、Message-ID 和收件地址查重。不同发件人可独立使用相同的 Message-ID。
func (a *App) completeCatchAllDelivery(ctx context.Context, id, token, sourceID string, payload localDeliveryPayload) error {
	base := payload.Message
	if strings.TrimSpace(base.MailboxID) != "" || strings.TrimSpace(base.FolderID) != "" {
		return errors.New("catch-all delivery must not target a mailbox")
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	created := []string{}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
			for _, messageID := range created {
				// 只清理本事务这次新建的附件目录，别的副本不受影响。
				_ = os.RemoveAll(filepath.Join(a.config().DataDir, "attachments", messageID))
			}
		}
	}()
	// 与普通投递一样先按租约加锁：同一 job 被并发领取时第二个会在这里等待，
	// 之后看到的查重结果已包含第一个插入的副本。
	now := a.now().UTC()
	res, err := tx.ExecContext(ctx, "UPDATE local_delivery_jobs SET lease_until=? WHERE id=? AND status='sending' AND lease_token=? AND lease_until>?", localDeliveryTimestamp(now.Add(localDeliveryLeaseDuration)), id, token, localDeliveryTimestamp(now))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return sql.ErrNoRows
	}
	missing, err := missingCatchAllRecipients(ctx, tx, base.MessageID, base.From, payload.CatchAll)
	if err != nil {
		return err
	}
	for _, address := range missing {
		msg := base
		msg.MailboxID = ""
		msg.FolderID = ""
		msg.RecipientAddr = address
		msg.MessageUID = newID("uid")
		insertedID, insertErr := a.insertMessageWithDB(ctx, tx, msg, payload.Attachments)
		if insertErr != nil {
			return insertErr
		}
		created = append(created, insertedID)
	}
	if err := a.finishLocalDelivery(ctx, tx, id, token, sourceID, base.MessageID, payload.CatchAll); err != nil {
		return err
	}
	// 和普通投递一样：COMMIT 应答失败也可能已经提交，此时不能删附件文件。
	committed = true
	if err = tx.Commit(); err != nil {
		return err
	}
	if a.config().DBDriver != databaseDriverSQLite {
		a.recordLocalDeliveryEvent(ctx, id, sourceID, base.MessageID, payload.CatchAll, "delivered", "")
	}
	return nil
}

type localDeliveryJobInfo struct {
	ID                    string `json:"id"`
	TargetMailboxID       string `json:"targetMailboxId"`
	Status                string `json:"status"`
	DeliveryState         string `json:"deliveryState,omitempty"`
	ReadyForSeconds       int64  `json:"readyForSeconds,omitempty"`
	Attempts              int    `json:"attempts"`
	MaxAttempts           int    `json:"maxAttempts"`
	LastError             string `json:"lastError"`
	NextAttemptAt         string `json:"nextAttemptAt,omitempty"`
	NextAttemptInSeconds  int64  `json:"nextAttemptInSeconds,omitempty"`
	LeaseRemainingSeconds int64  `json:"leaseRemainingSeconds,omitempty"`
	CreatedAt             string `json:"createdAt"`
	UpdatedAt             string `json:"updatedAt"`
}

// 显式排除无错误行，便于 SQLite 在绑定错误码时匹配部分索引。
const localDeliveryHasError = "last_error<>''"
const localDeliveryErrorFilter = localDeliveryHasError + " AND last_error=?"

func (a *App) handleLocalDeliveryJobs(w http.ResponseWriter, r *http.Request) {
	params := r.URL.Query()
	snapshot := a.now().UTC()
	now := localDeliveryTimestamp(snapshot)
	limit := 100
	if raw := strings.TrimSpace(params.Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			badRequest(w, errors.New("invalid limit"))
			return
		}
		limit = n
	}
	// 先筛选再截断，旧任务不会被其他邮箱最近完成的投递挤出结果集。
	stateExpr := `CASE WHEN status='queued' THEN CASE WHEN next_attempt_at='' OR next_attempt_at<=? THEN 'ready' ELSE 'backoff' END WHEN status='sending' THEN CASE WHEN lease_until>? THEN 'in_flight' ELSE 'lease_expired' END ELSE '' END`
	query := `SELECT id,target_mailbox_id,status,attempts,last_error,created_at,updated_at,next_attempt_at,COALESCE(lease_until,''),` + stateExpr + ` AS delivery_state FROM local_delivery_jobs WHERE 1=1`
	var args []any
	args = append(args, now, now)
	attemptClause, attemptArgs, err := deliveryAttemptFilter(params, "attempts")
	if err != nil {
		badRequest(w, err)
		return
	}
	query += attemptClause
	args = append(args, attemptArgs...)
	if id := strings.TrimSpace(params.Get("jobId")); id != "" {
		if len(id) > 64 {
			badRequest(w, errors.New("invalid jobId"))
			return
		}
		query += " AND id=?"
		args = append(args, id)
	}
	if id := strings.TrimSpace(params.Get("relatedJobId")); id != "" {
		if len(id) > 64 {
			badRequest(w, errors.New("invalid relatedJobId"))
			return
		}
		// 用已知任务定位同一次发送的所有目标（含该任务），不向客户端暴露内部来源。
		// 后续条件只筛选返回的任务，作为查询起点的任务无需满足这些条件。
		query += " AND source_id=(SELECT source_id FROM local_delivery_jobs WHERE id=? AND source_id<>'')"
		args = append(args, id)
	}
	// last_error 也记录退避中的最近一次失败，不能隐式限定为终态任务。
	switch code := strings.TrimSpace(params.Get("errorCode")); code {
	case "", "all":
	case "none":
		query += " AND last_error=''"
	case localDeliveryErrorFailed, localDeliveryErrorQuota:
		query += " AND " + localDeliveryErrorFilter
		args = append(args, code)
	default:
		badRequest(w, errors.New("invalid errorCode"))
		return
	}
	if target := strings.TrimSpace(params.Get("targetMailboxId")); target != "" {
		query += " AND target_mailbox_id=?"
		args = append(args, target)
	}
	switch status := strings.TrimSpace(params.Get("status")); status {
	case "", "all":
	case "pending":
		query += " AND status IN ('queued','sending')"
	case "queued", "sending", "delivered", "failed", "canceled", "restore_paused":
		query += " AND status=?"
		args = append(args, status)
	default:
		badRequest(w, errors.New("invalid delivery status"))
		return
	}
	minAge, err := deliveryReadyAge(params.Get("minReadySeconds"))
	if err != nil {
		badRequest(w, err)
		return
	}
	state := strings.TrimSpace(params.Get("deliveryState"))
	if minAge >= 0 {
		if state == "" {
			state = "ready"
		} else if state != "ready" {
			query += " AND 0=1"
		}
	}
	switch state {
	case "":
	case "ready":
		query += " AND status='queued' AND next_attempt_at<=?"
		if minAge > 0 {
			query += " AND next_attempt_at<>''"
			args = append(args, localDeliveryTimestamp(snapshot.Add(-minAge)))
		} else {
			args = append(args, now)
		}
	case "backoff":
		query += " AND status='queued' AND next_attempt_at>?"
		args = append(args, now)
	case "in_flight":
		query += " AND status='sending' AND lease_until>?"
		args = append(args, now)
	case "lease_expired":
		query += " AND status='sending' AND lease_until<=?"
		args = append(args, now)
	default:
		badRequest(w, errors.New("invalid delivery state"))
		return
	}
	if cursor := strings.TrimSpace(params.Get("cursor")); cursor != "" {
		created, id, err := parseOpenAPIListCursor(cursor)
		if err != nil || parseTime(created).IsZero() || len(id) > 64 {
			badRequest(w, errors.New("invalid cursor"))
			return
		}
		// 同批任务共用创建时间，保留原始时间文本，与数据库排序一致。
		query += " AND (created_at,id)<(?,?)"
		args = append(args, created, id)
	}
	query += " ORDER BY created_at DESC,id DESC LIMIT ?"
	args = append(args, limit+1)
	rows, err := a.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		respondError(w, 500, "failed to load local deliveries")
		return
	}
	defer rows.Close()
	items := make([]localDeliveryJobInfo, 0, limit+1)
	for rows.Next() {
		var leaseUntil string
		item := localDeliveryJobInfo{MaxAttempts: localDeliveryMaxAttempts}
		if err := rows.Scan(&item.ID, &item.TargetMailboxID, &item.Status, &item.Attempts, &item.LastError, &item.CreatedAt, &item.UpdatedAt, &item.NextAttemptAt, &leaseUntil, &item.DeliveryState); err != nil {
			respondError(w, 500, "failed to load local deliveries")
			return
		}
		// 终态行仍留有历史排期，不能让调用方误以为作业还会重试。
		if item.Status != "queued" {
			item.NextAttemptAt = ""
		}
		switch item.DeliveryState {
		case "ready":
			if due := parseTime(item.NextAttemptAt); !due.IsZero() && due.Before(snapshot) {
				item.ReadyForSeconds = int64(snapshot.Sub(due) / time.Second)
			}
		case "backoff":
			item.NextAttemptInSeconds = queueWaitSeconds(parseTime(item.NextAttemptAt), snapshot)
		case "in_flight":
			item.LeaseRemainingSeconds = queueWaitSeconds(parseTime(leaseUntil), snapshot)
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		respondError(w, 500, "failed to load local deliveries")
		return
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1]
		next = encodeOpenAPIListCursor(last.CreatedAt, last.ID)
	}
	respondJSON(w, http.StatusOK, map[string]any{"items": items, "limit": limit, "nextCursor": next, "hasMore": next != ""})
}
