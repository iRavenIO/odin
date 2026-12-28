package config

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/internal/upgrade"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/version"
)

const (
	// MemberChanged is the subject on which Heimdall tells of roles.
	MemberChanged = "odin.heimdall.member.changed"
	// InstallState is the subject that tells of a new state.
	InstallState = "odin.odin.install.state"

	codeAlphabet = "23456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	captureName  = "saga.capture"

	stepOwner, stepAddress, stepKeyService = "owner", "base_address", "key_service"
	stepObjectStore, stepTraceStore        = "object_store", "trace_store"
	stepCapture, stepMail, stepBrand       = "capture", "mail", "brand"
	stepProvider, stepWarning              = "first_provider", "key_service_warning"
	// factKeyTest is that the last test of the key service passed; the step needs the ticked warning too.
	factKeyTest = "key_service_test"

	pingLife    = 30 * time.Second
	pingTimeout = 10 * time.Second
	pingAnswer  = 1 << 10
)

var (
	stepOrder = []string{stepOwner, stepAddress, stepKeyService, stepObjectStore, stepTraceStore, stepCapture,
		stepMail, stepBrand, stepProvider}
	optional = []string{stepMail, stepProvider}
	// onlyWith names the product a step is for: without it there is no such step.
	onlyWith = map[string]string{stepCapture: "saga", stepProvider: "huginn"}
	// The logo for dark is optional and not here: a deployment that locked these three has the step done, and an
	// upgrade must not take that away.
	brandUses = []string{"odin.brand.name", "odin.brand.logo_url", "odin.brand.color"}
	pingName  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Step is one step of the installer, as the owner sees it.
type Step struct {
	Done   bool    `json:"done"`
	At     *string `json:"at"`
	Locked bool    `json:"locked"`
}

// Installation is the answer of GET /odin/v1/install. The last two are for the owner only.
type Installation struct {
	State           string          `json:"state"`
	Version         string          `json:"version"`
	Products        []string        `json:"products"`
	Steps           map[string]Step `json:"steps,omitempty"`
	RequiredMissing *[]string       `json:"required_missing,omitempty"`
	// Upgrade is for a member, while an upgrade runs.
	Upgrade *Upgrade `json:"upgrade,omitempty"`
}

// Upgrade is how far the running upgrade is: "roll" while services are replaced, "finish" while the finishing work
// runs.
type Upgrade struct {
	To        string              `json:"to"`
	Step      string              `json:"step"`
	Services  []upgrade.Service   `json:"services"`
	Finishing []upgrade.Finishing `json:"finishing"`
}

// newSetupCode makes 20 characters in five groups. The alphabet has 32 letters, which divides the 256 values of a
// byte, so every letter is as likely as every other.
func newSetupCode() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b) // it never fails: the program ends instead
	var out strings.Builder
	for i, v := range b {
		if i > 0 && i%4 == 0 {
			out.WriteByte('-')
		}
		out.WriteByte(codeAlphabet[int(v)%len(codeAlphabet)])
	}
	return out.String()
}

func (s *Service) printCode(code string) error {
	_, err := io.WriteString(s.Out, "odin setup code: "+code+"\n")
	return err
}

// Begin makes the row of a new installation and prints its setup code, once, by the one copy whose code the row
// holds. A restart finds the row and prints nothing. It then publishes what the other services read.
func (s *Service) Begin(ctx context.Context) error {
	row, ok, err := s.Store.Installation(ctx)
	if err != nil {
		return err
	}
	if !ok {
		code := newSetupCode()
		hash := install.HashSetupCode(code)
		if s.beforeCreate != nil {
			s.beforeCreate()
		}
		if err := s.Store.CreateInstallation(ctx, hash, version.Release); err != nil {
			return err
		}
		if row, ok, err = s.Store.Installation(ctx); err != nil {
			return err
		}
		if !ok {
			return errors.New("config: the database holds the installation of another tenant")
		}
		if row.CodeHash == hash {
			if err := s.printCode(code); err != nil {
				return err
			}
		}
	}
	return errors.Join(s.Publisher.Install(ctx), s.Publisher.Public(ctx))
}

// NewSetupCode replaces the unused code of a fresh installation and prints the new one.
func (s *Service) NewSetupCode(ctx context.Context) error {
	_, ok, err := s.Store.Installation(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return s.Begin(ctx)
	}
	return s.replaceCode(ctx, s.printCode)
}

// replaceCode gives a fresh installation another code, hands it to use and only then publishes its hash.
func (s *Service) replaceCode(ctx context.Context, use func(code string) error) error {
	row, ok, err := s.Store.Installation(ctx)
	if err != nil {
		return err
	}
	refused := errors.New("config: a setup code is replaced only while the installation is fresh")
	if !ok || row.State != install.Fresh || row.CodeUsedAt != 0 {
		return refused
	}
	code := newSetupCode()
	hash := install.HashSetupCode(code)
	if err := s.Store.ReplaceSetupCode(ctx, hash); err != nil {
		return err
	}
	if row, _, err = s.Store.Installation(ctx); err != nil {
		return err
	}
	if row.CodeHash != hash {
		return refused
	}
	if err := use(code); err != nil {
		return err
	}
	return s.Publisher.Install(ctx)
}

// announce tells of the state once. A try that failed is made again by whoever brought the state about.
func (s *Service) announce(ctx context.Context, state string, by queue.Actor) error {
	row, ok, err := s.Store.Installation(ctx)
	if err != nil || !ok || row.State != state {
		return err
	}
	marks, err := row.Marks()
	if err != nil {
		return err
	}
	if _, told := marks["told_"+state]; told {
		return nil
	}
	if err := s.Queue.Publish(ctx, InstallState, by, map[string]string{"state": state}); err != nil {
		return err
	}
	return s.Store.Mark(ctx, "told_"+state, true)
}

// HandleMember moves a fresh installation to setup when it gets its first owner. A later owner, another role and
// a message that comes again change nothing.
func (s *Service) HandleMember(ctx context.Context, m queue.Message) error {
	var d struct {
		User string `json:"user"`
		Role string `json:"role"`
	}
	if m.Type != strings.TrimPrefix(MemberChanged, "odin.") || json.Unmarshal(m.Data, &d) != nil {
		logx.Event(ctx, "install.member_refused", logx.ErrorKind("invalid"))
		return nil
	}
	if d.Role != "owner" || !strings.HasPrefix(d.User, "usr_") {
		return nil
	}
	if err := s.Store.TakeOwner(ctx); err != nil {
		return err
	}
	if err := s.Publisher.Install(ctx); err != nil {
		return err
	}
	return s.announce(ctx, install.Setup, queue.Actor{Kind: credential.User, ID: d.User})
}

// written is the value that wins for a setting of a step, without its default: the locked one, else the row's.
// An empty text and null are no value.
func (s *Service) written(rows map[string]store.Row, name string) (locked, set bool) {
	v := rows[name].Value
	if l, ok := s.Publisher.Locked[name]; ok {
		v, locked = string(l), true
	}
	return locked, v != "" && v != `""` && v != "null"
}

func stamp(at int64) *string {
	if at == 0 {
		return nil
	}
	out := time.UnixMilli(at).UTC().Format(timeForm)
	return &out
}

// products are those that are on. A publisher without a list has the default ones.
func (s *Service) products() []string {
	if len(s.Publisher.Products) == 0 {
		return install.Default
	}
	return s.Publisher.Products
}

func (s *Service) on(product string) bool { return slices.Contains(s.products(), product) }

// steps judges every step. judged are the rows the judgement rests on, for Finish.
func (s *Service) steps(row store.Installation, rows map[string]store.Row) (out map[string]Step, missing []string,
	judged map[string]string, err error) {
	marks, err := row.Marks()
	if err != nil {
		return nil, nil, nil, err
	}
	out, judged, missing = map[string]Step{}, map[string]string{}, []string{}
	// all says whether every one of the names has a value, whether all of them are locked, and when.
	all := func(names []string) Step {
		step, at := Step{Done: true, Locked: true}, int64(0)
		for _, name := range names {
			locked, set := s.written(rows, name)
			judged[name] = rows[name].Value
			step.Done, step.Locked = step.Done && set, step.Locked && locked
			at = max(at, rows[name].UpdatedAt)
		}
		step.Locked = step.Locked && step.Done
		if step.Done && !step.Locked {
			step.At = stamp(at)
		}
		return step
	}
	marked := func(names ...string) Step {
		at := int64(0)
		for _, name := range names {
			m, ok := marks[name]
			if !ok {
				return Step{}
			}
			at = max(at, m.At)
		}
		return Step{Done: true, At: stamp(at)}
	}
	for _, name := range stepOrder {
		if p, ok := onlyWith[name]; ok && !s.on(p) {
			continue
		}
		var step Step
		switch name {
		case stepOwner:
			if row.State != install.Fresh {
				step = Step{Done: true, At: stamp(row.CodeUsedAt)}
			}
		case stepAddress:
			step = marked(stepAddress)
		case stepKeyService:
			step = marked(factKeyTest, stepWarning)
		case stepObjectStore, stepTraceStore, stepMail:
			var names []string
			for _, field := range shapes[name].required {
				names = append(names, full(name, field))
			}
			step = all(names)
		case stepCapture:
			step = all([]string{captureName})
		case stepBrand:
			if !slices.ContainsFunc(brandUses, func(n string) bool { _, ok := s.Publisher.Locked[n]; return !ok }) {
				step = Step{Done: true, Locked: true}
			} else {
				step = marked(stepBrand)
			}
		}
		out[name] = step
		if !step.Done && !slices.Contains(optional, name) {
			missing = append(missing, name)
		}
	}
	// Mail never blocks, so a change of it does not undo a finish.
	for _, field := range shapes[stepMail].required {
		delete(judged, full(stepMail, field))
	}
	return out, missing, judged, nil
}

// current reads the row and judges the steps.
func (s *Service) current(ctx context.Context) (store.Installation, map[string]Step, []string, map[string]string, error) {
	row, ok, err := s.Store.Installation(ctx)
	if err == nil && !ok {
		err = errors.New("config: there is no row of the installation")
	}
	if err != nil {
		return row, nil, nil, nil, err
	}
	rows, err := s.Store.Values(ctx)
	if err != nil {
		return row, nil, nil, nil, err
	}
	steps, missing, judged, err := s.steps(row, rows)
	return row, steps, missing, judged, err
}

// owner refuses every caller but the signed-in owner, also a key that was given the owner's permission.
func owner(ctx context.Context) error {
	if c := credential.From(ctx); c.Kind != credential.User || c.Role != "owner" {
		return errs.New("forbidden")
	}
	return nil
}

func (s *Service) installation(w http.ResponseWriter, r *http.Request) error {
	row, steps, missing, _, err := s.current(r.Context())
	if err != nil {
		return err
	}
	out := Installation{State: row.State, Version: row.Version, Products: s.products()}
	if owner(r.Context()) == nil {
		out.Steps, out.RequiredMissing = steps, &missing
	}
	if c := credential.From(r.Context()); row.UpgradingTo != "" && c.Kind == credential.User && c.Role != "" {
		// What cannot be read is left out: the state of the installation matters more than the progress.
		if out.Upgrade, err = s.upgrading(r.Context(), row); err != nil {
			logx.Event(r.Context(), "upgrade.progress_not_read", logx.ErrorKind("store"))
		}
	}
	// The answer depends on who asks, so no cache on the way may keep it.
	w.Header().Set("Cache-Control", "no-store")
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Service) confirmStep(w http.ResponseWriter, r *http.Request) error {
	if err := owner(r.Context()); err != nil {
		return err
	}
	name := r.PathValue("step")
	if name != stepWarning && name != stepBrand {
		return errs.New("not_found")
	}
	var body struct {
		Done *bool `json:"done"`
	}
	if err := httpx.Decode(r, &body, httpx.MaxBody); err != nil {
		return err
	}
	if body.Done == nil || !*body.Done {
		return httpx.Invalid("done")
	}
	if err := s.Store.Mark(r.Context(), name, true); err != nil {
		return err
	}
	_, steps, _, _, err := s.current(r.Context())
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"steps": steps})
}

// finish moves to installed. The write holds only while what was judged is unchanged; otherwise it judges again.
// On an installed system it answers the same again.
func (s *Service) finish(w http.ResponseWriter, r *http.Request) error {
	if err := owner(r.Context()); err != nil {
		return err
	}
	by := queue.Actor{Kind: credential.User, ID: credential.From(r.Context()).User}
	if err := s.complete(r.Context(), by); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"state": install.Installed})
}

// complete does the work of finish for a caller who was judged before.
func (s *Service) complete(ctx context.Context, by queue.Actor) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishWrite)
	defer cancel()
	for try := 0; ; try++ {
		row, _, missing, judged, err := s.current(ctx)
		if err != nil {
			return err
		}
		if row.State == install.Installed {
			break
		}
		if len(missing) > 0 {
			return errs.New("install_step_missing", map[string]any{"missing": missing})
		}
		if try == 3 {
			return errs.New("version_conflict")
		}
		if s.beforeFinish != nil {
			s.beforeFinish()
		}
		if err := s.Store.Finish(ctx, row.Steps, judged); err != nil {
			return err
		}
	}
	if err := s.Publisher.Install(ctx); err != nil {
		return err
	}
	return s.announce(ctx, install.Installed, by)
}

func pingKey(n string) string { return cache.Key("odin", "ping", n) }

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// checkAddress asks this installation for a value through its public address. The address is the deployment's
// and not a person's, so netguard does not judge it: it may well be a private one. No redirect is followed, the
// answer is read up to a bound, and the refusal says only the cause.
func (s *Service) checkAddress(w http.ResponseWriter, r *http.Request) error {
	if err := owner(r.Context()); err != nil {
		return err
	}
	if err := s.askAddress(r.Context()); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) askAddress(ctx context.Context) error {
	n, value := random(), random()
	if err := s.Cache.Set(ctx, pingKey(n), value, pingLife); err != nil {
		return err
	}
	cause := s.reach(ctx, n, value)
	if err := s.Store.Mark(ctx, stepAddress, cause == ""); err != nil {
		return err
	}
	if cause != "" {
		return failed(cause)
	}
	return nil
}

func (s *Service) reach(ctx context.Context, n, value string) (cause string) {
	limit := s.CheckTimeout
	if limit == 0 {
		limit = pingTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	address := strings.TrimRight(s.BaseURL, "/") + "/odin/v1/install/ping?n=" + n
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return resources.NoAddress
	}
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	res, err := client.Do(req)
	if err != nil {
		var (
			timed  net.Error
			dialed *net.OpError
		)
		switch {
		case errors.As(err, &timed) && timed.Timeout():
			return resources.Timeout
		case errors.As(err, &dialed) && dialed.Op == "dial":
			return resources.NoAddress
		}
		return resources.Refused
	}
	defer func() { _ = res.Body.Close() }()
	var a struct {
		Value string `json:"value"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, pingAnswer)).Decode(&a)
	switch {
	case ctx.Err() != nil:
		return resources.Timeout
	case res.StatusCode != http.StatusOK || err != nil || subtle.ConstantTimeCompare([]byte(a.Value), []byte(value)) != 1:
		return resources.Refused
	}
	return ""
}

// ping answers the value kept for n. Only what has the form of such a name is looked up, and only under its
// prefix, so no other entry of the cache can be asked for.
func (s *Service) ping(w http.ResponseWriter, r *http.Request) error {
	n := r.URL.Query().Get("n")
	if !pingName.MatchString(n) {
		return errs.New("not_found")
	}
	value, ok, err := s.Cache.Get(r.Context(), pingKey(n))
	if err != nil {
		return err
	}
	if !ok {
		return errs.New("not_found")
	}
	w.Header().Set("Cache-Control", "no-store")
	return httpx.JSON(w, http.StatusOK, map[string]string{"value": value})
}

// upgrading is what a member is told about the upgrade that runs.
// progressLife is how long one look at the copies answers: any member may ask, and as often as the limit allows.
const progressLife = 5 * time.Second

type progress struct {
	mu   sync.Mutex
	at   time.Time
	of   string
	last *Upgrade
}

func (s *Service) upgrading(ctx context.Context, row store.Installation) (*Upgrade, error) {
	s.progress.mu.Lock()
	defer s.progress.mu.Unlock()
	of := row.UpgradingTo + row.Steps
	if s.progress.last != nil && s.progress.of == of && time.Since(s.progress.at) < progressLife {
		return s.progress.last, nil
	}
	out, err := s.lookAtUpgrade(ctx, row)
	if err != nil {
		return nil, err
	}
	s.progress.at, s.progress.of, s.progress.last = time.Now(), of, out
	return out, nil
}

func (s *Service) lookAtUpgrade(ctx context.Context, row store.Installation) (*Upgrade, error) {
	declared, err := s.Store.Declared(ctx)
	if err != nil {
		return nil, err
	}
	products := upgrade.Waited(declared, s.products())
	out := &Upgrade{To: row.UpgradingTo, Step: "roll", Finishing: []upgrade.Finishing{}}
	if out.Services, err = upgrade.Running(ctx, s.Cache, products, row.UpgradingTo); err != nil {
		return nil, err
	}
	marks, err := row.Upgrade()
	if err != nil {
		return nil, err
	}
	if marks.Finishing != nil && marks.Finishing.To == row.UpgradingTo {
		out.Step = "finish"
		out.Finishing, err = upgrade.Finished(ctx, s.Cache, products, row.UpgradingTo, marks.Finishing.At)
	}
	return out, err
}
