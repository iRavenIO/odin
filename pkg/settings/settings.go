// Package settings gives a service its settings: the declared defaults until Odin's published entry is read, then
// the entry, which is followed on the queue and read again every 60 seconds.
package settings

import (
	"context"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/logx"
)

// Def declares one setting.
type Def struct {
	Name, Type string // Type: bool, number, text, list, map or secret
	Default    any
	Min, Max   *float64
	Allowed    []string
	WriteRole  string
	Format     string // url, hex_color, timezone, bcp47, name or manager_right; checked by the config service
	MaxItems   int    // of a list; 0 means 50
	Public     bool   // shown to a caller who is not signed in
}

// Constraint is a rule over several settings.
type Constraint struct {
	Kind  string   `json:"kind"`
	Names []string `json:"names"`
}

// AtLeastOneTrue refuses a change that would leave all of these false.
func AtLeastOneTrue(names ...string) Constraint { return Constraint{"at_least_one_true", names} }

// Set is a product's settings.
type Set struct {
	product     string
	declared    []Def // in the order of the declaration
	constraints []Constraint
	needs       []string
	opener      Opener
	clock       clock.Clock
	every       time.Duration // between two reads of the entry
	retry       time.Duration // the same, until the first entry was read

	mu        sync.RWMutex
	defs      map[string]Def // the declared ones and the fields of the needed resources
	state     map[string]state
	ready     bool
	onChange  map[string][]func()
	announced map[string]int64 // the version a change message told of
	suspect   map[string]int64 // a lower version than the one held, seen once
	plain     map[string]*held
	opening   map[string]*sync.Mutex
}

// Declare lists a product's settings. A name declared twice or outside the product is a fault of the program.
func Declare(product string, defs []Def, constraints ...Constraint) *Set {
	s := &Set{product: product, declared: defs, constraints: constraints, clock: clock.System{},
		every: 60 * time.Second, retry: time.Second,
		defs: map[string]Def{}, state: map[string]state{}, onChange: map[string][]func(){}, announced: map[string]int64{},
		suspect: map[string]int64{}, plain: map[string]*held{}, opening: map[string]*sync.Mutex{}}
	for _, d := range defs {
		if _, twice := s.defs[d.Name]; twice || len(d.Name) <= len(product)+1 || d.Name[:len(product)+1] != product+"." {
			panic("settings: declared twice or outside the product: " + d.Name)
		}
		if !fits(d) {
			panic("settings: the default does not have the declared type: " + d.Name)
		}
		s.defs[d.Name] = d
	}
	for _, c := range constraints {
		for _, n := range c.Names {
			if _, ok := s.defs[n]; !ok {
				panic("settings: a constraint names an undeclared setting: " + n)
			}
		}
	}
	return s
}

// Needs names the resources the product needs: they are declared with its settings, and their fields can be read.
// It is called before Start.
func (s *Set) Needs(resources ...string) *Set {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range resources {
		s.needs = append(s.needs, r)
		for _, d := range Resource(r) {
			if _, own := s.defs[d.Name]; !own {
				s.defs[d.Name] = d
			}
		}
	}
	return s
}

func fits(d Def) bool {
	ok := false
	switch d.Type {
	case "bool":
		_, ok = d.Default.(bool)
	case "number":
		var n int
		n, ok = d.Default.(int)
		ok = ok && (d.Min == nil || float64(n) >= *d.Min) && (d.Max == nil || float64(n) <= *d.Max)
	case "text":
		_, ok = d.Default.(string)
	case "list":
		_, ok = d.Default.([]string)
	case "map":
		_, ok = d.Default.(map[string]string)
	case "secret":
		ok = d.Default == nil
	}
	return ok
}

// Defs returns the declarations, and the fields of the needed resources.
func (s *Set) Defs() map[string]Def { return s.defs }

func undeclared(name string) {
	if testing.Testing() {
		panic("settings: not declared, or of another type: " + name)
	}
	logx.Event(context.Background(), "settings.undeclared", logx.ErrorKind("undeclared"))
}

func get[T any](s *Set, name string) T {
	s.mu.RLock()
	d, ok := s.defs[name]
	value := d.Default
	if st, read := s.state[name]; read {
		value = st.value
	} else if name == AllowPrivate {
		value = false
	}
	s.mu.RUnlock()
	// The declared type, not the value, decides: a value of a secret is nil.
	v, right := d.Default.(T)
	if !ok || !right {
		undeclared(name)
		var zero T
		return zero
	}
	if now, is := value.(T); is {
		return now
	}
	return v
}

// Bool returns a setting of the type bool.
func (s *Set) Bool(name string) bool { return get[bool](s, name) }

// Int returns a setting of the type number.
func (s *Set) Int(name string) int64 { return int64(get[int](s, name)) }

// Text returns a setting of the type text.
func (s *Set) Text(name string) string { return get[string](s, name) }

// List returns a copy of a setting of the type list.
func (s *Set) List(name string) []string { return append([]string(nil), get[[]string](s, name)...) }

// Map returns a copy of a setting of the type map.
func (s *Set) Map(name string) map[string]string { return maps.Clone(get[map[string]string](s, name)) }

// OnChange calls f after the setting's value changed and can be read. It is called on the goroutine that reads the
// entry, so f does not block.
func (s *Set) OnChange(name string, f func()) {
	s.mu.Lock()
	_, ok := s.defs[name]
	if ok {
		s.onChange[name] = append(s.onChange[name], f)
	}
	s.mu.Unlock()
	if !ok {
		undeclared(name)
	}
}
