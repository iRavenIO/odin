package events

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/logx"
)

const (
	ttlCheck = time.Minute
	ttlLock  = time.Minute
)

// KeepTTL keeps the time the store keeps a row equal to odin.events.keep_days, until ctx ends. It looks when the
// setting changes, and every minute, because a new store starts with the 400 days of the file.
func (s *Service) KeepTTL(ctx context.Context, ready func() bool) {
	tick := time.NewTicker(ttlCheck)
	defer tick.Stop()
	for {
		if ready() {
			if _, err := s.ApplyTTL(ctx); err != nil && ctx.Err() == nil {
				logx.Event(ctx, "events.ttl_not_set", logx.ErrorKind("store"))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.keep:
		case <-tick.C:
		}
	}
}

// ApplyTTL changes the table's TTL if it differs from the setting, one copy at a time. A change makes the store
// rewrite its parts, so it is not sent when nothing differs. It tells whether it sent one.
func (s *Service) ApplyTTL(ctx context.Context) (bool, error) {
	conn, err := s.store(ctx)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	key := cache.Key("odin", "lock", "event-ttl")
	ok, err := s.Cache.SetNX(ctx, key, "1", ttlLock)
	if err != nil || !ok {
		return false, err
	}
	defer func() { _ = s.Cache.Del(context.WithoutCancel(ctx), key) }()
	days := s.days()
	database, name, _ := strings.Cut(s.Table, ".")
	var a args
	rows, err := conn.Query(ctx, "SELECT create_table_query FROM system.tables WHERE database = "+a.text(database)+
		" AND name = "+a.text(name), a...)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	var made string
	if rows.Next() {
		if err := rows.Scan(&made); err != nil {
			return false, err
		}
	}
	if err := rows.Err(); err != nil || made == "" || strings.Contains(made, fmt.Sprintf("toIntervalDay(%d)", days)) {
		return false, err
	}
	// A TTL takes no parameter. The table is the program's own name and days is a number.
	err = conn.Exec(ctx, fmt.Sprintf("ALTER TABLE %s MODIFY TTL toDateTime(at) + toIntervalDay(%d)", s.Table, days))
	return err == nil, err
}
