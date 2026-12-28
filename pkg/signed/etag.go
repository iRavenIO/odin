package signed

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ETag is the value of the header ETag for a document, its quotes included: the SHA-256 of the kid, the epoch, the seq
// and the product's own strings, in hex, then a dot and the iat.
func ETag(kid string, epoch, seq int64, more []string, iat int64) string {
	return `"` + state(kid, epoch, seq, more) + "." + strconv.FormatInt(iat, 10) + `"`
}

// state writes the length before each part, so that no two states give the same bytes.
func state(kid string, epoch, seq int64, more []string) string {
	h := sha256.New()
	for _, part := range append([]string{kid, strconv.FormatInt(epoch, 10), strconv.FormatInt(seq, 10)}, more...) {
		_, _ = fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// NotModified says whether a client's document, named by the header If-None-Match, is still good to keep: it has the
// same key, epoch, seq and strings, and less than half of its life has passed. Only then may the answer be 304. A
// client that sends a false iat harms nobody but itself: its document still ends at its own exp.
func NotModified(ifNoneMatch string, now time.Time, life time.Duration, kid string, epoch, seq int64, more []string) bool {
	if life <= 0 {
		return false
	}
	current := state(kid, epoch, seq, more)
	for tag := range strings.SplitSeq(ifNoneMatch, ",") {
		// A proxy that compresses an answer marks its tag as weak.
		tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
		if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
			continue
		}
		before, after, _ := strings.Cut(tag[1:len(tag)-1], ".")
		iat, err := strconv.ParseInt(after, 10, 64)
		if before != current || err != nil || iat < 0 || iat > now.Unix()+ahead {
			continue
		}
		if now.Sub(time.Unix(iat, 0)) < life/2 {
			return true
		}
	}
	return false
}
