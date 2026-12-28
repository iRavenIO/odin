package queue

import (
	"context"
	"time"
)

// The tests use streams and a lock bucket of their own, never the installation's.

var Covers = covers

func (s Stream) Fits(c *Conn, ctx context.Context) (bool, error) {
	found, err := c.js.Stream(ctx, s.Name)
	if err != nil {
		return false, err
	}
	return s.fits(found.CachedInfo().Config), nil
}

func (c *Conn) Ensure(ctx context.Context, streams ...Stream) error { return c.ensure(ctx, streams) }

func (c *Conn) MakeAnew(ctx context.Context, s Stream) error { return c.makeAnew(ctx, s) }

func (c *Conn) UseLocks(bucket string) { c.locks = bucket }

func (d *Delivery) Postponed() time.Duration { return d.later }
