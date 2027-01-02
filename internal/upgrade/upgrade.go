// Package upgrade is the job that brings an installation from one release to the next without losing anything:
// check, backup, expand, wait and finish. Every step can be run again. A step
// that fails leaves the installation usable on the release it has.
package upgrade

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/version"
)

// Steps are the steps of the job, in their order.
var Steps = []string{"check", "backup", "expand", "wait", "finish"}

const (
	// AlertKey is the alert of a step that failed.
	AlertKey = "odin.upgrade.failed"
	// StateSubject tells that the state of the installation changed.
	StateSubject = "odin.odin.install.state"
	// InstalledSubject tells that a release is in place. Its data is Installed.
	InstalledSubject = "odin.odin.release.installed"

	lockLife = time.Minute
	// backupUse is how old a checked copy may be when an upgrade begins with it. The steps run one after another, so
	// an older one is left from an earlier try and lacks what was written since.
	backupUse = 24 * time.Hour
)

// Rows is the installation's row. *store.Store is one.
type Rows interface {
	Installation(ctx context.Context) (store.Installation, bool, error)
	Declared(ctx context.Context) ([]string, error)
	Applied(ctx context.Context) (map[string]int, error)
	Settle(ctx context.Context, from, to string) (bool, error)
	TakeOver(ctx context.Context, was, to string) (bool, error)
	SaveBackup(ctx context.Context, b store.Backup) (bool, error)
	BeginUpgrade(ctx context.Context, from, to string) (bool, error)
	BeginFinishing(ctx context.Context, to string) (bool, error)
	EndUpgrade(ctx context.Context, to string) (bool, error)
}

// Job is one run of one step.
type Job struct {
	Rows Rows
	// Pending tells whether this program brings tables that the database lacks.
	Pending func(ctx context.Context) (bool, error)
	// Traced gives the highest applied file of each product in the trace store; false when no trace store is set.
	Traced func(ctx context.Context) (map[string]int, bool, error)
	// Database writes a copy of the whole database.
	Database func(ctx context.Context, w io.Writer) (int64, error)
	// Objects opens Odin's part of the installation's object store.
	Objects func(ctx context.Context) (Objects, error)
	Cache   cache.Client
	Queue   queue.Publisher
	// Publish writes odin:install from the row.
	Publish func(ctx context.Context) error
	// Image is the digest of the image of this program, or empty.
	Image string
	// Products are those that are on.
	Products []string
	Out      io.Writer
	// OldCopiesChecked says that the operator looked for copies the job cannot see, and found none.
	OldCopiesChecked bool
	// Hold is how long every copy must run the new release without a break.
	Hold time.Duration

	// Look is the time between two looks, WaitLimit the longest wait for the new services.
	Look, WaitLimit time.Duration
	Now             func() time.Time
}

// Installed is the data of InstalledSubject. Image is the digest of the image that installed it, if the deployment tells it.
type Installed struct {
	Version string `json:"version"`
	Image   string `json:"image,omitempty"`
}

func (j *Job) installed(ctx context.Context) error {
	return failed("queue", j.Queue.Publish(ctx, InstalledSubject, queue.Actor{}, Installed{version.Release, j.Image}))
}

// Refused is a step that would not be taken and changed nothing. The program ends with the status 2.
type Refused struct{ reason, text string }

func (r *Refused) Error() string { return r.text }

// Run does one step. A failed one raises the alert.
func (j *Job) Run(ctx context.Context, step string) error {
	if step != "settle" && !slices.Contains(Steps, step) {
		return fmt.Errorf("upgrade: the step is one of %v, or settle", Steps)
	}
	err := j.locked(ctx, func(ctx context.Context) error {
		j.sweep(ctx)
		switch step {
		case "check":
			return j.check(ctx)
		case "backup":
			return j.backup(ctx)
		case "expand":
			return j.expand(ctx)
		case "wait":
			return j.wait(ctx)
		case "settle":
			return j.settle(ctx)
		}
		return j.finish(ctx)
	})
	if errors.Is(err, errBusy) {
		// The other job's step is what counts; this one changed nothing and has not failed the upgrade.
		return err
	}
	if err != nil {
		j.alert(ctx, step, reason(err))
		return err
	}
	logx.Event(ctx, logx.Word("upgrade."+step+"_done"))
	return nil
}

var errBusy = &Refused{"busy", "another upgrade job runs: wait for it to end, then run this step again"}

// locked runs one job at a time. What must never happen twice is also held by conditions in the statements on the
// row, so a lock that is lost does no harm.
func (j *Job) locked(ctx context.Context, step func(context.Context) error) error {
	key, mine := cache.Key("odin", "lock", "upgrade"), ids.New("job")
	got, err := j.Cache.SetNX(ctx, key, mine, lockLife)
	if err != nil {
		return err
	}
	if !got {
		return errBusy
	}
	ctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	holds := func(ctx context.Context) bool {
		v, found, err := j.Cache.Get(ctx, key)
		return err == nil && found && v == mine
	}
	go func() {
		defer close(done)
		t := time.NewTicker(lockLife / 4)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if !holds(ctx) || j.Cache.Expire(ctx, key, lockLife) != nil {
					logx.Event(ctx, "upgrade.lock_lost", logx.ErrorKind("cache"))
					stop()
				}
			}
		}
	}()
	defer func() {
		stop()
		<-done
		after, end := context.WithTimeout(context.Background(), 5*time.Second)
		defer end()
		if holds(after) {
			_ = j.Cache.Del(after, key)
		}
	}()
	return step(ctx)
}

// alert raises odin.upgrade.failed. The reason is a word, because an alert keeps no sentence.
func (j *Job) alert(ctx context.Context, step, why string) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	logx.Event(ctx, logx.Word("upgrade."+step+"_failed"), logx.ErrorKind(logx.Word(why)))
	if err := j.Queue.Publish(ctx, "odin.odin.alert.raised", queue.Actor{}, map[string]any{
		"key": AlertKey, "severity": "critical", "data": map[string]any{"step": step, "reason": why}}); err != nil {
		logx.Event(ctx, "upgrade.alert_not_raised", logx.ErrorKind("queue"))
	}
}

// failure is an error with the word that the alert carries.
type failure struct {
	reason string
	err    error
}

func (f *failure) Error() string { return "upgrade: " + f.err.Error() }
func (f *failure) Unwrap() error { return f.err }

func failed(why string, err error) error {
	if err == nil {
		return nil
	}
	return &failure{why, err}
}

func reason(err error) string {
	var f *failure
	var r *Refused
	switch {
	case errors.As(err, &f):
		return f.reason
	case errors.As(err, &r):
		return r.reason
	}
	return "internal"
}

// plan is where the installation stands.
type plan struct {
	row     store.Installation
	nothing bool
	// takeover: an upgrade to an earlier patch of this release was begun.
	takeover bool
}

// plan reads the row and refuses what this release must not do. Every step begins with it, so that a step run
// without the check refuses as the check does.
func (j *Job) plan(ctx context.Context) (plan, error) {
	row, ok, err := j.Rows.Installation(ctx)
	if err != nil {
		return plan{}, failed("database", err)
	}
	if !ok {
		return plan{nothing: true}, nil
	}
	mine, err := version.Parse(version.Release)
	if err != nil {
		return plan{}, failed("release", err)
	}
	have, err := version.Parse(row.Version)
	if err != nil {
		return plan{}, failed("release", err)
	}
	takeover := row.UpgradingTo != "" && row.UpgradingTo != version.Release && laterPatch(mine, row.UpgradingTo)
	if row.UpgradingTo != "" && row.UpgradingTo != version.Release && !takeover {
		return plan{}, &Refused{"other_upgrade", fmt.Sprintf("the upgrade to %s is not finished: run its steps to the end before release %s",
			row.UpgradingTo, version.Release)}
	}
	if row.UpgradingTo == "" {
		unsettled, err := j.unsettled(ctx, row.Version)
		if err != nil {
			return plan{}, err
		}
		if unsettled && !version.Newer(version.V{Minor: 4}, mine) {
			return plan{}, &Refused{"settle_first", fmt.Sprintf("the installation names release %s and its database is that of %s: "+
				"run \"odin upgrade settle\" with this program while every service runs %s", row.Version, settleRelease, settleMinor)}
		}
	}
	step := version.Step(have, mine)
	if step < 0 {
		if mine.Major < have.Major || mine.Major == have.Major && mine.Minor < have.Minor {
			return plan{}, &Refused{"older_release", fmt.Sprintf("release %s is installed, which is newer than %s: nothing goes back. "+
				"To go back, restore the backup taken before the upgrade", row.Version, version.Release)}
		}
		return plan{}, &Refused{"skipped_release", fmt.Sprintf("release %s is installed: install %s first, then the releases after it one at a time",
			row.Version, version.Next(have))}
	}
	p := plan{row: row, takeover: takeover}
	if row.UpgradingTo == "" && step == 0 {
		pending, err := j.Pending(ctx)
		if err != nil {
			return plan{}, failed("database", err)
		}
		p.nothing = row.Version == version.Release || !pending
	}
	return p, nil
}

// laterPatch tells whether mine is a later patch of the same minor release as the other.
func laterPatch(mine version.V, other string) bool {
	v, err := version.Parse(other)
	return err == nil && v.Major == mine.Major && v.Minor == mine.Minor && mine.Patch > v.Patch
}

// takenOver refuses a step of the roll until expand has made the begun upgrade this release's.
func takenOver(p plan) error {
	if !p.takeover {
		return nil
	}
	return failed("not_expanded", fmt.Errorf("the upgrade to %s was begun: run the step expand with release %s first",
		p.row.UpgradingTo, version.Release))
}

func (j *Job) say(format string, args ...any) {
	_, _ = fmt.Fprintf(j.Out, "upgrade: "+format+"\n", args...)
}

func (j *Job) check(ctx context.Context) error {
	p, err := j.plan(ctx)
	if err != nil {
		return err
	}
	if p.nothing {
		j.say("nothing to do")
		return nil
	}
	j.say("release %s can follow release %s", version.Release, p.row.Version)
	if p.takeover {
		j.say("it takes over the upgrade to %s that was begun, with the backup taken then: run backup, then expand",
			p.row.UpgradingTo)
	}
	for _, product := range stopFirst[minor(p.row.Version)] {
		j.say("stop every copy of %s before the step expand: those of %s cannot write beside the new tables", product, p.row.Version)
	}
	return nil
}

func (j *Job) expand(ctx context.Context) error {
	p, err := j.plan(ctx)
	if err != nil || p.nothing {
		return j.skip(p, err)
	}
	// Once expand has begun, the database holds what the new release added: the copy taken before stays the one.
	// Also a second time: a copy that was silent, or was started again, is found now.
	if err := j.stopped(ctx, p.row.Version); err != nil {
		return err
	}
	if p.row.UpgradingTo == "" {
		if err := j.checkedBackup(ctx, p.row); err != nil {
			return err
		}
		changed, err := j.Rows.BeginUpgrade(ctx, p.row.Version, version.Release)
		if err != nil {
			return failed("database", err)
		}
		if !changed {
			return failed("changed", errors.New("the installation changed while the step ran: run it again"))
		}
	}
	if p.takeover {
		if err := j.checkedBackup(ctx, p.row); err != nil {
			return err
		}
		changed, err := j.Rows.TakeOver(ctx, p.row.UpgradingTo, version.Release)
		if err != nil {
			return failed("database", err)
		}
		if !changed {
			return failed("changed", errors.New("the installation changed while the step ran: run it again"))
		}
	}
	if err := j.tell(ctx); err != nil {
		return err
	}
	j.say("upgrading %s to %s: run \"migrate\" of every product now, then replace the services", p.row.Version, version.Release)
	return nil
}

func (j *Job) skip(p plan, err error) error {
	if err == nil && p.nothing {
		j.say("nothing to do")
	}
	return err
}

// tell publishes the row and tells that it changed.
func (j *Job) tell(ctx context.Context) error {
	if err := j.Publish(ctx); err != nil {
		return failed("publish", err)
	}
	return failed("queue", j.Queue.Publish(ctx, StateSubject, queue.Actor{}, map[string]any{}))
}

// stopFirst names, by the installed minor release, the products whose copies must be stopped before expand. Saga of
// 0.3 writes spans without naming the columns, so a new column breaks its writes.
var stopFirst = map[string][]string{"0.3": {"saga"}}

func minor(release string) string { return version.Minor(release) }

// beyond names the products whose database holds more files than the installed release has: tables of a later one.
func (j *Job) beyond(ctx context.Context, installed string) ([]string, error) {
	released, known := version.Released[minor(installed)]
	if !known {
		return nil, &Refused{"unknown_release", fmt.Sprintf("this program does not know the tables of release %s, so it "+
			"cannot tell what a copy would hold: nothing was changed", installed)}
	}
	applied, err := j.Rows.Applied(ctx)
	if err != nil {
		return nil, failed("database", err)
	}
	var out []string
	for product, n := range applied {
		if n > released[product].RQLite {
			out = append(out, product)
		}
	}
	slices.Sort(out)
	return out, nil
}

// stopped refuses to go on while a copy of a release whose product must be stopped still reports. It judges the
// release each copy says it runs, not the one the row names, and looks for longer than the life of an entry.
func (j *Job) stopped(ctx context.Context, installed string) error {
	if len(stopFirst[minor(installed)]) == 0 {
		return nil
	}
	return j.every(ctx, installed, func(copies map[string]running) error {
		for field, r := range copies {
			product, _, _ := strings.Cut(field, ":")
			if slices.Contains(stopFirst[minor(r.release)], product) {
				return failed("stop_first", fmt.Errorf("copies of %s still run: stop them, wait 30 seconds and run this step again", product))
			}
		}
		return nil
	})
}
