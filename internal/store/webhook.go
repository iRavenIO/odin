package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Webhook is a row of odin_webhook. CreatedBy is who made it, or last changed its address or switched it on.
// FailingSince is in milliseconds, 0 when it is not failing.
type Webhook struct {
	ID, URL, SecretSealed, CreatedBy string
	Types                            []string
	Enabled                          bool
	// MayReachInside says that the address was written by somebody who may let it lead to a private one.
	MayReachInside                   bool
	FailingSince, Version, CreatedAt int64
}

const webhookColumns = "SELECT id, url, secret_sealed, types, enabled, COALESCE(failing_since, 0), version, created_by, " +
	"created_at, may_reach_inside FROM odin_webhook WHERE tenant_id = ?"

func (s *Store) webhooks(ctx context.Context, q rq.Stmt) ([]Webhook, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, q)
	if err != nil {
		return nil, err
	}
	out := []Webhook{}
	for rows.Next() {
		var (
			w       Webhook
			types   string
			enabled int64
			inside  int64
		)
		if err := rows.Scan(&w.ID, &w.URL, &w.SecretSealed, &types, &enabled, &w.FailingSince, &w.Version, &w.CreatedBy,
			&w.CreatedAt, &inside); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(types), &w.Types); err != nil {
			return nil, errors.New("store: a webhook cannot be read")
		}
		w.Enabled, w.MayReachInside = enabled == 1, inside == 1
		out = append(out, w)
	}
	return out, nil
}

// Webhooks are all endpoints, oldest first.
func (s *Store) Webhooks(ctx context.Context) ([]Webhook, error) {
	return s.webhooks(ctx, rq.Stmt{SQL: webhookColumns + " ORDER BY id", Args: []any{s.Tenant}})
}

// Webhook is one endpoint, or not_found.
func (s *Store) Webhook(ctx context.Context, id string) (Webhook, error) {
	found, err := s.webhooks(ctx, rq.Stmt{SQL: webhookColumns + " AND id = ?", Args: []any{s.Tenant, id}})
	if err != nil {
		return Webhook{}, err
	}
	if len(found) == 0 {
		return Webhook{}, errs.New("not_found")
	}
	return found[0], nil
}

// AddWebhook writes a new endpoint if there are fewer than most. One statement counts and writes, so that two
// requests at once cannot both take the last place.
func (s *Store) AddWebhook(ctx context.Context, w Webhook, most int, events ...queue.Message) (Webhook, error) {
	types, err := json.Marshal(w.Types)
	if err != nil {
		return Webhook{}, err
	}
	now := s.Clock.Now().UnixMilli()
	stmts, err := s.with(rq.Stmt{SQL: "INSERT INTO odin_webhook (tenant_id, id, url, secret_sealed, types, " +
		"enabled, version, created_by, created_at, updated_at, may_reach_inside) SELECT ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, ? " +
		"WHERE (SELECT COUNT(*) FROM odin_webhook WHERE tenant_id = ?) < ? ON CONFLICT(id) DO NOTHING",
		Args: []any{s.Tenant, w.ID, w.URL, w.SecretSealed, string(types), w.CreatedBy, now, now, w.MayReachInside, s.Tenant, most}}, events)
	if err != nil {
		return Webhook{}, err
	}
	if _, err := s.DB.Exec(ctx, stmts...); err != nil {
		return Webhook{}, err
	}
	// The row is read back: an earlier try of this write may have made it.
	made, err := s.Webhook(ctx, w.ID)
	if errs.Is(err, "not_found") {
		return Webhook{}, errs.New("webhook_limit", map[string]any{"max": most})
	}
	return made, err
}

// PutWebhook writes address, its permission, types, switch, failure and maker over the version the caller read.
func (s *Store) PutWebhook(ctx context.Context, w Webhook, ifVersion int64, events ...queue.Message) (Webhook, error) {
	types, err := json.Marshal(w.Types)
	if err != nil {
		return Webhook{}, err
	}
	var failing any
	if w.FailingSince != 0 {
		failing = w.FailingSince
	}
	enabled := 0
	if w.Enabled {
		enabled = 1
	}
	stmts, err := s.with(rq.Stmt{SQL: "UPDATE odin_webhook SET url = ?, types = ?, enabled = ?, failing_since = ?, " +
		"created_by = ?, may_reach_inside = ?, version = version + 1, updated_at = ? WHERE id = ? AND tenant_id = ? AND version = ?",
		Args: []any{w.URL, string(types), enabled, failing, w.CreatedBy, w.MayReachInside, s.Clock.Now().UnixMilli(), w.ID,
			s.Tenant, ifVersion}}, events)
	if err != nil {
		return Webhook{}, err
	}
	res, err := s.DB.Exec(ctx, stmts...)
	if err != nil {
		return Webhook{}, err
	}
	now, err := s.Webhook(ctx, w.ID)
	if err != nil {
		return Webhook{}, err
	}
	if res[0].RowsAffected == 0 && (now.Version != ifVersion+1 || now.URL != w.URL || now.CreatedBy != w.CreatedBy ||
		now.Enabled != w.Enabled || now.MayReachInside != w.MayReachInside || !slices.Equal(now.Types, w.Types)) {
		return Webhook{}, errs.New("version_conflict", map[string]any{"version": now.Version})
	}
	return now, nil
}

func (s *Store) changed(ctx context.Context, sql string, args ...any) (bool, error) {
	return s.changedWith(ctx, nil, sql, args...)
}

func (s *Store) changedWith(ctx context.Context, events []queue.Message, sql string, args ...any) (bool, error) {
	stmts, err := s.with(rq.Stmt{SQL: sql, Args: args}, events)
	if err != nil {
		return false, err
	}
	res, err := s.DB.Exec(ctx, stmts...)
	if err != nil {
		return false, err
	}
	return res[0].RowsAffected > 0, nil
}

// SetWebhookSecret replaces the secret.
func (s *Store) SetWebhookSecret(ctx context.Context, id, sealed string, events ...queue.Message) (bool, error) {
	return s.changedWith(ctx, events, "UPDATE odin_webhook SET secret_sealed = ?, updated_at = ? WHERE id = ? AND tenant_id = ?",
		sealed, s.Clock.Now().UnixMilli(), id, s.Tenant)
}

// DeleteWebhook removes an endpoint.
func (s *Store) DeleteWebhook(ctx context.Context, id string, events ...queue.Message) (bool, error) {
	return s.changedWith(ctx, events, "DELETE FROM odin_webhook WHERE id = ? AND tenant_id = ?", id, s.Tenant)
}

// WebhookFailed notes when an endpoint began to fail.
func (s *Store) WebhookFailed(ctx context.Context, id string) error {
	_, err := s.changed(ctx, "UPDATE odin_webhook SET failing_since = ? WHERE id = ? AND tenant_id = ? AND failing_since IS NULL",
		s.Clock.Now().UnixMilli(), id, s.Tenant)
	return err
}

// WebhookSucceeded clears the failure.
func (s *Store) WebhookSucceeded(ctx context.Context, id string) error {
	_, err := s.changed(ctx, "UPDATE odin_webhook SET failing_since = NULL WHERE id = ? AND tenant_id = ?", id, s.Tenant)
	return err
}

// SwitchWebhook switches an endpoint off or on, and tells whether this call did it. Only then are the events kept.
func (s *Store) SwitchWebhook(ctx context.Context, id string, on bool, events ...queue.Message) (bool, error) {
	to, from := 0, 1
	if on {
		to, from = 1, 0
	}
	return s.changedWith(ctx, events, "UPDATE odin_webhook SET enabled = ?, version = version + 1, updated_at = ? "+
		"WHERE id = ? AND tenant_id = ? AND enabled = ?", to, s.Clock.Now().UnixMilli(), id, s.Tenant, from)
}
