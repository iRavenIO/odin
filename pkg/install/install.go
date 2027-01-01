// Package install reads the published entry odin:install: whether the installation is set up, and which release it has.
package install

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/product"
)

// Form is the number of the entry's form.
const Form = 1

const memory = 5 * time.Second

// The states of an installation.
const (
	Fresh     = "fresh"
	Setup     = "setup"
	Installed = "installed"
)

// State is the entry. The hash of the setup code is not part of it: only the check of a setup code needs that.
type State struct {
	Form        int    `json:"v"`
	State       string `json:"state"`
	Version     string `json:"version"`
	UpgradingTo string `json:"upgrading_to"`
	// Finishing is the release whose finishing work is asked for, while an upgrade runs. An older reader leaves the
	// field out, so the form stays.
	Finishing string `json:"finishing,omitempty"`
	// Asking numbers one request for that work: an answer to an earlier request does not count.
	Asking int64  `json:"asking,omitempty"`
	Tenant string `json:"tenant"`
	// Products are those that are on. An entry of an older Odin has none, and then all are.
	Products []string `json:"products,omitempty"`
}

// Products are the products there are, in the order in which they are published.
var Products = product.Names(func(p product.Product) bool { return p.Listed })

// Default are the products that are on without a list: those that have a release. The others must be named.
var Default = product.Names(func(p product.Product) bool { return p.ByDefault })

// always are on in every installation: without them nobody can sign in and nothing has settings.
var always = product.Names(func(p product.Product) bool { return p.Always })

// ParseProducts reads the value of ODIN_PRODUCTS: names separated by commas. Heimdall and Odin need not be named.
func ParseProducts(value string) ([]string, error) {
	on := map[string]bool{}
	for _, p := range strings.Split(value, ",") {
		p = strings.TrimSpace(p)
		if !slices.Contains(Products, p) {
			return nil, errors.New("ODIN_PRODUCTS must be a list of names separated by commas, out of " + strings.Join(Products, ", "))
		}
		on[p] = true
	}
	return slices.DeleteFunc(slices.Clone(Products), func(p string) bool { return !on[p] && !slices.Contains(always, p) }), nil
}

// On tells whether a product is part of the installation.
func (s State) On(product string) bool {
	return len(s.Products) == 0 || slices.Contains(s.Products, product)
}

// Published is the entry as Odin writes it. SetupCodeHash is absent once the code is used.
type Published struct {
	State
	SetupCodeHash string `json:"setup_code_hash,omitempty"`
}

// HashSetupCode is the published form of a setup code. The hyphens, spaces and lower case a person may type do
// not count.
func HashSetupCode(code string) string {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// CheckSetupCode tells whether code is the unused setup code of a fresh installation. It reads the entry anew,
// past the memory, so that a used or replaced code is refused at once. It does not limit the number of tries:
// the route that asks does.
func (r *Reader) CheckSetupCode(ctx context.Context, code string) bool {
	raw, ok, err := r.cache.Get(ctx, cache.Key("odin", "install"))
	var p Published
	if err != nil || !ok || json.Unmarshal([]byte(raw), &p) != nil || p.Form != Form || p.State.State != Fresh {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(p.SetupCodeHash), []byte(HashSetupCode(code))) == 1
}

// Reader reads the entry through a memory of 5 seconds, which keeps only an installation that is installed: the
// states before it end at a moment that must be seen at once.
type Reader struct {
	cache cache.Client
	clock clock.Clock
	mu    sync.Mutex
	last  State
	until time.Time
}

// NewReader makes a Reader.
func NewReader(c cache.Client, clk clock.Clock) *Reader { return &Reader{cache: c, clock: clk} }

// State returns the entry. A missing one is an installation that has not begun.
func (r *Reader) State(ctx context.Context) (State, error) {
	now := r.clock.Now()
	r.mu.Lock()
	last, until := r.last, r.until
	r.mu.Unlock()
	if now.Before(until) {
		return last, nil
	}
	raw, ok, err := r.cache.Get(ctx, cache.Key("odin", "install"))
	if err != nil {
		return State{}, err
	}
	s := State{Form: Form, State: Fresh}
	if ok {
		if err := json.Unmarshal([]byte(raw), &s); err != nil || (s.Form != Form && s.Form != Form-1) {
			return State{}, errors.New("install: the entry odin:install cannot be read")
		}
	}
	if s.State == Installed {
		r.mu.Lock()
		r.last, r.until = s, now.Add(memory)
		r.mu.Unlock()
	}
	return s, nil
}

// On tells whether a product is part of the installation.
func (r *Reader) On(ctx context.Context, product string) (bool, error) {
	s, err := r.State(ctx)
	return err == nil && s.On(product), err
}

// Phase returns only the state, in the form the middleware Installed takes.
func (r *Reader) Phase(ctx context.Context) (string, error) {
	s, err := r.State(ctx)
	return s.State, err
}
