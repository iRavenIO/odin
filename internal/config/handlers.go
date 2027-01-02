package config

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/outbox"
	"github.com/iRavenIO/odin/internal/proof"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/settings"
)

const (
	// Changed is the subject that tells of a write.
	Changed = store.SettingChanged

	// finishWrite is how long what follows a write may take. A caller who goes away does not stop it.
	finishWrite = 15 * time.Second

	timeForm = "2006-01-02T15:04:05.000Z"
)

// Limits are what a value must keep to. A limit that is not set is null.
type Limits struct {
	Min      *float64 `json:"min"`
	Max      *float64 `json:"max"`
	Allowed  []string `json:"allowed"`
	Format   *string  `json:"format"`
	MaxItems *int     `json:"max_items"`
}

// Setting is a setting as the routes answer it. A secret's value and default are always null.
type Setting struct {
	Name      string          `json:"name"`
	Product   string          `json:"product"`
	Type      string          `json:"type"`
	Value     json.RawMessage `json:"value"`
	Default   json.RawMessage `json:"default"`
	Limits    Limits          `json:"limits"`
	WriteRole string          `json:"write_role"`
	Locked    bool            `json:"locked"`
	IsSet     bool            `json:"is_set"`
	Version   int64           `json:"version"`
	UpdatedBy *string         `json:"updated_by"`
	UpdatedAt *string         `json:"updated_at"`
}

// Change is the data of the event of a write. Only a number and a bool have Old and New. Of every other type LeftOut says
// that the values are not told, and of a secret nothing does. User is whose key it was, when a key made the change.
type Change struct {
	Name    string          `json:"name"`
	Version int64           `json:"version"`
	Old     json.RawMessage `json:"old,omitempty"`
	New     json.RawMessage `json:"new,omitempty"`
	LeftOut bool            `json:"left_out,omitempty"`
	User    string          `json:"user,omitempty"`
}

// view makes the answer of one setting. The version is that of the row, also when the row's value does not count,
// because that is the version a write must name.
func view(e publish.Effective, rows map[string]store.Row) Setting {
	d := e.Def
	out := Setting{Name: d.Name, Product: d.Product, Type: d.Type, Value: e.Value, Default: d.Default,
		Limits: Limits{Min: d.Min, Max: d.Max, Allowed: d.Allowed}, WriteRole: d.WriteRole, Locked: e.Locked, IsSet: e.IsSet}
	if d.Format != "" {
		out.Limits.Format = &d.Format
	}
	if d.MaxItems != 0 {
		out.Limits.MaxItems = &d.MaxItems
	}
	if d.Type == "secret" {
		out.Value, out.Default = nil, nil
	}
	if r, ok := rows[d.Name]; ok {
		at := time.UnixMilli(r.UpdatedAt).UTC().Format(timeForm)
		out.Version, out.UpdatedBy, out.UpdatedAt = r.Version, &r.UpdatedBy, &at
	}
	return out
}

// settings are a product's own settings, without those of the resources its entry also holds.
func (s *Service) settings(ctx context.Context, product string, rows map[string]store.Row) ([]Setting, error) {
	all, err := s.Publisher.Effective(ctx, product)
	if err != nil {
		return nil, err
	}
	out := []Setting{}
	for _, e := range all {
		if e.Def.Product == product {
			out = append(out, view(e, rows))
		}
	}
	return out, nil
}

func (s *Service) setting(ctx context.Context, def domain.Def) (Setting, error) {
	rows, err := s.Store.Values(ctx)
	if err != nil {
		return Setting{}, err
	}
	all, err := s.settings(ctx, def.Product, rows)
	if err != nil {
		return Setting{}, err
	}
	i := slices.IndexFunc(all, func(x Setting) bool { return x.Name == def.Name })
	if i < 0 {
		return Setting{}, errs.New("setting_unknown")
	}
	return all[i], nil
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	products := []string{r.URL.Query().Get("product")}
	if products[0] == "" {
		var err error
		if products, err = s.Store.Products(ctx); err != nil {
			return err
		}
	}
	rows, err := s.Store.Values(ctx)
	if err != nil {
		return err
	}
	out := []Setting{}
	c := credential.From(ctx)
	for _, p := range products {
		some, err := s.settings(ctx, p, rows)
		if err != nil {
			return err
		}
		for _, one := range some {
			if c.Role != authz.Manager || authz.HoldsFor(c, read, one.Name) {
				out = append(out, one)
			}
		}
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"settings": out})
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	if err := only(r, read); err != nil {
		return err
	}
	def, err := s.Store.Definition(r.Context(), r.PathValue("name"))
	if err != nil {
		return err
	}
	out, err := s.setting(r.Context(), def)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// only refuses a manager who does not hold the permission for the setting or the document of the path. It comes before
// every other check, so that a refusal says nothing about the thing.
func only(r *http.Request, permission string) error {
	c := credential.From(r.Context())
	if c.Role == authz.Manager && !authz.HoldsFor(c, permission, r.PathValue("name")) {
		return errs.New("forbidden")
	}
	return nil
}

// writable takes the first three steps of a write: the setting is declared, the deployment does not set it, and
// the caller's role reaches the setting's write role.
func (s *Service) writable(r *http.Request) (domain.Def, error) {
	if err := only(r, write); err != nil {
		return domain.Def{}, err
	}
	def, err := s.Store.Definition(r.Context(), r.PathValue("name"))
	if err != nil {
		return def, err
	}
	if s.Publisher.SetByDeployment(def.Name) {
		return def, errs.New("setting_locked")
	}
	// A manager holds the right for this very setting, so what an admin may write is open to them.
	role := credential.From(r.Context()).Role
	if role != "owner" && (def.WriteRole != "admin" || role != "admin" && role != authz.Manager) {
		return def, errs.New("forbidden")
	}
	return def, nil
}

// allowed checks the product's constraints against the values as they would be after the write.
func (s *Service) allowed(ctx context.Context, def domain.Def, value json.RawMessage) (old json.RawMessage, err error) {
	constraints, err := s.Store.Constraints(ctx, def.Product)
	if err != nil {
		return nil, err
	}
	all, err := s.Publisher.Effective(ctx, def.Product)
	if err != nil {
		return nil, err
	}
	values := map[string]json.RawMessage{}
	for _, e := range all {
		values[e.Def.Name] = e.Value
	}
	old, values[def.Name] = values[def.Name], value
	return old, domain.CheckConstraints(constraints, values)
}

// same tells whether a row holds the value that was sent. A secret is sealed anew each time, so its row is opened.
func (s *Service) same(ctx context.Context, def domain.Def, row store.Row, sent json.RawMessage) (bool, error) {
	if def.Type != "secret" {
		return row.Value == string(sent), nil
	}
	var text string
	if err := json.Unmarshal(sent, &text); err != nil {
		return false, domain.Invalid(def.Name, "type")
	}
	held, err := s.Publisher.OpenSecret(ctx, def.Name, row.Value)
	if err != nil {
		return false, err
	}
	defer clear(held)
	return subtle.ConstantTimeCompare(held, []byte(text)) == 1, nil
}

// repeated tells whether this write was already made: the row is the one it would have left. The version check
// stays as strict: one version further, by the same caller, with the same content.
func (s *Service) repeated(ctx context.Context, def domain.Def, value json.RawMessage, by string, ifVersion int64) (bool, error) {
	row, ok, err := s.Store.Value(ctx, def.Name)
	if err != nil || !ok || row.Version != ifVersion+1 || row.UpdatedBy != by {
		return false, err
	}
	return s.same(ctx, def, row, value)
}

// store writes a value and answers its event, or nothing when the write was already made.
func (s *Service) store(ctx context.Context, def domain.Def, old, value json.RawMessage, by queue.Actor, ifVersion int64) ([]queue.Message, error) {
	done, err := s.repeated(ctx, def, value, by.ID, ifVersion)
	if err != nil || done {
		return nil, err
	}
	event, err := s.changed(ctx, def, by, Change{Name: def.Name, Version: ifVersion + 1, Old: old, New: value})
	if err != nil {
		return nil, err
	}
	stored := string(value)
	if def.Type == "secret" {
		var text string
		if err := json.Unmarshal(value, &text); err != nil {
			return nil, domain.Invalid(def.Name, "type")
		}
		plain := []byte(text)
		defer clear(plain)
		if stored, err = s.Publisher.SealSecret(ctx, def.Name, plain); err != nil {
			return nil, err
		}
	}
	if err := s.Ledger.Changed(ctx, by, []ledger.Setting{{Name: def.Name, Secret: def.Type == "secret", Version: ifVersion + 1, Old: old, New: value}}, func() error {
		_, err := s.Store.Put(ctx, def.Name, stored, by.ID, ifVersion, event)
		return err
	}); err != nil {
		// Another copy of the program may have taken the same write in between.
		if done, again := s.repeated(ctx, def, value, by.ID, ifVersion); again == nil && done {
			return nil, nil
		}
		return nil, err
	}
	return []queue.Message{event}, nil
}

// changed is the event of a changed setting. It has the values of a number and a bool. A text can hold an address or a name,
// and the record of events keeps the message.
func (s *Service) changed(ctx context.Context, def domain.Def, by queue.Actor, change Change) (queue.Message, error) {
	if def.Type != "number" && def.Type != "bool" {
		change.Old, change.New, change.LeftOut = nil, nil, def.Type != "secret"
	}
	if c := credential.From(ctx); c.Kind == credential.Key {
		change.User = cmp.Or(c.User, c.Maker)
	}
	return s.Store.Event(Changed, by, change)
}

// send lets the events of a change go and sends them, with a few that waited. It comes after the change is in the
// cache, where the other services read it when they get the event.
func (s *Service) send(ctx context.Context, events []queue.Message) error {
	return outbox.After(ctx, s.Store, s.Queue, events)
}

// tell is send for a caller that is not told of a queue that is away: the change stands, and its events wait in the
// database.
func (s *Service) tell(ctx context.Context, events []queue.Message) {
	if err := s.send(ctx, events); err != nil {
		logx.Event(ctx, "events.waiting", logx.ErrorKind("queue"))
	}
}

// who is the caller as an event names it.
func who(ctx context.Context) queue.Actor {
	c := credential.From(ctx)
	return queue.Actor{Kind: string(c.Kind), ID: c.User}
}

func (s *Service) put(w http.ResponseWriter, r *http.Request) error {
	def, err := s.writable(r)
	if err != nil {
		return err
	}
	if strings.HasPrefix(def.Name, "odin.resource.") {
		// A resource is written whole, after its test, by PUT /odin/v1/resources/{name}. Here the test would be
		// passed by, and a stored password could be led to another host by changing the host alone.
		return errs.New("forbidden")
	}
	if err := s.proven(r, def.Name); err != nil {
		return err
	}
	var body struct {
		Value     json.RawMessage `json:"value"`
		IfVersion *int64          `json:"if_version"`
	}
	if err := httpx.Decode(r, &body, httpx.MaxBody); err != nil {
		return err
	}
	if body.Value == nil {
		return httpx.Invalid("value")
	}
	if body.IfVersion == nil || *body.IfVersion < 0 {
		return httpx.Invalid("if_version")
	}
	if err := domain.Validate(def, body.Value); err != nil {
		return err
	}
	var value bytes.Buffer
	if err := json.Compact(&value, body.Value); err != nil {
		return httpx.Invalid("value")
	}
	// Only now: a caller who sends the body slowly must not hold up the writes of others.
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.allowed(r.Context(), def, value.Bytes())
	if err != nil {
		return err
	}
	events, err := s.store(r.Context(), def, old, value.Bytes(), proof.Actor(credential.From(r.Context())), *body.IfVersion)
	if err != nil {
		return err
	}
	return s.answerWrite(w, r, def, events)
}

func (s *Service) remove(w http.ResponseWriter, r *http.Request) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	def, err := s.writable(r)
	if err != nil {
		return err
	}
	if strings.HasPrefix(def.Name, "odin.resource.") && !switchesOff(def.Name) {
		// Back to its default, a port or an encryption would change where the stored password is sent, without
		// a test.
		return errs.New("forbidden")
	}
	if err := s.proven(r, def.Name); err != nil {
		return err
	}
	ifVersion, err := strconv.ParseInt(r.URL.Query().Get("if_version"), 10, 64)
	if err != nil || ifVersion < 0 {
		return httpx.Invalid("if_version")
	}
	old, err := s.allowed(r.Context(), def, def.Default)
	if err != nil {
		return err
	}
	// No row is left, so the setting is at version 0.
	by := proof.Actor(credential.From(r.Context()))
	event, err := s.changed(r.Context(), def, by, Change{Name: def.Name, Old: old, New: def.Default})
	if err != nil {
		return err
	}
	told := []ledger.Setting{{Name: def.Name, Secret: def.Type == "secret", Old: old, New: def.Default}}
	if err := s.Ledger.Changed(r.Context(), by, told, func() error { return s.Store.Delete(r.Context(), def.Name, ifVersion, event) }); err != nil {
		return err
	}
	return s.answerWrite(w, r, def, []queue.Message{event})
}

// answerWrite publishes the entries that hold the setting and then sends the event, if this request changed something.
// A write that was sent again publishes the entries once more, which heals a first try that failed there.
func (s *Service) answerWrite(w http.ResponseWriter, r *http.Request, def domain.Def, events []queue.Message) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), finishWrite)
	defer cancel()
	published := s.republish(ctx, def)
	s.tell(ctx, events)
	if published != nil {
		return published
	}
	out, err := s.setting(ctx, def)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// republish writes the entry of the setting's product and, for a field of a resource or the switch for private
// addresses, of every product that needs it.
func (s *Service) republish(ctx context.Context, def domain.Def) error {
	if err := s.Publisher.Publish(ctx, def.Product); err != nil {
		return err
	}
	resource := "network"
	if def.Name != settings.AllowPrivate {
		rest, ok := strings.CutPrefix(def.Name, "odin.resource.")
		if !ok {
			return nil
		}
		resource, _, _ = strings.Cut(rest, ".")
	}
	products, err := s.Store.Products(ctx)
	if err != nil {
		return err
	}
	for _, p := range products {
		if p == def.Product {
			continue
		}
		needs, err := s.Store.Needs(ctx, p)
		if err != nil {
			return err
		}
		if slices.Contains(needs, resource) {
			if err := s.Publisher.Publish(ctx, p); err != nil {
				return err
			}
		}
	}
	return nil
}
