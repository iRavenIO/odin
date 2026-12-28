package publish

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/install"
)

// The keys of the installer's entries.
var (
	InstallKey = cache.Key("odin", "install")
	BrandKey   = cache.Key("odin", "brand")
	PortalKey  = cache.Key("odin", "portal")
)

const brandPrefix, portalPrefix = "odin.brand.", "odin.portal."

// Install writes odin:install from the row; without a row it writes nothing. It reads the row again after the
// write, so that of two writers the older one does not have the last word: an entry never stays behind its row.
func (p *Publisher) Install(ctx context.Context) error {
	row, ok, err := p.Store.Installation(ctx)
	for range 5 {
		if err != nil || !ok {
			return err
		}
		e := install.Published{State: install.State{Form: install.Form, State: row.State, Version: row.Version,
			UpgradingTo: row.UpgradingTo, Tenant: p.Store.Tenant, Products: p.Products}}
		marks, err := row.Upgrade()
		if err != nil {
			return err
		}
		if marks.Finishing != nil && marks.Finishing.To == row.UpgradingTo {
			e.Finishing, e.Asking = marks.Finishing.To, marks.Finishing.At
		}
		if row.State == install.Fresh && row.CodeUsedAt == 0 {
			e.SetupCodeHash = row.CodeHash
		}
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if err := p.Cache.Set(ctx, InstallKey, string(b), 0); err != nil {
			return err
		}
		written := row
		if row, ok, err = p.Store.Installation(ctx); err == nil && sameEntry(written, row) {
			return nil
		}
	}
	return err
}

// sameEntry tells whether two reads of the row give the same entry: of the steps only the finishing mark is part of
// it.
func sameEntry(a, b store.Installation) bool {
	x, errX := a.Upgrade()
	y, errY := b.Upgrade()
	finishing := func(u store.Upgrade) store.Finishing {
		if u.Finishing == nil {
			return store.Finishing{}
		}
		return *u.Finishing
	}
	a.Steps, b.Steps = "", ""
	return errX == nil && errY == nil && a == b && finishing(x) == finishing(y)
}

// Public writes the bodies of the public routes brand and portal, and the entry with the optional products. Before Odin's settings are declared it writes nothing.
func (p *Publisher) Public(ctx context.Context) error {
	all, err := p.Effective(ctx, "odin")
	if err != nil {
		return err
	}
	brand, portal := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for _, e := range all {
		if !e.Def.Public || e.Def.Type == "secret" {
			continue
		}
		if name, ok := strings.CutPrefix(e.Def.Name, brandPrefix); ok {
			brand[name] = e.Value
		}
		if name, ok := strings.CutPrefix(e.Def.Name, portalPrefix); ok {
			portal[name] = e.Value
		}
	}
	for key, body := range map[string]map[string]json.RawMessage{BrandKey: brand, PortalKey: portal} {
		if len(body) == 0 {
			continue
		}
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		if err := p.Cache.Set(ctx, key, string(b), 0); err != nil {
			return err
		}
	}
	on, err := products(all)
	if err != nil || on == nil {
		return err
	}
	b, err := json.Marshal(on)
	if err != nil {
		return err
	}
	return p.Cache.Set(ctx, ProductsKey, string(b), 0)
}
