package config

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/mail"
	"github.com/iRavenIO/odin/internal/proof"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/settings"
)

const (
	// ResourceChanged is the subject that tells of a saved resource.
	ResourceChanged = "odin.odin.resource.changed"

	allowPrivateName = settings.AllowPrivate
	conditionalName  = "conditional_writes"
	mailKey          = "odin-mail-address"
	boot             = "boot"
	editable         = "setting"
)

// MailAAD is the place of the address in heimdall:mail:<user id>. Heimdall seals it for this place.
func MailAAD(user string) string { return "heimdall/mail/" + user + "/address" }

// Resource is a resource as the routes answer it.
type Resource struct {
	Name     string         `json:"name"`
	Kind     string         `json:"kind"`
	Fields   map[string]any `json:"fields"`
	Status   string         `json:"status"`
	LastTest *LastTest      `json:"last_test"`
}

// LastTest is how the last test of the values in use ended.
type LastTest struct {
	At    string `json:"at"`
	OK    bool   `json:"ok"`
	Cause string `json:"cause,omitempty"`
}

// kept is a LastTest in the cache, with the versions of the values it was made of.
type kept struct {
	LastTest
	Versions int64 `json:"versions"`
}

// what a resource is made of: the names of its settings, those without which it is unset, and its secret.
type shape struct {
	kind     string
	required []string
	secret   string
}

var (
	order  = []string{"object_store", "trace_store", "mail", "key_service", "rqlite", "cache", "queue"}
	shapes = map[string]shape{
		"object_store": {editable, []string{"endpoint", "bucket", "access_key", "secret_key"}, "secret_key"},
		"trace_store":  {editable, []string{"endpoint"}, "password"},
		"mail":         {editable, []string{"host", "from_address"}, "password"},
		"key_service":  {kind: boot}, "rqlite": {kind: boot}, "cache": {kind: boot}, "queue": {kind: boot},
	}
)

// snapshot is a resource as it is stored now: what wins for each field, and the versions of the rows.
type snapshot struct {
	name         string
	fields       map[string]publish.Effective // by field
	versions     map[string]int64             // of the rows, by field
	rows         map[string]store.Row
	allowPrivate bool
}

func full(resource, field string) string { return "odin.resource." + resource + "." + field }

// switchesOff tells whether taking this setting back to its default switches its resource off: it is the field
// that names where the resource is, the first of those without which it is unset.
func switchesOff(name string) bool {
	for resource, sh := range shapes {
		if len(sh.required) > 0 && name == full(resource, sh.required[0]) {
			return true
		}
	}
	return false
}

func (s *Service) snapshot(ctx context.Context, name string) (snapshot, error) {
	rows, err := s.Store.Values(ctx)
	if err != nil {
		return snapshot{}, err
	}
	all, err := s.Publisher.Effective(ctx, "odin")
	if err != nil {
		return snapshot{}, err
	}
	out := snapshot{name: name, fields: map[string]publish.Effective{}, versions: map[string]int64{}, rows: rows}
	if s.AllowPrivate != nil {
		out.allowPrivate = s.AllowPrivate()
	}
	for _, e := range all {
		if field, ok := strings.CutPrefix(e.Def.Name, full(name, "")); ok {
			out.fields[field] = e
			out.versions[field] = rows[e.Def.Name].Version
		}
	}
	return out, nil
}

func (s snapshot) total() (n int64) {
	for _, v := range s.versions {
		n += v
	}
	return n
}

// failedTest is the one cause of everybody but the owner: with the exact one, the test of a resource would
// tell which hosts of the private network answer.
const failedTest = "failed"

// owns tells whether the caller may save resources, which only the owner may.
func owns(ctx context.Context) bool {
	return authz.Rule{Permission: save}.Decide(credential.From(ctx)) == nil
}

// seen is the cause as this caller may see it.
func seen(ctx context.Context, cause string) string {
	if owns(ctx) {
		return cause
	}
	return failedTest
}

// hold lets the failure of a test be known to another than the owner only after the longest time a test may
// take, so that the time tells no more than the cause. A caller who goes away does not end the wait, or what is
// kept of the test would tell the time.
func (s *Service) hold(ctx context.Context, cause string, started time.Time) {
	if cause == "" || owns(ctx) {
		return
	}
	wait := s.Tests.Bound() - s.now().Sub(started)
	if s.pause != nil {
		s.pause(wait)
		return
	}
	time.Sleep(wait)
}

func testKey(name string) string { return cache.Key("odin", "resource_test", name) }

// keep remembers how the test of the stored values ended. A cache that does not answer loses only that.
func (s *Service) keep(ctx context.Context, name, cause string, versions int64) {
	at := s.now().UTC().Format(timeForm)
	b, err := json.Marshal(kept{LastTest{At: at, OK: cause == "", Cause: cause}, versions})
	if err == nil {
		err = s.Cache.Set(context.WithoutCancel(ctx), testKey(name), string(b), 0)
	}
	if err != nil {
		logx.Event(ctx, "resources.test_not_kept", logx.ErrorKind("cache"))
	}
}

func (s *Service) now() time.Time { return s.Store.Clock.Now() }

func (s *Service) resource(ctx context.Context, name string) (Resource, error) {
	sh := shapes[name]
	out := Resource{Name: name, Kind: sh.kind, Fields: map[string]any{}, Status: "ok"}
	versions := int64(0)
	if sh.kind == boot {
		b := s.Tests.Boot
		switch name {
		case "key_service":
			out.Fields = map[string]any{"address": resources.Redact(b.KeyURL), "role": b.KeyRole}
		case "rqlite":
			out.Fields["address"] = resources.Redact(b.DBURL)
		case "cache":
			out.Fields["address"] = resources.Redact(b.CacheURL)
		case "queue":
			out.Fields["address"] = resources.Redact(b.QueueURL)
		}
	} else {
		snap, err := s.snapshot(ctx, name)
		if err != nil {
			return out, err
		}
		versions = snap.total()
		for field, e := range snap.fields {
			switch {
			case e.Def.Type == "secret":
				out.Fields[field] = map[string]bool{"is_set": e.IsSet}
			default:
				out.Fields[field] = e.Value
			}
			if slices.Contains(sh.required, field) && (!e.IsSet || string(e.Value) == `""`) {
				out.Status = "unset"
			}
		}
	}
	raw, ok, err := s.Cache.Get(ctx, testKey(name))
	if err != nil {
		return out, err
	}
	var last kept
	// A test of values that are no longer in use says nothing about these.
	if ok && json.Unmarshal([]byte(raw), &last) == nil && last.Versions == versions && out.Status != "unset" {
		if !last.OK {
			last.Cause = seen(ctx, last.Cause)
		}
		out.LastTest = &last.LastTest
		if !last.OK {
			out.Status = "failing"
		}
	}
	return out, nil
}

func (s *Service) listResources(w http.ResponseWriter, r *http.Request) error {
	out := []Resource{}
	for _, name := range order {
		one, err := s.resource(r.Context(), name)
		if err != nil {
			return err
		}
		out = append(out, one)
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"resources": out})
}

// trial is what a test or a save works with: the stored values with those of the request in their place.
type trial struct {
	snapshot
	sent    map[string]json.RawMessage // the fields of the request, compacted
	values  map[string]json.RawMessage // every field but the secret
	secret  []byte                     // nil when there is none
	changed bool                       // the request differs from what is stored
	// recipient is where the test of mail writes to; "" is the caller.
	recipient string
}

func (t *trial) text(field string) string {
	var v string
	_ = json.Unmarshal(t.values[field], &v)
	return v
}

func (t *trial) flag(field string) bool { return string(t.values[field]) == "true" }

// destination is where the secret of these values would go, and how protected. Equal texts are the same place.
func destination(name string, values map[string]json.RawMessage) string {
	t := &trial{values: values}
	switch name {
	case "object_store":
		u, err := url.Parse(t.text("endpoint"))
		if err != nil {
			return "?" + t.text("endpoint")
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		out := u.Scheme + "|" + u.Hostname() + "|" + port
		if !t.flag("path_style") {
			// The bucket is then part of the host's name.
			out += "|" + t.text("bucket")
		}
		return out
	case "trace_store":
		host, port, err := net.SplitHostPort(t.text("endpoint"))
		if err != nil {
			return "?" + t.text("endpoint")
		}
		return host + "|" + port + "|" + string(values["secure"])
	}
	return t.text("host") + "|" + string(values["port"]) + "|" + t.text("encryption")
}

// prepare reads the request over what is stored. It is where a stored secret is kept from going elsewhere: it is
// used only for the place, the port and the protection it is stored for. A locked field takes no other value.
// With save, every field must be there but the secret, and no locked one.
func (s *Service) prepare(ctx context.Context, name string, body map[string]json.RawMessage, save bool) (*trial, error) {
	snap, err := s.snapshot(ctx, name)
	if err != nil {
		return nil, err
	}
	t := &trial{snapshot: snap, sent: map[string]json.RawMessage{}, values: map[string]json.RawMessage{}}
	secret := shapes[name].secret
	for field := range body {
		if _, ok := snap.fields[field]; !ok {
			return nil, httpx.Invalid(field)
		}
	}
	stored := map[string]json.RawMessage{}
	var sentSecret bool
	for field, e := range snap.fields {
		raw, sent := body[field]
		if field != secret {
			stored[field], t.values[field] = e.Value, e.Value
		}
		// The test sets this one.
		if field == conditionalName {
			continue
		}
		if !sent {
			if save && !e.Locked && field != secret {
				return nil, httpx.Invalid(field)
			}
			continue
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return nil, httpx.Invalid(field)
		}
		value := json.RawMessage(compact.Bytes())
		if e.Locked && (save || field == secret || !sameJSON(value, e.Value)) {
			return nil, errs.New("setting_locked", map[string]any{"name": e.Def.Name})
		}
		if err := domain.Validate(e.Def, value); err != nil {
			return nil, err
		}
		t.sent[field] = value
		if field == secret {
			var text string
			if err := json.Unmarshal(value, &text); err != nil {
				return nil, domain.Invalid(e.Def.Name, "type")
			}
			t.secret, sentSecret, t.changed = []byte(text), true, true
		} else {
			t.values[field] = value
			t.changed = t.changed || !sameJSON(value, e.Value)
		}
	}
	held := snap.fields[secret]
	if !sentSecret && held.IsSet {
		if destination(name, t.values) != destination(name, stored) {
			return nil, httpx.Invalid(secret)
		}
		if held.Locked {
			var text string
			if json.Unmarshal(held.Value, &text) != nil {
				return nil, errors.New("config: a locked secret is not a text")
			}
			t.secret = []byte(text)
		} else if t.secret, err = s.Publisher.OpenSecret(ctx, held.Def.Name, string(held.Value)); err != nil {
			return nil, err
		}
	}
	return t, nil
}

func sameJSON(a, b json.RawMessage) bool {
	var x, y bytes.Buffer
	return json.Compact(&x, a) == nil && json.Compact(&y, b) == nil && bytes.Equal(x.Bytes(), y.Bytes())
}

// recipient is the caller's own address, from the record Heimdall publishes. "" is that there is none.
func (s *Service) recipient(ctx context.Context) (string, error) {
	user := credential.From(ctx).User
	if user == "" {
		return "", nil
	}
	raw, ok, err := s.Cache.Get(ctx, cache.Key("heimdall", "mail", user))
	if err != nil || !ok {
		return "", err
	}
	var record struct {
		Sealed string `json:"address_sealed"`
	}
	if json.Unmarshal([]byte(raw), &record) != nil || record.Sealed == "" {
		return "", nil
	}
	b, err := s.Publisher.Sealer.Open(ctx, mailKey, record.Sealed, MailAAD(user))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func failed(cause string, more ...string) error {
	details := map[string]any{"cause": cause}
	if len(more) > 0 {
		details["field"] = more[0]
	}
	return errs.New("resource_test_failed", details)
}

// try runs the resource's test on the values. notes is what a passed test found out.
func (s *Service) try(ctx context.Context, t *trial) (notes map[string]any, cause string, err error) {
	notes = map[string]any{}
	switch t.name {
	case "object_store":
		var conditional bool
		conditional, cause = s.Tests.ObjectStore(ctx, s.Store.Tenant, resources.ObjectStore{
			Endpoint: t.text("endpoint"), Region: t.text("region"), Bucket: t.text("bucket"), AccessKey: t.text("access_key"),
			SecretKey: t.secret, PathStyle: t.flag("path_style")}, t.allowPrivate)
		if cause == "" {
			notes[conditionalName] = conditional
		}
	case "trace_store":
		cause = s.Tests.TraceStore(ctx, resources.TraceStore{Endpoint: t.text("endpoint"),
			User: t.text("user"), Password: t.secret, Secure: t.flag("secure")}, t.allowPrivate)
	case "mail":
		var port int
		if err := json.Unmarshal(t.values["port"], &port); err != nil {
			return nil, "", domain.Invalid(full("mail", "port"), "type")
		}
		c := mail.Config{Host: t.text("host"), Port: port, User: t.text("user"), Encryption: t.text("encryption"),
			FromAddress: t.text("from_address"), FromName: t.text("from_name")}
		if c.User != "" {
			c.Password = t.secret
		}
		if c.Check() != nil {
			field := "from_name"
			if c.Encryption == mail.None && c.User != "" {
				field = "encryption"
			}
			return nil, "", domain.Invalid(full("mail", field), "format")
		}
		to := t.recipient
		if to == "" {
			if to, err = s.recipient(ctx); err != nil {
				return nil, "", err
			}
		}
		if to == "" {
			return nil, "", failed(resources.NoAddress, "recipient")
		}
		cause = s.Tests.Mail(ctx, c, to, t.allowPrivate)
	}
	return notes, cause, nil
}

func (s *Service) tryBoot(ctx context.Context, name string) string {
	switch name {
	case "key_service":
		return s.Tests.KeyService(ctx)
	case "rqlite":
		return s.Tests.RQLite(ctx)
	case "cache":
		return s.Tests.Cache(ctx)
	}
	return s.Tests.Queue(ctx)
}

func (s *Service) testResource(w http.ResponseWriter, r *http.Request) error {
	started := s.now()
	name := r.PathValue("name")
	sh, ok := shapes[name]
	if !ok {
		return errs.New("not_found")
	}
	var body map[string]json.RawMessage
	if err := httpx.Decode(r, &body, httpx.MaxBody); err != nil {
		return err
	}
	notes := map[string]any{}
	var cause string
	if sh.kind == boot {
		for field := range body {
			return httpx.Invalid(field)
		}
		cause = s.tryBoot(r.Context(), name)
		s.hold(r.Context(), cause, started)
		s.keep(r.Context(), name, cause, 0)
		if name == "key_service" {
			if err := s.Store.Mark(r.Context(), factKeyTest, cause == ""); err != nil {
				return err
			}
		}
	} else {
		t, err := s.prepare(r.Context(), name, body, false)
		if err != nil {
			return err
		}
		defer clear(t.secret)
		if notes, cause, err = s.try(r.Context(), t); err != nil {
			return err
		}
		s.hold(r.Context(), cause, started)
		if !t.changed {
			s.keep(r.Context(), name, cause, t.total())
		}
	}
	if cause != "" {
		return failed(seen(r.Context(), cause))
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"ok": true, "notes": notes})
}

// putResource tests and, only when the test passed, writes every field in one transaction, at the versions that
// were read before the test: of two saves at once one is refused, and their fields never mix.
func (s *Service) putResource(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	sh, ok := shapes[name]
	if !ok {
		return errs.New("not_found")
	}
	if sh.kind == boot {
		return errs.New("setting_locked")
	}
	if err := s.proven(r, full(name, sh.required[0])); err != nil {
		return err
	}
	var body map[string]json.RawMessage
	if err := httpx.Decode(r, &body, httpx.MaxBody); err != nil {
		return err
	}
	t, err := s.prepare(r.Context(), name, body, true)
	if err != nil {
		return err
	}
	defer clear(t.secret)
	notes, cause, err := s.try(r.Context(), t)
	if err != nil {
		return err
	}
	if cause != "" {
		return failed(cause)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), finishWrite)
	defer cancel()
	events, err := s.save(ctx, t, notes, proof.Actor(credential.From(r.Context())))
	if err != nil {
		return err
	}
	return s.answerResource(ctx, w, t, events)
}

// save writes the fields that are not locked, all of them or none, with an event for every field that changed, as a
// write of a setting has, and one for the resource. When nothing differs nothing is written, so that a request that is
// sent twice has the effect of once. It answers the events.
func (s *Service) save(ctx context.Context, t *trial, notes map[string]any, by queue.Actor) ([]queue.Message, error) {
	if v, ok := notes[conditionalName].(bool); ok && !t.fields[conditionalName].Locked {
		t.sent[conditionalName] = json.RawMessage("false")
		if v {
			t.sent[conditionalName] = json.RawMessage("true")
		}
	}
	names := make([]string, 0, len(t.fields))
	for field := range t.fields {
		names = append(names, field)
	}
	slices.Sort(names)
	var (
		writes []store.Write
		events []queue.Message
		told   []ledger.Setting
	)
	for _, field := range names {
		e := t.fields[field]
		row, written := t.rows[e.Def.Name]
		w := store.Write{Name: e.Def.Name, IfVersion: t.versions[field]}
		value, sent := t.sent[field]
		if sent {
			same := written && row.Value == string(value)
			change := Change{Name: e.Def.Name, Version: w.IfVersion + 1, Old: e.Value, New: value}
			w.Value = string(value)
			if e.Def.Type == "secret" {
				if written {
					held, err := s.Publisher.OpenSecret(ctx, e.Def.Name, row.Value)
					if err != nil && !errors.Is(err, sealer.ErrOpen) {
						return nil, err
					}
					same = err == nil && subtle.ConstantTimeCompare(held, t.secret) == 1
					clear(held)
				}
				sealed, err := s.Publisher.SealSecret(ctx, e.Def.Name, t.secret)
				if err != nil {
					return nil, err
				}
				w.Value = sealed
			}
			if !same {
				event, err := s.changed(ctx, e.Def, by, change)
				if err != nil {
					return nil, err
				}
				events = append(events, event)
				told = append(told, ledger.Setting{Name: e.Def.Name, Secret: e.Def.Type == "secret", Version: change.Version, Old: change.Old, New: change.New})
			}
		}
		writes = append(writes, w)
	}
	if len(events) == 0 {
		return nil, nil
	}
	event, err := s.Store.Event(ResourceChanged, by, map[string]string{"resource": t.name})
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	events = append(events, event)
	err = s.Ledger.Changed(ctx, by, told, func() error { return s.Store.PutAll(ctx, writes, by.ID, events...) })
	if errors.Is(err, store.ErrChanged) {
		rows, again := s.Store.Values(ctx)
		if again != nil {
			return nil, again
		}
		highest := int64(0)
		for _, w := range writes {
			highest = max(highest, rows[w.Name].Version)
		}
		return nil, errs.New("version_conflict", map[string]any{"version": highest})
	}
	return events, err
}

// answerResource publishes the entries that hold the resource and then sends the events, if something changed.
func (s *Service) answerResource(ctx context.Context, w http.ResponseWriter, t *trial, events []queue.Message) error {
	s.mu.Lock()
	published := s.republish(ctx, domain.Def{Name: full(t.name, ""), Product: "odin"})
	s.mu.Unlock()
	s.tell(ctx, events)
	if published != nil {
		return published
	}
	now, err := s.snapshot(ctx, t.name)
	if err != nil {
		return err
	}
	s.keep(ctx, t.name, "", now.total())
	out, err := s.resource(ctx, t.name)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
