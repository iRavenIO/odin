package store

import (
	"bytes"
	"context"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/rq"
)

// Document is one version of a document. Without Content it was emptied. Version 0 was never written.
type Document struct {
	Name, MediaType, UpdatedBy string
	Version, Size, UpdatedAt   int64
	Content                    []byte
	Empty                      bool
}

const documentColumns = "SELECT name, version, media_type, size, updated_by, updated_at, content IS NULL FROM odin_document WHERE tenant_id = ? "

func (s *Store) documents(ctx context.Context, q rq.Stmt) ([]Document, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, q)
	if err != nil {
		return nil, err
	}
	var out []Document
	for rows.Next() {
		var d Document
		var empty int64
		if err := rows.Scan(&d.Name, &d.Version, &d.MediaType, &d.Size, &d.UpdatedBy, &d.UpdatedAt, &empty); err != nil {
			return nil, err
		}
		d.Empty = empty != 0
		out = append(out, d)
	}
	return out, nil
}

// DocumentVersions are the versions of a document that are kept, the newest first, without their content.
func (s *Store) DocumentVersions(ctx context.Context, name string) ([]Document, error) {
	return s.documents(ctx, rq.Stmt{SQL: documentColumns + "AND name = ? ORDER BY version DESC", Args: []any{s.Tenant, name}})
}

// Document is the newest version of a document, without its content. One that was never written is version 0 and empty.
func (s *Store) Document(ctx context.Context, name string) (Document, error) {
	all, err := s.documents(ctx, rq.Stmt{SQL: documentColumns + "AND name = ? ORDER BY version DESC LIMIT 1",
		Args: []any{s.Tenant, name}})
	if err != nil {
		return Document{}, err
	}
	if len(all) == 0 {
		return Document{Name: name, Empty: true}, nil
	}
	return all[0], nil
}

// DocumentContent is the content of one version, and whether that version is kept.
func (s *Store) DocumentContent(ctx context.Context, name string, version int64) ([]byte, bool, error) {
	rows, err := s.DB.Query(ctx, rq.Weak, rq.Stmt{SQL: "SELECT content FROM odin_document WHERE tenant_id = ? AND name = ? AND version = ?",
		Args: []any{s.Tenant, name, version}})
	if err != nil || !rows.Next() {
		return nil, false, err
	}
	var content []byte
	return content, true, rows.Scan(&content)
}

// NextVersion is the version that PutDocument writes.
func NextVersion(ifVersion, above int64) int64 { return max(ifVersion, above) + 1 }

// PutDocument writes the version after ifVersion, or after above when that is larger. The content nil empties the
// document. It answers false when this same write was made before: it is safe to send twice.
func (s *Store) PutDocument(ctx context.Context, d Document, by string, ifVersion, above int64, events ...queue.Message) (Document, bool, error) {
	next := NextVersion(ifVersion, above)
	var content any
	if !d.Empty {
		content = d.Content
	}
	stmts, err := s.with(
		rq.Stmt{SQL: "INSERT INTO odin_document (tenant_id, name, version, media_type, size, content, updated_by, updated_at) " +
			"SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE (SELECT COALESCE(MAX(version), 0) FROM odin_document WHERE name = ?) = ?",
			Args: []any{s.Tenant, d.Name, next, d.MediaType, int64(len(d.Content)), content, by, s.Clock.Now().UnixMilli(), d.Name, ifVersion}}, events)
	if err != nil {
		return Document{}, false, err
	}
	res, err := s.DB.Exec(ctx, append(stmts,
		rq.Stmt{SQL: "DELETE FROM odin_document WHERE name = ? AND version NOT IN " +
			"(SELECT version FROM odin_document WHERE name = ? ORDER BY version DESC LIMIT ?)",
			Args: []any{d.Name, d.Name, int64(domain.DocumentVersions)}})...)
	if err != nil {
		return Document{}, false, err
	}
	now, err := s.Document(ctx, d.Name)
	if err != nil {
		return Document{}, false, err
	}
	if res[0].RowsAffected != 0 {
		return now, true, nil
	}
	if now.Version == next && now.UpdatedBy == by && now.Empty == d.Empty && now.MediaType == d.MediaType {
		held, _, err := s.DocumentContent(ctx, d.Name, next)
		if err != nil {
			return Document{}, false, err
		}
		if bytes.Equal(held, d.Content) {
			return now, false, nil
		}
	}
	return Document{}, false, errs.New("version_conflict", map[string]any{"version": now.Version})
}
