// Package store holds every SQL statement of Odin. Every statement takes its values as parameters and names the
// tenant.
package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Store is Odin's tables for one tenant.
type Store struct {
	DB     *rq.DB
	Tenant string
	Clock  clock.Clock
}

type limits struct {
	Min      *float64 `json:"min,omitempty"`
	Max      *float64 `json:"max,omitempty"`
	Allowed  []string `json:"allowed,omitempty"`
	Format   string   `json:"format,omitempty"`
	MaxItems int      `json:"max_items,omitempty"`
}

// ReplaceDefinitions puts a product's declaration in the place of its last one, in one transaction. Values are not
// touched: the value of a setting that is no longer declared is kept and ignored.
func (s *Store) ReplaceDefinitions(ctx context.Context, d domain.Declaration) error {
	of := []any{d.Product, s.Tenant}
	stmts := []rq.Stmt{
		{SQL: "DELETE FROM odin_setting_def WHERE product = ? AND tenant_id = ?", Args: of},
		{SQL: "DELETE FROM odin_constraint WHERE product = ? AND tenant_id = ?", Args: of},
		{SQL: "DELETE FROM odin_product_need WHERE product = ? AND tenant_id = ?", Args: of},
	}
	now := s.Clock.Now().UnixMilli()
	for _, def := range d.Settings {
		lim, err := json.Marshal(limits{def.Min, def.Max, def.Allowed, def.Format, def.MaxItems})
		if err != nil {
			return err
		}
		public := 0
		if def.Public {
			public = 1
		}
		stmts = append(stmts, rq.Stmt{SQL: "INSERT INTO odin_setting_def " +
			"(tenant_id, name, product, type, default_value, limits, write_role, public, declared_at) " +
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)",
			Args: []any{s.Tenant, def.Name, d.Product, def.Type, string(def.Default), string(lim), def.WriteRole, public, now}})
	}
	for _, c := range d.Constraints {
		names, err := json.Marshal(c.Names)
		if err != nil {
			return err
		}
		stmts = append(stmts, rq.Stmt{SQL: "INSERT INTO odin_constraint (tenant_id, product, kind, names) VALUES (?, ?, ?, ?) " +
			"ON CONFLICT(product, kind, names) DO NOTHING", Args: []any{s.Tenant, d.Product, c.Kind, string(names)}})
	}
	for _, r := range d.Resources {
		stmts = append(stmts, rq.Stmt{SQL: "INSERT INTO odin_product_need (tenant_id, product, resource) VALUES (?, ?, ?) " +
			"ON CONFLICT(product, resource) DO NOTHING", Args: []any{s.Tenant, d.Product, r}})
	}
	_, err := s.DB.Exec(ctx, stmts...)
	return err
}

const defColumns = "SELECT name, product, type, default_value, limits, write_role, public FROM odin_setting_def WHERE tenant_id = ?"

func (s *Store) defs(ctx context.Context, q rq.Stmt) ([]domain.Def, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, q)
	if err != nil {
		return nil, err
	}
	var out []domain.Def
	for rows.Next() {
		var (
			d          domain.Def
			value, lim string
			public     int64
			l          limits
		)
		if err := rows.Scan(&d.Name, &d.Product, &d.Type, &value, &lim, &d.WriteRole, &public); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(lim), &l); err != nil {
			return nil, fmt.Errorf("store: the limits of %s cannot be read", d.Name)
		}
		d.Default, d.Public = json.RawMessage(value), public != 0
		d.Min, d.Max, d.Allowed, d.Format, d.MaxItems = l.Min, l.Max, l.Allowed, l.Format, l.MaxItems
		out = append(out, d)
	}
	return out, nil
}

// Definitions are a product's settings, by name.
func (s *Store) Definitions(ctx context.Context, product string) ([]domain.Def, error) {
	return s.defs(ctx, rq.Stmt{SQL: defColumns + " AND product = ? ORDER BY name", Args: []any{s.Tenant, product}})
}

// Definition is one declared setting, or the error setting_unknown.
func (s *Store) Definition(ctx context.Context, name string) (domain.Def, error) {
	d, err := s.defs(ctx, rq.Stmt{SQL: defColumns + " AND name = ?", Args: []any{s.Tenant, name}})
	if err != nil {
		return domain.Def{}, err
	}
	if len(d) == 0 {
		return domain.Def{}, errs.New("setting_unknown")
	}
	return d[0], nil
}

func (s *Store) words(ctx context.Context, q rq.Stmt) ([]string, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, q)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var w string
		if err := rows.Scan(&w); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}

// Products are those that have declared settings or a resource they need.
func (s *Store) Products(ctx context.Context) ([]string, error) {
	return s.words(ctx, rq.Stmt{SQL: "SELECT product FROM odin_setting_def WHERE tenant_id = ? " +
		"UNION SELECT product FROM odin_product_need WHERE tenant_id = ? ORDER BY product", Args: []any{s.Tenant, s.Tenant}})
}
