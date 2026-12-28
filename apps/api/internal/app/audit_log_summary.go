package app

import (
	"context"
	"database/sql"
	"strings"
)

// Counts describe matching events, not the latest status of each message.
// Several retries followed by delivery contribute just one distinct queue.
type adminSendAuditSummary struct {
	TotalEvents    int64 `json:"totalEvents"`
	DistinctQueues int64 `json:"distinctQueues"`
	WithError      int64 `json:"withError"`
	EventCounts    struct {
		Accepted  int64 `json:"accepted"`
		Queued    int64 `json:"queued"`
		Retry     int64 `json:"retry"`
		Delivered int64 `json:"delivered"`
		Failed    int64 `json:"failed"`
		Canceled  int64 `json:"canceled"`
	} `json:"eventCounts"`
}

func (s *adminSendAuditSummary) load(ctx context.Context, tx *sql.Tx, where []string, args []any) error {
	// Empty IDs on older events are not a queue. Keep events after their queue
	// has expired, and count errors independently of the event or status.
	const query = `SELECT COUNT(*), COUNT(DISTINCT NULLIF(sae.queue_id,'')),
  COUNT(CASE WHEN sae.error<>'' THEN 1 END),
  COUNT(CASE WHEN sae.event='accepted' THEN 1 END),
  COUNT(CASE WHEN sae.event='queued' THEN 1 END),
  COUNT(CASE WHEN sae.event='retry' THEN 1 END),
  COUNT(CASE WHEN sae.event='delivered' THEN 1 END),
  COUNT(CASE WHEN sae.event='failed' THEN 1 END),
  COUNT(CASE WHEN sae.event='canceled' THEN 1 END)
  FROM send_audit_events sae WHERE `
	c := &s.EventCounts
	return tx.QueryRowContext(ctx, query+strings.Join(where, " AND "), args...).Scan(
		&s.TotalEvents, &s.DistinctQueues, &s.WithError, &c.Accepted, &c.Queued, &c.Retry, &c.Delivered, &c.Failed, &c.Canceled)
}
