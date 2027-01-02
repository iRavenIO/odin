package config

import (
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/credential"
	"github.com/iRavenIO/odin/pkg/httpx"
)

const (
	read  = "odin.settings.read"
	write = "odin.settings.write"
	save  = "odin.resources.write"
	draft = "odin.documents.write"
)

// Routes registers the config service's routes. Without a service there are none: the other services of the
// program listen too, and serve nothing of this.
func Routes(d authz.Deps, s *Service) *authz.Router {
	rt := authz.NewRouter(d)
	if s == nil {
		return rt
	}
	// The installer needs every route but those of the documents, of the changes of a setting and of what a person can use.
	open := httpx.OpenDuringInstall()
	anyone := authz.Rule{AllowAnonymous: true}
	rt.Handle("GET /odin/v1/install", s.installation, anyone, open)
	rt.Handle("POST /odin/v1/install/check-address", s.checkAddress, authz.Rule{Permission: save}, open)
	rt.Handle("GET /odin/v1/install/ping", s.ping, anyone, open)
	rt.Handle("POST /odin/v1/install/steps/{step}", s.confirmStep, authz.Rule{Permission: save}, open)
	rt.Handle("POST /odin/v1/install/finish", s.finish, authz.Rule{Permission: save}, open)
	rt.Handle("GET /odin/v1/brand", s.brand, anyone, open)
	rt.Handle("GET /odin/v1/portal", s.portal, anyone, open)
	rt.Handle("GET /odin/v1/products", s.optional, anyone, open)
	rt.Handle("GET /odin/v1/settings", s.list, authz.Rule{Permission: read, Narrow: read}, open)
	rt.Handle("GET /odin/v1/settings/{name}", s.get, authz.Rule{Permission: read, Narrow: read}, open)
	rt.Handle("GET /odin/v1/settings/{name}/changes", s.changes, authz.Rule{Permission: read, Narrow: read, KeyForOne: true})
	rt.Handle("PUT /odin/v1/settings/{name}", s.put, authz.Rule{Permission: write, Narrow: write}, open)
	rt.Handle("DELETE /odin/v1/settings/{name}", s.remove, authz.Rule{Permission: write, Narrow: write}, open)
	rt.Handle("GET /odin/v1/resources", s.listResources, authz.Rule{Permission: read}, open)
	rt.Handle("POST /odin/v1/resources/{name}/test", s.testResource, authz.Rule{Permission: write}, open)
	rt.Handle("PUT /odin/v1/resources/{name}", s.putResource, authz.Rule{Permission: save}, open)
	// An app that a person signed in to asks for that person. A key does not: it knows its own scopes.
	rt.Handle("GET /odin/v1/me/products", s.myProducts, authz.Rule{AllowUser: true, UserScope: credential.OpenID, OwnApp: true})
	// Every person who is signed in reads a document, also from an application that the owner marked as their own.
	signedIn := authz.Rule{AllowUser: true, OwnApp: true}
	drafts := authz.Rule{Permission: draft, Narrow: draft}
	rt.Handle("GET /odin/v1/documents", s.listDocuments, drafts)
	rt.Handle("GET /odin/v1/documents/{name}", s.readDocument, signedIn)
	rt.Handle("PUT /odin/v1/documents/{name}", s.putDocument, drafts)
	rt.Handle("DELETE /odin/v1/documents/{name}", s.emptyDocument, drafts)
	rt.Handle("GET /odin/v1/documents/{name}/versions", s.listVersions, drafts)
	rt.Handle("GET /odin/v1/documents/{name}/versions/{version}", s.readVersion, drafts)
	return rt
}
