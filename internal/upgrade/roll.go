package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/product"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/version"
)

// Services are the services of each product that has any. A product that declared settings is waited for with all.
var Services = services()

func services() map[string][]string {
	out := map[string][]string{}
	for _, p := range product.All() {
		if len(p.Services) > 0 {
			out[p.Name] = p.Services
		}
	}
	return out
}

// Service is how many copies of a service run, and how many of them run the new release.
type Service struct {
	Product string `json:"product"`
	Service string `json:"service"`
	Copies  int    `json:"copies"`
	OnNew   int    `json:"on_new"`
}

// Finishing is how far a product's finishing work is.
type Finishing struct {
	Product string `json:"product"`
	State   string `json:"state"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
}

// Running counts the copies that write themselves into the hash of version.ServicesKey: those of the named products'
// services, and any other that does. It walks no keys, so a request may ask for it.
func Running(ctx context.Context, c cache.Client, products []string, release string) ([]Service, error) {
	found, err := written(ctx, c)
	if err != nil {
		return nil, err
	}
	return count(found, products, release), nil
}

// running is what one copy says it runs.
type running struct {
	release string
	ready   bool
}

// forgotten is how long after its last word an entry is taken out of the hash.
const forgotten = 24 * time.Hour

// written reads the hash. Its keys are <product>:<service>:<copy>.
func written(ctx context.Context, c cache.Client) (map[string]running, error) {
	hash, ok := c.(cache.Registry)
	if !ok {
		return nil, errors.New("upgrade: this cache has no hashes")
	}
	now, err := hash.Time(ctx)
	if err != nil {
		return nil, err
	}
	all, err := hash.HGetAll(ctx, version.ServicesKey())
	if err != nil {
		return nil, err
	}
	out, gone := map[string]running{}, []string{}
	for field, raw := range all {
		var e version.Entry
		// An entry that cannot be read is a copy that is not on any release.
		_ = json.Unmarshal([]byte(raw), &e)
		switch age := now.Sub(time.UnixMilli(e.At)); {
		case e.At != 0 && age > forgotten:
			gone = append(gone, field)
		case e.At == 0 || age < version.EntryLife:
			out[field] = running{e.Release, e.Ready}
		}
	}
	if len(gone) > 0 {
		// What is not taken out now is taken out at another look.
		_ = hash.HDel(ctx, version.ServicesKey(), gone...)
	}
	return out, nil
}

// writesOldOnly are the minor releases whose copies write only an entry of their own, which only a walk over the keys
// finds.
var writesOldOnly = map[string]bool{"0.3": true, "0.4": true}

// oldCopies adds the copies that wrote an entry of their own and are not in the hash. It is cache.ErrNoScan where the
// keys may not be listed.
func oldCopies(ctx context.Context, c cache.Client, into map[string]running) error {
	lister, ok := c.(cache.Lister)
	if !ok {
		return cache.ErrNoScan
	}
	keys, err := lister.Keys(ctx, cache.Key("odin", "service", ""))
	if err != nil {
		return err
	}
	for _, k := range keys {
		parts := strings.Split(k, ":")
		if len(parts) != 5 {
			continue
		}
		field := strings.Join(parts[2:], ":")
		if _, there := into[field]; there {
			continue
		}
		v, ok, err := c.Get(ctx, k)
		if err != nil {
			return err
		}
		if ok {
			into[field] = running{v, true}
		}
	}
	return nil
}

// copies is every copy that can be seen while the installed release is that one.
func (j *Job) copies(ctx context.Context, installed string) (map[string]running, error) {
	found, err := written(ctx, j.Cache)
	if err != nil {
		return nil, failed("cache", err)
	}
	if !writesOldOnly[minor(installed)] {
		return found, nil
	}
	switch err := oldCopies(ctx, j.Cache, found); {
	case errors.Is(err, cache.ErrNoScan) && !j.OldCopiesChecked:
		return nil, &Refused{"old_copies", fmt.Sprintf("copies of release %s write only the entries odin:service:..., and this "+
			"user of the cache may not list keys, so the job cannot see whether such a copy still runs: look yourself that "+
			"every one is stopped or replaced, then run this step again with --old-copies-checked", minor(installed))}
	case err != nil && !errors.Is(err, cache.ErrNoScan):
		return nil, failed("cache", err)
	}
	return found, nil
}

func count(copies map[string]running, products []string, release string) []Service {
	found := map[[2]string]*Service{}
	at := func(product, service string) *Service {
		s := found[[2]string{product, service}]
		if s == nil {
			s = &Service{Product: product, Service: service}
			found[[2]string{product, service}] = s
		}
		return s
	}
	for _, p := range products {
		for _, s := range Services[p] {
			at(p, s)
		}
	}
	for field, r := range copies {
		parts := strings.Split(field, ":")
		if len(parts) != 3 {
			continue
		}
		s := at(parts[0], parts[1])
		s.Copies++
		if r.release == release && r.ready {
			s.OnNew++
		}
	}
	out := []Service{}
	for _, s := range found {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b Service) int {
		return strings.Compare(a.Product+" "+a.Service, b.Product+" "+b.Service)
	})
	return out
}

// Finished reads what the products say about their finishing work of a release. One that said nothing is waiting.
func Finished(ctx context.Context, c cache.Client, products []string, release string, asking int64) ([]Finishing, error) {
	out := []Finishing{}
	for _, p := range products {
		f := Finishing{Product: p, State: "waiting"}
		raw, ok, err := c.Get(ctx, version.FinishKey(p))
		if err != nil {
			return nil, err
		}
		var e version.FinishEntry
		if ok && json.Unmarshal([]byte(raw), &e) == nil && e.Release == release && e.Asking == asking {
			f.State, f.Done, f.Total = e.State, e.Done, e.Total
		}
		out = append(out, f)
	}
	return out, nil
}

// stallAfter is how long finishing work may stand still before the owner is told.
const stallAfter = 5 * time.Minute

// Waited are the products that an upgrade waits for: they declared settings, are on and have services.
func Waited(declared, on []string) []string {
	out := []string{}
	for _, p := range on {
		if slices.Contains(declared, p) && len(Services[p]) > 0 {
			out = append(out, p)
		}
	}
	return out
}

// behind names what still keeps the roll from being done.
func (j *Job) behind(ctx context.Context, installed string) ([]string, []string, error) {
	declared, err := j.Rows.Declared(ctx)
	if err != nil {
		return nil, nil, failed("database", err)
	}
	products := Waited(declared, j.Products)
	copies, err := j.copies(ctx, installed)
	if err != nil {
		return nil, nil, err
	}
	services := count(copies, products, version.Release)
	var missing []string
	for _, s := range services {
		switch {
		case s.Copies > s.OnNew:
			missing = append(missing, fmt.Sprintf("%s %s: %d of %d copies are old or not ready", s.Product, s.Service, s.Copies-s.OnNew, s.Copies))
		case s.Copies == 0:
			missing = append(missing, fmt.Sprintf("%s %s: no copy runs", s.Product, s.Service))
		}
	}
	return products, missing, nil
}

func (j *Job) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return failed("stopped", ctx.Err())
	case <-time.After(j.Look):
		return nil
	}
}

func (j *Job) wait(ctx context.Context) error {
	p, err := j.plan(ctx)
	if err != nil || p.nothing {
		return j.skip(p, err)
	}
	if p.row.UpgradingTo == "" {
		return failed("not_expanded", errors.New("expand has not run"))
	}
	if err := takenOver(p); err != nil {
		return err
	}
	end := j.Now().Add(j.WaitLimit)
	var since time.Time
	for {
		_, missing, err := j.behind(ctx, p.row.Version)
		if err != nil {
			return err
		}
		// One look is not enough: a copy that is silent for a moment, and one that starts and dies, pass it.
		switch {
		case len(missing) > 0:
			since = time.Time{}
		case since.IsZero():
			since = j.Now()
		case j.Now().Sub(since) >= j.Hold:
			j.say("every service runs %s", version.Release)
			return nil
		}
		if len(missing) > 0 && !j.Now().Before(end) {
			return failed("timeout", fmt.Errorf("not every service runs %s after %s: %s", version.Release, j.WaitLimit,
				strings.Join(missing, "; ")))
		}
		if err := j.pause(ctx); err != nil {
			return err
		}
	}
}

// hold looks for as long as Hold, and fails at the first look that finds a copy old or missing.
func (j *Job) hold(ctx context.Context, installed string) error {
	since := j.Now()
	for {
		_, missing, err := j.behind(ctx, installed)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			return failed("not_rolled", fmt.Errorf("services changed while the work ran: %s", strings.Join(missing, "; ")))
		}
		if j.Now().Sub(since) >= j.Hold {
			return nil
		}
		if err := j.pause(ctx); err != nil {
			return err
		}
	}
}

func (j *Job) finish(ctx context.Context) error {
	p, err := j.plan(ctx)
	if err != nil {
		return err
	}
	if p.nothing {
		// An earlier try may have ended the upgrade and failed to publish it.
		if p.row.Version == version.Release {
			if err := j.tell(ctx); err != nil {
				return err
			}
			if err := j.installed(ctx); err != nil {
				return err
			}
		}
		return j.skip(p, nil)
	}
	if p.row.UpgradingTo == "" {
		return failed("not_expanded", errors.New("expand has not run"))
	}
	if err := takenOver(p); err != nil {
		return err
	}
	products, missing, err := j.behind(ctx, p.row.Version)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return failed("not_rolled", fmt.Errorf("run the step wait first: %s", strings.Join(missing, "; ")))
	}
	changed, err := j.Rows.BeginFinishing(ctx, version.Release)
	if err != nil {
		return failed("database", err)
	}
	if !changed {
		return failed("changed", errors.New("the installation changed while the step ran: run it again"))
	}
	// The number of this request is in the row. What a product answered to an earlier one does not count.
	asked, _, err := j.Rows.Installation(ctx)
	if err != nil {
		return failed("database", err)
	}
	marks, err := asked.Upgrade()
	if err != nil || marks.Finishing == nil {
		return failed("database", errors.Join(err, errors.New("the request for the finishing work is not in the row")))
	}
	if err := j.tell(ctx); err != nil {
		return err
	}
	told := map[string]bool{}
	moved, last, stalled := map[string]time.Time{}, map[string]Finishing{}, map[string]bool{}
	for {
		states, err := Finished(ctx, j.Cache, products, version.Release, marks.Finishing.At)
		if err != nil {
			return failed("cache", err)
		}
		left := 0
		for _, f := range states {
			if f.State != version.FinishDone {
				left++
				if was, seen := last[f.Product]; !seen || was != f {
					last[f.Product], moved[f.Product] = f, j.Now()
					j.say("waiting for the finishing work of %s: %s, %d of %d", f.Product, f.State, f.Done, f.Total)
				} else if !stalled[f.Product] && j.Now().Sub(moved[f.Product]) >= stallAfter {
					stalled[f.Product] = true
					j.say("the finishing work of %s has not moved for %s: look at its services and their logs; the step "+
						"goes on waiting and may be ended and run again", f.Product, stallAfter)
					j.alert(ctx, "finish", "finishing_stalled")
				}
			}
			if f.State == version.FinishFailed && !told[f.Product] {
				// The product tries again by itself; the owner is told once.
				told[f.Product] = true
				j.say("the finishing work of %s failed and is tried again", f.Product)
				j.alert(ctx, "finish", "finishing_work")
			}
		}
		if left == 0 {
			break
		}
		// The entry may be lost with the cache: it is written again from the row.
		if err := j.Publish(ctx); err != nil {
			return failed("publish", err)
		}
		if err := j.pause(ctx); err != nil {
			return err
		}
	}
	// An old copy that came back would write what the finishing work brought forward.
	if err := j.hold(ctx, p.row.Version); err != nil {
		return err
	}
	if _, err := j.Rows.EndUpgrade(ctx, version.Release); err != nil {
		return failed("database", err)
	}
	row, ok, err := j.Rows.Installation(ctx)
	if err != nil || !ok || row.Version != version.Release {
		return failed("changed", errors.Join(err, errors.New("the installation changed while the step ran: run it again")))
	}
	if err := j.tell(ctx); err != nil {
		return err
	}
	if err := j.installed(ctx); err != nil {
		return err
	}
	if err := j.Queue.Publish(ctx, "odin.odin.alert.cleared", queue.Actor{}, map[string]any{"key": AlertKey, "severity": "critical"}); err != nil {
		return failed("queue", err)
	}
	j.say("release %s is installed", version.Release)
	return nil
}
