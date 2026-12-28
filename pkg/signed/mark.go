package signed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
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
// Every call holds the lock of the folder, so a comparison and its write are one step. The system gives the lock back when
// a program dies. A new mark takes the place of the old one whole or not at all. A forgotten mark is a file too, without the
// person's document or id. The name of a file holds a hash of the issuer, and one of the document's name and the person:
// whoever knows an id can find out whether the folder has a mark for it.
type FileMarks struct {
	dir string
	// The tests let these fail.
	createTemp func(dir, pattern string) (*os.File, error)
	rename     func(from, to string) error
}

// NewFileMarks keeps the marks in the folder, which it makes if it is absent. The file system needs locks. On a system for
// which this package has none it is an error.
func NewFileMarks(dir string) (*FileMarks, error) {
	if dir == "" {
		return nil, errors.New("signed: the folder of the marks has no name")
	}
	if !canLock {
		return nil, fmt.Errorf("signed: no lock for files on this system: %w", errors.ErrUnsupported)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &FileMarks{dir, os.CreateTemp, os.Rename}, nil
}

const (
	markEnd    = ".mark"
	unfinished = "new-"
	aside      = "aside-"
	// lockFile is never removed: two programs could else hold the locks of two files.
	lockFile = "lock"
	lockPoll = 5 * time.Millisecond
	// believed is the highest revision that Forget goes on from. No device comes near it by writing.
	believed = largest / 2
)

var errMark = errors.New("signed: the file of the mark holds something else")

func digest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func ofIssuer(issuer string) string { return digest(issuer) + "-" }

func fileOf(p Place) string { return ofIssuer(p.Issuer) + digest(p.Name, p.Person) + markEnd }

// lock waits until no other call works in the folder.
func (f *FileMarks) lock(ctx context.Context) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l, err := os.OpenFile(filepath.Join(f.dir, lockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		held, err := tryLock(l)
		if held {
			return func() { unlock(l); _ = l.Close() }, nil
		}
		if err == nil {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(lockPoll):
				continue
			}
		}
		_ = l.Close()
		return nil, err
	}
}

// Load reads the file of the place.
func (f *FileMarks) Load(ctx context.Context, place Place) (*Mark, error) {
	release, err := f.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return f.read(place)
}

func (f *FileMarks) read(place Place) (*Mark, error) {
	b, err := f.content(fileOf(place))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m Mark
	if json.Unmarshal(b, &m) != nil || m.Revision < 1 || !m.Forgotten && m.Place != place {
		return nil, errMark
	}
	m.Place = place
	return &m, nil
}

// content reads a file. What is no regular file is not opened, because a pipe would hold the lock for ever.
func (f *FileMarks) content(name string) ([]byte, error) {
	name = filepath.Join(f.dir, name)
	is, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !is.Mode().IsRegular() {
		return nil, errMark
	}
	return os.ReadFile(name)
}

// Save writes the file of the place if it holds the revision before.
func (f *FileMarks) Save(ctx context.Context, next Mark) (bool, error) {
	release, err := f.lock(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	kept, err := f.read(next.Place)
	if err != nil {
		return false, err
	}
	var revision int64
	if kept != nil {
		revision = kept.Revision
	}
	if next.Revision != revision+1 {
		return false, nil
	}
	b, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	if err := f.write(fileOf(next.Place), b); err != nil {
		return false, err
	}
	return true, nil
}

// write puts the bytes in the place of what the file held. The caller has the lock.
func (f *FileMarks) write(name string, b []byte) error {
	t, err := f.createTemp(f.dir, unfinished+"*")
	if err != nil {
		return err
	}
	_, err = t.Write(b)
	if err == nil {
		err = t.Sync()
	}
	if closed := t.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = f.replace(t.Name(), filepath.Join(f.dir, name))
	}
	if err != nil {
		_ = os.Remove(t.Name())
		return err
	}
	// The new name stays through a loss of power. Not every system can promise it.
	if d, err := os.Open(f.dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// replace gives a finished file the name of the mark. A file cannot take the place of a folder, so a folder there is moved
// aside first, and stays there if it holds something. When the power is lost between the two steps, nothing is in the place,
// and the device takes the next document as its first.
func (f *FileMarks) replace(finished, name string) error {
	is, err := os.Lstat(name)
	if err != nil || !is.IsDir() {
		return f.rename(finished, name)
	}
	away := filepath.Join(f.dir, aside+strings.TrimPrefix(filepath.Base(finished), unfinished))
	if err := f.rename(name, away); err != nil {
		return err
	}
	if err := f.rename(finished, name); err != nil {
		return errors.Join(err, f.rename(away, name))
	}
	_ = os.Remove(away)
	return nil
}

// Forget writes a forgotten mark over each one of the issuer. It also removes the
// files that a program that died left unfinished. One that the system does not let go stays, and can hold a document of a
// person.
func (f *FileMarks) Forget(ctx context.Context, issuer string) (int, error) {
	release, err := f.lock(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	all, err := os.ReadDir(f.dir)
	if err != nil {
		return 0, err
	}
	forgot := 0
	for _, e := range all {
		name := e.Name()
		if strings.HasPrefix(name, unfinished) {
			_ = os.Remove(filepath.Join(f.dir, name))
			continue
		}
		if !strings.HasPrefix(name, ofIssuer(issuer)) || !strings.HasSuffix(name, markEnd) || len(name) != len(fileOf(Place{})) {
			continue
		}
		was, err := f.forget(name)
		if err != nil {
			return forgot, err
		}
		if was {
			forgot++
		}
	}
	return forgot, nil
}

// forget says whether the file held a mark that was not forgotten yet.
func (f *FileMarks) forget(name string) (bool, error) {
	// The revision before is not known when the file does not tell it. A call from before the forgetting knows it, so the
	// next one is a number that such a call cannot meet.
	revision := believed/4 + rand.Int64N(believed/4)
	var m Mark
	b, err := f.content(name)
	if err == nil && json.Unmarshal(b, &m) == nil && m.V == version && m.Revision >= 1 && m.Revision <= believed {
		if same, err := forgottenAt(m.Revision); err != nil || bytes.Equal(b, same) {
			return false, err
		}
		if !m.Forgotten && fileOf(m.Place) == name {
			revision = m.Revision
		}
	}
	if b, err = forgottenAt(revision + 1); err != nil {
		return false, err
	}
	return true, f.write(name, b)
}

func forgottenAt(revision int64) ([]byte, error) {
	return json.Marshal(Mark{V: version, Revision: revision, Forgotten: true})
}
