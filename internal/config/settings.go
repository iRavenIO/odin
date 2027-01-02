// Package config is the service that keeps settings and publishes them.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/outbox"
	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/internal/resources"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/version"
)

// Declared is the subject on which every product declares its settings.
const Declared = "odin.*.settings.declared"

const maxSettings = 500

// ErrDeclaration is a declaration that can never be taken, however often it comes.
var ErrDeclaration = errors.New("config: the declaration is refused")

var (
	productName = regexp.MustCompile(`^[a-z]{1,32}$`)
	settingName = regexp.MustCompile(`^[a-z]+(\.[a-z0-9_]+)+$`)
	needable    = []string{"object_store", "trace_store", "mail", "network"}
	types       = []string{"bool", "number", "text", "list", "map", "secret"}
)

// Queue is the queue as the config service uses it. A *queue.Conn is one.
type Queue interface {
	queue.Publisher
	outbox.Sender
}

// Service holds what the config service works with.
type Service struct {
	progress progress

	Store     *store.Store
	Publisher *publish.Publisher
	Cache     cache.Client
	Queue     Queue
	// Ledger is told of each changed setting before and after.
	Ledger ledger.Ledger
	// Tests runs the tests of the resources.
	Tests *resources.Tester
	// Documents are the documents that the deployment names.
	Documents []domain.Document
	// AllowPrivate is the present value of odin.net.allow_private; nil is no.
	AllowPrivate func() bool
	// BaseURL is the public address, as the deployment sets it.
	BaseURL string
	// Out is where the setup code is printed: standard output, and never the log.
	Out io.Writer
	// SetupWait bounds each wait of the command setup for another service; 0 is five minutes.
	SetupWait time.Duration
	// CheckTimeout bounds the check of the public address; 0 is ten seconds.
	CheckTimeout time.Duration

	// beforeFinish lets a test change a step between the reading and the writing of finish.
	beforeFinish func()
	// beforeCreate lets a test hold two copies that both found no row.
	beforeCreate func()
	// pause takes the place of the wait of hold in a test.
	pause func(time.Duration)

	mu sync.Mutex
}

func declaredKey(product string) string { return cache.Key("odin", "declared", product) }

// check refuses a declaration that is not whole. No setting of it is taken then.
func check(d domain.Declaration) error {
	no := func(why string) error { return fmt.Errorf("%w: %s", ErrDeclaration, why) }
	if !productName.MatchString(d.Product) {
		return no("the product's name")
	}
	if _, err := version.Parse(d.Release); err != nil {
		return no("the release")
	}
	if len(d.Settings) > maxSettings {
		return no("too many settings")
	}
	defs, values := map[string]domain.Def{}, map[string]json.RawMessage{}
	for _, def := range d.Settings {
		_, twice := defs[def.Name]
		switch {
		case twice:
			return no("a name is declared twice")
		case !settingName.MatchString(def.Name) || !strings.HasPrefix(def.Name, d.Product+"."):
			return no("a name is not the product's")
		case !slices.Contains(types, def.Type):
			return no("a type")
		case def.WriteRole != "admin" && def.WriteRole != "owner":
			return no("a write role")
		case def.Format != "" && !slices.Contains(domain.Formats, def.Format):
			return no("a format")
		case def.Type == "secret" && len(def.Default) > 0 && string(def.Default) != "null":
			return no("a secret has a default")
		case def.Type != "secret" && domain.Validate(def, def.Default) != nil:
			return no("a default does not fit its limits")
		}
		defs[def.Name], values[def.Name] = def, def.Default
	}
	for _, c := range d.Constraints {
		if c.Kind != domain.AtLeastOneTrue || len(c.Names) == 0 {
			return no("a constraint")
		}
		for _, n := range c.Names {
			if defs[n].Type != "bool" {
				return no("a constraint names what is not a bool of the product")
			}
		}
	}
	if domain.CheckConstraints(d.Constraints, values) != nil {
		return no("the defaults break a constraint")
	}
	for _, r := range d.Resources {
		if !slices.Contains(needable, r) {
			return no("a resource")
		}
	}
	return nil
}

func older(a, b string) bool {
	x, err1 := version.Parse(a)
	y, err2 := version.Parse(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return slices.Compare([]int{x.Major, x.Minor, x.Patch}, []int{y.Major, y.Minor, y.Patch}) < 0
}

// Declare takes a product's declaration and publishes its entry. One from an older release than the last seen is
// ignored, so that old and new copies do not fight during an upgrade.
func (s *Service) Declare(ctx context.Context, d domain.Declaration) error {
	if err := check(d); err != nil {
		return err
	}
	for i := range d.Settings {
		d.Settings[i].Product = d.Product
		if d.Settings[i].Type == "secret" {
			d.Settings[i].Default = json.RawMessage("null")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	last, ok, err := s.Cache.Get(ctx, declaredKey(d.Product))
	if err != nil {
		return err
	}
	if ok && older(d.Release, last) {
		logx.Event(ctx, "settings.declaration_ignored", logx.ErrorKind("older_release"))
		return nil
	}
	if err := s.Store.ReplaceDefinitions(ctx, d); err != nil {
		return err
	}
	if err := s.Cache.Set(ctx, declaredKey(d.Product), d.Release, 0); err != nil {
		return err
	}
	return s.Publisher.Publish(ctx, d.Product)
}

// Handle takes a declaration from the queue. A product declares only for itself, which its subject names, and
// nobody declares for Odin, whose own settings the config service declares at its start.
func (s *Service) Handle(ctx context.Context, m queue.Message) error {
	product, _, _ := strings.Cut(m.Type, ".")
	var d domain.Declaration
	err := ErrDeclaration
	if json.Unmarshal(m.Data, &d) == nil && d.Product == product && product != "odin" &&
		m.Type == product+".settings.declared" {
		err = s.Declare(ctx, d)
	}
	if errors.Is(err, ErrDeclaration) {
		// It will be refused every time, so it is not asked for again.
		logx.Event(ctx, "settings.declaration_refused", logx.ID(m.ID), logx.ErrorKind("declaration"))
		return nil
	}
	return err
}
