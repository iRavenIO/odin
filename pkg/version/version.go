// Package version knows which release this program is, which one is installed, and whether the two may meet.
// An upgrade goes one minor release at a time, so at most two forms of anything stored exist side by side.
package version

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/iRavenIO/odin/pkg/cache"
	"github.com/iRavenIO/odin/pkg/clock"
	"github.com/iRavenIO/odin/pkg/install"
	"github.com/iRavenIO/odin/pkg/logx"
)

// Release is this program's release. The build sets it: -ldflags "-X github.com/iRavenIO/odin/pkg/version.Release=0.2.1".
var Release = "0.0.0"

// ExitRefused is the status a service ends with when CheckStart refuses.
const ExitRefused = 78

const reportLife = 30 * time.Second

var reportEvery = 10 * time.Second

// V is a release number.
type V struct{ Major, Minor, Patch int }

var form = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)

// Parse reads a release number of the form 1.2.3.
func Parse(s string) (V, error) {
	m := form.FindStringSubmatch(s)
	if m == nil {
		return V{}, errors.New("version: a release is three numbers, 1.2.3")
	}
	var n [3]int
	for i := range n {
		n[i], _ = strconv.Atoi(m[i+1])
	}
	return V{n[0], n[1], n[2]}, nil
}

// Step says how far apart two releases are: 0 for the same minor, 1 for the next one, which after the last minor of a
// major is the first of the next major, and -1 for anything else.
func Step(from, to V) int {
	switch {
	case from.Major == to.Major && from.Minor == to.Minor:
		return 0
	case from.Major == to.Major && to.Minor == from.Minor+1:
		return 1
	case to.Major == from.Major+1 && to.Minor == 0:
		if last, ended := lastMinor[from.Major]; ended && last == from.Minor {
			return 1
		}
	}
	return -1
}

// CheckStart refuses to start beside a release that this one does not understand. An empty installed is a fresh installation.
func CheckStart(installed, upgradingTo string) error {
	if installed == "" {
		return nil
	}
	mine, err := Parse(Release)
	if err != nil {
		return err
	}
	have, err := Parse(installed)
	if err != nil {
		return err
	}
	if Step(have, mine) >= 0 {
		return nil
	}
	if upgradingTo != "" {
		to, err := Parse(upgradingTo)
		if err != nil {
			return err
		}
		if Step(to, mine) == 0 {
			return nil
		}
	}
	// Both were parsed, so they hold numbers and nothing else.
	logx.Event(context.Background(), "version.refused", logx.Version(logx.Word(installed+" installed, "+Release+" refused")))
	return fmt.Errorf("version: release %s cannot start: release %s is installed, and only the next minor release may follow it", Release, installed)
}

// MayApply tells whether this program may bring new tables into an installation: its release is not newer than the
// installed minor release, or an upgrade to its own minor release has begun, which is after a copy of the database was
// taken and checked. An empty installed is a fresh installation.
func MayApply(installed, upgradingTo string) error {
	if installed == "" {
		return nil
	}
	mine, err := Parse(Release)
	if err != nil {
		return err
	}
	have, err := Parse(installed)
	if err != nil {
		return err
	}
	if !Newer(mine, have) {
		return nil
	}
	if upgradingTo != "" {
		to, err := Parse(upgradingTo)
		if err != nil {
			return err
		}
		if Step(to, mine) == 0 {
			return nil
		}
	}
	return fmt.Errorf("version: release %s is installed and the upgrade to %s has not begun, so nothing was changed: "+
		"run \"odin upgrade backup\" and \"odin upgrade expand\" with release %s first", installed, Release, Release)
}

// Newer tells whether a is a later minor release than b. A patch does not count.
func Newer(a, b V) bool { return a.Major > b.Major || a.Major == b.Major && a.Minor > b.Minor }

// Forms tells a product which form to write.
type Forms struct{ install *install.Reader }

// NewForms makes a Forms.
func NewForms(r *install.Reader) *Forms { return &Forms{r} }

// WriteOld tells whether the installed release is the one before this one: the forms of that release are written until
// the finishing work of the upgrade is asked for, which is when every copy runs the new release. When the installed
// release cannot be read it is true, because both releases read the old forms.
func (f *Forms) WriteOld(ctx context.Context) bool {
	s, err := f.install.State(ctx)
	if err != nil {
		return true
	}
	if s.Version == "" || s.Finishing == Release {
		return false
	}
	have, errHave := Parse(s.Version)
	mine, errMine := Parse(Release)
	return errHave != nil || errMine != nil || Step(have, mine) != 0
}

// Report tells, until ctx ends, that this copy of a service runs this release. It also does the product's part of
// finishing an upgrade: see OnFinish.
//
// The copy counts for an upgrade only while ready answers true; without ready it always does. It writes itself into
// the hash of ServicesKey and, for the releases that read only that, into an entry of its own. A copy that finds a
// later minor release installed than its own, at two looks in a row, stops the program: see Stop.
func Report(ctx context.Context, c cache.Client, product, service, copyID string, ready ...func() bool) {
	var finishing sync.WaitGroup
	finishing.Go(func() { newFinisher(c, product, copyID).run(ctx) })
	defer finishing.Wait()
	key := cache.Key("odin", "service", product, service, copyID)
	t := time.NewTicker(reportEvery)
	defer t.Stop()
	newer := 0
	for {
		up := true
		for _, f := range ready {
			up = up && f()
		}
		if err := report(ctx, c, product+":"+service+":"+copyID, key, up); err != nil && ctx.Err() == nil {
			logx.Event(ctx, "version.not_reported", logx.ErrorKind("cache"))
		}
		if installed, later := outrun(ctx, c); !later {
			newer = 0
		} else if newer++; newer == 2 {
			logx.Event(ctx, "version.outdated", logx.Version(logx.Word(installed+" installed, "+Release+" stops")))
			fmt.Fprintf(os.Stderr, "version: release %s is installed, which is newer than this copy of release %s: it stops\n",
				installed, Release)
			Stop()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Entry is what one copy of a service says about itself in the hash of ServicesKey, in the field
// <product>:<service>:<copy>. At is the server's time in milliseconds.
type Entry struct {
	Release string `json:"release"`
	Ready   bool   `json:"ready"`
	At      int64  `json:"at"`
}

// ServicesKey is the hash of the copies.
func ServicesKey() string { return cache.Key("odin", "services") }

// EntryLife is how long a copy counts after it last wrote itself.
const EntryLife = reportLife

func report(ctx context.Context, c cache.Client, field, key string, ready bool) error {
	var errKey error
	if ready {
		errKey = c.Set(ctx, key, Release, reportLife)
	}
	hash, ok := c.(cache.Registry)
	if !ok {
		return errKey
	}
	now, err := hash.Time(ctx)
	if err != nil {
		return err
	}
	b, err := json.Marshal(Entry{Release, ready, now.UnixMilli()})
	if err != nil {
		return err
	}
	return errors.Join(errKey, hash.HSet(ctx, ServicesKey(), field, string(b)))
}

// Stop ends this program the way its supervisor does, so that running requests end first.
var Stop = func() {
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(syscall.SIGTERM)
	}
}

// outrun reads the installed release anew and tells whether it is a later minor release than this program's. A
// program built without a release has none to compare.
func outrun(ctx context.Context, c cache.Client) (string, bool) {
	if Release == "0.0.0" {
		return "", false
	}
	s, err := install.NewReader(c, clock.System{}).State(ctx)
	if err != nil {
		return "", false
	}
	have, errHave := Parse(s.Version)
	mine, errMine := Parse(Release)
	return s.Version, errHave == nil && errMine == nil && Newer(have, mine)
}

var formLine = regexp.MustCompile(`^([a-z][a-z0-9_.]*) ([1-9][0-9]*)$`)

// ReadForms reads a product's forms.txt: one line per stored thing, its name and the number of its form.
func ReadForms(r io.Reader) (map[string]int, error) {
	out := map[string]int{}
	for s := bufio.NewScanner(r); ; {
		if !s.Scan() {
			return out, s.Err()
		}
		line := strings.TrimSpace(s.Text())
		if line == "" {
			continue
		}
		m := formLine.FindStringSubmatch(line)
		if m == nil {
			return nil, errors.New("version: a line of forms.txt is a name and a number: " + line)
		}
		if _, twice := out[m[1]]; twice {
			return nil, errors.New("version: named twice in forms.txt: " + m[1])
		}
		out[m[1]], _ = strconv.Atoi(m[2])
	}
}

// Next is the release that must follow this one: the next minor release, or after the last minor of a major the
// first of the next major.
func Next(v V) string {
	if last, ended := lastMinor[v.Major]; ended && last == v.Minor {
		return fmt.Sprintf("%d.0.x", v.Major+1)
	}
	return fmt.Sprintf("%d.%d.x", v.Major, v.Minor+1)
}
