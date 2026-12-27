package upgrade

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/iRavenIO/odin/pkg/version"
)

// No release up to 0.4.0 wrote the installed release into the row when it was upgraded to: an installation that was
// begun with an older one and runs 0.4 still has the older one there, and every later release would be refused.
const (
	settleMinor   = "0.4"
	settleRelease = "0.4.0"
)

// unsettled tells whether the row names a release older than the one the database holds.
func (j *Job) unsettled(ctx context.Context, row string) (bool, error) {
	have, err := version.Parse(row)
	if four, _ := version.Parse(settleRelease); err != nil || !version.Newer(four, have) {
		return false, nil
	}
	short, err := j.shortOfFour(ctx)
	return len(short) == 0, err
}

// shortOfFour names the products that are on whose database lacks files of 0.4.0.
func (j *Job) shortOfFour(ctx context.Context) ([]string, error) {
	applied, err := j.Rows.Applied(ctx)
	if err != nil {
		return nil, failed("database", err)
	}
	var out []string
	for _, p := range j.Products {
		if applied[p] < version.Released[settleMinor][p].RQLite {
			out = append(out, p)
		}
	}
	return out, nil
}

// settle brings the row to 0.4.0, only where everything says that 0.4 is what is installed.
func (j *Job) settle(ctx context.Context) error {
	row, ok, err := j.Rows.Installation(ctx)
	if err != nil {
		return failed("database", err)
	}
	have, errHave := version.Parse(row.Version)
	mine, errMine := version.Parse(version.Release)
	four, _ := version.Parse(settleRelease)
	switch {
	case !ok:
		j.say("nothing to do")
		return nil
	case errHave != nil || errMine != nil:
		return failed("release", errors.Join(errHave, errMine))
	case !version.Newer(four, have):
		// An earlier try may have changed the row and failed to publish it.
		if err := j.tell(ctx); err != nil {
			return err
		}
		j.say("nothing to do")
		return nil
	case version.Newer(four, mine):
		return &Refused{"older_release", "run this step with release " + settleMinor + " or later"}
	case row.UpgradingTo != "":
		return &Refused{"other_upgrade", fmt.Sprintf("the upgrade to %s is not finished: run its steps to the end", row.UpgradingTo)}
	}
	short, err := j.shortOfFour(ctx)
	if err != nil {
		return err
	}
	if j.Traced != nil {
		traced, set, err := j.Traced(ctx)
		if err != nil {
			return failed("trace_store", err)
		}
		for _, p := range j.Products {
			if set && traced[p] < version.Released[settleMinor][p].ClickHouse && !slices.Contains(short, p) {
				short = append(short, p)
			}
		}
	}
	if len(short) > 0 {
		return &Refused{"not_at_release", fmt.Sprintf("not every table of %s is there: run \"migrate\" of release %s of %s, "+
			"then this step again. Nothing was changed", settleRelease, settleMinor, strings.Join(short, ", "))}
	}
	if err := j.every(ctx, row.Version, func(copies map[string]running) error {
		for field, r := range copies {
			if minor(r.release) != settleMinor {
				return &Refused{"not_at_release", fmt.Sprintf("a copy of %s runs release %s: every copy must run %s. Nothing "+
					"was changed", strings.ReplaceAll(field, ":", " "), r.release, settleMinor)}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	changed, err := j.Rows.Settle(ctx, row.Version, settleRelease)
	if err != nil {
		return failed("database", err)
	}
	if !changed {
		return failed("changed", errors.New("the installation changed while the step ran: run it again"))
	}
	if err := j.tell(ctx); err != nil {
		return err
	}
	j.say("release %s is recorded as installed", settleRelease)
	return nil
}

// every looks at the copies for as long as Hold and stops at the first fault.
func (j *Job) every(ctx context.Context, installed string, look func(map[string]running) error) error {
	since := j.Now()
	for {
		copies, err := j.copies(ctx, installed)
		if err != nil {
			return err
		}
		if err := look(copies); err != nil {
			return err
		}
		if j.Now().Sub(since) >= j.Hold {
			return nil
		}
		if err := j.pause(ctx); err != nil {
			return err
		}
	}
}
