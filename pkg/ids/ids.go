// Package ids makes and reads the ids of every record: a prefix, an underscore and a ULID in lower case.
package ids

import (
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

const (
	ulidLength = 26
	alphabet   = "0123456789abcdefghjkmnpqrstvwxyz"
)

var errForm = errors.New("ids: not an id")

// New makes an id with the prefix. Ids made later sort later, to the millisecond.
func New(prefix string) string {
	if !validPrefix(prefix) {
		panic("ids: a prefix is lower-case letters")
	}
	return prefix + "_" + strings.ToLower(ulid.MustNew(ulid.Now(), rand.Reader).String())
}

// Valid tells whether id has the form of an id with this prefix.
func Valid(id, prefix string) bool {
	return prefix != "" && Prefix(id) == prefix
}

// Time returns the moment inside the id.
func Time(id string) (time.Time, error) {
	if Prefix(id) == "" {
		return time.Time{}, errForm
	}
	u, err := ulid.ParseStrict(strings.ToUpper(id[len(id)-ulidLength:]))
	if err != nil {
		return time.Time{}, errForm
	}
	return ulid.Time(u.Time()).UTC(), nil
}

// Prefix returns the id's prefix, or an empty string when id does not have the form of an id.
func Prefix(id string) string {
	at := len(id) - ulidLength - 1
	if at < 1 || id[at] != '_' || !validPrefix(id[:at]) {
		return ""
	}
	body := id[at+1:]
	// 26 characters hold 130 bits and a ULID has 128, so the first is at most 7.
	if body[0] > '7' {
		return ""
	}
	for i := range len(body) {
		if strings.IndexByte(alphabet, body[i]) < 0 {
			return ""
		}
	}
	return id[:at]
}

func validPrefix(p string) bool {
	if p == "" {
		return false
	}
	for i := range len(p) {
		if p[i] < 'a' || p[i] > 'z' {
			return false
		}
	}
	return true
}
