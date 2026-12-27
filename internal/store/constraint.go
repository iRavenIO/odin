package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Constraints are the rules a product declared across its settings.
func (s *Store) Constraints(ctx context.Context, product string) ([]domain.Constraint, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, rq.Stmt{SQL: "SELECT kind, names FROM odin_constraint WHERE product = ? AND tenant_id = ?",
		Args: []any{product, s.Tenant}})
	if err != nil {
		return nil, err
	}
	var out []domain.Constraint
	for rows.Next() {
		var (
			c     domain.Constraint
			names string
		)
		if err := rows.Scan(&c.Kind, &names); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(names), &c.Names); err != nil {
			return nil, errors.New("store: a constraint cannot be read")
		}
		out = append(out, c)
	}
	return out, nil
}

// Needs are the resources a product declared it needs.
func (s *Store) Needs(ctx context.Context, product string) ([]string, error) {
	return s.words(ctx, rq.Stmt{SQL: "SELECT resource FROM odin_product_need WHERE product = ? AND tenant_id = ? ORDER BY resource",
		Args: []any{product, s.Tenant}})
}
