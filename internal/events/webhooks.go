package events

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/iRavenIO/odin/internal/domain"
	"github.com/iRavenIO/odin/internal/outbox"
	"github.com/iRavenIO/odin/internal/proof"
	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/errs"
	"github.com/iRavenIO/odin/pkg/httpx"
	"github.com/iRavenIO/odin/pkg/ids"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/netguard"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/settings"
)

const (
	readHooks  = "odin.webhooks.read"
	writeHooks = "odin.webhooks.write"
	// insideRight is what an address needs, besides the setting, to lead to a private one.
	insideRight = "odin.settings.write"

	secretKey    = "odin-odin-settings"
	changedEvent = "odin.odin.webhook.changed"
	stampForm    = "2006-01-02T15:04:05.000Z"
)

// Sealer seals and opens the secrets of the endpoints. *sealer.Sealer is one.
type Sealer interface {
	Seal(ctx context.Context, key string, plaintext []byte, aad string) (string, error)
	Open(ctx context.Context, key, sealed, aad string) ([]byte, error)
}

func secretPlace(id string) string { return "webhook/" + id }

// Webhook is an endpoint as the routes show it.
type Webhook struct {
	ID  string `json:"id"`
	URL string `json:"url"`
	// URLShortened says that URL holds only the scheme and the host.
	URLShortened bool     `json:"url_shortened"`
	Types        []string `json:"types"`
	Enabled      bool     `json:"enabled"`
	FailingSince *string  `json:"failing_since"`
	Version      int64    `json:"version"`
	CreatedBy    string   `json:"created_by"`
	CreatedAt    string   `json:"created_at"`
	// MayReachInside says whether a private address may be called, while the setting allows it too.
	MayReachInside bool `json:"may_reach_inside"`
	// Secret is only in the answer that made the endpoint.
	Secret string `json:"secret,omitempty"`
}

func stamp(ms int64) string { return time.UnixMilli(ms).UTC().Format(stampForm) }

func shown(w store.Webhook) Webhook {
	out := Webhook{ID: w.ID, URL: w.URL, Types: w.Types, Enabled: w.Enabled, Version: w.Version, CreatedBy: w.CreatedBy,
		CreatedAt: stamp(w.CreatedAt), MayReachInside: w.MayReachInside}
	if w.FailingSince != 0 {
		at := stamp(w.FailingSince)
		out.FailingSince = &at
	}
	return out
}

// origin is the scheme and the host of an address.
func origin(address string) string {
	u, err := url.Parse(address)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// Routes adds the routes of the webhooks to those of the events service.
func (h *Hooks) Routes(rt *authz.Router) {
	read, write := authz.Rule{Permission: readHooks}, authz.Rule{Permission: writeHooks}
	rt.Handle("GET /odin/v1/webhooks", h.list, read)
	rt.Handle("POST /odin/v1/webhooks", h.create, write)
	rt.Handle("PATCH /odin/v1/webhooks/{id}", h.change, write)
	rt.Handle("DELETE /odin/v1/webhooks/{id}", h.delete, write)
	rt.Handle("POST /odin/v1/webhooks/{id}/secret", h.newSecret, write)
	rt.Handle("POST /odin/v1/webhooks/{id}/test", h.test, write)
	rt.Handle("GET /odin/v1/webhooks/{id}/deliveries", h.deliveries, read)
}

func (h *Hooks) list(w http.ResponseWriter, r *http.Request) error {
	rows, err := h.Store.Webhooks(r.Context())
	if err != nil {
		return err
	}
	out := []Webhook{}
	// A path or a query can be the secret of a receiver, so only who may change an address sees the whole of it.
	c := credential.From(r.Context())
	whole := c.Kind == credential.User && authz.RoleHolds(c.Role, writeHooks)
	for _, row := range rows {
		one := shown(row)
		if !whole {
			one.URL, one.URLShortened = origin(row.URL), true
		}
		out = append(out, one)
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"webhooks": out})
}

// mayInside says whether the caller may let an address lead into the installation's own network.
func mayInside(ctx context.Context) bool {
	return authz.Rule{Permission: insideRight}.Decide(credential.From(ctx)) == nil
}

// reaches says whether a private address may be reached for a webhook with this permission, now.
func (h *Hooks) reaches(permitted bool) bool {
	return permitted && h.Settings.Bool(settings.AllowPrivate)
}

// address refuses an address that may not be called. It is judged again at every delivery, when it is dialled.
func (h *Hooks) address(ctx context.Context, address string, permitted bool) error {
	check := h.Check
	if check == nil {
		check = netguard.Check
	}
	if len(address) > domain.MaxWebhookURL || check(ctx, address, h.reaches(permitted)) != nil {
		return httpx.Invalid("url")
	}
	return nil
}

func types(in []string) ([]string, error) {
	if len(in) == 0 || len(in) > domain.MaxWebhookTypes || slices.ContainsFunc(in, func(t string) bool {
		return !domain.WebhookType(t)
	}) {
		return nil, httpx.Invalid("types")
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out), nil
}

// secret makes a secret and seals it for one endpoint.
func (h *Hooks) secret(ctx context.Context, id string) (plain, sealed string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	plain = "whs_" + base64.RawURLEncoding.EncodeToString(b)
	sealed, err = h.Sealer.Seal(ctx, secretKey, []byte(plain), secretPlace(id))
	return plain, sealed, err
}

// changed is the event of an endpoint that changed.
func (h *Hooks) changed(ctx context.Context, id string) (queue.Message, error) {
	return h.Store.Event(changedEvent, proof.Actor(credential.From(ctx)), map[string]string{"webhook": id})
}

// tell sends the events that were written with a change. They wait in the database while the queue is away.
func (h *Hooks) tell(ctx context.Context, id string) {
	if err := outbox.After(ctx, h.Store, h.Queue, nil); err != nil {
		logx.Event(ctx, "events.waiting", logx.ID(id), logx.ErrorKind("queue"))
	}
}

// proven asks for a recent proof. A webhook sends what happens here to an address outside.
func (h *Hooks) proven(ctx context.Context) error { return proof.Ask(ctx, h.Clock) }

func (h *Hooks) create(w http.ResponseWriter, r *http.Request) error {
	if err := h.proven(r.Context()); err != nil {
		return err
	}
	var in struct {
		URL   string   `json:"url"`
		Types []string `json:"types"`
	}
	if err := httpx.Decode(r, &in, 16<<10); err != nil {
		return err
	}
	asked, err := types(in.Types)
	if err != nil {
		return err
	}
	inside := mayInside(r.Context())
	if err := h.address(r.Context(), in.URL, inside); err != nil {
		return err
	}
	id := ids.New(domain.WebhookPrefix)
	plain, sealed, err := h.secret(r.Context(), id)
	if err != nil {
		return err
	}
	event, err := h.changed(r.Context(), id)
	if err != nil {
		return err
	}
	row, err := h.Store.AddWebhook(r.Context(), store.Webhook{ID: id, URL: in.URL, SecretSealed: sealed, Types: asked,
		CreatedBy: proof.Actor(credential.From(r.Context())).ID, MayReachInside: inside}, domain.MaxWebhooks, event)
	if err != nil {
		return err
	}
	h.tell(r.Context(), id)
	out := shown(row)
	out.Secret = plain
	w.Header().Set("Cache-Control", "no-store")
	return httpx.JSON(w, http.StatusCreated, out)
}

func (h *Hooks) change(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Version int64    `json:"version"`
		URL     *string  `json:"url"`
		Types   []string `json:"types"`
		Enabled *bool    `json:"enabled"`
	}
	if err := httpx.Decode(r, &in, 16<<10); err != nil {
		return err
	}
	if in.Version < 1 {
		return httpx.Invalid("version")
	}
	row, err := h.Store.Webhook(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	// The proof is judged by this row, so nothing may be written over a newer one. An older version is a request that was
	// sent again, which the store answers.
	if in.Version > row.Version {
		return errs.New("version_conflict", map[string]any{"version": row.Version})
	}
	by, was := proof.Actor(credential.From(r.Context())).ID, row
	if in.Types != nil {
		if row.Types, err = types(in.Types); err != nil {
			return err
		}
	}
	// Switching it off asks for no proof, and neither does sending what is there already.
	if in.URL != nil && (*in.URL != was.URL || mayInside(r.Context()) && !was.MayReachInside) || !slices.Equal(row.Types, was.Types) ||
		in.Enabled != nil && *in.Enabled && (!was.Enabled || was.FailingSince != 0) {
		if err := h.proven(r.Context()); err != nil {
			return err
		}
	}
	// The permission is of whoever wrote the address. Somebody without the right who sends the address it already
	// has writes nothing; with the right, sending it gives the permission.
	if inside := mayInside(r.Context()); in.URL != nil && (*in.URL != row.URL || inside) {
		if err := h.address(r.Context(), *in.URL, inside); err != nil {
			return err
		}
		// Whoever chooses where the events go answers for it.
		if *in.URL != row.URL {
			row.URL, row.CreatedBy = *in.URL, by
		}
		row.MayReachInside = inside
	}
	if in.Enabled != nil {
		if *in.Enabled {
			row.FailingSince = 0
			if !row.Enabled {
				row.CreatedBy = by
			}
		}
		row.Enabled = *in.Enabled
	}
	event, err := h.changed(r.Context(), row.ID)
	if err != nil {
		return err
	}
	row, err = h.Store.PutWebhook(r.Context(), row, in.Version, event)
	if err != nil {
		return err
	}
	if !row.Enabled {
		h.forget(r.Context(), row.ID)
	}
	h.tell(r.Context(), row.ID)
	return httpx.JSON(w, http.StatusOK, shown(row))
}

// delete asks for a proof: the address and the list of its deliveries go too, and no other place says where the events went.
func (h *Hooks) delete(w http.ResponseWriter, r *http.Request) error {
	if err := h.proven(r.Context()); err != nil {
		return err
	}
	id := r.PathValue("id")
	event, err := h.changed(r.Context(), id)
	if err != nil {
		return err
	}
	found, err := h.Store.DeleteWebhook(r.Context(), id, event)
	if err != nil {
		return err
	}
	if !found {
		return errs.New("not_found")
	}
	h.forget(r.Context(), id)
	h.remove(r.Context(), id)
	h.tell(r.Context(), id)
	return httpx.NoContent(w)
}

func (h *Hooks) newSecret(w http.ResponseWriter, r *http.Request) error {
	if err := h.proven(r.Context()); err != nil {
		return err
	}
	row, err := h.Store.Webhook(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	plain, sealed, err := h.secret(r.Context(), row.ID)
	if err != nil {
		return err
	}
	event, err := h.changed(r.Context(), row.ID)
	if err != nil {
		return err
	}
	if _, err := h.Store.SetWebhookSecret(r.Context(), row.ID, sealed, event); err != nil {
		return err
	}
	h.tell(r.Context(), row.ID)
	w.Header().Set("Cache-Control", "no-store")
	return httpx.JSON(w, http.StatusOK, map[string]string{"secret": plain})
}
