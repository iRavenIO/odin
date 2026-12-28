package config

import (
	"bytes"
	"encoding/json"

	"github.com/iRavenIO/odin/pkg/detect"
)

var addresses = func() detect.Detector {
	d, err := detect.New(detect.Email, nil)
	if err != nil {
		panic("config: there is no detector of email addresses")
	}
	return d
}()

// mostAnnounced is the most bytes of both values in an event. A message can be six times as long, since JSON writes a
// character such as < with six, and the queue takes 1 MB.
const mostAnnounced = 128 << 10

// announced is a change as the event tells it. A message never holds an email address, and
// the record of events keeps the message: when either value holds one, both are left out. So are values that would
// make the message larger than the queue takes.
func announced(c Change) Change {
	if len(c.Old)+len(c.New) > mostAnnounced || holdsAddress(c.Old) || holdsAddress(c.New) {
		c.Old, c.New, c.LeftOut = nil, nil, true
	}
	return c
}

// holdsAddress looks at every text of a value, as it reads after decoding, the names in an object too. A value
// that cannot be read counts as one that holds an address.
func holdsAddress(value json.RawMessage) bool {
	if len(value) == 0 {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(value))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return true
	}
	var holds func(any) bool
	found := func(s string) bool { return len(detect.Find(s, addresses)) > 0 }
	holds = func(v any) bool {
		switch v := v.(type) {
		case string:
			return found(v)
		case []any:
			for _, e := range v {
				if holds(e) {
					return true
				}
			}
		case map[string]any:
			for name, e := range v {
				if found(name) || holds(e) {
					return true
				}
			}
		}
		return false
	}
	return holds(v)
}
