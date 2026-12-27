// Package domain holds Odin's types and rules that touch no store and no HTTP.
package domain

import (
	"github.com/iRavenIO/odin/pkg/authz"
	"github.com/iRavenIO/odin/pkg/errs"
)

// The prefixes of Odin's ids.
const (
	TenantPrefix      = "tnt"
	EventPrefix       = "evt"
	WebhookPrefix     = "whk"
	DeliveryPrefix    = "whd"
	AlertPrefix       = "alr"
	MailRequestPrefix = "mlr"
)

// The codes and roles are registered once, when a program or a test that uses this package starts.
func init() {
	errs.Register("setting_unknown", 404, "No product declared this setting.")
	errs.Register("setting_invalid", 400, "The value breaks a limit or a constraint.")
	errs.Register("setting_locked", 409, "The setting is set by the deployment.")
	errs.Register("resource_test_failed", 422, "The test of the resource failed.")
	errs.Register("install_step_missing", 409, "A required step is not ready.")
	errs.Register("document_unknown", 404, "The installation names no such document.")
	errs.Register("document_too_large", 413, "A document has at most 256 KiB.")
	errs.Register("version_required", 428, "The header If-Match must name the version that was read.")
	errs.Register("webhook_limit", 409, "There are as many webhooks as an installation may have.")

	read := []string{"odin.settings.read", "odin.events.read", "odin.webhooks.read", "odin.alerts.read"}
	authz.RegisterRole("reader", read...)
	authz.RegisterRole("developer", append(read, "odin.webhooks.write")...)
	admin := append(read, "odin.settings.write", "odin.documents.write", "odin.webhooks.write", "odin.alerts.write")
	authz.RegisterRole("admin", admin...)
	authz.RegisterRole("owner", append(admin, "odin.resources.write")...)
}
