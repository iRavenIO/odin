package config

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/iRavenIO/odin/internal/publish"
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
