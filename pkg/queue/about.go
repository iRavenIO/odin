package queue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The kinds of an About: what happened, in words that mean the same for every source.
const (
	Opened    = "opened"
	Changed   = "changed"
	Accepted  = "accepted"
	Closed    = "closed"
	Mentioned = "mentioned"
	Answered  = "answered"
	Finished  = "finished"
	Due       = "due"
)

// Kinds are all kinds of an About.
func Kinds() []string {
	return []string{Opened, Changed, Accepted, Closed, Mentioned, Answered, Finished, Due}
}

// longestWord is the most characters of a text of an About or a Cause.
const longestWord = 200

// About says in general words what an event is about, so that a program can read it without knowing the product. Each text is
// an id or a word of at most 200 characters, and never content, an address or a secret. Source and Kind are always there.
type About struct {
	// Source is the system that it comes from, and Place where in it: a mailbox, a project, a folder.
	Source string `json:"source"`
	Place  string `json:"place,omitempty"`
	// Kind is one of Kinds.
	Kind string `json:"kind"`
	// Subject is the one thing, Thread what belongs together, and Revision the state of the subject.
	Subject  string `json:"subject,omitempty"`
	Thread   string `json:"thread,omitempty"`
	Revision string `json:"revision,omitempty"`
	// Stranger says whether text of somebody outside the installation stands behind it. Nil is not known, and a message that is
	// made says true then. Read it with FromStranger.
	Stranger *bool `json:"stranger,omitempty"`
}

// FromStranger tells whether text of somebody outside may stand behind the event.
func (a About) FromStranger() bool { return a.Stranger == nil || *a.Stranger }

// Cause says which run caused an event. Depth is one more than that of the event which started the run, and 1 for a run that no
// event started. A program that starts runs can see a loop by it.
type Cause struct {
	Run   string `json:"run"`
	Depth int    `json:"depth"`
}

// Told are the two parts of a message that are not for every one.
type Told struct {
	About *About
	Cause *Cause
}

// ErrTold says that an About or a Cause is none.
var ErrTold = errors.New("queue: not a description of an event")

// with puts the parts into the message, or refuses them.
func (m Message) with(t Told) (Message, error) {
	if t.About != nil {
		a := *t.About
		if !slices.Contains(Kinds(), a.Kind) {
			return Message{}, fmt.Errorf("%w: about.kind is none of %s", ErrTold, strings.Join(Kinds(), ", "))
		}
		if a.Source == "" {
			return Message{}, fmt.Errorf("%w: about.source is empty", ErrTold)
		}
		for _, one := range []struct{ name, text string }{{"source", a.Source}, {"place", a.Place}, {"subject", a.Subject},
			{"thread", a.Thread}, {"revision", a.Revision}} {
			if !isWord(one.text) {
				return Message{}, fmt.Errorf("%w: about.%s", ErrTold, one.name)
			}
		}
		stranger := a.FromStranger()
		a.Stranger = &stranger
		m.About = &a
	}
	if t.Cause != nil {
		c := *t.Cause
		if c.Run == "" || !isWord(c.Run) || c.Depth < 1 {
			return Message{}, fmt.Errorf("%w: cause", ErrTold)
		}
		m.Cause = &c
	}
	return m, nil
}

// isWord tells whether the text is short and has no space and no sign that does not show. Empty is one.
func isWord(text string) bool {
	return utf8.ValidString(text) && utf8.RuneCountInString(text) <= longestWord &&
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) })
}

// EnvelopeTold is Envelope with what the event is about and what caused it.
func EnvelopeTold(tenant, subject string, actor Actor, data any, told Told, now time.Time) (Message, error) {
	m, err := envelope(tenant, subject, actor, data, now)
	if err != nil {
		return Message{}, err
	}
	return m.with(told)
}

// PublishTold is Publish with what the event is about and what caused it. A part that is none refuses the message.
func (c *Conn) PublishTold(ctx context.Context, subject string, actor Actor, data any, told Told) error {
	m, err := EnvelopeTold(c.tenant, subject, actor, data, told, c.clock.Now())
	if err != nil {
		return err
	}
	return c.send(ctx, subject, m)
}
