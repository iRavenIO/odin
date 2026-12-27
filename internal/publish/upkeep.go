package publish

import (
	"context"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
)

const (
	rewriteEvery = 60 * time.Second
	lockLife     = 60 * time.Second
	renewEvery   = 5 * time.Second
)

// hold takes or renews the lock of the copy that publishes.
func (p *Publisher) hold(ctx context.Context, key, me string) bool {
	if took, err := p.Cache.SetNX(ctx, key, me, lockLife); err != nil || took {
		return err == nil
	}
	holder, ok, err := p.Cache.Get(ctx, key)
	return err == nil && ok && holder == me && p.Cache.Expire(ctx, key, lockLife) == nil
}

// letGo gives the lock up, so that the next copy publishes at once. After an upgrade the entries are those of the
// old copy until then, with its locked settings.
func (p *Publisher) letGo(ctx context.Context, key, me string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if holder, ok, err := p.Cache.Get(ctx, key); err == nil && ok && holder == me {
		_ = p.Cache.Del(ctx, key) // it ends by itself within a minute
	}
}

// Run rewrites every entry each minute until ctx ends, so that an emptied cache heals. Only the copy that holds
// the lock does it.
func (p *Publisher) Run(ctx context.Context) {
	key, me := cache.Key("odin", "lock", "publish"), ids.New("lck")
	tick := time.NewTicker(renewEvery)
	defer tick.Stop()
	defer p.letGo(ctx, key, me)
	for since := rewriteEvery; ; since += renewEvery {
		if p.hold(ctx, key, me) && since >= rewriteEvery {
			since = 0
			if err := p.All(ctx); err != nil && ctx.Err() == nil {
				logx.Event(ctx, "settings.publish_failed", logx.ErrorKind("publish"))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
