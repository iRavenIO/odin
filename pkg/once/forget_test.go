package once_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/httpx"
)

// answers counts the answers that lie in the database and in the cache.
func (p *place) answers() (table, cached int) {
	p.t.Helper()
	require.NoError(p.t, p.raw.QueryRow("SELECT COUNT(*) FROM demo_request_key WHERE answer IS NOT NULL").Scan(&table))
	keys, err := p.cache.Keys(p.t.Context(), "")
	require.NoError(p.t, err)
	for _, k := range keys {
		text, _, err := p.cache.Get(p.t.Context(), k)
		require.NoError(p.t, err)
		if strings.Contains(text, `"body":`) || strings.Contains(text, `"status":`) {
			cached++
		}
	}
	return table, cached
}

func (p *place) none() {
	p.t.Helper()
	table, cached := p.answers()
	require.Zero(p.t, table, "in the table")
	require.Zero(p.t, cached, "in the cache")
}

// destroy deletes a thing, as a service does before it forgets the answers.
func (p *place) destroy(id string) {
	p.t.Helper()
	_, err := p.raw.Exec("DELETE FROM demo_thing WHERE id = ?", id)
	require.NoError(p.t, err)
}

func TestForget_AnAccount(t *testing.T) {
	p := newPlace(t)
	one := p.call("a")
	p.who.Subject = "usr_2"
	other := p.call("a")
	table, cached := p.answers()
	require.Equal(t, 2, table)
	require.Zero(t, cached, "the answer is in one place")

	for range 2 {
		require.NoError(t, p.keeper.Forget(t.Context(), "usr_1"))
		table, cached = p.answers()
		require.Equal(t, 1, table)
		require.Zero(t, cached)
	}
	require.Equal(t, other.Body.String(), p.call("a").Body.String(), "of another caller")
	require.Equal(t, 2, p.runs)
	p.who.Subject = "usr_1"
	require.NotEqual(t, one.Body.String(), p.call("a").Body.String())
}

func TestForget_AThing(t *testing.T) {
	p := newPlace(t)
	p.id = "thg_first"
	p.call("a")
	p.id = ""
	p.who.Subject = "usr_2"
	other := p.call("a")
	p.who.Subject = "usr_1"
	p.destroy("thg_first")
	for range 2 {
		require.NoError(t, p.keeper.ForgetMade(t.Context(), "thg_first", "thg_unknown"))
		table, cached := p.answers()
		require.Equal(t, 1, table)
		require.Zero(t, cached)
		for range 2 {
			again := p.call("a")
			require.Equal(t, 404, again.Code, again.Body.String())
		}
		reason, _ := p.refused(p.call("another body"))
		require.Empty(t, reason, "the key is still that request's")
	}
	require.Len(t, p.things(), 1, "nothing is made again")
	p.who.Subject = "usr_2"
	runs := p.runs
	require.Equal(t, other.Body.String(), p.call("a").Body.String(), "of another thing")
	require.Equal(t, runs, p.runs)

	p.who.Subject = "usr_1"
	p.clock.Add(24 * time.Hour)
	require.Equal(t, 201, p.call("another body").Code, "the key is over")
	table, _ := p.answers()
	require.Equal(t, 2, table, "a new thing is kept again")
}

func TestForget_ManyThings(t *testing.T) {
	p := newPlace(t)
	p.call("a")
	made := p.things()[0]
	many := make([]string, 0, 251)
	for i := range 250 {
		many = append(many, fmt.Sprint("thg_", i))
	}
	require.NoError(t, p.keeper.ForgetMade(t.Context(), append(many, made)...))
	p.none()
	require.NoError(t, p.keeper.ForgetMade(t.Context()))
	require.Error(t, p.keeper.ForgetMade(t.Context(), "thg_1", ""))
}

// The run is at work when its answers are forgotten: before it writes its thing, and after that.
func TestForget_ARunAtWork(t *testing.T) {
	forget := map[string]func(p *place) error{
		"the account": func(p *place) error { return p.keeper.Forget(t.Context(), "usr_1") },
		"the thing":   func(p *place) error { return p.keeper.ForgetMade(t.Context(), "thg_x") },
	}
	for what, f := range forget {
		for _, when := range []string{"before the write", "after the write"} {
			t.Run(what+" "+when, func(t *testing.T) {
				p := newPlace(t)
				p.id = "thg_x"
				hook := func() { require.NoError(t, f(p)) }
				if when == "before the write" {
					p.before = hook
				} else {
					p.after = hook
				}
				p.call("a")
				p.none()
				p.call("a")
				p.none()
			})
		}
	}
	// The account was forgotten between the check of its token and the claim of the key.
	p := newPlace(t)
	require.NoError(t, p.keeper.Forget(t.Context(), "usr_1"))
	require.Equal(t, 201, p.call("a").Code)
	p.none()
	again := p.call("a")
	require.Equal(t, 201, again.Code, "at once: nobody is at work")
	require.Contains(t, again.Body.String(), p.things()[0])
	require.Len(t, p.things(), 1)
}

func TestForget_AStoreThatDoesNotAnswer(t *testing.T) {
	p := newPlace(t)
	p.id = "thg_x"
	p.call("a")
	p.down = true
	require.Error(t, p.keeper.Forget(t.Context(), "usr_1"))
	require.Error(t, p.keeper.ForgetMade(t.Context(), "thg_x"))
	p.down = false
	table, _ := p.answers()
	require.Equal(t, 1, table)
	// The cache holds no answer, so it is not needed.
	p.cache.SetDown(true)
	p.twice = true
	require.NoError(t, p.keeper.ForgetMade(t.Context(), "thg_x"))
	require.NoError(t, p.keeper.Forget(t.Context(), "usr_1"))
	p.cache.SetDown(false)
	p.none()
}

func TestForget_IsRememberedForADay(t *testing.T) {
	p := newPlace(t)
	count := func() (n int) {
		require.NoError(t, p.raw.QueryRow("SELECT COUNT(*) FROM demo_request_key").Scan(&n))
		return n
	}
	require.NoError(t, p.keeper.Forget(t.Context(), "usr_1"))
	require.NoError(t, p.keeper.ForgetMade(t.Context(), "thg_1"))
	require.Equal(t, 2, count())
	var all string
	require.NoError(t, p.raw.QueryRow("SELECT group_concat(place || user || made) FROM demo_request_key").Scan(&all))
	require.NotContains(t, all, "usr_1")
	require.NotContains(t, all, "thg_1")
	p.clock.Add(24*time.Hour - time.Millisecond)
	require.NoError(t, p.keeper.Sweep(t.Context()))
	require.Equal(t, 2, count())
	p.clock.Add(time.Millisecond)
	require.NoError(t, p.keeper.Sweep(t.Context()))
	require.Zero(t, count())
}

// before06 is a copy without the keeper, which knows only the cache.
func (p *place) before06() http.Handler {
	return httpx.Limits{Product: "demo", Cache: p.cache, Clock: p.clock, Caller: func(context.Context) httpx.CallerInfo { return p.who }}.
		Idempotency(0)(httpx.Handle(p.make))
}

// What was made is not made again by a copy that knows only the cache, however its answer went.
func TestForget_ACopyOfTheReleaseBeforeMakesNothingAgain(t *testing.T) {
	forget := func(p *place) { require.NoError(p.t, p.keeper.ForgetMade(p.t.Context(), "thg_x")) }
	for what, do := range map[string]func(p *place){
		"a repeat after it was forgotten": func(p *place) {
			p.call("a")
			p.destroy("thg_x")
			forget(p)
			require.Equal(p.t, 404, p.call("a").Code)
		},
		"a repeat that failed": func(p *place) {
			p.call("a")
			p.destroy("thg_x")
			forget(p)
			p.found = func() { panic("boom") }
			require.Panics(p.t, func() { p.call("a") })
		},
		"forgotten while the run was at work": func(p *place) {
			p.after = func() { forget(p); p.destroy("thg_x") }
			p.call("a")
		},
		"the run failed after its write": func(p *place) {
			p.after = func() { p.destroy("thg_x"); panic("boom") }
			require.Panics(p.t, func() { p.call("a") })
		},
	} {
		t.Run(what, func(t *testing.T) {
			p := newPlace(t)
			p.id = "thg_x"
			do(p)
			now := p.h
			p.h = p.before06()
			reason, _ := p.refused(p.call("a"))
			require.Equal(t, "in_progress", reason)
			require.Empty(t, p.things())
			p.h = now
			require.Equal(t, 404, p.call("a").Code, "at once: the database knows that it was made")
			require.Empty(t, p.things())
		})
	}
}

// The database does not take the first answer. The entry in the cache lasts an hour from the run that ended last.
func TestKeeper_TheEntryLastsFromTheLastRun(t *testing.T) {
	p := newPlace(t)
	p.after = func() { p.down = true }
	p.call("a")
	p.down = false
	p.clock.Add(50 * time.Minute)
	require.Equal(t, 201, p.call("a").Code)
	require.Equal(t, 2, p.runs)
	p.clock.Add(11 * time.Minute)
	p.h = p.before06()
	reason, _ := p.refused(p.call("a"))
	require.Equal(t, "in_progress", reason)
	require.Equal(t, 2, p.runs)
	require.Len(t, p.things(), 1)
}

// A copy of the release before knows nothing of what was forgotten. It keeps its answer only while the run is its own.
func TestForget_TakesTheRunAway(t *testing.T) {
	p := newPlace(t)
	p.id = "thg_x"
	run := "none"
	p.after = func() {
		require.NoError(t, p.keeper.ForgetMade(t.Context(), "thg_x"))
		require.NoError(t, p.raw.QueryRow("SELECT run FROM demo_request_key WHERE made = 'thg_x'").Scan(&run))
	}
	p.call("a")
	require.Empty(t, run)
}

// A finished request says "running" to a copy that asks nobody but the cache, so that it makes nothing a second time.
func TestKeeper_ACopyOfTheReleaseBeforeBesideIt(t *testing.T) {
	p := newPlace(t)
	one := p.call("a")
	now := p.h
	p.h = p.before06()
	reason, _ := p.refused(p.call("a"))
	require.Equal(t, "in_progress", reason)
	reason, _ = p.refused(p.call("another body"))
	require.Empty(t, reason)
	p.h = now
	require.Equal(t, one.Body.String(), p.call("a").Body.String())
	require.Equal(t, 1, p.runs)

	keys, err := p.cache.Keys(t.Context(), "")
	require.NoError(t, err)
	require.Len(t, keys, 1)
	text, _, err := p.cache.Get(t.Context(), keys[0])
	require.NoError(t, err)
	var entry map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &entry))
	require.Equal(t, "running", entry["state"], "the field that the release before reads")

	p.clock.Add(time.Hour)
	require.Equal(t, one.Body.String(), p.call("a").Body.String(), "the entry in the cache is over, the answer is not")
	require.Equal(t, 1, p.runs)
}

// While a repeat runs again after ForgetMade, the cache says so.
func TestForget_ARepeatHoldsTheKey(t *testing.T) {
	p := newPlace(t)
	p.id = "thg_x"
	p.call("a")
	require.NoError(t, p.keeper.ForgetMade(t.Context(), "thg_x"))
	during := ""
	p.found = func() { during, _ = p.refused(p.call("a")) }
	require.Equal(t, 201, p.call("a").Code)
	require.Equal(t, "in_progress", during)
	require.Equal(t, 2, p.runs)
}
