package config

import (
	"net/http"

	"github.com/iRavenIO/odin/internal/proof"
)

// proofs says for each setting whether writing it asks for a recent proof of who the caller is: yes, unless it changes only
// looks or words. A setting that is not here asks too, so that one of a newer product is never open by an oversight.
var proofs = map[string]bool{
	"heimdall.apps.apple":                    true, // which applications of Apple sign people in
	"heimdall.invite.days":                   true, // how long an invitation lets somebody in
	"heimdall.keys.user_keys":                true, // whether everybody makes keys of their own
	"heimdall.manager.rights":                true,
	"heimdall.members.roles":                 true,
	"heimdall.registration.policy":           true,
	"heimdall.session.idle_days":             true, // how long a sign-in lasts
	"heimdall.session.max_days":              true,
	"heimdall.signin.email_code.enabled":     true,
	"heimdall.signin.passkey.enabled":        true,
	"heimdall.signin.password.enabled":       true,
	"heimdall.signin.require_verified_email": true,
	"heimdall.signin.totp.enabled":           true,
	"heimdall.token.access_minutes":          true,
	"heimdall.token.attribute_names":         true, // the products' ceilings hang on them
	"heimdall.token.signing_key_days":        true,

	"odin.alerts.mail_roles":                        true,
	"odin.alerts.repeat_hours":                      true,
	"odin.brand.color":                              false,
	"odin.brand.logo_dark_url":                      false,
	"odin.brand.logo_url":                           false,
	"odin.brand.name":                               false,
	"odin.bifrost.enabled":                          true,
	"odin.brokkr.enabled":                           true,
	"odin.mimir.enabled":                            true,
	"odin.dagr.enabled":                             true,
	"odin.events.keep_days":                         true,
	"odin.forseti.enabled":                          true,
	"odin.ledger.waiting":                           true,
	"odin.mail.per_address_per_hour":                true,
	"odin.net.allow_private":                        true, // whether an address that a member types reaches the private network
	"odin.portal.default_language":                  false,
	"odin.portal.home":                              false,
	"odin.portal.languages":                         false,
	"odin.portal.privacy_url":                       true,  // a link leads people elsewhere
	"odin.portal.show_access":                       false, // what the portal shows; the routes behind it stay as they are
	"odin.portal.show_keys":                         false,
	"odin.portal.show_safe":                         false,
	"odin.portal.show_usage":                        false,
	"odin.portal.signin_text":                       false,
	"odin.portal.signin_title":                      false,
	"odin.portal.support_url":                       true,
	"odin.portal.terms_url":                         true,
	"odin.resource.mail.encryption":                 true, // the links that set a password go through this server
	"odin.resource.mail.from_address":               true,
	"odin.resource.mail.from_name":                  true,
	"odin.resource.mail.host":                       true,
	"odin.resource.mail.password":                   true,
	"odin.resource.mail.port":                       true,
	"odin.resource.mail.user":                       true,
	"odin.resource.object_store.access_key":         true,
	"odin.resource.object_store.bucket":             true,
	"odin.resource.object_store.conditional_writes": true,
	"odin.resource.object_store.endpoint":           true,
	"odin.resource.object_store.path_style":         true,
	"odin.resource.object_store.region":             true,
	"odin.resource.object_store.secret_key":         true,
	"odin.resource.trace_store.endpoint":            true,
	"odin.resource.trace_store.password":            true,
	"odin.resource.trace_store.secure":              true,
	"odin.resource.trace_store.user":                true,

	"huginn.call.max_body_mb":                true,
	"huginn.call.timeout_first_byte_seconds": true,
	"huginn.call.timeout_seconds":            true,
	"huginn.files.keep_days":                 true,
	"huginn.files.max_mb":                    true,
	"huginn.files.max_open_uploads":          true,
	"huginn.files.max_total_mb":              true,
	"huginn.guards.chunk_chars":              true,
	"huginn.jobs.expire_days":                true,
	"huginn.jobs.max_result_mb":              true,
	"huginn.meter.default_output_tokens":     true,
	"huginn.meter.timezone":                  true,
	"huginn.names.model_slugs":               true,
	"huginn.usage.keep_days":                 true,

	"saga.capture":                     true,
	"saga.capture.names":               true,
	"saga.content.max_kb":              true,
	"saga.evals.key":                   true,
	"saga.evals.parallel":              true,
	"saga.grafana.clickhouse_password": true, // opens the traces to Grafana, as the next one
	"saga.grafana.enabled":             true,
	"saga.keep.content_days":           true,
	"saga.keep.facts_days":             true,
	"saga.media.max_mb":                true,
	"saga.share.hours":                 true, // how long a shared link lets anybody in

	"muninn.embed.key":                    true,
	"muninn.embed.name":                   true,
	"muninn.file.max_mb":                  true,
	"muninn.keys.hold_seconds":            true,
	"muninn.members.access":               true, // whether others read a member's space
	"muninn.members.consent_hours":        true,
	"muninn.shared.max_mb":                true,
	"muninn.space.max_mb":                 true,
	"muninn.sql.cache_mb":                 true,
	"muninn.sql.exec_ms":                  true,
	"muninn.sql.query_ms":                 true,
	"muninn.state.cache_mb":               true,
	"muninn.table.max_mb":                 true,
	"muninn.templates.catchup_per_second": true,
	"muninn.trash.days":                   true,
	"muninn.vectors.max_items":            true,
	"muninn.vectors.segment_items":        true,
	"muninn.versions.keep_count":          true,
	"muninn.versions.keep_days":           true,

	"vor.backup.keep_days":             true,
	"vor.check.hours":                  true,
	"vor.export.keep_hours":            true,
	"vor.ingest.max_batch_mb":          true,
	"vor.ingest.max_waiting_mb":        true,
	"vor.ingest.max_waiting_sender_mb": true,
	"vor.ledger.block_ms":              true,
	"vor.senders.auto_approve":         true, // lets every new sender in
	"vor.senders.silent_days":          true,

	"brokkr.bundle.max_files":  true,
	"brokkr.bundle.max_mib":    true,
	"brokkr.check.self":        true,
	"brokkr.index.hours":       true,
	"brokkr.install.unchecked": true,
	"brokkr.publish.per_hour":  true,

	"forseti.documents.max_kib": true,
	"forseti.effective.hours":   true,
}

// proven refuses a write of the setting that asks for a recent proof and has none.
func (s *Service) proven(r *http.Request, name string) error {
	if asks, listed := proofs[name]; listed && !asks {
		return nil
	}
	return proof.Ask(r.Context(), s.Store.Clock)
}
