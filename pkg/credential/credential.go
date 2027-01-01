// Package credential finds out who is calling: from a token signed by Heimdall, or from a key that Heimdall
// has published. It asks no other service.
package credential

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
)

// The kinds of a caller.
const (
	Anonymous = "anonymous"
	User      = "user"
	Key       = "key"
	Internal  = "internal"
	// Run is the credential of one run of an agent or a program for one user. A route takes it only if its rule says so.
	Run = "run"
)

// OpenID is the scope of a sign-in. A rule whose UserScope it is takes no key.
const OpenID = "openid"

// The most scopes a token may carry, and the form of one.
const maxScopes = 20

var scopeForm = regexp.MustCompile(`^[a-z0-9._]{1,64}$`)

// RoleManager is the role that holds nothing but the rights in the token.
const RoleManager = "manager"

// The most rights that a token may name.
const maxRights = 20

// The most ways to sign in that a token may name.
const maxMethods = 10

// ActForUser is the scope a key needs to name a user with the header odin-user.
const ActForUser = "act_for_user"

const (
	ordinary       = "odin" // the audience of the tokens that every product takes
	internalClient = "odin-internal"
	maxToken       = 4096
	keyMemory      = 30 * time.Second
	ownKeyMemory   = 4 * time.Second // a user's own key: suspending the user removes the record, and nothing else says so
	revokedMemory  = 4 * time.Second // a revocation takes effect within 5 seconds, the reading of the entry included
	keySetLife     = time.Hour
	keySetRetry    = time.Minute
	keySetFirst    = 5 * time.Second // between two tries while no key was ever read
	keySetKept     = 24 * time.Hour
	usedLife       = 90000 * time.Second
	maxRemembered  = 20000
)

// Caller is who is calling.
type Caller struct {
	// Client is, for a token, the application that it was made for. For a key it is the key client (kcl_...) that the key
	// belongs to, which outlives the key, and empty without one. It never gives a permission.
	Tenant, Kind, User, Role, Client, Session, Key, RequestID string
	Groups, Scopes                                            []string
	Attrs                                                     map[string]string
	// App says that the user signed in to another application, which holds no more than the user allowed it on
	// the consent page: Scopes. Such a caller has no role.
	App bool
	// OwnApp says that the owner marked that application as the installation's own. It is true only with App. The id
	// of a client is public, so the mark proves little: it is for the user's own things and for data that every
	// signed-in user may read, never for a role.
	OwnApp bool
	// ActingRole is the role of the user that an installation key names with the header odin-user. Rules of a
	// product may read it. It never gives a permission: Role stays empty for every key.
	ActingRole string
	// Maker is, for a key, the user who made it, and empty where that is not known. It is for counting the keys of
	// one maker together and never gives a permission.
	Maker string
	// Rights are what the owner lets this one member do beyond the role: for a manager permissions, or a permission
	// for one thing behind a colon, and for another role the grants that the role allows. Package authz reads them
	// and says which count. Only a token with a role, of one of the platform's own applications, has them.
	Rights []string
	// The three below are only in a token of one of the platform's own applications, and never of a key. None gives a
	// permission.

	// IdentitiesChangedAt is since when somebody else may be able to sign in to the account: an identity of a sign-in
	// provider was added or removed, the password reset by a mailed link, or the account claimed. 1970 (Unix time 0) is
	// never. Nil is not known, also while Heimdall's database has no leader, and a service that decides by the time
	// refuses then. It does not rise when an administrator changes, switches or deletes a provider: the event
	// odin.heimdall.config.changed with the kind provider tells of that.
	IdentitiesChangedAt *time.Time
	// SignedInAt is when the person signed in, which a renewal of the token does not move. The zero time is not known,
	// which is not the same as long ago. A service that needs a recent sign-in refuses both and can say which it was. It
	// never takes the time of the token instead: that is the last renewal.
	SignedInAt time.Time
	// SaysSignedInAt is false for a token of a Heimdall that is too old to say it. A newer one writes null when it does
	// not know.
	SaysSignedInAt bool
	// AMR is how the person signed in: pwd, otp for a mailed code, passkey, sso for a provider, and mfa beside it when a
	// time-based code followed. Empty is not known. For an act that needs a second person a service refuses otp without
	// mfa, and also a confirmation that is older than IdentitiesChangedAt: one of the two is not enough.
	AMR []string
	// Run says for which run the credential was made, when Kind is Run. Such a caller acts for User, holds Scopes and
	// nothing else, and has no Role.
	Run RunOf
	// Audience is the one audience of the token when Config named another than odin, and empty otherwise. A handler that
	// must have such a token can make sure with it that it stands behind the right verifier.
	Audience string
}

// recent is how old a proof may be for a write that matters.
const recent = 10 * time.Minute

// Recent tells whether the person proved less than 10 minutes ago who they are.
func (c Caller) Recent(now time.Time) bool {
	return !c.SignedInAt.IsZero() && now.Sub(c.SignedInAt) < recent
}

type callerKey struct{}

// From returns the caller of the request. Before the middleware ran it is anonymous.
func From(ctx context.Context) Caller {
	if c, ok := ctx.Value(callerKey{}).(Caller); ok {
		return c
	}
	return Caller{Kind: Anonymous}
}

// With puts a caller into a context.
func With(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// Info gives the rate limits and the idempotency answers the caller in the form they need.
func Info(ctx context.Context) httpx.CallerInfo {
	c := From(ctx)
	i := httpx.CallerInfo{Kind: c.Kind, Subject: c.User, Key: c.Key}
	if c.App {
		i.App = c.Client
	}
	if c.Kind == Run {
		// A run shares the limits of its user. It shares no answer with them, and none with another run.
		i.App = c.Run.Service + "." + c.Run.ID
	}
	if c.Key != "" {
		// Two keys that act for one user do not share answers, nor does one key for two users.
		i.Subject = c.Key
		if c.User != "" {
			i.Subject += "+" + c.User
		}
	}
	return i
}

// Config is what the check needs to know of the installation.
type Config struct {
	BaseURL string // the installation's base address
	Tenant  string // the installation's tenant
	// Audience is the one audience whose tokens are accepted. Empty is odin, for the tokens that every product takes. With
	// another one only a token that was made for that audience alone passes, and it has to be of a person in one of the
	// platform's own applications: no key, no service, no other application and no anonymous call.
	Audience string
	HTTP     *http.Client
}

// Verifier checks credentials.
type Verifier struct {
	cfg   Config
	cache cache.Client
	clock clock.Clock
	keys  keySet

	mu      sync.Mutex
	records map[string]remembered // published key records, by hash
	revoked map[string]remembered // revocation entries, by cache key
	users   map[string]remembered // published user records, by cache key
	used    map[string]string     // key id to the last date reported

	authTime sync.Once // the log line on an auth_time that cannot be read
}

type remembered struct {
	value string
	found bool
	until time.Time
}

// NewVerifier makes a Verifier. It fetches nothing until the first token arrives.
func NewVerifier(cfg Config, c cache.Client, clk clock.Clock) *Verifier {
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.Audience == "" {
		cfg.Audience = ordinary
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 2 * time.Second}
	}
	return &Verifier{cfg: cfg, cache: c, clock: clk, records: map[string]remembered{},
		revoked: map[string]remembered{}, users: map[string]remembered{}, used: map[string]string{},
		keys: keySet{address: cfg.BaseURL + "/heimdall/.well-known/jwks.json", http: cfg.HTTP, clock: clk}}
}

// Middleware fills the Caller. Without a credential the caller is anonymous; a wrong one is refused at once.
func (v *Verifier) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := v.check(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		c.Tenant = v.cfg.Tenant
		c.RequestID = httpx.RequestID(r)
		httpx.SetCallerKind(r.Context(), c.Kind)
		next.ServeHTTP(w, r.WithContext(With(r.Context(), c)))
	})
}

func (v *Verifier) check(r *http.Request) (Caller, error) {
	headers := r.Header.Values("Authorization")
	if len(headers) == 0 && v.named() {
		return Caller{}, errs.New("missing_credentials")
	}
	if len(headers) == 0 {
		return Caller{Kind: Anonymous}, nil
	}
	scheme, value, _ := strings.Cut(headers[0], " ")
	if len(headers) > 1 || !strings.EqualFold(scheme, "Bearer") {
		return Caller{}, errs.New("invalid_token")
	}
	if SigningPublicID(value) || SigningSecret(value) {
		return Caller{}, errs.New("wrong_kind_of_key")
	}
	if v.named() && (strings.HasPrefix(value, "odk_") || len(r.Header.Values("odin-user")) > 0) {
		return Caller{}, errs.New("invalid_token")
	}
	if strings.HasPrefix(value, "odk_") {
		return v.key(r.Context(), value, r.Header.Values("odin-user"))
	}
	return v.token(r.Context(), value)
}

// Token judges a token that came in another way than as the credential of the request, such as in a body. It takes no key.
func (v *Verifier) Token(ctx context.Context, raw string) (Caller, error) {
	if SigningPublicID(raw) || SigningSecret(raw) {
		return Caller{}, errs.New("wrong_kind_of_key")
	}
	c, err := v.token(ctx, raw)
	if err != nil {
		return Caller{}, err
	}
	c.Tenant = v.cfg.Tenant
	return c, nil
}

// named tells whether the verifier is for an audience of its own.
func (v *Verifier) named() bool { return v.cfg.Audience != ordinary }

// meant tells whether a token was made for this verifier. One for a named audience holds that and nothing else.
func (v *Verifier) meant(audience []string) bool {
	if v.named() {
		return len(audience) == 1 && audience[0] == v.cfg.Audience
	}
	return slices.Contains(audience, ordinary)
}

type claims struct {
	jwt.RegisteredClaims
	Tenant  string            `json:"tid"`
	Session string            `json:"sid"`
	Client  string            `json:"cid"`
	Role    string            `json:"role"`
	Groups  []string          `json:"groups"`
	Attrs   map[string]string `json:"attrs"`
	// These are read as whatever they are, so that no form of them is taken for the right one.
	FirstParty any `json:"first_party"`
	OwnApp     any `json:"own_app"`
	Scope      any `json:"scope"`
	Rights     any `json:"rights"`
	// Run is there in the credential of a run and in no other token.
	Run json.RawMessage `json:"run"`
	// These are not read with the token, so that no form of them, such as 1e999, has the token refused.
	Changed  json.RawMessage `json:"identities_changed_at"`
	AuthTime json.RawMessage `json:"auth_time"`
	AMR      json.RawMessage `json:"amr"`
}

// whole reads a claim that is a whole number and not below 0.
func whole(claim json.RawMessage) (int64, bool) {
	n, err := strconv.ParseInt(string(claim), 10, 64)
	return n, err == nil && n >= 0
}

// changedAt reads identities_changed_at, in milliseconds. 0 is never.
func changedAt(claim json.RawMessage) *time.Time {
	n, ok := whole(claim)
	if !ok {
		return nil
	}
	at := time.UnixMilli(n)
	return &at
}

// signedInAt reads auth_time, in seconds. One that is ahead of the clock would count as recent for ever, so it is not
// known.
func signedInAt(claim json.RawMessage, now time.Time) time.Time {
	n, ok := whole(claim)
	if !ok || n == 0 || n > now.Add(time.Minute).Unix() {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

// methods reads the amr claim.
func methods(claim json.RawMessage) []string {
	var list any
	if json.Unmarshal(claim, &list) != nil {
		return nil
	}
	return texts(list, maxMethods)
}

// texts reads a claim that is a short list of texts. Whatever has another form gives none.
func texts(claim any, most int) []string {
	list, ok := claim.([]any)
	if !ok || len(list) > most {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, one := range list {
		text, ok := one.(string)
		if !ok {
			return nil
		}
		out = append(out, text)
	}
	return out
}

// scopes reads the scope claim: names separated by single spaces. No claim is no scope.
func scopes(claim any) ([]string, bool) {
	if claim == nil || claim == "" {
		return nil, true
	}
	text, ok := claim.(string)
	if !ok || strings.Count(text, " ") >= maxScopes {
		return nil, false
	}
	out := strings.Split(text, " ")
	return out, !slices.ContainsFunc(out, func(s string) bool { return !scopeForm.MatchString(s) })
}

func (v *Verifier) token(ctx context.Context, raw string) (Caller, error) {
	refused := errs.New("invalid_token")
	if len(raw) > maxToken {
		return Caller{}, refused
	}
	var c claims
	var fetch error
	parser := jwt.NewParser(jwt.WithValidMethods([]string{"ES256"}), jwt.WithoutClaimsValidation(), jwt.WithStrictDecoding())
	_, err := parser.ParseWithClaims(raw, &c, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		k, err := v.keys.find(ctx, kid)
		if errors.Is(err, errNoKeySet) {
			fetch = err
		}
		return k, err
	})
	if fetch != nil {
		// The token was not judged: Heimdall's keys could not be read. To call it invalid would sign the user out.
		return Caller{}, errs.New("store_unavailable")
	}
	if err != nil {
		return Caller{}, refused
	}
	now := v.clock.Now()
	if c.Issuer != v.cfg.BaseURL+"/heimdall" || c.Tenant != v.cfg.Tenant || !v.meant(c.Audience) ||
		c.ExpiresAt == nil || !now.Before(c.ExpiresAt.Time) ||
		c.IssuedAt == nil || c.IssuedAt.After(now.Add(time.Minute)) {
		return Caller{}, refused
	}
	if len(c.Run) > 0 {
		return v.run(ctx, c)
	}
	// Heimdall never writes both, whatever they say.
	if c.FirstParty != nil && c.OwnApp != nil {
		return Caller{}, refused
	}
	if v.named() && (c.Client == internalClient || c.FirstParty != true) {
		return Caller{}, refused
	}
	if c.Client == internalClient {
		if c.OwnApp != nil { // the mark is of an application
			return Caller{}, refused
		}
		return Caller{Kind: Internal, Client: c.Client}, nil
	}
	if !ids.Valid(c.Subject, "usr") || !ids.Valid(c.Session, "ses") {
		return Caller{}, refused
	}
	if _, found, err := v.revocation(ctx, "ses", c.Session); err != nil || found {
		return Caller{}, or(err, refused)
	}
	at, found, err := v.revocation(ctx, "usr", c.Subject)
	if err != nil {
		return Caller{}, err
	}
	if found && revokedAfter(at, c.IssuedAt.Time) {
		return Caller{}, refused
	}
	granted, ok := scopes(c.Scope)
	if !ok {
		return Caller{}, refused
	}
	// Ceilings and rules hang on the groups and attributes, so they hold for an application's calls too.
	out := Caller{Kind: User, User: c.Subject, Client: c.Client, Session: c.Session, Groups: c.Groups, Attrs: c.Attrs}
	// Only the platform's own applications act as the user. Whatever does not say so plainly is another one.
	if c.FirstParty != true {
		out.App, out.OwnApp, out.Scopes = true, c.OwnApp == true && c.Client != "", granted
		return out, nil
	}
	out.Role = c.Role
	if v.named() {
		out.Audience = v.cfg.Audience
	}
	if out.Role != "" {
		out.Rights = texts(c.Rights, maxRights)
	}
	out.IdentitiesChangedAt, out.SignedInAt, out.AMR = changedAt(c.Changed), signedInAt(c.AuthTime, now), methods(c.AMR)
	out.SaysSignedInAt = len(c.AuthTime) > 0
	if out.SignedInAt.IsZero() && out.SaysSignedInAt && string(c.AuthTime) != "null" {
		v.authTime.Do(func() { logx.Event(ctx, "token.auth_time_not_read", logx.ErrorKind("heimdall")) })
	}
	return out, nil
}

func or(err, other error) error {
	if err != nil {
		return err
	}
	return other
}

// revokedAfter tells whether a token was issued before its user was revoked. The entry holds seconds, as iat does.
// Within one second the order is not known, so the token is refused. An entry that does not hold a time in
// seconds refuses too: a wrong entry never admits.
func revokedAfter(entry string, issued time.Time) bool {
	at, err := strconv.ParseInt(entry, 10, 64)
	if err != nil || at < 1_000_000_000 || at > 100_000_000_000 {
		return true
	}
	return issued.Unix() <= at
}

func (v *Verifier) revocation(ctx context.Context, kind, id string) (string, bool, error) {
	return v.remember(ctx, v.revoked, cache.Key("heimdall", "revoked", kind, id), func(string) time.Duration { return revokedMemory })
}

// remember reads a cache entry through a short memory. life says how long a value may be kept.
func (v *Verifier) remember(ctx context.Context, m map[string]remembered, key string, life func(value string) time.Duration) (string, bool, error) {
	now := v.clock.Now()
	v.mu.Lock()
	r, ok := m[key]
	v.mu.Unlock()
	if ok && now.Before(r.until) {
		return r.value, r.found, nil
	}
	value, found, err := v.cache.Get(ctx, key)
	if err != nil {
		return "", false, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(m) >= maxRemembered {
		clear(m)
	}
	m[key] = remembered{value, found, now.Add(life(value))}
	return value, found, nil
}

var keyForm = regexp.MustCompile(`^odk_([0-9a-hjkmnp-tv-z]{26})_[A-Za-z0-9_-]{43}$`)

type record struct {
	KeyID     string   `json:"key_id"`
	User      *string  `json:"user"`
	Groups    []string `json:"groups"`
	Scopes    []string `json:"scopes"`
	ExpiresAt *int64   `json:"expires_at"`
	// Maker is the user who made the key. A record that an older release wrote has none: the maker is unknown.
	Maker string `json:"maker"`
	// Client is the key client that the key belongs to. Whatever is no id of one is read as none: it never refuses a key.
	Client json.RawMessage `json:"client"`
}

// recordLife is how long a key's record may be kept in memory.
func recordLife(value string) time.Duration {
	var rec record
	if json.Unmarshal([]byte(value), &rec) == nil && rec.User != nil {
		return ownKeyMemory
	}
	return keyMemory
}

func (v *Verifier) key(ctx context.Context, raw string, actFor []string) (Caller, error) {
	refused := errs.New("invalid_key")
	m := keyForm.FindStringSubmatch(raw)
	if m == nil {
		return Caller{}, refused
	}
	sum := sha256.Sum256([]byte(raw))
	value, found, err := v.remember(ctx, v.records, cache.Key("heimdall", "key", hex.EncodeToString(sum[:])), recordLife)
	if err != nil {
		return Caller{}, err
	}
	var rec record
	if !found || json.Unmarshal([]byte(value), &rec) != nil || rec.KeyID != "key_"+m[1] {
		return Caller{}, refused
	}
	now := v.clock.Now()
	if rec.ExpiresAt != nil && now.UnixMilli() >= *rec.ExpiresAt {
		return Caller{}, refused
	}
	if _, gone, err := v.revocation(ctx, "key", rec.KeyID); err != nil || gone {
		return Caller{}, or(err, refused)
	}
	c := Caller{Kind: Key, Key: rec.KeyID, Scopes: rec.Scopes, Maker: rec.Maker}
	var client string
	if json.Unmarshal(rec.Client, &client) == nil && ids.Valid(client, "kcl") {
		c.Client = client
	}
	if rec.User != nil {
		c.User, c.Groups = *rec.User, rec.Groups
	}
	if len(actFor) > 0 {
		user := actFor[0]
		if len(actFor) > 1 || !ids.Valid(user, "usr") {
			return Caller{}, httpx.Invalid("odin-user")
		}
		if c.User != "" && c.User != user || c.User == "" && !slices.Contains(rec.Scopes, ActForUser) {
			return Caller{}, errs.New("forbidden")
		}
		// A user's own key has named its user already. Another key names a user who must be published.
		if c.User == "" {
			if err := v.actFor(ctx, &c, user); err != nil {
				return Caller{}, err
			}
		}
	}
	v.reportUse(ctx, rec.KeyID, now)
	return c, nil
}

// reportUse tells Heimdall, once a day per copy, that a key is in use. It never fails a request.
func (v *Verifier) reportUse(ctx context.Context, key string, now time.Time) {
	day := now.UTC().Format(time.DateOnly)
	v.mu.Lock()
	seen := v.used[key] == day
	if len(v.used) >= maxRemembered {
		clear(v.used)
	}
	v.used[key] = day
	v.mu.Unlock()
	if seen {
		return
	}
	if _, err := v.cache.SetNX(ctx, cache.Key("heimdall", "key_used", key), day, usedLife); err != nil {
		logx.Event(ctx, "key.use_not_reported", logx.ErrorKind("cache"))
	}
}

// keySet holds Heimdall's published signing keys.
type keySet struct {
	address string
	http    *http.Client
	clock   clock.Clock

	mu      sync.Mutex
	keys    map[string]*ecdsa.PublicKey
	read    time.Time // the last successful read
	tried   time.Time // the last try
	reading chan struct{}
}

var (
	errNoKeySet = errors.New("credential: Heimdall's keys cannot be read")
	errNoKey    = errors.New("credential: no such key")
)

// find returns the key with this id. The set is read again once an hour, and at most once a minute when an id
// is unknown. Until a first read succeeds it is tried every 5 seconds. While Heimdall does not answer, the keys already read are used for up to a day.
func (s *keySet) find(ctx context.Context, kid string) (*ecdsa.PublicKey, error) {
	for {
		now := s.clock.Now()
		s.mu.Lock()
		k := s.keys[kid]
		age := now.Sub(s.read)
		fresh := s.keys != nil && age < keySetLife
		usable := s.keys != nil && age < keySetKept
		if k != nil && fresh {
			s.mu.Unlock()
			return k, nil
		}
		retry := keySetRetry
		if s.keys == nil {
			retry = keySetFirst
		}
		if !s.tried.IsZero() && now.Sub(s.tried) < retry && s.reading == nil {
			s.mu.Unlock()
			switch {
			case !usable:
				return nil, errNoKeySet
			case k == nil:
				return nil, errNoKey
			}
			return k, nil
		}
		if wait := s.reading; wait != nil {
			s.mu.Unlock()
			if k != nil && usable {
				return k, nil
			}
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, errNoKeySet
			}
		}
		done := make(chan struct{})
		s.reading, s.tried = done, now
		s.mu.Unlock()

		// The read serves every waiting request, so it does not end with this one.
		got, err := s.fetch(context.WithoutCancel(ctx))
		s.mu.Lock()
		if err == nil {
			s.keys, s.read = got, now
		}
		s.reading = nil
		s.mu.Unlock()
		close(done)
		if err != nil {
			logx.Event(ctx, "keys.not_read", logx.ErrorKind("heimdall"))
		}
	}
}

func (s *keySet) fetch(ctx context.Context) (map[string]*ecdsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.address, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, errNoKeySet
	}
	var set struct {
		Keys []struct {
			Kty, Crv, Kid, X, Y string
		} `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&set); err != nil {
		return nil, err
	}
	out := map[string]*ecdsa.PublicKey{}
	for _, k := range set.Keys {
		x, errX := base64.RawURLEncoding.DecodeString(k.X)
		y, errY := base64.RawURLEncoding.DecodeString(k.Y)
		if k.Kty != "EC" || k.Crv != "P-256" || k.Kid == "" || errX != nil || errY != nil {
			continue
		}
		if len(x) != 32 || len(y) != 32 {
			continue
		}
		p, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), slices.Concat([]byte{4}, x, y))
		if err != nil { // the point is not on the curve
			continue
		}
		out[k.Kid] = p
	}
	return out, nil
}
