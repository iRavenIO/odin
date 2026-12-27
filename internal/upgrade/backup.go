package upgrade

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver" // the library Muninn uses: the copy is loaded and checked with it

	"github.com/iRavenIO/odin/internal/store"
	"github.com/iRavenIO/odin/pkg/blob"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/version"
)

// A copy holds secrets in the form the database has them. It goes to the installation's object store and nowhere
// else, nothing of it is ever written to a log or an error, and one that does not pass the check is removed.

// Objects is what the job needs of the object store. *blob.Store is one.
type Objects interface {
	Put(ctx context.Context, key string, r io.Reader, size int64) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix, after string) ([]blob.Object, error)
}

const (
	backupPrefix = "backup/"
	backupsKept  = 5
	// backupLife is how long a copy is kept: it holds what was deleted since it was made.
	backupLife = 90 * 24 * time.Hour
	// clockSlack is how far in the future the time of a copy may lie: the clocks of two machines differ a little.
	clockSlack = 5 * time.Minute
	stamp      = "20060102T150405.000Z"
)

var backupName = regexp.MustCompile(`^backup/[0-9.]+-to-[0-9.]+(-after-expand)?-[0-9]{8}T[0-9]{6}\.[0-9]{3}Z\.sqlite$`)

// sqliteCheck reads a file of SQLite as it passes by.
type sqliteCheck struct {
	head []byte
	size int64
	sum  hash.Hash
}

func newCheck() *sqliteCheck { return &sqliteCheck{sum: sha256.New()} }

func (c *sqliteCheck) Write(p []byte) (int, error) {
	if n := 100 - len(c.head); n > 0 {
		c.head = append(c.head, p[:min(n, len(p))]...)
	}
	c.size += int64(len(p))
	return c.sum.Write(p)
}

func (c *sqliteCheck) digest() string { return hex.EncodeToString(c.sum.Sum(nil)) }

// whole tells whether the file begins as SQLite's do and is as long as its header says: page size times pages.
func (c *sqliteCheck) whole() error {
	if len(c.head) < 100 || string(c.head[:16]) != "SQLite format 3\x00" {
		return errors.New("the copy is not a database of SQLite")
	}
	page := int64(binary.BigEndian.Uint16(c.head[16:18]))
	if page == 1 {
		page = 65536
	}
	pages := int64(binary.BigEndian.Uint32(c.head[28:32]))
	if page < 512 || pages < 1 || page*pages != c.size {
		return errors.New("the copy is not as long as its header says")
	}
	return nil
}

// read reads an object, and writes what passes into also.
func read(ctx context.Context, objects Objects, key string, also io.Writer) (*sqliteCheck, error) {
	r, err := objects.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	c := newCheck()
	if _, err := io.Copy(io.MultiWriter(c, also), r); err != nil {
		return nil, errors.New("the copy could not be read back")
	}
	return c, nil
}

// tracked keeps the first error of the writes that pass through it.
type tracked struct {
	w   io.Writer
	err error
}

func (w *tracked) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if err != nil && w.err == nil {
		w.err = err
	}
	return n, err
}

// The copies that are loaded lie in the temporary folder under names of this kind. A job holds a lock on its file for
// as long as it lives.
const spoolName = "odin-backup-*.sqlite"

// spool is where the copy is written to be loaded.
var spool = func(f *os.File) io.Writer { return f }

// noRoom says that the disk took no more of the copy.
func noRoom(err error, size int64) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return failed("disk", fmt.Errorf("the disk of %s is full: the copy is loaded there to be checked and needs %d bytes",
			os.TempDir(), size))
	}
	return failed("disk", fmt.Errorf("the copy of %d bytes cannot be written to %s", size, os.TempDir()))
}

// sweep removes the copies that a job which was killed left behind: they hold what the database holds.
func (j *Job) sweep(ctx context.Context) {
	names, err := filepath.Glob(filepath.Join(os.TempDir(), spoolName))
	if err != nil {
		return
	}
	for _, name := range names {
		f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		// The lock is free only where no living job holds the file.
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			if err := os.Remove(name); err != nil {
				logx.Event(ctx, "upgrade.copy_not_removed", logx.ErrorKind("disk"))
				j.say("a copy of the database that an earlier job left could not be removed: remove %s by hand", name)
			}
		}
		_ = f.Close()
	}
}

// load reads the copy back into a file, lets SQLite check all of it and reads the installation's row from it. The
// file holds what the database holds, so only this job may read it, and it does not stay.
func load(ctx context.Context, objects Objects, key, installed string, size int64) (*sqliteCheck, error) {
	f, err := os.CreateTemp("", spoolName)
	if err != nil {
		return nil, noRoom(err, size)
	}
	defer func() {
		_ = os.Remove(f.Name())
		_ = f.Close()
	}()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, noRoom(err, size)
	}
	to := &tracked{w: spool(f)}
	c, err := read(ctx, objects, key, to)
	if to.err != nil {
		return nil, noRoom(to.err, size)
	}
	if err != nil {
		return nil, failed("read_back", err)
	}
	if err := c.whole(); err != nil {
		return nil, failed("not_whole", err)
	}
	db, err := sql.Open("sqlite3", "file:"+f.Name()+"?mode=ro&immutable=1")
	if err != nil {
		return nil, failed("not_whole", errors.New("the copy cannot be opened"))
	}
	defer func() { _ = db.Close() }()
	// What SQLite answers may hold content of the database, so none of it goes into the error.
	var result, version string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&result); err != nil || result != "ok" {
		return nil, failed("not_whole", errors.New("the copy does not pass the check of its integrity"))
	}
	if err := db.QueryRowContext(ctx, "SELECT version FROM odin_install WHERE id = 1").Scan(&version); err != nil || version != installed {
		return nil, failed("not_whole", errors.New("the copy does not hold the row of this installation"))
	}
	return c, nil
}

// madeAt is when the object store says it got the object.
func madeAt(ctx context.Context, objects Objects, key string) (time.Time, error) {
	page, err := objects.List(ctx, key, "")
	if err == nil && (len(page) == 0 || page[0].Key != key || page[0].Modified.IsZero()) {
		err = errors.New("the object store does not say when it got the copy")
	}
	if err != nil {
		return time.Time{}, failed("object_store", err)
	}
	return page[0].Modified, nil
}

// take writes a copy of the database, reads it back and checks it. One that does not pass is removed.
func (j *Job) take(ctx context.Context, objects Objects, key, installed string) (*sqliteCheck, error) {
	sent, err := j.copy(ctx, objects, key)
	if err == nil {
		var back *sqliteCheck
		if back, err = load(ctx, objects, key, installed, sent.size); err == nil && (back.size != sent.size || back.digest() != sent.digest()) {
			err = failed("read_back", errors.New("the object store holds other bytes than were sent"))
		}
	}
	if err != nil {
		j.remove(ctx, objects, key)
		return nil, err
	}
	j.say("backup %s of %d bytes, read back, loaded and checked", key, sent.size)
	j.say("it holds rqlite only: not ClickHouse, not the files of the users, not the keys of the key service")
	return sent, nil
}

func (j *Job) backup(ctx context.Context) error {
	p, err := j.plan(ctx)
	if err != nil || p.nothing {
		return j.skip(p, err)
	}
	objects, err := j.Objects(ctx)
	if err != nil {
		return failed("object_store", err)
	}
	name := func(to, after string) string {
		return backupPrefix + p.row.Version + "-to-" + to + after + "-" + j.Now().UTC().Format(stamp) + ".sqlite"
	}
	if p.row.UpgradingTo != "" {
		// The first copy is the one to go back to and is never replaced. This one more holds what was written since.
		if err := j.checkedBackup(ctx, p.row); err != nil {
			return err
		}
		j.say("expand has begun: the backup taken before it is kept and is still whole")
		key := name(version.Release, "-after-expand")
		if _, err := j.take(ctx, objects, key, p.row.Version); err != nil {
			return err
		}
		j.prune(ctx, objects, key, p.row)
		return nil
	}
	ahead, err := j.beyond(ctx, p.row.Version)
	if err != nil {
		return err
	}
	if len(ahead) > 0 {
		return &Refused{"already_new", fmt.Sprintf("the database already holds tables of a release after %s (%s): a copy of it "+
			"is not one to go back to, and nothing was changed", p.row.Version, strings.Join(ahead, ", "))}
	}
	b := store.Backup{From: p.row.Version, To: version.Release, Key: name(version.Release, "")}
	sent, err := j.take(ctx, objects, b.Key, b.From)
	if err != nil {
		return err
	}
	b.Size, b.SHA256 = sent.size, sent.digest()
	at, err := madeAt(ctx, objects, b.Key)
	if err == nil {
		b.At = at.UnixMilli()
		var saved bool
		if saved, err = j.Rows.SaveBackup(ctx, b); err != nil {
			// The answer may be lost and the statement done: the object stays, so that no record is left without it.
			return failed("database", err)
		} else if !saved {
			err = failed("changed", errors.New("the installation changed while the step ran: run it again"))
		}
	}
	if err != nil {
		j.remove(ctx, objects, b.Key)
		return err
	}
	j.prune(ctx, objects, b.Key, store.Installation{}) // the row now names this one
	return nil
}

// copy streams the database into the object.
func (j *Job) copy(ctx context.Context, objects Objects, key string) (*sqliteCheck, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	r, pipe := io.Pipe()
	// The database may answer a failed write with an error of its own, so what the upload refused is kept here.
	w := &tracked{w: pipe}
	sent := newCheck()
	read := make(chan error, 1)
	go func() {
		_, err := j.Database(ctx, io.MultiWriter(sent, w))
		// An error reaches the upload as an error, so that no half of a copy becomes an object.
		_ = pipe.CloseWithError(err)
		read <- err
	}()
	put := objects.Put(ctx, key, r, -1)
	_ = r.CloseWithError(errors.New("the upload ended"))
	stop()
	err := <-read
	// A write that failed means the upload ended first. Otherwise an error of the database reaches the upload through
	// the pipe, so it is looked at first.
	switch {
	case put != nil && w.err != nil:
		return sent, failed("object_store", put)
	case err != nil && !errors.Is(err, context.Canceled):
		return sent, failed("database", err)
	case put != nil:
		return sent, failed("object_store", put)
	}
	return sent, nil
}

func (j *Job) remove(ctx context.Context, objects Objects, key string) {
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer stop()
	if err := objects.Delete(ctx, key); err != nil {
		logx.Event(ctx, "upgrade.backup_not_removed", logx.ErrorKind("object_store"))
		j.say("the unchecked backup %s could not be removed: remove it by hand", key)
	}
}

// checkedBackup reads the recorded copy of this upgrade again. Nothing begins without it.
func (j *Job) checkedBackup(ctx context.Context, row store.Installation) error {
	marks, err := row.Upgrade()
	if err != nil {
		return failed("database", err)
	}
	b := marks.Backup
	if b == nil || b.From != row.Version || minor(b.To) != minor(version.Release) {
		return failed("no_backup", errors.New("there is no checked backup of this upgrade: run the step backup"))
	}
	if age := j.Now().Sub(time.UnixMilli(b.At)); row.UpgradingTo == "" && age < -clockSlack {
		return failed("old_backup", errors.New("the checked backup is dated in the future: set the clocks right and run the step backup again"))
	} else if row.UpgradingTo == "" && age > backupUse {
		return failed("old_backup", errors.New("the checked backup is older than a day: run the step backup again"))
	}
	objects, err := j.Objects(ctx)
	if err != nil {
		return failed("object_store", err)
	}
	back, err := read(ctx, objects, b.Key, io.Discard)
	if err != nil {
		return failed("no_backup", err)
	}
	if back.whole() != nil || back.size != b.Size || back.digest() != b.SHA256 {
		return failed("no_backup", errors.New("the backup is not what was checked: run the step backup again"))
	}
	return nil
}

// prune keeps the newest backups and none older than backupLife. The one just made and the one the row names, which
// is that of the upgrade that runs or the last that was checked, stay whatever the clocks say. A failure here loses
// nothing.
func (j *Job) prune(ctx context.Context, objects Objects, made string, row store.Installation) {
	marks, err := row.Upgrade()
	if err != nil {
		return
	}
	kept := map[string]bool{made: true}
	if marks.Backup != nil {
		kept[marks.Backup.Key] = true
	}
	found, err := copies(ctx, objects, kept)
	if err != nil {
		logx.Event(ctx, "upgrade.backups_not_pruned", logx.ErrorKind("object_store"))
		return
	}
	slices.SortFunc(found, func(a, b blob.Object) int { return b.Modified.Compare(a.Modified) })
	for i, o := range found {
		old := !o.Modified.IsZero() && j.Now().Sub(o.Modified) > backupLife
		if i < backupsKept-1 && !old {
			continue
		}
		if err := objects.Delete(ctx, o.Key); err != nil {
			logx.Event(ctx, "upgrade.backups_not_pruned", logx.ErrorKind("object_store"))
		}
	}
}

// copies lists the copies in the object store, without those in kept.
func copies(ctx context.Context, objects Objects, kept map[string]bool) ([]blob.Object, error) {
	var found []blob.Object
	for after := ""; ; {
		page, err := objects.List(ctx, backupPrefix, after)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 || page[len(page)-1].Key <= after {
			return found, nil
		}
		for _, o := range page {
			if backupName.MatchString(o.Key) && !kept[o.Key] {
				found = append(found, o)
			}
		}
		after = page[len(page)-1].Key
	}
}

// Expire removes every copy older than backupLife, because it holds what was deleted since it was made. An upgrade
// prunes too, but the next one may be far away. The copy of an upgrade that has begun and not ended stays: it is the
// one to go back to.
func Expire(ctx context.Context, objects Objects, row store.Installation, now time.Time) error {
	kept := map[string]bool{}
	if row.UpgradingTo != "" {
		marks, err := row.Upgrade()
		if err != nil {
			return err
		}
		if marks.Backup != nil {
			kept[marks.Backup.Key] = true
		}
	}
	found, err := copies(ctx, objects, kept)
	if err != nil {
		return err
	}
	var failures []error
	for _, o := range found {
		if !o.Modified.IsZero() && now.Sub(o.Modified) > backupLife {
			failures = append(failures, objects.Delete(ctx, o.Key))
		}
	}
	return errors.Join(failures...)
}
