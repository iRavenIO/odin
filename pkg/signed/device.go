package signed

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"time"
)

// Device is the way of a program that is often offline: it keeps a mark and refuses what is older. Every member is
// needed.
type Device struct {
	Marks Marks
	// Epochs reads the issuer's epoch statements: ReadEpochs.
	Epochs EpochsFunc
	// Rule is the product's own rule, or NoRule.
	Rule Rule
	// ClockJumped is told when the device's clock is earlier than the newest document that the device took. The time of
	// that document then counts instead.
	ClockJumped func(clock, document time.Time)
}

// Rule sees the body of the document that is held and of the new one, and may refuse the new one with an error. held is
// nil when nothing is held, and after a step of the epochs that was no planned change, because nobody can say then who
// made the held one.
type Rule func(held, fresh jsontext.Value) error

// NoRule says that the product has no rule of its own.
func NoRule(_, _ jsontext.Value) error { return nil }

func (d *Device) check() error {
	switch {
	case d.Marks == nil:
		return errors.New("signed: the device has no marks")
	case d.Epochs == nil:
		return errors.New("signed: the device has no way to the epochs")
	case d.Rule == nil:
		return errors.New("signed: the product's rule is missing, and NoRule is not said")
	case d.ClockJumped == nil:
		return errors.New("signed: nobody is told when the clock jumps")
	}
	return nil
}

// tries bounds how often a mark is read again because another call wrote it first.
const tries = 100

// take checks a genuine document against the mark and writes the mark.
func (d *Device) take(ctx context.Context, x Expect, document []byte, p Payload, kid string) error {
	for range tries {
		m, revision, err := d.load(ctx, x)
		if err != nil {
			return err
		}
		next, refused := d.next(ctx, x, m, document, p, kid)
		if refused != nil && (m == nil || next.Ended == m.Ended) || refused == nil && m != nil && next.equal(m.Mark) {
			return refused
		}
		next.Revision = revision + 1
		wrote, err := d.Marks.Save(ctx, next)
		if err != nil {
			return fmt.Errorf("%w: %w", MarkUnavailable, err)
		}
		if wrote {
			return refused
		}
	}
	return fmt.Errorf("%w: other calls always write first", MarkUnavailable)
}

func (m Mark) equal(o Mark) bool {
	return m.Epoch == o.Epoch && m.Key == o.Key && m.Seq == o.Seq && m.IssuedAt == o.IssuedAt && m.Latest == o.Latest && m.Ended == o.Ended &&
		bytes.Equal(m.Document, o.Document)
}

// marked is a mark that was checked, with what it holds.
type marked struct {
	Mark
	key  *ecdsa.PublicKey
	held Payload
}

// load gives the mark for what is expected, or nil, and the revision that is kept. The held document is checked again,
// because a file can be changed.
func (d *Device) load(ctx context.Context, x Expect) (*marked, int64, error) {
	place := Place{Issuer: x.Issuer, Name: x.Name, Person: x.Person.id}
	m, err := d.Marks.Load(ctx, place)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", MarkUnavailable, err)
	}
	if m == nil {
		return nil, 0, nil
	}
	wrong := func(why error) (*marked, int64, error) { return nil, 0, fmt.Errorf("%w: %w", MarkUnavailable, why) }
	if m.V != version || m.Place != place || m.Revision < 1 || m.Revision >= largest {
		return wrong(errors.New("signed: the mark has another form"))
	}
	if m.Forgotten {
		return nil, m.Revision, nil
	}
	if m.Tenant != x.Tenant {
		return wrong(WrongTenant)
	}
	key, err := m.Key.Key()
	if err != nil {
		return wrong(err)
	}
	held, kid, err := x.genuine(m.Document, func(string) (*ecdsa.PublicKey, error) { return key, nil })
	if err != nil {
		return wrong(err)
	}
	if kid != m.Key.Kid || held.Epoch != m.Epoch || held.Seq != m.Seq || held.IssuedAt != m.IssuedAt || m.Latest < m.IssuedAt ||
		m.Latest > largest || m.Ended != 0 && m.Ended <= m.Epoch {
		return wrong(errors.New("signed: the mark and its document differ"))
	}
	return &marked{*m, key, held}, m.Revision, nil
}

// next is the mark after the document. With a refusal it is the mark as it was, except that it knows of an epoch that
// began without the key before it: what the device learned stays, whatever became of the document.
func (d *Device) next(ctx context.Context, x Expect, m *marked, document []byte, p Payload, kid string) (Mark, error) {
	var as Mark
	if m != nil {
		as = m.Mark
		if p.Epoch < max(m.Epoch, m.Ended) {
			return as, OlderEpoch
		}
	}
	at, err := d.epoch(ctx, x, m, p.Epoch)
	if err != nil {
		return as, err
	}
	if m != nil {
		as.Ended = max(m.Ended, at.ended)
	}
	switch {
	case p.Epoch > at.epoch:
		return as, EpochUnpublished
	case p.Epoch < at.epoch:
		return as, OlderEpoch
	case kid != at.kid:
		return as, WrongEpochKey
	}
	next := Mark{V: version, Place: Place{Issuer: x.Issuer, Name: x.Name, Person: x.Person.id}, Tenant: x.Tenant,
		Epoch: p.Epoch, Seq: p.Seq, IssuedAt: p.IssuedAt, Latest: p.IssuedAt, Document: document}
	if next.Key, err = NewJWK(at.key); err != nil {
		return as, err
	}
	var latest int64
	var held jsontext.Value
	if m != nil && as.Ended == 0 {
		latest, held = m.Latest, m.held.Body
		next.Latest = max(p.IssuedAt, latest)
		d.time(x, latest)
	}
	if err := p.checkTimes(x.Now.Unix(), latest); err != nil {
		return as, err
	}
	if m != nil && p.Epoch == m.Epoch {
		switch {
		case p.Seq < m.Seq:
			return as, OlderSeq
		case p.Seq == m.Seq && p.IssuedAt < m.IssuedAt:
			return as, OlderTime
		}
	}
	if err := d.Rule(held, p.Body); err != nil {
		return as, fmt.Errorf("%w: %w", RefusedByRule, err)
	}
	return next, nil
}

// epoch gives the key of the marked epoch for a document of it, and else the newest epoch that the issuer publishes.
func (d *Device) epoch(ctx context.Context, x Expect, m *marked, epoch int64) (newest, error) {
	var from *trusted
	if m != nil {
		from = &trusted{m.Epoch, m.Key.Kid, m.key}
		if epoch == m.Epoch {
			return newest{trusted: *from}, nil
		}
	}
	list, err := d.Epochs(ctx, x.Issuer)
	if err != nil {
		return newest{}, fmt.Errorf("%w: %w", ChainUnavailable, err)
	}
	return walk(list, x.Issuer, x.Tenant, from)
}

// time is the present moment, or the latest document's when the clock is behind it.
func (d *Device) time(x Expect, latest int64) int64 {
	now := x.Now.Unix()
	if now < latest {
		d.ClockJumped(x.Now, time.Unix(latest, 0).UTC())
		return latest
	}
	return now
}

// HeldDocument is what a device took last for a person.
type HeldDocument struct {
	Payload Payload
	// Document is the document itself, to show it to somebody else.
	Document []byte
	// ExpiredSince is when it expired, and zero while it holds. Whether an expired document still counts is the
	// product's choice.
	ExpiredSince time.Time
}

// Held gives the document that the device holds for the expected person, also when it has expired. It needs no network.
// NothingHeld is the only refusal that means there is none. The check of the held document proves that it fits its mark,
// and no more: whoever can write the store of the marks can put a key and a document of their own there.
func Held(ctx context.Context, x Expect) (HeldDocument, error) {
	if err := x.check(); err != nil {
		return HeldDocument{}, err
	}
	if x.OnDevice == nil {
		return HeldDocument{}, errors.New("signed: only a device holds documents")
	}
	m, _, err := x.OnDevice.load(ctx, x)
	switch {
	case err != nil:
		return HeldDocument{}, err
	case m == nil:
		return HeldDocument{}, NothingHeld
	case m.Ended != 0:
		return HeldDocument{}, EpochEnded
	}
	h := HeldDocument{Payload: m.held, Document: m.Document}
	if x.OnDevice.time(x, m.Latest) >= m.held.Expires {
		h.ExpiredSince = time.Unix(m.held.Expires, 0).UTC()
	}
	return h, nil
}
