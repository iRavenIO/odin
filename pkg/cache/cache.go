// Package cache opens the installation's cache and hides its library. A key begins with the product's name,
// and a product writes only under its own. The client puts the installation's name before every key it sends.
package cache

import (
	"context"
	"crypto/tls"
	_ "embed" // ifsame.lua
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/instance"
)

// Client is what a product may do with the cache. Every fault of the cache is the error cache_unavailable.
type Client interface {
	// Get answers false when there is no such key.
	Get(ctx context.Context, key string) (string, bool, error)
	// GetDel reads a value and removes it in one step: a value read once.
	GetDel(ctx context.Context, key string) (string, bool, error)
	// Set writes a value. A life of 0 keeps it until it is deleted.
	Set(ctx context.Context, key, value string, life time.Duration) error
	// SetNX writes only if the key is absent, and tells whether it did.
	SetNX(ctx context.Context, key, value string, life time.Duration) (bool, error)
	Del(ctx context.Context, key string) error
	// Incr adds one and returns the result. The life is set when the key is made.
	Incr(ctx context.Context, key string, life time.Duration) (int64, error)
	Expire(ctx context.Context, key string, life time.Duration) error
	SAdd(ctx context.Context, key string, members ...string) error
	SRem(ctx context.Context, key string, members ...string) error
	SMembers(ctx context.Context, key string) ([]string, error)
	// Run runs a script. All its keys are built with one tag of Slot. A script touches only what is in KEYS: a key
	// it builds itself has no prefix.
	Run(ctx context.Context, s *Script, keys []string, args ...any) (any, error)
	Ping(ctx context.Context) error
	Close() error
}

// Script is a Lua script kept as a file beside the code that calls it.
type Script struct{ s *redis.Script }

// NewScript prepares a script. It is loaded into the cache at its first use.
func NewScript(source string) *Script { return &Script{redis.NewScript(source)} }

// Key builds a key under the product's prefix.
func Key(product string, parts ...string) string {
	return strings.Join(append([]string{product}, parts...), ":")
}

// Slot builds a key whose tag, product included, decides where it is kept: keys with one tag can be touched by one script.
// The tag is the product and the subject, "huginn:usr_..." for example.
func Slot(tag string, rest ...string) string {
	product, subject, ok := strings.Cut(tag, ":")
	if !ok || product == "" || subject == "" || strings.ContainsAny(tag, "{}") {
		panic("cache: a slot's tag is <product>:<subject>")
	}
	return strings.Join(append([]string{product, "{" + subject + "}"}, rest...), ":")
}

// SlotTag returns the part of a key that decides where it is kept.
func SlotTag(key string) string {
	if open := strings.IndexByte(key, '{'); open >= 0 {
		if end := strings.IndexByte(key[open+1:], '}'); end > 0 {
			return key[open+1 : open+1+end]
		}
	}
	return key
}

var errSlots = errors.New("cache: a script's keys are not in one slot")

// CheckSlots refuses keys that a cluster could keep in different places. It looks at them as an installation sends
// them, with a prefix, so it is as strict on a development stack.
func CheckSlots(keys []string) error {
	sent := make([]string, len(keys))
	for i, k := range keys {
		sent[i] = "x:" + k
	}
	return oneSlot(sent)
}

func oneSlot(keys []string) error {
	for _, k := range keys {
		if SlotTag(k) != SlotTag(keys[0]) {
			return errSlots
		}
	}
	return nil
}

// patience is how long Open waits for a server that cannot be reached. A test shortens it.
var patience = 20 * time.Second

type client struct {
	r redis.UniversalClient
	// prefix stands before every key, so that installations that share a server do not see each other.
	prefix string
}

// Open connects to the cache. The address may name several nodes, separated by commas.
// It waits up to 20 seconds for a server that cannot be reached. A server that is not a cluster works too. The user needs the command INFO.
func Open(address string, name instance.Name) (Client, error) {
	if err := name.Check(); err != nil {
		return nil, err
	}
	o, err := options(address)
	if err != nil {
		return nil, err
	}
	single := redis.NewClient(o.Simple())
	info, err := firstAnswer(single)
	if err != nil {
		_ = single.Close()
		return nil, errs.New("cache_unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	// A user that is not this installation's is told apart from a server that is away. Any other answer says nothing here.
	if err := single.Exists(ctx, name.CachePrefix()+Key("odin", "install")).Err(); err != nil && strings.HasPrefix(err.Error(), "NOPERM") {
		_ = single.Close()
		return nil, errors.New("cache: the user of the address may not use the keys of the installation in ODIN_NAME")
	}
	if !strings.Contains(info, "cluster_enabled:1") {
		return &client{single, name.CachePrefix()}, nil
	}
	_ = single.Close()
	return &client{redis.NewClusterClient(o.Cluster()), name.CachePrefix()}, nil
}

// firstAnswer asks the server what it is. A network that has just made room for a new container may refuse it for some
// seconds, so a server that cannot be reached is asked again. One that answers with a fault is not.
func firstAnswer(c *redis.Client) (string, error) {
	for end := time.Now().Add(patience); ; time.Sleep(patience / 40) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		info, err := c.Info(ctx, "cluster").Result()
		cancel()
		var answered redis.Error
		if err == nil || errors.As(err, &answered) || time.Now().After(end) {
			return info, err
		}
	}
}

func options(address string) (*redis.UniversalOptions, error) {
	bad := errors.New("cache: the address is not redis:// or rediss://")
	o := &redis.UniversalOptions{DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second}
	for i, part := range strings.Split(address, ",") {
		part = strings.TrimSpace(part)
		if i > 0 && !strings.Contains(part, "://") {
			part = "redis://" + part
		}
		u, err := url.Parse(part)
		if err != nil || u.Host == "" || (u.Scheme != "redis" && u.Scheme != "rediss") {
			return nil, bad
		}
		if i == 0 {
			o.Username = u.User.Username()
			o.Password, _ = u.User.Password()
			if u.Scheme == "rediss" {
				o.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, ServerName: u.Hostname()}
			}
		}
		host := u.Host
		if u.Port() == "" {
			host += ":6379"
		}
		o.Addrs = append(o.Addrs, host)
	}
	return o, nil
}

func fault(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	return errs.New("cache_unavailable")
}

func read(v string, err error) (string, bool, error) {
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fault(err)
	}
	return v, true, nil
}

func (c *client) Get(ctx context.Context, key string) (string, bool, error) {
	return read(c.r.Get(ctx, c.prefix+key).Result())
}

func (c *client) GetDel(ctx context.Context, key string) (string, bool, error) {
	return read(c.r.GetDel(ctx, c.prefix+key).Result())
}

func (c *client) Set(ctx context.Context, key, value string, life time.Duration) error {
	return fault(c.r.Set(ctx, c.prefix+key, value, life).Err())
}

func (c *client) SetNX(ctx context.Context, key, value string, life time.Duration) (bool, error) {
	err := c.r.SetArgs(ctx, c.prefix+key, value, redis.SetArgs{Mode: "NX", TTL: life}).Err()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	return err == nil, fault(err)
}

func (c *client) Del(ctx context.Context, key string) error {
	return fault(c.r.Del(ctx, c.prefix+key).Err())
}

// The life is set in the same step as the count, so that a counter without an end cannot be left behind.
var incr = redis.NewScript(`local n = redis.call('INCR', KEYS[1])
if n == 1 and tonumber(ARGV[1]) > 0 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return n`)

func (c *client) Incr(ctx context.Context, key string, life time.Duration) (int64, error) {
	n, err := incr.Run(ctx, c.r, []string{c.prefix + key}, life.Milliseconds()).Int64()
	return n, fault(err)
}

func (c *client) Expire(ctx context.Context, key string, life time.Duration) error {
	return fault(c.r.Expire(ctx, c.prefix+key, life).Err())
}

func anys(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

func (c *client) SAdd(ctx context.Context, key string, members ...string) error {
	return fault(c.r.SAdd(ctx, c.prefix+key, anys(members)...).Err())
}

func (c *client) SRem(ctx context.Context, key string, members ...string) error {
	return fault(c.r.SRem(ctx, c.prefix+key, anys(members)...).Err())
}

func (c *client) SMembers(ctx context.Context, key string) ([]string, error) {
	v, err := c.r.SMembers(ctx, c.prefix+key).Result()
	return v, fault(err)
}

func (c *client) Run(ctx context.Context, s *Script, keys []string, args ...any) (any, error) {
	sent := make([]string, len(keys))
	for i, k := range keys {
		sent[i] = c.prefix + k
	}
	// The keys as they are sent: a key without a tag lies elsewhere once the prefix stands before it.
	if err := oneSlot(sent); err != nil {
		return nil, err
	}
	v, err := s.s.Run(ctx, c.r, sent, args...).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return v, fault(err)
}

//go:embed ifsame.lua
var ifSameText string

// IfSame is the script of SetIf and DelIf. It is exported for a Client that runs no Lua, such as testkit's.
var IfSame = NewScript(ifSameText)

// SetIf writes a value only if the key still holds was, in one step, and tells whether it did.
func SetIf(ctx context.Context, c Client, key, was, value string, life time.Duration) (bool, error) {
	if life < time.Millisecond {
		return false, errors.New("cache: SetIf needs a life")
	}
	v, err := c.Run(ctx, IfSame, []string{key}, was, life.Milliseconds(), value)
	return v == int64(1), err
}

// DelIf removes a key only if it still holds was, in one step, and tells whether it did.
func DelIf(ctx context.Context, c Client, key, was string) (bool, error) {
	v, err := c.Run(ctx, IfSame, []string{key}, was, int64(0), "")
	return v == int64(1), err
}

func (c *client) Ping(ctx context.Context) error { return fault(c.r.Ping(ctx).Err()) }
func (c *client) Close() error                   { return c.r.Close() }

// Lister lists keys. The clients that Open makes are Listers. It walks every key of the server, so it is for work
// that is done rarely, such as an upgrade, and never for a request that anyone may repeat at will.
type Lister interface {
	// Keys returns the keys that begin with prefix, each once and in no order.
	Keys(ctx context.Context, prefix string) ([]string, error)
}

func (c *client) Keys(ctx context.Context, prefix string) ([]string, error) {
	var (
		mu    sync.Mutex
		found = map[string]bool{}
	)
	match := scanEscape.Replace(c.prefix+prefix) + "*"
	scan := func(ctx context.Context, node redis.Cmdable) error {
		it := node.Scan(ctx, 0, match, 500).Iterator()
		for key := range it.Vals(ctx) {
			mu.Lock()
			found[strings.TrimPrefix(key, c.prefix)] = true
			mu.Unlock()
		}
		return it.Err()
	}
	var err error
	if cluster, ok := c.r.(*redis.ClusterClient); ok {
		err = cluster.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error { return scan(ctx, node) })
	} else {
		err = scan(ctx, c.r)
	}
	if redis.HasErrorPrefix(err, "NOPERM") {
		return nil, ErrNoScan
	}
	if err != nil {
		return nil, fault(err)
	}
	return slices.Collect(maps.Keys(found)), nil
}

// ErrNoScan is the answer to Keys where this user of the cache may not list keys, as in an installation that shares
// its server with others.
var ErrNoScan = errors.New("cache: this user may not list keys")

// Registry is the hash in which the copies of the services write themselves. The clients that Open makes are one.
type Registry interface {
	HSet(ctx context.Context, key, field, value string) error
	HGetAll(ctx context.Context, key string) (map[string]string, error)
	HDel(ctx context.Context, key string, fields ...string) error
	// Time is the server's clock, so that machines whose clocks differ agree on the age of an entry.
	Time(ctx context.Context) (time.Time, error)
}

func (c *client) HSet(ctx context.Context, key, field, value string) error {
	return fault(c.r.HSet(ctx, c.prefix+key, field, value).Err())
}

func (c *client) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	v, err := c.r.HGetAll(ctx, c.prefix+key).Result()
	return v, fault(err)
}

func (c *client) HDel(ctx context.Context, key string, fields ...string) error {
	return fault(c.r.HDel(ctx, c.prefix+key, fields...).Err())
}

func (c *client) Time(ctx context.Context) (time.Time, error) {
	t, err := c.r.Time(ctx).Result()
	return t, fault(err)
}

var scanEscape = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`)
