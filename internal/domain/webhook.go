package domain

import (
	"regexp"
	"strings"
)

// The limits of the webhooks.
const (
	MaxWebhooks     = 20
	MaxWebhookTypes = 50
	MaxWebhookURL   = 2048
)

// A prefix of an event type names at least a product.
var typePrefix = regexp.MustCompile(`^[a-z][a-z0-9_]*\.([a-z0-9_]+\.)*([a-z0-9_]+)?$`)

// WebhookType tells whether a prefix may be asked for. A command is never delivered: it can hold a code or a link.
func WebhookType(prefix string) bool {
	return len(prefix) <= 200 && typePrefix.MatchString(prefix) && !strings.HasPrefix(prefix, "cmd.")
}
