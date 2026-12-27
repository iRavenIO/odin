package version

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/logx"
)

// The states of the entry odin:finish:<product>.
const (
	FinishRunning = "running"
	FinishDone    = "done"
	FinishFailed  = "failed"
)

// FinishEntry is what a product says about its finishing work of one release.
type FinishEntry struct {
	Release string `json:"release"`
	State   string `json:"state"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	// Asking is the request this answers: see install.State.
	Asking int64 `json:"asking,omitempty"`
}

// FinishKey is the key of a product's entry.
func FinishKey(product string) string { return cache.Key("odin", "finish", product) }

// Finisher is the work of a product that must be complete before an upgrade is finished. It is safe to run again,
// also after it was stopped half way, and it ends when its context does.
type Finisher func(ctx context.Context, report func(done, total int)) error

var finishWork struct {
	sync.Mutex
	f Finisher
}

// OnFinish registers the finishing work of this product. A product registers it in every one of its services and
// before Report: the copy that does the work is any one of them. A product that registers nothing has no work.
func OnFinish(f Finisher) {
	finishWork.Lock()
	defer finishWork.Unlock()
	finishWork.f = f
}

// finisher watches for the request to finish and does the work, one copy of a product at a time.
type finisher struct {
	cache             cache.Client
	install           *install.Reader
	product, copyID   string
	look, every, life time.Duration
	// settle is how long a request is seen before the work begins: by then every copy writes the new form, so that
	// nothing in the old one is written behind the work.
	settle time.Duration
	// asking is the request that is being answered.
	asking           int64
	retry, retryMost time.Duration
}

func newFinisher(c cache.Client, product, copyID string) *finisher {
	return &finisher{cache: c, install: install.NewReader(c, clock.System{}), product: product, copyID: copyID,
		look: 5 * time.Second, settle: 10 * time.Second, every: 5 * time.Second, life: 30 * time.Second, retry: 5 * time.Second, retryMost: 5 * time.Minute}
}

func (f *finisher) run(ctx context.Context) {
	wait := f.retry
	var seen time.Time
	for pause := f.look; ; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(pause):
		}
		pause = f.look
		s, err := f.install.State(ctx)
		if err != nil || s.Finishing != Release {
			wait, seen = f.retry, time.Time{}
			continue
		}
		if s.Asking != f.asking || seen.IsZero() {
			f.asking, seen = s.Asking, time.Now()
		}
		if time.Since(seen) < f.settle {
			continue
		}
		if err := f.once(ctx); err != nil && ctx.Err() == nil {
			logx.Event(ctx, "version.finish_failed", logx.ErrorKind("finish"))
			pause, wait = wait, min(2*wait, f.retryMost)
		}
	}
}

// once does the work if it is not done and no other copy does it.
func (f *finisher) once(ctx context.Context) error {
	if done, err := f.done(ctx); err != nil || done {
		return err
	}
	lock := cache.Key("odin", "lock", "finish", f.product)
	got, err := f.cache.SetNX(ctx, lock, f.copyID, f.life)
	if err != nil || !got {
		return err
	}
	defer func() {
		ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if f.holds(ctx, lock) {
			_ = f.cache.Del(ctx, lock)
		}
	}()
	// Another copy may have ended the work between the look and the lock.
	if done, err := f.done(ctx); err != nil || done {
		return err
	}
	finishWork.Lock()
	work := finishWork.f
	finishWork.Unlock()

	var mu sync.Mutex
	entry := FinishEntry{Release: Release, State: FinishRunning, Asking: f.asking}
	write := func(ctx context.Context, state string) error {
		mu.Lock()
		defer mu.Unlock()
		entry.State = state
		b, err := json.Marshal(entry)
		if err != nil {
			return err
		}
		return f.cache.Set(ctx, FinishKey(f.product), string(b), 0)
	}
	if work == nil {
		return write(ctx, FinishDone)
	}
	if err := write(ctx, FinishRunning); err != nil {
		return err
	}
	working, stop := context.WithCancel(ctx)
	var beat sync.WaitGroup
	beat.Go(func() {
		t := time.NewTicker(f.every)
		defer t.Stop()
		for {
			select {
			case <-working.Done():
				return
			case <-t.C:
			}
			// A copy that no longer holds the lock stops, so that two never work at once for longer than its life.
			if !f.holds(working, lock) || f.cache.Expire(working, lock, f.life) != nil {
				stop()
				return
			}
			_ = write(working, FinishRunning)
		}
	})
	err = work(working, func(done, total int) {
		mu.Lock()
		defer mu.Unlock()
		entry.Done, entry.Total = done, total
	})
	lost := working.Err() != nil
	stop()
	beat.Wait()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case lost:
		return errors.New("version: the lock of the finishing work was lost")
	case err != nil:
		return errors.Join(err, write(ctx, FinishFailed))
	}
	return write(ctx, FinishDone)
}

// holds tells whether the lock is still this copy's. Between the look and what follows another copy could take it,
// only if the lock's life ended in that moment; the work is safe to run again, so that costs time and nothing else.
func (f *finisher) holds(ctx context.Context, lock string) bool {
	v, found, err := f.cache.Get(ctx, lock)
	return err == nil && found && v == f.copyID
}

func (f *finisher) done(ctx context.Context) (bool, error) {
	raw, found, err := f.cache.Get(ctx, FinishKey(f.product))
	if err != nil || !found {
		return false, err
	}
	var e FinishEntry
	return json.Unmarshal([]byte(raw), &e) == nil && e.Release == Release && e.Asking == f.asking && e.State == FinishDone, nil
}
