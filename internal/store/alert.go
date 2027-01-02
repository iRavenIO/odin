package store

import (
	"context"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Alert is a row of odin_alert. Times are in milliseconds; LastSentAt is 0 while no mail of this time it is open
// was asked for.
type Alert struct {
	ID, Key, Product, Severity, State, Data, AcknowledgedBy string
	FirstAt, LastAt, LastSentAt, Count                      int64
}

const alertColumns = "SELECT id, key, product, severity, state, data, COALESCE(acknowledged_by, ''), first_at, " +
	"last_at, COALESCE(last_sent_at, 0), count FROM odin_alert WHERE tenant_id = ?"

func (s *Store) alerts(ctx context.Context, q rq.Stmt) ([]Alert, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, q)
	if err != nil {
		return nil, err
	}
	out := []Alert{}
	for rows.Next() {
		var a Alert
		if err := rows.Scan(&a.ID, &a.Key, &a.Product, &a.Severity, &a.State, &a.Data, &a.AcknowledgedBy, &a.FirstAt,
			&a.LastAt, &a.LastSentAt, &a.Count); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// RaiseAlert applies a raise made at a.LastAt, and gives the row as it then stands. One statement does it, and
// only a raise that is newer than what the row holds changes anything: the same message again, or one that a
// clear or a newer raise has passed, counts nothing.
func (s *Store) RaiseAlert(ctx context.Context, a Alert) (Alert, error) {
	now := s.Clock.Now().UnixMilli()
	const closed = "CASE WHEN odin_alert.state = 'closed' THEN "
	if _, err := s.DB.Exec(ctx, rq.Stmt{SQL: "INSERT INTO odin_alert (tenant_id, id, key, product, severity, state, " +
		"first_at, last_at, count, data, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 'open', ?, ?, 1, ?, ?, ?) " +
		"ON CONFLICT(key) DO UPDATE SET " +
		"count = " + closed + "1 ELSE odin_alert.count + 1 END, " +
		"first_at = " + closed + "excluded.first_at ELSE odin_alert.first_at END, " +
		"last_sent_at = " + closed + "NULL ELSE odin_alert.last_sent_at END, " +
		"acknowledged_by = " + closed + "NULL ELSE odin_alert.acknowledged_by END, " +
		"state = " + closed + "'open' ELSE odin_alert.state END, " +
		"severity = excluded.severity, data = excluded.data, last_at = excluded.last_at, updated_at = excluded.updated_at " +
		"WHERE odin_alert.tenant_id = excluded.tenant_id AND excluded.last_at > " +
		closed + "COALESCE(odin_alert.closed_at, 0) ELSE odin_alert.last_at END",
		Args: []any{s.Tenant, a.ID, a.Key, a.Product, a.Severity, a.LastAt, a.LastAt, a.Data, now, now}}); err != nil {
		return Alert{}, err
	}
	return s.alertOf(ctx, " AND key = ?", a.Key)
}

// ClearAlert closes a key as of at, unless a newer raise holds it open. A clear that arrives before its raise
// leaves a closed row that counts nothing, so that the late raise is known to be late.
func (s *Store) ClearAlert(ctx context.Context, id, key, product string, at int64) error {
	now := s.Clock.Now().UnixMilli()
	_, err := s.DB.Exec(ctx, rq.Stmt{SQL: "INSERT INTO odin_alert (tenant_id, id, key, product, severity, state, " +
		"first_at, last_at, count, closed_at, created_at, updated_at) VALUES (?, ?, ?, ?, 'info', 'closed', ?, ?, 0, ?, ?, ?) " +
		"ON CONFLICT(key) DO UPDATE SET state = 'closed', closed_at = excluded.closed_at, updated_at = excluded.updated_at " +
		"WHERE odin_alert.tenant_id = excluded.tenant_id AND excluded.closed_at >= odin_alert.last_at " +
		"AND excluded.closed_at > COALESCE(odin_alert.closed_at, 0)",
		Args: []any{s.Tenant, id, key, product, at, at, at, now, now}})
	return err
}

// OpenAlert gives the alert of a key that is not closed, or nil.
func (s *Store) OpenAlert(ctx context.Context, key string) (*Alert, error) {
	found, err := s.alerts(ctx, rq.Stmt{SQL: alertColumns + " AND key = ? AND state <> 'closed'", Args: []any{s.Tenant, key}})
	if err != nil || len(found) == 0 {
		return nil, err
	}
	return &found[0], nil
}

func (s *Store) alertOf(ctx context.Context, where string, arg any) (Alert, error) {
	found, err := s.alerts(ctx, rq.Stmt{SQL: alertColumns + where, Args: []any{s.Tenant, arg}})
	if err != nil {
		return Alert{}, err
	}
	if len(found) == 0 {
		return Alert{}, errs.New("not_found")
	}
	return found[0], nil
}

// AlertMailed notes that the mails of an alert were asked for, if it is still the same time it is open.
func (s *Store) AlertMailed(ctx context.Context, a Alert, at int64) error {
	_, err := s.changed(ctx, "UPDATE odin_alert SET last_sent_at = ? WHERE id = ? AND tenant_id = ? AND first_at = ?",
		at, a.ID, s.Tenant, a.FirstAt)
	return err
}

// AcknowledgeAlert acknowledges an open alert. Of one that is acknowledged or closed nothing changes.
func (s *Store) AcknowledgeAlert(ctx context.Context, id, by string) (Alert, error) {
	if _, err := s.changed(ctx, "UPDATE odin_alert SET state = 'acknowledged', acknowledged_by = ?, updated_at = ? "+
		"WHERE id = ? AND tenant_id = ? AND state = 'open'", by, s.Clock.Now().UnixMilli(), id, s.Tenant); err != nil {
		return Alert{}, err
	}
	return s.alertOf(ctx, " AND count > 0 AND id = ?", id)
}

// AlertPosition is the sort key of an alert in the list.
type AlertPosition struct {
	Group   int    `json:"g"`
	FirstAt int64  `json:"f"`
	ID      string `json:"i"`
}

// Alerts lists those of a state, or of every state: the open ones first, then the newest.
func (s *Store) Alerts(ctx context.Context, state string, after *AlertPosition, limit int) ([]Alert, error) {
	const group = "(CASE WHEN state = 'open' THEN 0 ELSE 1 END)"
	q := rq.Stmt{SQL: alertColumns + " AND count > 0", Args: []any{s.Tenant}}
	if state != "" {
		q.SQL += " AND state = ?"
		q.Args = append(q.Args, state)
	}
	if after != nil {
		q.SQL += " AND (" + group + " > ? OR (" + group + " = ? AND (first_at < ? OR (first_at = ? AND id < ?))))"
		q.Args = append(q.Args, after.Group, after.Group, after.FirstAt, after.FirstAt, after.ID)
	}
	q.SQL += " ORDER BY " + group + ", first_at DESC, id DESC LIMIT ?"
	q.Args = append(q.Args, limit)
	return s.alerts(ctx, q)
}

// SetRecipient keeps a member's role as of at; an empty role is nobody's. An older word than the one that is
// kept changes nothing, so that messages may come in any order.
func (s *Store) SetRecipient(ctx context.Context, user, role string, at int64) error {
	_, err := s.changed(ctx, "INSERT INTO odin_alert_recipient (tenant_id, user_id, role, updated_at) VALUES (?, ?, ?, ?) "+
		"ON CONFLICT(user_id) DO UPDATE SET role = excluded.role, updated_at = excluded.updated_at "+
		"WHERE odin_alert_recipient.tenant_id = excluded.tenant_id AND excluded.updated_at > odin_alert_recipient.updated_at",
		s.Tenant, user, role, at)
	return err
}

// Recipients are the members that hold one of the roles.
func (s *Store) Recipients(ctx context.Context, roles []string) ([]string, error) {
	out := []string{}
	for _, role := range roles {
		if role == "" {
			continue
		}
		found, err := s.words(ctx, rq.Stmt{SQL: "SELECT user_id FROM odin_alert_recipient WHERE role = ? AND tenant_id = ? " +
			"ORDER BY user_id", Args: []any{role, s.Tenant}})
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}
