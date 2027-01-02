package events

import (
	"context"
	"encoding/json"

	"github.com/iRavenIO/odin/internal/ledger"
	"github.com/iRavenIO/odin/internal/upgrade"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/queue"
	"github.com/iRavenIO/odin/pkg/version"
)

// ReleaseConsumer reads which releases were installed. The job that installs one has no folder of its own in which a record could wait.
const ReleaseConsumer = "odin-events-releases"

// Releases tells the ledger of installed releases.
type Releases struct {
	Ledger ledger.Ledger
	// Products are those that are on.
	Products []string
}

// Run takes messages until ctx ends. consumer is ReleaseConsumer, except in a test.
func (s *Releases) Run(ctx context.Context, q *queue.Conn, consumer string, ready func() bool) error {
	return q.ConsumeBatch(ctx, Stream, consumer, []string{upgrade.InstalledSubject}, queue.BatchOptions{Ready: ready},
		func(ctx context.Context, batch []*queue.Delivery) error {
			for _, d := range batch {
				s.Handle(ctx, d.Message)
			}
			return nil
		})
}

// Handle tells of one release. A message that names none is passed over.
func (s *Releases) Handle(ctx context.Context, m queue.Message) {
	var in upgrade.Installed
	if json.Unmarshal(m.Data, &in) != nil {
		in = upgrade.Installed{}
	}
	if _, err := version.Parse(in.Version); err != nil {
		logx.Event(ctx, "release.refused", logx.ID(m.ID))
		return
	}
	s.Ledger.Installed(ctx, in.Version, in.Image, s.Products)
}
