// Package events is the service events of Odin: the record of every event and the route that reads it.
package events

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ch"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/migrate"
	"github.com/iRavenIO/odin/pkg/settings"
)

const (
	traceStore = "odin.resource.trace_store."
	keepDays   = "odin.events.keep_days"
	// table is where the record is kept, unless a test names another.
	// table is the record in Odin's database.
	table = "event"
)

// Settings is what the service reads of Odin's settings.
type Settings interface {
	migrate.TraceSettings
	Int(name string) int64
}

// Service writes the record of events and reads it. It is made with New before the settings are started.
type Service struct {
	Tenant   string
	Settings Settings
	Cache    cache.Client
	Clock    clock.Clock
	// Limits bound every reading statement.
	Limits Limits
	// Table is a name of the program's own, never a caller's: the installation's database for Odin and the record in it.
	Table string

	recorder Recorder
	keep     chan struct{}

	mu   sync.Mutex
	conn *ch.Conn
	cfg  ch.Config
}

// New makes the service over Odin's database in the trace store, and follows the settings it acts on.
func New(tenant, database string, s Settings, c cache.Client) *Service {
	sv := &Service{Tenant: tenant, Settings: s, Cache: c, Clock: clock.System{}, Limits: ReadLimits, Table: database + "." + table,
		keep: make(chan struct{}, 1)}
	sv.recorder.Store = sv
	s.OnChange(keepDays, func() {
		select {
		case sv.keep <- struct{}{}:
		default:
		}
	})
	return sv
}

// days is how long a row is kept.
func (s *Service) days() int64 {
	if n := s.Settings.Int(keepDays); n > 0 {
		return n
	}
	return 400
}

// store gives the connection to the trace store that is set now.
func (s *Service) store(ctx context.Context) (*ch.Conn, error) {
	if !s.Settings.Ready() || s.Settings.Text(traceStore+"endpoint") == "" {
		return nil, migrate.ErrNoTraceStore
	}
	password, err := s.password(ctx)
	if err != nil {
		return nil, err
	}
	cfg := ch.Config{Address: s.Settings.Text(traceStore + "endpoint"), User: s.Settings.Text(traceStore + "user"),
		Password: password, TLS: s.Settings.Bool(traceStore + "secure")}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil || s.cfg.Address != cfg.Address || s.cfg.User != cfg.User || s.cfg.Password != cfg.Password ||
		s.cfg.TLS != cfg.TLS {
		conn, err := ch.Open(cfg)
		if err != nil {
			return nil, err
		}
		if s.conn != nil {
			_ = s.conn.Close()
		}
		s.conn, s.cfg = conn, cfg
	}
	return s.conn, nil
}

// password opens the store's password. A store may have none; one that cannot be read is not the same.
func (s *Service) password(ctx context.Context) (string, error) {
	p, err := s.Settings.Secret(ctx, traceStore+"password")
	if err != nil && !errors.Is(err, settings.ErrNotSet) {
		return "", err
	}
	defer clear(p)
	return string(p), nil
}

// Insert sends rows to the trace store that is set now.
func (s *Service) Insert(ctx context.Context, rows [][]any) error {
	conn, err := s.store(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return conn.InsertInto(ctx, s.Table, columns, rows)
}

// Close ends the connection to the trace store.
func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn != nil {
		_ = s.conn.Close()
		s.conn = nil
	}
}
