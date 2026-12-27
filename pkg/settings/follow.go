package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/version"
)

const (
	// Form is the form of the entry odin:settings:<product> that this program knows.
	Form = 1
	form = Form

	settingChanged  = "odin.odin.setting.changed"
	resourceChanged = "odin.odin.resource.changed"

	maxText, maxItems, maxKeys = 2000, 50, 50
)

// bus is what Start needs of the queue. *queue.Conn is one.
type bus interface {
	Publish(ctx context.Context, subject string, actor queue.Actor, data any) error
	Follow(ctx context.Context, subject string, h func(queue.Message)) error
}

// state is what is held of a setting that the entry gave.
type state struct {
	value   any // nil for a secret
	sealed  string
	version int64
}

type declaredDef struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Default   any      `json:"default"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	Allowed   []string `json:"allowed,omitempty"`
	WriteRole string   `json:"write_role"`
	Format    string   `json:"format,omitempty"`
	MaxItems  int      `json:"max_items,omitempty"`
	Public    bool     `json:"public,omitempty"`
}

type declaration struct {
	Product     string        `json:"product"`
	Release     string        `json:"release"`
	Settings    []declaredDef `json:"settings"`
	Constraints []Constraint  `json:"constraints"`
	Resources   []string      `json:"resources"`
}

func (s *Set) declaration() declaration {
	d := declaration{Product: s.product, Release: version.Release, Settings: []declaredDef{},
		Constraints: append([]Constraint{}, s.constraints...), Resources: append([]string{}, s.needs...)}
	for _, x := range s.declared {
		def := declaredDef(x)
		if def.WriteRole == "" {
			// The config service refuses a declaration that names no role.
			def.WriteRole = "admin"
		}
		d.Settings = append(d.Settings, def)
	}
	return d
}

// Start declares the product's settings, reads its entry, and until ctx ends follows the changes and reads the
// entry again every 60 seconds. It does not wait for the entry: see Ready. Odin's own settings are declared by the
// config service, so nothing is published for them.
func (s *Set) Start(ctx context.Context, c cache.Client, q *queue.Conn) error {
	return s.start(ctx, c, q)
}

// Ready tells whether an entry has been read. A service is not ready before.
func (s *Set) Ready() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ready
}

func (s *Set) start(ctx context.Context, c cache.Client, q bus) error {
	kick := make(chan struct{}, 1)
	// Every copy of a service hears every change. A message that is lost is made good by the next read.
	for _, subject := range []string{settingChanged, resourceChanged} {
		if err := q.Follow(ctx, subject, func(m queue.Message) {
			s.hear(m)
			select {
			case kick <- struct{}{}:
			default:
			}
		}); err != nil {
			return err
		}
	}
	declare := func() bool {
		if s.product == "odin" {
			return true
		}
		err := q.Publish(ctx, "odin."+s.product+".settings.declared", queue.Actor{}, s.declaration())
		if err != nil && ctx.Err() == nil {
			logx.Event(ctx, "settings.not_declared", logx.ErrorKind("queue"))
		}
		return err == nil
	}
	// A declaration that does not get through is sent again, apart from the reading of the entry.
	if !declare() {
		go func() {
			again := time.NewTicker(s.retry)
			defer again.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-again.C:
					if declare() {
						return
					}
				}
			}
		}()
	}
	s.read(ctx, c, false)
	go func() {
		wait := func() time.Duration {
			if s.Ready() {
				return s.every
			}
			return s.retry
		}
		next := time.NewTimer(wait())
		sweep := time.NewTicker(time.Second)
		defer next.Stop()
		defer sweep.Stop()
		defer s.forget(0)
		for {
			select {
			case <-ctx.Done():
				return
			case <-kick:
				s.read(ctx, c, false)
			case <-next.C:
				s.read(ctx, c, true)
				next.Reset(wait())
			case <-sweep.C:
				s.forget(holdFor - time.Second)
			}
		}
	}()
	return nil
}

// hear notes what a change message tells: the version to expect, and that a secret held is old.
func (s *Set) hear(m queue.Message) {
	var change struct {
		Name     string `json:"name"`
		Version  int64  `json:"version"`
		Resource string `json:"resource"`
	}
	if json.Unmarshal(m.Data, &change) != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.defs[change.Name]; ok {
		s.announced[change.Name] = change.Version
		s.drop(change.Name)
	}
	if change.Resource != "" {
		for name := range s.plain {
			if strings.HasPrefix(name, "odin.resource."+change.Resource+".") {
				s.drop(name)
			}
		}
	}
}

// read takes the entry from the cache. Whatever is wrong with it, or with the cache, the values held stay.
func (s *Set) read(ctx context.Context, c cache.Client, periodic bool) {
	refused := func(kind logx.Word) {
		if ctx.Err() == nil {
			logx.Event(ctx, "settings.entry_not_read", logx.ErrorKind(kind))
		}
	}
	raw, found, err := c.Get(ctx, cache.Key("odin", "settings", s.product))
	switch {
	case err != nil:
		refused("cache")
		return
	case !found:
		refused("missing")
		return
	}
	var entry struct {
		V      int `json:"v"`
		Values map[string]struct {
			Value   json.RawMessage `json:"value"`
			Version int64           `json:"version"`
		} `json:"values"`
	}
	// The form is read first: another form may not parse as this one.
	var head struct {
		V int `json:"v"`
	}
	if json.Unmarshal([]byte(raw), &head) != nil {
		refused("damaged")
		return
	}
	if head.V != form {
		refused("form")
		return
	}
	if json.Unmarshal([]byte(raw), &entry) != nil || entry.Values == nil {
		refused("damaged")
		return
	}

	var changed []string
	var calls []func()
	s.mu.Lock()
	for name, d := range s.defs {
		v, ok := entry.Values[name]
		if !ok {
			continue
		}
		now, ok := decode(d, v.Value)
		if !ok {
			// The name is one the program declares, so it is a fixed word. The value is never written.
			logx.Event(ctx, "settings.value_ignored", logx.Code(logx.Word(name)), logx.ErrorKind("invalid"))
			continue
		}
		now.version = v.Version
		was, held := s.state[name]
		told, announced := s.announced[name]
		if announced && told == now.version {
			delete(s.announced, name)
		} else if held && now.version > 0 && now.version < was.version {
			// Older than what is held: a slow writer, or a value set back and written anew while its messages were
			// lost. Only the second lasts until the next periodic read.
			seen, twice := s.suspect[name]
			if !periodic || !twice || seen != now.version {
				if periodic {
					s.suspect[name] = now.version
				}
				continue
			}
		}
		delete(s.suspect, name)
		if !held {
			was = state{value: d.Default}
		}
		different := !reflect.DeepEqual(was.value, now.value)
		if d.Type == "secret" {
			if was.sealed != now.sealed {
				s.drop(name)
			}
			// The same secret may be sealed anew by another copy of the config service, so the sealed text alone
			// does not say that it changed.
			different = (was.sealed == "") != (now.sealed == "") || was.version != now.version ||
				(announced && told == now.version && was.sealed != now.sealed)
		}
		s.state[name] = now
		if different {
			changed = append(changed, name)
		}
	}
	s.ready = true
	slices.Sort(changed)
	for _, name := range changed {
		calls = append(calls, s.onChange[name]...)
	}
	s.mu.Unlock()

	for _, f := range calls {
		call(ctx, f)
	}
}

func call(ctx context.Context, f func()) {
	defer func() {
		if recover() != nil {
			logx.Event(ctx, "settings.callback_panicked", logx.ErrorKind("panic"))
		}
	}()
	f()
}

// decode reads a value of the entry as the declared type.
func decode(d Def, raw json.RawMessage) (state, bool) {
	null := string(raw) == "null" || len(raw) == 0
	if d.Type == "secret" {
		if null {
			return state{}, true
		}
		var v struct {
			Sealed string `json:"sealed"`
		}
		ok := json.Unmarshal(raw, &v) == nil && v.Sealed != ""
		return state{sealed: v.Sealed}, ok
	}
	if null {
		return state{}, false
	}
	if (d.Type == "list" || d.Type == "map") && bytes.Contains(raw, []byte("null")) && holdsNull(raw) {
		return state{}, false
	}
	word := func(w string) bool { return utf8.RuneCountInString(w) <= maxText }
	allowed := func(w string) bool { return word(w) && (len(d.Allowed) == 0 || slices.Contains(d.Allowed, w)) }
	var (
		value any
		ok    bool
	)
	switch d.Type {
	case "bool":
		var v bool
		ok = json.Unmarshal(raw, &v) == nil
		value = v
	case "number":
		var v int
		ok = json.Unmarshal(raw, &v) == nil && (d.Min == nil || float64(v) >= *d.Min) && (d.Max == nil || float64(v) <= *d.Max)
		value = v
	case "text":
		var v string
		ok = json.Unmarshal(raw, &v) == nil && allowed(v)
		value = v
	case "list":
		var v []string
		most := d.MaxItems
		if most == 0 {
			most = maxItems
		}
		ok = json.Unmarshal(raw, &v) == nil && len(v) <= most && !slices.ContainsFunc(v, func(w string) bool { return !allowed(w) })
		value = v
	case "map":
		var v map[string]string
		ok = json.Unmarshal(raw, &v) == nil && len(v) <= maxKeys
		for k, w := range v {
			ok = ok && word(k) && word(w)
		}
		value = v
	}
	return state{value: value}, ok
}

func holdsNull(raw json.RawMessage) bool {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	switch x := v.(type) {
	case []any:
		return slices.Contains(x, nil)
	case map[string]any:
		for _, w := range x {
			if w == nil {
				return true
			}
		}
	}
	return false
}
