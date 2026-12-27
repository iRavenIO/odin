package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/sealer"
	"github.com/iRavenIO/odin/pkg/settings"
)

const (
	// setupBy is the author of what the command setup writes: the deployment, and no person.
	setupBy = "odin-setup"

	setupWait      = 5 * time.Minute
	setupPause     = time.Second
	setupLongPause = 15 * time.Second // Heimdall takes five tries a minute
	ownerTimeout   = 30 * time.Second
	ownerAnswer    = 1 << 16
	maxPlan        = 1 << 20
	maxSecret      = 1 << 16
	firstOwnerPath = "/heimdall/v1/install/first-owner"
	issuerPath     = "/heimdall"
	discoveryPath  = issuerPath + "/.well-known/openid-configuration"
)

var (
	errorCode  = regexp.MustCompile(`^[a-z][a-z_]{0,63}$`)
	setupActor = queue.Actor{Kind: credential.Internal, ID: setupBy}
)

// SecretFile names the file that holds a secret. It takes the place of the secret in the file of an installation.
type SecretFile struct {
	File string `json:"file"`
}

// Plan is the file of the command setup.
type Plan struct {
	Owner struct {
		Email       string     `json:"email"`
		DisplayName string     `json:"display_name"`
		Password    SecretFile `json:"password"`
	} `json:"owner"`
	// KeyServiceWarningRead stands for the tick of the owner in the installer.
	KeyServiceWarningRead bool                                  `json:"key_service_warning_read"`
	Resources             map[string]map[string]json.RawMessage `json:"resources"`
	Settings              map[string]json.RawMessage            `json:"settings"`

	// dir is where a relative name of a secret's file begins: the folder of the plan.
	dir string
}

// LoadPlan reads the file. A fault is told with the name of a field at most: somebody may have written a secret
// where it does not belong.
func LoadPlan(path string) (*Plan, error) {
	b, err := readBounded(path, maxPlan)
	if err != nil {
		return nil, errors.New("setup: the file of the installation cannot be read")
	}
	p := &Plan{dir: filepath.Dir(path)}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(p); err != nil {
		var wrong *json.UnmarshalTypeError
		if errors.As(err, &wrong) && wrong.Field != "" {
			return nil, fmt.Errorf("setup: the field %s of the file has the wrong type", wrong.Field)
		}
		return nil, errors.New("setup: the file of the installation is not JSON of the known fields")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("setup: the file of the installation holds more than one JSON value")
	}
	return p, nil
}

func readBounded(path string, most int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, most+1))
	if err == nil && int64(len(b)) > most {
		err = errors.New("the file is too large")
	}
	return b, err
}

// secret reads the file of a secret, without the line end an editor leaves. what is the field, for the refusal.
func (p *Plan) secret(what string, from SecretFile) (string, error) {
	if from.File == "" {
		return "", fmt.Errorf(`setup: %s needs {"file": "<name>"}, the file that holds the secret`, what)
	}
	path := from.File
	if !filepath.IsAbs(path) {
		path = filepath.Join(p.dir, path)
	}
	b, err := readBounded(path, maxSecret)
	if err != nil {
		return "", fmt.Errorf("setup: the file of the secret %s cannot be read", what)
	}
	defer clear(b)
	text := bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\n")), []byte("\r"))
	if len(text) == 0 || !utf8.Valid(text) {
		return "", fmt.Errorf("setup: the file of the secret %s is empty or not text", what)
	}
	return string(text), nil
}

// secretValue is the value of a secret field as a route would take it. A secret in the file itself is refused.
func (p *Plan) secretValue(name string, raw json.RawMessage) (json.RawMessage, error) {
	var from SecretFile
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&from) != nil {
		from = SecretFile{}
	}
	text, err := p.secret(name, from)
	if err != nil {
		return nil, err
	}
	return json.Marshal(text)
}

// Setup does the steps of the installer from the plan. It judges the whole plan before it makes the owner. While
// the installation is not finished it can run again, and then the plan wins; on an installed one it does nothing.
func (s *Service) Setup(ctx context.Context, p *Plan) error {
	row, err := s.awaitState(ctx, func(store.Installation) bool { return true })
	if err != nil {
		return fmt.Errorf("setup: the config service did not begin the installation: %w", err)
	}
	if row.State == install.Installed {
		// It writes nothing, but tells of the end once more if the run that made it could not.
		if err := s.complete(ctx, setupActor); err != nil {
			return told("the end of the installation", err)
		}
		return s.say("the installation is installed; nothing was changed")
	}
	if err := s.checkPlan(ctx, p); err != nil {
		return err
	}
	if row.State == install.Fresh {
		if err := s.setupOwner(ctx, p); err != nil {
			return err
		}
	}
	if err := s.say("owner: done"); err != nil {
		return err
	}
	if err := s.askAddress(ctx); err != nil {
		return told("the base address", err)
	}
	if err := s.setupKeyService(ctx); err != nil {
		return err
	}
	if err := s.say("base address and key service: done"); err != nil {
		return err
	}
	// Odin's own settings are first, because one of them says where the tests of the resources may connect to.
	products := map[string]map[string]json.RawMessage{"odin": {}}
	for name, value := range p.Settings {
		product, _, _ := strings.Cut(name, ".")
		if products[product] == nil {
			products[product] = map[string]json.RawMessage{}
		}
		products[product][name] = value
	}
	if err := s.setupSettings(ctx, p, "odin", products["odin"]); err != nil {
		return err
	}
	delete(products, "odin")
	allow, err := s.setting(ctx, domain.Def{Name: settings.AllowPrivate, Product: "odin"})
	if err != nil {
		return err
	}
	// The stored value: nothing follows the settings in this program.
	s.AllowPrivate = func() bool { return string(allow.Value) == "true" }
	for _, name := range order {
		if fields, ok := p.Resources[name]; ok {
			if err := s.setupResource(ctx, p, name, fields); err != nil {
				return err
			}
			if err := s.say(name + ": done"); err != nil {
				return err
			}
		}
	}
	for _, product := range slices.Sorted(maps.Keys(products)) {
		if err := s.setupSettings(ctx, p, product, products[product]); err != nil {
			return err
		}
	}
	if err := s.Store.Mark(ctx, stepBrand, true); err != nil {
		return err
	}
	if err := s.say("settings: done"); err != nil {
		return err
	}
	if err := s.complete(ctx, setupActor); err != nil {
		return told("the end of the installation", err)
	}
	return s.say("the installation is installed")
}

func (s *Service) say(line string) error {
	_, err := io.WriteString(s.Out, "odin setup: "+line+"\n")
	return err
}

// told adds to a refusal the details that hold a name or a rule, and never a value.
func told(what string, err error) error {
	var e *errs.Error
	if !errors.As(err, &e) {
		return fmt.Errorf("setup: %s: %w", what, err)
	}
	var more []string
	for _, key := range []string{"name", "field", "rule", "cause", "missing"} {
		if v, ok := e.Details[key]; ok {
			more = append(more, fmt.Sprintf("%s %v", key, v))
		}
	}
	if len(more) == 0 {
		return fmt.Errorf("setup: %s: %w", what, err)
	}
	return fmt.Errorf("setup: %s: %w (%s)", what, err, strings.Join(more, ", "))
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (s *Service) waiting(ctx context.Context) (context.Context, context.CancelFunc) {
	limit := s.SetupWait
	if limit == 0 {
		limit = setupWait
	}
	return context.WithTimeout(ctx, limit)
}

// awaitState waits for a row of the installation that is good.
func (s *Service) awaitState(ctx context.Context, good func(store.Installation) bool) (store.Installation, error) {
	ctx, cancel := s.waiting(ctx)
	defer cancel()
	for {
		row, ok, err := s.Store.Installation(ctx)
		if err != nil || ok && good(row) {
			return row, err
		}
		if err := pause(ctx, setupPause); err != nil {
			return row, err
		}
	}
}

// checkPlan judges what can be judged before anything is written, so that a fault of the file does not leave an
// installation with an owner and nothing else.
func (s *Service) checkPlan(ctx context.Context, p *Plan) error {
	refuse := func(format string, args ...any) error { return fmt.Errorf("setup: "+format, args...) }
	if p.Owner.Email == "" || p.Owner.DisplayName == "" {
		return refuse("owner needs email and display_name")
	}
	if _, err := p.secret("owner.password", p.Owner.Password); err != nil {
		return err
	}
	if !p.KeyServiceWarningRead {
		return refuse("key_service_warning_read must be true: without the data of the key service, or without the " +
			"secret that unseals it, nothing that was sealed can be opened again, so both must be kept safe")
	}
	locked := func(name string) bool { _, ok := s.Publisher.Locked[name]; return ok }
	for name, fields := range p.Resources {
		sh, ok := shapes[name]
		if !ok || sh.kind == boot {
			return refuse("there is no resource %s to set", quoted(name))
		}
		for field := range fields {
			if locked(full(name, field)) {
				return refuse("the deployment sets %s; the file cannot", full(name, field))
			}
		}
		if raw, ok := fields[sh.secret]; ok {
			if _, err := p.secretValue(full(name, sh.secret), raw); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{stepObjectStore, stepTraceStore} {
		_, given := p.Resources[name]
		if !given && slices.ContainsFunc(shapes[name].required, func(f string) bool { return !locked(full(name, f)) }) {
			return refuse("resources needs %s", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Settings)) {
		product, _, _ := strings.Cut(name, ".")
		switch {
		case !settingName.MatchString(name):
			return refuse("settings holds %s, which is no name of a setting", quoted(name))
		case strings.HasPrefix(name, "odin.resource."):
			return refuse("%s belongs under resources", name)
		case locked(name):
			return refuse("the deployment sets %s; the file cannot", name)
		case !s.on(product):
			return refuse("%s is of a product that is not on", name)
		}
	}
	needed := []string{"odin.brand.name"}
	if s.on(onlyWith[stepCapture]) {
		needed = append(needed, captureName)
	}
	for _, name := range needed {
		if _, ok := p.Settings[name]; !ok && !locked(name) {
			return refuse("settings needs %s", name)
		}
	}
	// A product that has declared its settings has its part judged now; of another it is judged when it has.
	declared, err := s.Store.Products(ctx)
	if err != nil {
		return err
	}
	for _, product := range declared {
		mine := map[string]json.RawMessage{}
		for name, value := range p.Settings {
			if strings.HasPrefix(name, product+".") {
				mine[name] = value
			}
		}
		if len(mine) > 0 {
			if _, err := s.judge(ctx, p, product, mine); err != nil {
				return err
			}
		}
	}
	return nil
}

// quoted shows a name only when it looks like one.
func quoted(name string) string {
	if len(name) > 64 || strings.ContainsFunc(name, func(r rune) bool { return (r < 'a' || r > 'z') && r != '_' && r != '.' }) {
		return "a key"
	}
	return name
}

// ownerAddress is the route of the first owner. The password and the setup code are not sent in the clear, but to
// this machine itself.
func (s *Service) ownerAddress() (address, origin string, err error) {
	u, err := url.Parse(s.BaseURL)
	if err != nil || u.Host == "" {
		return "", "", errors.New("setup: the base address is not an address")
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())) {
		return "", "", errors.New("setup: the base address is not https, and the owner's password is not sent in the clear")
	}
	return strings.TrimRight(s.BaseURL, "/") + firstOwnerPath, u.Scheme + "://" + u.Host, nil
}

// setupOwner makes the owner by Heimdall's route, as the first page of the installer does, with a setup code of its
// own that nobody sees. The code that was printed before is dead afterwards.
func (s *Service) setupOwner(ctx context.Context, p *Plan) error {
	address, origin, err := s.ownerAddress()
	if err != nil {
		return err
	}
	password, err := p.secret("owner.password", p.Owner.Password)
	if err != nil {
		return err
	}
	client := &http.Client{
		Timeout:       ownerTimeout,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	limited, cancel := s.waiting(ctx)
	defer cancel()
	// The password goes to nobody but this installation: whatever else answers at the address is not told it.
	for {
		status, own := s.answersHere(limited, client)
		if own {
			break
		}
		if pause(limited, setupPause) != nil {
			return fmt.Errorf("setup: this installation does not answer at its base address, so the owner's password was not sent: "+
				"last status %d; its name, certificate and way in must work first", status)
		}
	}
	var code string
	if err := s.replaceCode(ctx, func(c string) error { code = c; return nil }); err != nil {
		return err
	}
	body, err := json.Marshal(map[string]string{"setup_code": code, "email": p.Owner.Email,
		"display_name": p.Owner.DisplayName, "password": password})
	if err != nil {
		return errors.New("setup: the request for the owner cannot be written")
	}
	defer clear(body)
	for {
		status, refusal := askOwner(limited, client, address, origin, body)
		if status == http.StatusCreated || refusal == "owner_exists" {
			break
		}
		wait := setupPause
		switch status {
		case 0, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		case http.StatusTooManyRequests, http.StatusInternalServerError:
			wait = setupLongPause
		default:
			return fmt.Errorf("setup: the owner was refused: status %d %s", status, refusal)
		}
		if pause(limited, wait) != nil {
			return fmt.Errorf("setup: the route of the first owner gave no answer in time: last status %d %s", status, refusal)
		}
	}
	// Heimdall tells of the owner by a message, and the config service then leaves the state fresh.
	if _, err := s.awaitState(ctx, func(row store.Installation) bool { return row.State != install.Fresh }); err != nil {
		return fmt.Errorf("setup: the owner is made, but the installation did not take it: %w", err)
	}
	return nil
}

// answersHere asks the base address who it is. Heimdall of this installation names the same address as its issuer.
// Status 0 is that no answer came.
func (s *Service) answersHere(ctx context.Context, client *http.Client) (status int, own bool) {
	base := strings.TrimRight(s.BaseURL, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+discoveryPath, nil)
	if err != nil {
		return 0, false
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, false
	}
	defer func() { _ = res.Body.Close() }()
	var answer struct {
		Issuer string `json:"issuer"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, ownerAnswer)).Decode(&answer)
	return res.StatusCode, err == nil && res.StatusCode == http.StatusOK && answer.Issuer == base+issuerPath
}

// askOwner sends the request once. Status 0 is that no answer came. The refusal is the code of the error, and
// nothing else of the answer.
func askOwner(ctx context.Context, client *http.Client, address, origin string, body []byte) (status int, refusal string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return 0, ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	res, err := client.Do(req)
	if err != nil {
		return 0, ""
	}
	defer func() { _ = res.Body.Close() }()
	var answer struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.NewDecoder(io.LimitReader(res.Body, ownerAnswer)).Decode(&answer) == nil && errorCode.MatchString(answer.Error.Code) {
		refusal = answer.Error.Code
	}
	return res.StatusCode, refusal
}

// setupKeyService seals and opens a value, and records the warning as read, which the plan said.
func (s *Service) setupKeyService(ctx context.Context) error {
	cause := s.tryBoot(ctx, stepKeyService)
	s.keep(ctx, stepKeyService, cause, 0)
	if err := s.Store.Mark(ctx, factKeyTest, cause == ""); err != nil {
		return err
	}
	if cause != "" {
		return told("the key service", failed(cause))
	}
	return s.Store.Mark(ctx, stepWarning, true)
}

// setupResource tests a resource and saves it when the test passed, as its route does. A field the plan leaves out
// keeps its present value.
func (s *Service) setupResource(ctx context.Context, p *Plan, name string, given map[string]json.RawMessage) error {
	snap, err := s.snapshot(ctx, name)
	if err != nil {
		return err
	}
	secret, body := shapes[name].secret, maps.Clone(given)
	if raw, ok := body[secret]; ok {
		if body[secret], err = p.secretValue(full(name, secret), raw); err != nil {
			return err
		}
	}
	for field, e := range snap.fields {
		if _, ok := body[field]; !ok && !e.Locked && field != secret && field != conditionalName {
			body[field] = e.Value
		}
	}
	t, err := s.prepare(ctx, name, body, true)
	if err != nil {
		return told(name, err)
	}
	defer clear(t.secret)
	t.recipient = p.Owner.Email
	notes, cause, err := s.try(ctx, t)
	if err != nil {
		return told(name, err)
	}
	if cause != "" {
		return told(name, failed(cause))
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishWrite)
	defer cancel()
	changes, err := s.save(ctx, t, notes, setupBy)
	if err != nil {
		return told(name, err)
	}
	if err := s.republish(ctx, domain.Def{Name: full(name, ""), Product: "odin"}); err != nil {
		return err
	}
	s.tellResource(ctx, name, changes, setupActor)
	now, err := s.snapshot(ctx, name)
	if err != nil {
		return err
	}
	s.keep(ctx, name, "", now.total())
	return nil
}

// planned is a setting of the plan with its definition, and its value as a route would take it.
type planned struct {
	def   domain.Def
	old   json.RawMessage
	value json.RawMessage
}

// judge checks the plan's values of a product that has declared its settings, each by its definition and all
// together by the product's constraints. No refusal holds a value.
func (s *Service) judge(ctx context.Context, p *Plan, product string, values map[string]json.RawMessage) ([]planned, error) {
	defs, err := s.Store.Definitions(ctx, product)
	if err != nil {
		return nil, err
	}
	constraints, err := s.Store.Constraints(ctx, product)
	if err != nil {
		return nil, err
	}
	present, err := s.Publisher.Effective(ctx, product)
	if err != nil {
		return nil, err
	}
	after := map[string]json.RawMessage{}
	for _, e := range present {
		after[e.Def.Name] = e.Value
	}
	var out []planned
	for _, name := range slices.Sorted(maps.Keys(values)) {
		i := slices.IndexFunc(defs, func(d domain.Def) bool { return d.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("setup: %s has no setting %s", product, name)
		}
		one := planned{def: defs[i], old: after[name], value: values[name]}
		one.def.Product = product
		if one.def.Type == "secret" {
			if one.value, err = p.secretValue(name, one.value); err != nil {
				return nil, err
			}
		}
		if err := domain.Validate(one.def, one.value); err != nil {
			return nil, told("a setting", err)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, one.value); err != nil {
			return nil, told("a setting", domain.Invalid(name, "type"))
		}
		one.value = compact.Bytes()
		after[name] = one.value
		out = append(out, one)
	}
	if err := domain.CheckConstraints(constraints, after); err != nil {
		return nil, told("the settings of "+product, err)
	}
	return out, nil
}

// setupSettings writes the plan's settings of one product in one transaction, so that their order does not matter
// to a constraint. A value that is stored already is not written again.
func (s *Service) setupSettings(ctx context.Context, p *Plan, product string, values map[string]json.RawMessage) error {
	if len(values) == 0 {
		return nil
	}
	if err := s.awaitDeclared(ctx, product); err != nil {
		return err
	}
	all, err := s.judge(ctx, p, product, values)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishWrite)
	defer cancel()
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.Store.Values(ctx)
	if err != nil {
		return err
	}
	var (
		writes  []store.Write
		changes []Change
	)
	for _, one := range all {
		row, written := rows[one.def.Name]
		if written {
			same, err := s.same(ctx, one.def, row, one.value)
			if err != nil && !errors.Is(err, sealer.ErrOpen) {
				return err
			}
			if same {
				continue
			}
		}
		w := store.Write{Name: one.def.Name, Value: string(one.value), IfVersion: row.Version}
		change := Change{Name: w.Name, Version: row.Version + 1, Old: one.old, New: one.value}
		if one.def.Type == "secret" {
			change.Old, change.New = nil, nil
			var text string
			if json.Unmarshal(one.value, &text) != nil {
				return told("a setting", domain.Invalid(w.Name, "type"))
			}
			plain := []byte(text)
			w.Value, err = s.Publisher.SealSecret(ctx, w.Name, plain)
			clear(plain)
			if err != nil {
				return err
			}
		}
		writes, changes = append(writes, w), append(changes, change)
	}
	if len(writes) > 0 {
		if err := s.Store.PutAll(ctx, writes, setupBy); err != nil {
			return fmt.Errorf("setup: the settings of %s: %w", product, err)
		}
	}
	// Also when nothing was written: a run before this one may have ended between the write and this.
	def := domain.Def{Product: product}
	if _, ok := values[settings.AllowPrivate]; ok {
		def.Name = settings.AllowPrivate
	}
	if err := s.republish(ctx, def); err != nil {
		return err
	}
	for _, change := range changes {
		err = errors.Join(err, s.Queue.Publish(ctx, Changed, setupActor, announced(change)))
	}
	if err != nil {
		return s.say("the settings of " + product + " are written, but the queue did not take the news of it")
	}
	return nil
}

// awaitDeclared waits until a product has told its settings, which it does when it starts.
func (s *Service) awaitDeclared(ctx context.Context, product string) error {
	ctx, cancel := s.waiting(ctx)
	defer cancel()
	for {
		declared, err := s.Store.Products(ctx)
		if err != nil {
			return err
		}
		if slices.Contains(declared, product) {
			return nil
		}
		if pause(ctx, setupPause) != nil {
			return fmt.Errorf("setup: %s did not declare its settings in time; is it running?", product)
		}
	}
}
