package config

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
)

// served answers a public route from its cache entry, which an emptied cache has until it is written again.
func (s *Service) served(w http.ResponseWriter, r *http.Request, key string) error {
	ctx := r.Context()
	body, ok, err := s.Cache.Get(ctx, key)
	if err == nil && !ok {
		if err = s.Publisher.Public(ctx); err == nil {
			body, ok, err = s.Cache.Get(ctx, key)
		}
	}
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("config: the settings of the public routes are not declared")
	}
	w.Header().Set("Cache-Control", "public, max-age=60")
	return httpx.JSON(w, http.StatusOK, json.RawMessage(body))
}

func (s *Service) brand(w http.ResponseWriter, r *http.Request) error {
	return s.served(w, r, publish.BrandKey)
}

func (s *Service) portal(w http.ResponseWriter, r *http.Request) error {
	return s.served(w, r, publish.PortalKey)
}

// optional says which optional products are on. A client that enforces policy believes a false that it read, so an entry
// that is missing or damaged is a fault here and is not written again by the request, as those of served are.
func (s *Service) optional(w http.ResponseWriter, r *http.Request) error {
	entry, ok, err := s.Cache.Get(r.Context(), publish.ProductsKey)
	if err != nil {
		return err
	}
	all, whole := publish.ReadProducts(entry)
	if !ok || !whole {
		return errs.New("cache_unavailable")
	}
	w.Header().Set("Cache-Control", "max-age=300")
	return httpx.JSON(w, http.StatusOK, all)
}
