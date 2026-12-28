package signed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Place says whose mark it is: one issuer, one of its documents, and one person. Person is empty for a document that is
// for nobody in particular.
type Place struct {
	Issuer string `json:"iss"`
	Name   string `json:"name"`
	Person string `json:"sub"`
}

// Mark is what a device remembers of the newest document it took.
type Mark struct {
	Place
	V      int64  `json:"v"`
	Tenant string `json:"tid"`
	// Revision counts the writes at this place, from 1. It goes on when the mark is forgotten, so that a call from before
	// cannot bring the mark back.
	Revision int64 `json:"revision"`
	// Forgotten is a mark that was removed. Only V, Place and Revision then count.
	Forgotten bool `json:"forgotten,omitempty"`
	// Epoch and Key are the epoch and its public key.
	Epoch int64 `json:"epoch"`
	Key   JWK   `json:"jwk"`
	// Seq and IssuedAt are those of the document.
	Seq      int64 `json:"seq"`
	IssuedAt int64 `json:"iat"`
	// Latest is the highest iat that the device took in this epoch. Nothing here comes from the device's own clock.
	Latest int64 `json:"latest"`
	// Ended is the newest epoch the device learned of that began without the key before it, when it holds no document of
	// it yet. Documents of the epochs below it no longer count.
	Ended    int64  `json:"ended,omitempty"`
	Document []byte `json:"document"`
}

// Marks keeps the marks of a device.
type Marks interface {
	// Load gives the mark of a place, a forgotten one too, or nil when nothing was ever written there. A mark that cannot
	// be read is an error and never nil.
	Load(ctx context.Context, place Place) (*Mark, error)
	// Save writes a mark if the one that is kept, forgotten or not, has the revision before it, or if there is none and
	// the revision is 1. Else it writes nothing and gives false. The comparison and the write are one step, also for two
	// programs.
	Save(ctx context.Context, next Mark) (bool, error)
	// Forget replaces every mark of an issuer, also one that cannot be read, by a forgotten one of the next revision, and
	// says how many there were.
	Forget(ctx context.Context, issuer string) (int, error)
}

// Note says that the marks of an issuer were removed. The app must record it: from then on the device takes the newest
// epoch on the word of the issuer's address, as on its first day.
type Note struct {
	Issuer string    `json:"issuer"`
	At     time.Time `json:"at"`
	Marks  int       `json:"marks"`
}

func (n Note) String() string {
	return fmt.Sprintf("%s: %d marks of %s were removed; the device trusts its address anew", n.At.UTC().Format(time.RFC3339), n.Marks, n.Issuer)
}

// ForgetMark removes the marks of one issuer. It is the repair when somebody with the signing key also stood between the
// device and the issuer and led the device to an epoch of their own.
func ForgetMark(ctx context.Context, marks Marks, issuer string, now time.Time) (Note, error) {
	if marks == nil || issuer == "" || now.IsZero() {
		return Note{}, errors.New("signed: the marks, the issuer and the time are needed")
	}
	n, err := marks.Forget(ctx, issuer)
	if err != nil {
		return Note{}, fmt.Errorf("%w: %w", MarkUnavailable, err)
	}
	return Note{Issuer: issuer, At: now, Marks: n}, nil
}

// FileMarks keeps each mark in a file of a folder. Several programs may use the folder at once.
//
// A file has the mark's revision in its name and is never written again: a new revision is a new file, which appears
// whole or not at all and only if no other program made it first. Then the older ones go. A forgotten mark is a file too,
// without anything of the person.
type FileMarks struct{ dir string }

// NewFileMarks keeps the marks in the folder, which it makes if it is absent. The file system needs hard links.
func NewFileMarks(dir string) (*FileMarks, error) {
	if dir == "" {
		return nil, errors.New("signed: the folder of the marks has no name")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &FileMarks{dir}, nil
}

const (
	markEnd    = ".mark"
	unfinished = "new-"
	// longest is the number of digits of the highest revision.
	longest = 16
)

func digest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func ofIssuer(issuer string) string { return digest(issuer) + "-" }

func ofPlace(p Place) string { return ofIssuer(p.Issuer) + digest(p.Name, p.Person) + "-" }

// files gives the names of the files that begin with prefix, in the order of their revisions.
func (f *FileMarks) files(prefix string) ([]string, error) {
	all, err := os.ReadDir(f.dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range all {
		if strings.HasPrefix(e.Name(), prefix) && (prefix == unfinished || strings.HasSuffix(e.Name(), markEnd)) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, nil
}

func fileOf(prefix string, revision int64) string {
	return fmt.Sprintf("%s%0*d%s", prefix, longest, revision, markEnd)
}

// revisionOf reads the revision in a name of a file that begins with prefix.
func revisionOf(prefix, name string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimSuffix(name[len(prefix):], markEnd), 10, 64)
	if err != nil || n < 1 || n > largest || fileOf(prefix, n) != name {
		return 0, errors.New("signed: a file of the marks has another name")
	}
	return n, nil
}

// Load reads the file with the highest revision.
func (f *FileMarks) Load(ctx context.Context, place Place) (*Mark, error) {
	prefix := ofPlace(place)
	for range tries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		names, err := f.files(prefix)
		if err != nil || len(names) == 0 {
			return nil, err
		}
		name := names[len(names)-1]
		b, err := os.ReadFile(filepath.Join(f.dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			// A newer one took its place in between.
			continue
		}
		if err != nil {
			return nil, err
		}
		var m Mark
		if json.Unmarshal(b, &m) != nil || name != fileOf(prefix, m.Revision) || !m.Forgotten && m.Place != place {
			return nil, errors.New("signed: the file of the mark holds something else")
		}
		m.Place = place
		return &m, nil
	}
	return nil, errors.New("signed: the file of the mark is named and not there")
}

// Save makes the file of the next revision.
func (f *FileMarks) Save(_ context.Context, next Mark) (bool, error) {
	prefix := ofPlace(next.Place)
	names, err := f.files(prefix)
	if err != nil {
		return false, err
	}
	var kept int64
	if len(names) > 0 {
		if kept, err = revisionOf(prefix, names[len(names)-1]); err != nil {
			return false, err
		}
	}
	if next.Revision != kept+1 {
		return false, nil
	}
	return f.add(prefix, next)
}

// add makes a file, if nobody made it or a newer one before, and removes the older ones.
func (f *FileMarks) add(prefix string, m Mark) (bool, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return false, err
	}
	whole, err := f.write(b)
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(whole) }()
	name := fileOf(prefix, m.Revision)
	// Without the unfinished file the marks were forgotten in between.
	if err := os.Link(whole, filepath.Join(f.dir, name)); errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	f.settle()
	// Others may have gone past this revision and removed it before the link was made.
	names, err := f.files(prefix)
	if err != nil {
		return false, err
	}
	for _, old := range names {
		if old < name {
			_ = os.Remove(filepath.Join(f.dir, old))
		}
	}
	return len(names) > 0 && names[len(names)-1] == name, nil
}

// write puts the bytes into a file that has no mark's name.
func (f *FileMarks) write(b []byte) (string, error) {
	t, err := os.CreateTemp(f.dir, unfinished+"*")
	if err != nil {
		return "", err
	}
	_, err = t.Write(b)
	if err == nil {
		err = t.Sync()
	}
	if closed := t.Close(); err == nil {
		err = closed
	}
	if err != nil {
		_ = os.Remove(t.Name())
		return "", err
	}
	return t.Name(), nil
}

// settle asks the system to keep the names in the folder through a loss of power. Not every system can.
func (f *FileMarks) settle() {
	if d, err := os.Open(f.dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

// Forget writes a forgotten mark after each one of the issuer. It also removes what a program that died left unfinished.
func (f *FileMarks) Forget(ctx context.Context, issuer string) (int, error) {
	names, err := f.files(unfinished)
	if err != nil {
		return 0, err
	}
	for _, name := range names {
		_ = os.Remove(filepath.Join(f.dir, name))
	}
	if names, err = f.files(ofIssuer(issuer)); err != nil {
		return 0, err
	}
	forgot := 0
	done := map[string]bool{}
	for _, name := range names {
		prefix := name[:min(len(name), len(ofPlace(Place{})))]
		if done[prefix] {
			continue
		}
		done[prefix] = true
		was, err := f.forget(ctx, prefix)
		if err != nil {
			return forgot, err
		}
		if was {
			forgot++
		}
	}
	return forgot, nil
}

// forget says whether there was a mark that was not forgotten yet.
func (f *FileMarks) forget(ctx context.Context, prefix string) (bool, error) {
	for range tries {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		names, err := f.files(prefix)
		if err != nil || len(names) == 0 {
			return false, err
		}
		name := names[len(names)-1]
		revision, err := revisionOf(prefix, name)
		if err != nil {
			return false, err
		}
		var m Mark
		if b, err := os.ReadFile(filepath.Join(f.dir, name)); err == nil && json.Unmarshal(b, &m) == nil && m.Forgotten {
			return false, nil
		}
		wrote, err := f.add(prefix, Mark{V: version, Revision: revision + 1, Forgotten: true})
		if err != nil || wrote {
			return wrote, err
		}
	}
	return false, errors.New("signed: other calls always write first")
}
