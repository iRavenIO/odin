package config

import (
	"net/http"

	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/product"
)

// mine is what one caller can use of a product. Use is nil when nobody can tell, which is not the same as nothing.
type mine struct {
	Installed bool      `json:"installed"`
	Use       *[]string `json:"use,omitempty"`
}

// myProducts says which products the caller can use. It helps an app to show what is there, and decides nothing. A record that
// is missing or cannot be read is a fault, and never "not installed".
func (s *Service) myProducts(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	// Not from the memory of the reader of the program: a product that was switched on is there at once.
	state, err := install.NewReader(s.Cache, clock.System{}).State(ctx)
	if err != nil {
		return errs.New("cache_unavailable")
	}
	entry, ok, err := s.Cache.Get(ctx, publish.ProductsKey)
	if err != nil {
		return err
	}
	optional, whole := publish.ReadProducts(entry)
	if !ok || !whole || state.State != install.Installed {
		return errs.New("cache_unavailable")
	}
	out := map[string]mine{}
	for _, p := range product.All() {
		// A front end holds nothing.
		if p.Front {
			continue
		}
		installed := p.Always || p.Listed && state.On(p.Name)
		if p.Switch != "" {
			installed = *optional[p.Name].Enabled
		}
		held, known := authz.HeldIn(credential.From(ctx), p)
		out[p.Name] = show(installed, held, known)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	return httpx.JSON(w, http.StatusOK, map[string]any{"products": out})
}

// show leaves the list out when it is not known, and empties it when the product is not there.
func show(installed bool, held []string, known bool) mine {
	if !known {
		return mine{Installed: installed}
	}
	if !installed {
		held = []string{}
	}
	return mine{Installed: installed, Use: &held}
}
