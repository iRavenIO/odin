package testkit

import (
	"testing"
	"time"
)

// The rules are the same ones that rules_integration_test.go checks against the real cache.
func TestFakes_BehaveAsReal(t *testing.T) {
	clk := Clock(time.Now())
	cacheRules(t, Cache(clk), "fake:", clk.Add)
}
