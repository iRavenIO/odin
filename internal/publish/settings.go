// Package publish writes the cache entries that other services read, and keeps them there.
package publish

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/sealer"
)

// Form is the number of the form of the entry odin:settings:<product>.
const Form = 1

// odinKey seals what Odin keeps.
const odinKey = "odin-odin-settings"

// Sealer is what publishing needs of the key service.
type Sealer interface {
	Seal(ctx context.Context, key string, plaintext []byte, aad string) (string, error)
	Open(ctx context.Context, key, sealed, aad string) ([]byte, error)
}

// Locked are the values the deployment sets, by name. A secret among them is plain, and lives only here.
type Locked map[string]json.RawMessage

// Value is one setting of the entry.
type Value struct {
	Value   any   `json:"value"`
	Version int64 `json:"version"`
}

// Sealed is the form of a secret: in its row under Odin's key, in an entry under the product's.
type Sealed struct {
	Sealed string `json:"sealed"`
}

// Entry is the value of odin:settings:<product>.
type Entry struct {
	V       int              `json:"v"`
	Version int64            `json:"version"`
	Values  map[string]Value `json:"values"`
}

// Effective is a setting with the value that wins. For a secret that is not locked, Value is the sealed row.
type Effective struct {
	Def     domain.Def
	Value   json.RawMessage
	Version int64
	Locked  bool
	IsSet   bool
}

// Publisher builds and writes the entries.
type Publisher struct {
	Store  *store.Store
	Cache  cache.Client
	Sealer Sealer
	Locked Locked
	// Products are those that are on; an empty list says nothing about them.
	Products []string

	mu     sync.Mutex
	sealed map[string]map[[32]byte]string // product, then what was sealed: the value under the product's key
}

// EntryKey is where a product's entry is.
func EntryKey(product string) string { return cache.Key("odin", "settings", product) }

func rowAAD(name string) string   { return "odin/setting/" + name }
func entryAAD(name string) string { return "settings/" + name }

// SealSecret makes the value of a secret's row. The caller has validated it.
func (p *Publisher) SealSecret(ctx context.Context, name string, plaintext []byte) (string, error) {
	s, err := p.Sealer.Seal(ctx, odinKey, plaintext, rowAAD(name))
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(Sealed{s})
	return string(b), err
}

// OpenSecret reads the value of a secret's row. The caller wipes it when it is done.
func (p *Publisher) OpenSecret(ctx context.Context, name, row string) ([]byte, error) {
	var s Sealed
	if err := json.Unmarshal([]byte(row), &s); err != nil {
		return nil, sealer.ErrOpen
	}
	return p.Sealer.Open(ctx, odinKey, s.Sealed, rowAAD(name))
}

// The name is written out here: this package cannot import pkg/settings, whose tests of forms import this one.
const allowPrivate = "odin.net.allow_private"

// definitions are a product's settings and those of the resources it needs.
func (p *Publisher) definitions(ctx context.Context, product string) ([]domain.Def, error) {
	defs, err := p.Store.Definitions(ctx, product)
	if err != nil {
		return nil, err
	}
	needs, err := p.Store.Needs(ctx, product)
	if err != nil || len(needs) == 0 || product == "odin" {
		return defs, err
	}
	own, err := p.Store.Definitions(ctx, "odin")
	if err != nil {
		return nil, err
	}
	for _, d := range own {
		if slices.ContainsFunc(needs, func(r string) bool {
			return strings.HasPrefix(d.Name, "odin.resource."+r+".") || r == "network" && d.Name == allowPrivate
		}) {
			defs = append(defs, d)
		}
	}
	return defs, nil
}

// Effective is every setting of a product's entry with the value that wins: the locked one, else the written one,
// else the default. A setting that only the deployment sets has no written one.
func (p *Publisher) Effective(ctx context.Context, product string) ([]Effective, error) {
	defs, err := p.definitions(ctx, product)
	if err != nil {
		return nil, err
	}
	rows, err := p.Store.Values(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Effective, 0, len(defs))
	for _, d := range defs {
		e := Effective{Def: d, Value: d.Default}
		row, written := rows[d.Name]
		if v, ok := p.Locked[d.Name]; ok {
			// The declaration may be newer than the check at start.
			if err := domain.Validate(d, v); err != nil {
				return nil, fmt.Errorf("publish: the locked value of %s does not fit its definition: %w", d.Name, err)
			}
			e.Value, e.Locked, e.IsSet = v, true, true
		} else if ofDeployment(d.Name) {
			e.Locked = true
		} else if written {
			if d.Type == "secret" {
				var s Sealed
				if json.Unmarshal([]byte(row.Value), &s) == nil && s.Sealed != "" {
					e.Value, e.Version, e.IsSet = json.RawMessage(row.Value), row.Version, true
				}
			} else if domain.Validate(d, json.RawMessage(row.Value)) == nil {
				e.Value, e.Version, e.IsSet = json.RawMessage(row.Value), row.Version, true
			} else {
				// A later release narrowed the limits.
				logx.Event(ctx, "settings.stored_value_ignored", logx.ErrorKind("invalid"))
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// reseal hands a secret to a product. The plain value is held only here, and is wiped.
func (p *Publisher) reseal(ctx context.Context, product string, e Effective) (string, error) {
	var (
		plain []byte
		err   error
	)
	defer func() { clear(plain) }()
	if e.Locked {
		var s string
		if json.Unmarshal(e.Value, &s) != nil {
			return "", errors.New("publish: a locked secret is not a text")
		}
		plain = []byte(s)
	} else {
		if plain, err = p.OpenSecret(ctx, e.Def.Name, string(e.Value)); err != nil {
			return "", err
		}
	}
	return p.Sealer.Seal(ctx, "odin-"+product+"-settings", plain, entryAAD(e.Def.Name))
}

// Entry builds a product's entry.
func (p *Publisher) Entry(ctx context.Context, product string) (Entry, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.entry(ctx, product)
}

func (p *Publisher) entry(ctx context.Context, product string) (Entry, error) {
	all, err := p.Effective(ctx, product)
	if err != nil {
		return Entry{}, err
	}
	out := Entry{V: Form, Values: map[string]Value{}}
	kept := map[[32]byte]string{}
	for _, e := range all {
		out.Version = max(out.Version, e.Version)
		v := Value{Value: e.Value, Version: e.Version}
		if e.Def.Type == "secret" {
			v.Value = nil
			if e.IsSet {
				// The name, the version and the sealed row itself: a row that was removed and written again
				// starts at version 1 once more, and must not be answered with the old value.
				id := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%t\x00%s", e.Def.Name, e.Version, e.Locked, e.Value))
				sealed, ok := p.sealed[product][id]
				if !ok {
					sealed, err = p.reseal(ctx, product, e)
				}
				switch {
				case errors.Is(err, sealer.ErrOpen):
					// One damaged secret must not hold back every other change of the product.
					logx.Event(ctx, "settings.secret_does_not_open", logx.ErrorKind("sealed"))
					err = nil
				case err != nil:
					return Entry{}, err
				default:
					kept[id], v.Value = sealed, Sealed{sealed}
				}
			}
		}
		out.Values[e.Def.Name] = v
	}
	if p.sealed == nil {
		p.sealed = map[string]map[[32]byte]string{}
	}
	p.sealed[product] = kept
	return out, nil
}

// Publish writes a product's entry. One copy of the program builds one entry at a time, so that an older one
// cannot be written over a newer one.
func (p *Publisher) Publish(ctx context.Context, product string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	e, err := p.entry(ctx, product)
	if err != nil {
		return err
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := p.Cache.Set(ctx, EntryKey(product), string(b), 0); err != nil {
		return err
	}
	if product == "odin" {
		return p.Public(ctx)
	}
	return nil
}

// All writes every product's entry. A product that fails does not hold back the others.
func (p *Publisher) All(ctx context.Context) error {
	products, err := p.Store.Products(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for _, product := range products {
		failed = append(failed, p.Publish(ctx, product))
	}
	return errors.Join(append(failed, p.Install(ctx))...)
}
