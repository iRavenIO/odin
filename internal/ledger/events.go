// Package ledger tells Vör, the ledger of the installation, of what Odin did. It sends ids, names, numbers and digests, and never
// the value of a setting.
package ledger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/iRavenIO/aviary/go/record"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/vor/send"
	"github.com/iRavenIO/vor/tell"
)

// The acts that Odin tells of.
const (
	SettingChanged   = "setting.changed"
	ReleaseInstalled = "release.installed"
	AlertRaised      = "alert.raised"
	AlertClosed      = "alert.closed"
)

// Teller is what the package needs of tell.Teller.
type Teller interface {
	Around(ctx context.Context, e send.Event, do func(end *send.Event) error) error
	After(ctx context.Context, events ...send.Event)
}

// Ledger builds the events. Without a Teller it tells nobody.
type Ledger struct {
	Teller Teller
	// Installation is the id of the tenant: it vouches for whoever an event names.
	Installation string
}

// Setting is the change of one setting. Version is the one after it, and 0 for a setting that goes back to its default.
type Setting struct {
	Name     string
	Secret   bool
	Version  int64
	Old, New json.RawMessage
}

// Changed stores changes that are written together, between two records for each. After an error that does not say that nothing was
// written, nobody knows whether it was, and the records stay without an end.
func (l Ledger) Changed(ctx context.Context, by queue.Actor, changes []Setting, write func() error) error {
	if l.Teller == nil || len(changes) == 0 {
		return write()
	}
	return l.Teller.Around(ctx, l.setting(by, changes[0]), func(*send.Event) error {
		err := l.Changed(ctx, by, changes[1:], write)
		if err == nil || nothingDone(err) {
			return err
		}
		return tell.Unsure(err)
	})
}

func nothingDone(err error) bool {
	return errors.Is(err, store.ErrChanged) || errs.Is(err, "version_conflict") || errs.Is(err, tell.NotRecorded)
}

func (l Ledger) setting(by queue.Actor, c Setting) send.Event {
	attrs := []record.Member{record.Field("version", record.WholeValue(c.Version))}
	// Whoever reads the ledger could find a short secret by its digest.
	if c.Secret {
		attrs = append(attrs, record.Field("secret", record.BoolValue(true)))
	} else {
		attrs = append(attrs, text("old_sha256", digest(c.Old)), text("new_sha256", digest(c.New)))
	}
	return send.Event{Action: SettingChanged, Actor: l.actor(by), Targets: []record.Target{{Type: "setting", ID: c.Name}}, Attrs: record.ObjectValue(attrs...)}
}

func digest(value json.RawMessage) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func (l Ledger) actor(by queue.Actor) *record.Actor {
	a := &record.Actor{Kind: "system", VouchedBy: "odin", VoucherID: l.Installation}
	switch {
	case by.ID == "":
	case by.Kind == "user":
		a.Kind, a.ID = "person", by.ID
	case by.Kind == "key":
		a.Kind, a.ID = "key", by.ID
	}
	return a
}

// Installed tells of a release that is in place. image is the digest of the image that put it there, or empty.
func (l Ledger) Installed(ctx context.Context, version, image string, products []string) {
	attrs := []record.Member{text("version", version)}
	if image != "" {
		attrs = append(attrs, text("image", image))
	}
	l.after(ctx, ReleaseInstalled, "release."+version, "product", products, attrs)
}

// Raised tells of an alert that began, and Closed of one that ended. The same alert at the same time it began is the same act.
func (l Ledger) Raised(ctx context.Context, a store.Alert) { l.alert(ctx, AlertRaised, a) }

// Closed is for an alert that ended.
func (l Ledger) Closed(ctx context.Context, a store.Alert) { l.alert(ctx, AlertClosed, a) }

func (l Ledger) alert(ctx context.Context, action string, a store.Alert) {
	l.after(ctx, action, a.ID+"."+strconv.FormatInt(a.FirstAt, 10)+"."+action, "alert", []string{a.ID},
		[]record.Member{text("product", a.Product), text("key", a.Key), text("severity", a.Severity)})
}

func (l Ledger) after(ctx context.Context, action, id, kind string, targets []string, attrs []record.Member) {
	if l.Teller == nil {
		return
	}
	e := send.Event{Action: action, SourceID: id, Actor: l.actor(queue.Actor{}), Attrs: record.ObjectValue(attrs...)}
	for _, t := range targets {
		e.Targets = append(e.Targets, record.Target{Type: kind, ID: t})
	}
	l.Teller.After(ctx, e)
}

func text(name, value string) record.Member { return record.Field(name, record.TextValue(value)) }
