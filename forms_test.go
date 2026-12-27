package odin_test

import (
	"testing"

	"github.com/iRavenIO/odin/internal/publish"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/settings"
	"github.com/iRavenIO/odin/pkg/version/formstest"
)

func TestFormsFile_MatchesCode(t *testing.T) {
	forms := map[string]formstest.Form{
		"cache.odin.install":  {Number: install.Form},
		"queue.envelope":      {Number: queue.Form},
		"cache.odin.settings": {Number: publish.Form},
	}
	formstest.Check(t, ".", forms)
}

// A product's services read the settings entry, so their number is the one Odin publishes.
func TestSettingsEntry_OneNumber(t *testing.T) {
	if settings.Form != publish.Form {
		t.Fatalf("pkg/settings reads form %d and Odin publishes %d", settings.Form, publish.Form)
	}
}
