package queue

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/product"
)

// Stream is one of the streams of an installation.
type Stream struct {
	Name     string
	Subjects []string
	Kept     time.Duration
	// MaxBytes bounds what one copy of the stream takes on a disk. A full stream refuses the new message.
	MaxBytes int64
	// Commands makes it a work queue: a message goes when its one reader has acknowledged it, or when Kept is over.
	Commands bool
	// Product is the one product that reads the stream; empty is a stream every installation has.
	Product string
	// Named is a stream that is made only for an installation that names its product.
	Named bool
	// form is another form than streamsForm, for the tests.
	form int
}

// streamsForm is the number of the settings below. It grows by one with every change of what put or config sets, in
// either size, so that an older program does not set it back. A new subject or a new stream needs none.
const streamsForm = 1

// Streams are made, and brought to these settings, by a product's migrate command. The sizes are reckoned in the
// README of this package.
// The first one takes the events of every product. The others are the streams of commands in the table of products.
var Streams, smallBytes = streams(product.All())

func streams(products []product.Product) ([]Stream, map[string]int64) {
	events := Stream{Name: "EVENTS", Kept: 14 * 24 * time.Hour, MaxBytes: 4 << 30}
	small := map[string]int64{"EVENTS": 1 << 30}
	var commands []Stream
	for _, p := range products {
		if !p.Front {
			events.Subjects = append(events.Subjects, "odin."+p.Name+".>")
		}
		for _, s := range p.Streams {
			one := Stream{Name: s.Name, Subjects: []string{s.Subject}, Kept: s.Kept, MaxBytes: s.Bytes, Commands: true, Product: p.Name, Named: s.Named}
			if s.Everywhere {
				one.Product = ""
			}
			commands, small[s.Name] = append(commands, one), s.SmallBytes
		}
	}
	return append([]Stream{events}, commands...), small
}

const (
	// formKey is where the metadata of a stream names the form of its settings.
	formKey = "odin-form"
	// lockBucket holds, for each stream that is being changed, who changes it.
	lockBucket = "odin_queue_lock"
	// lockFor ends a lock whose holder died.
	lockFor  = time.Minute
	lockPoll = 100 * time.Millisecond
	// lockBytes bounds the bucket of the locks.
	lockBytes = 1 << 20
	// sealedSubject is where a stream listens while it is looked at before it is made anew: nobody publishes there.
	sealedSubject = "odinsealed."

	// The server's errors for a stream it has no room for.
	noStorage jetstream.ErrorCode = 10047
	noPeers   jetstream.ErrorCode = 10005
)

// SizeVariable is the boot setting that says how large the streams are: "full", which is also meant by nothing, or
// "small" for a server with little disk. Every product of an installation has the same.
const SizeVariable = "ODIN_QUEUE_SIZE"

// Sized gives the streams in a size, "full" or "small". How long a message is kept is the same in both.
func Sized(size string) ([]Stream, error) {
	switch size {
	case "", "full":
		return Streams, nil
	case "small":
		out := slices.Clone(Streams)
		for i := range out {
			out[i].MaxBytes = smallBytes[out[i].Name]
		}
		return out, nil
	}
	return nil, errors.New("queue: " + SizeVariable + " is full or small")
}

// RoomNeeded is how many bytes of files the server reserves for each copy of all streams, and of the locks on them.
// An account has at least this much for an installation with every product.
func RoomNeeded() int64 { return roomOf(Streams) }

func roomOf(streams []Stream) int64 {
	n := int64(lockBytes)
	for _, s := range streams {
		n += s.MaxBytes
	}
	return n
}

// EnsureStreams makes the streams that are absent and brings the others to their settings. With the names of
// products it leaves out the streams that only another product reads, and never removes one; without a name it makes
// all but those that wait for the name of their product. Each is kept in three copies; a server that says it is not part of a cluster can keep one only, and gets one. A cluster that is too
// small, or not whole yet, is an error: a stream made with fewer copies would stay so. The copies of a stream that
// is there are not changed.
//
// The boot setting ODIN_QUEUE_SIZE chooses the bounds of the streams.
//
// A subject of a stream that this version does not know stays: a newer product added it. A stream whose settings a newer
// version made keeps them all, and gets only the subjects that it lacks.
//
// A stream whose way of keeping messages the server cannot change is made anew, but only if no message in it
// waits for a reader. Otherwise it stays as it is, one log event says so and OldForm names it.
func (c *Conn) EnsureStreams(ctx context.Context, products ...string) error {
	all, err := Sized(os.Getenv(SizeVariable))
	if err != nil {
		return err
	}
	return c.ensure(ctx, streamsOf(all, products))
}

func streamsOf(all []Stream, products []string) []Stream {
	return slices.DeleteFunc(slices.Clone(all), func(s Stream) bool {
		if len(products) == 0 {
			return s.Named
		}
		return s.Product != "" && !slices.Contains(products, s.Product)
	})
}

// OldForm names the streams that the last EnsureStreams could not bring to all their settings, because that would
// have removed a message that still waits.
func (c *Conn) OldForm() []string { return slices.Clone(c.old) }

func (c *Conn) ensure(ctx context.Context, streams []Stream) error {
	c.old = nil
	for _, s := range streams {
		old, err := c.ensureStream(ctx, s)
		if err != nil {
			return err
		}
		if old {
			c.old = append(c.old, s.Name)
			// The name is one of the list above.
			logx.Event(ctx, "queue.stream_kept_old_form", logx.Code(logx.Word(s.Name)))
		}
	}
	return nil
}

func (s Stream) config() jetstream.StreamConfig {
	cfg := jetstream.StreamConfig{Name: s.Name, Storage: jetstream.FileStorage}
	s.put(&cfg)
	if s.Commands {
		cfg.Retention = jetstream.WorkQueuePolicy
	}
	return cfg
}

// put sets what a server lets a stream change.
func (s Stream) put(cfg *jetstream.StreamConfig) {
	cfg.Subjects = s.listens(cfg.Subjects)
	if s.older(*cfg) {
		return
	}
	cfg.MaxAge, cfg.Duplicates = s.Kept, min(s.Kept, 2*time.Minute)
	cfg.MaxBytes, cfg.Discard = s.MaxBytes, jetstream.DiscardNew
	cfg.Metadata = maps.Clone(cfg.Metadata)
	if cfg.Metadata == nil {
		cfg.Metadata = map[string]string{}
	}
	cfg.Metadata[formKey] = strconv.Itoa(s.formNumber())
}

func (s Stream) formNumber() int {
	if s.form != 0 {
		return s.form
	}
	return streamsForm
}

// older tells whether a newer version made the settings of the stream. A stream without a form, or with one that is no
// number, is from before the forms.
func (s Stream) older(have jetstream.StreamConfig) bool {
	n, err := strconv.Atoi(have.Metadata[formKey])
	return err == nil && n > s.formNumber()
}

func (s Stream) keepsAsWanted(have jetstream.StreamConfig) bool {
	return s.older(have) || (have.Retention == jetstream.WorkQueuePolicy) == s.Commands
}

// listens gives the subjects of the stream when it has some already: those, and what it lacks of its own. The server
// takes no two that overlap, so the wider one stands for both.
func (s Stream) listens(have []string) []string {
	out := slices.DeleteFunc(slices.Clone(have), func(h string) bool {
		return strings.HasPrefix(h, sealedSubject) ||
			slices.ContainsFunc(s.Subjects, func(own string) bool { return own != h && covers(own, h) })
	})
	for _, own := range s.Subjects {
		if !slices.ContainsFunc(out, func(h string) bool { return covers(h, own) }) {
			out = append(out, own)
		}
	}
	return out
}

func (s Stream) fits(have jetstream.StreamConfig) bool {
	want := have
	s.put(&want)
	return s.keepsAsWanted(have) && slices.Equal(have.Subjects, want.Subjects) && have.Metadata[formKey] == want.Metadata[formKey] &&
		have.MaxAge == want.MaxAge && have.Duplicates == want.Duplicates && have.MaxBytes == want.MaxBytes &&
		have.Discard == want.Discard
}

// ensureStream tells whether the stream was left short of its settings.
func (c *Conn) ensureStream(ctx context.Context, s Stream) (bool, error) {
	found, err := c.js.Stream(ctx, s.Name)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		// Another copy that makes it at the same moment makes the same.
		if err = c.create(ctx, s); !errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
			return false, err
		}
		found, err = c.js.Stream(ctx, s.Name)
	}
	if err != nil {
		return false, unavailable()
	}
	if s.fits(found.CachedInfo().Config) {
		return false, nil
	}
	// One copy at a time changes it: a second one could delete the stream that the first has just made anew.
	release, err := c.lock(ctx, s.Name)
	if err != nil {
		return false, err
	}
	defer release()
	return c.change(ctx, s)
}

func (c *Conn) change(ctx context.Context, s Stream) (bool, error) {
	stream, err := c.js.Stream(ctx, s.Name)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return c.makeAnew(ctx, s)
	}
	if err != nil {
		return false, unavailable()
	}
	info := stream.CachedInfo()
	if s.fits(info.Config) {
		return false, nil
	}
	want := info.Config
	s.put(&want)
	// A server removes the oldest messages of a stream that is over a new bound, whether they wait or not.
	over := !s.older(info.Config) && s.MaxBytes > 0 && info.State.Bytes > uint64(s.MaxBytes)
	if over {
		want.MaxBytes, want.Discard = info.Config.MaxBytes, info.Config.Discard
	}
	if _, err := c.js.UpdateStream(ctx, want); err != nil {
		return false, refusal(err, s.Name)
	}
	if s.keepsAsWanted(info.Config) {
		return over, nil
	}
	if read, err := drained(ctx, stream); err != nil || !read {
		return true, err
	}
	// Nothing new can come in between the look and the deletion: the stream listens elsewhere meanwhile, and a
	// publisher is told that its message was not kept.
	ctx = context.WithoutCancel(ctx)
	sealed := want
	sealed.Subjects = []string{sealedSubject + s.Name}
	if _, err := c.js.UpdateStream(ctx, sealed); err != nil {
		return false, refusal(err, s.Name)
	}
	read, err := drained(ctx, stream)
	if err != nil || !read {
		_, back := c.js.UpdateStream(ctx, want)
		if back != nil {
			return false, refusal(back, s.Name)
		}
		return true, err
	}
	if err := c.js.DeleteStream(ctx, s.Name); err != nil {
		return false, unavailable()
	}
	s.Subjects = want.Subjects
	return c.makeAnew(ctx, s)
}

// makeAnew makes the stream that is not there. Another copy that found none makes it without the lock, and then it is
// brought to these settings, so that nothing the other does not know is lost.
func (c *Conn) makeAnew(ctx context.Context, s Stream) (bool, error) {
	err := c.create(ctx, s)
	if !errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
		return false, err
	}
	return c.change(ctx, s)
}

// drained tells whether no message of the stream waits for a reader: each subject that holds one has a consumer
// that has read from the first message on, and no consumer has one to be given or to acknowledge.
func drained(ctx context.Context, stream jetstream.Stream) (bool, error) {
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(">"))
	if err != nil {
		return false, unavailable()
	}
	if info.State.Msgs == 0 {
		return true, nil
	}
	var filters []string
	list := stream.ListConsumers(ctx)
	for consumer := range list.Info() {
		cfg := consumer.Config
		if cfg.DeliverPolicy != jetstream.DeliverAllPolicy || cfg.AckPolicy != jetstream.AckExplicitPolicy ||
			cfg.MaxDeliver > 0 || consumer.NumPending > 0 || consumer.NumAckPending > 0 {
			return false, nil
		}
		switch {
		case cfg.FilterSubject != "":
			filters = append(filters, cfg.FilterSubject)
		case len(cfg.FilterSubjects) > 0:
			filters = append(filters, cfg.FilterSubjects...)
		default:
			filters = append(filters, ">")
		}
	}
	if list.Err() != nil {
		return false, unavailable()
	}
	for subject := range info.State.Subjects {
		if !slices.ContainsFunc(filters, func(f string) bool { return covers(f, subject) }) {
			return false, nil
		}
	}
	return true, nil
}

// covers tells whether a filter, with its wildcards, takes in a subject, or all that another filter takes in.
func covers(filter, subject string) bool {
	f, s := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, part := range f {
		if part == ">" {
			return len(s) > i
		}
		if i >= len(s) || s[i] == ">" || part != "*" && part != s[i] {
			return false
		}
	}
	return len(f) == len(s)
}

// copies runs f for three copies, and for one where the server is not part of a cluster. A server alone counts the
// room of an account for all three before it says that it cannot keep them, so there "no storage" can mean the same.
func (c *Conn) copies(ctx context.Context, f func(copies int) error) error {
	err := f(streamCopies)
	var refused jetstream.JetStreamError
	if errors.As(err, &refused) && refused.APIError() != nil {
		code := refused.APIError().ErrorCode
		if code == notClustered || code == noStorage && c.alone() {
			logx.Event(ctx, "queue.one_copy_only")
			err = f(1)
		}
	}
	return err
}

// alone tells whether the server says that it is part of no cluster. Without a connection there is no name of a
// cluster either, so the same server must be there before and after the question.
func (c *Conn) alone() bool {
	before := c.nc.ConnectedServerId()
	cluster := c.nc.ConnectedClusterName()
	return before != "" && cluster == "" && c.nc.ConnectedServerId() == before
}

func (c *Conn) create(ctx context.Context, s Stream) error {
	err := c.copies(ctx, func(n int) error {
		cfg := s.config()
		cfg.Replicas = n
		_, err := c.js.CreateStream(ctx, cfg)
		return err
	})
	if errors.Is(err, jetstream.ErrStreamNameAlreadyInUse) {
		return err
	}
	if err != nil {
		return refusal(err, s.Name)
	}
	return nil
}

// refusal keeps a server without room for a stream apart from one that does not answer.
func refusal(err error, name string) error {
	var refused jetstream.JetStreamError
	if errors.As(err, &refused) && refused.APIError() != nil {
		if code := refused.APIError().ErrorCode; code == noStorage || code == noPeers {
			return errors.New("queue: the server has too little storage for the stream " + name)
		}
	}
	return unavailable()
}

// lock waits for the turn to change the stream.
func (c *Conn) lock(ctx context.Context, name string) (func(), error) {
	var kv jetstream.KeyValue
	err := c.copies(ctx, func(n int) (err error) {
		kv, err = c.js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: c.locks, TTL: lockFor,
			MaxBytes: lockBytes, Replicas: n})
		return err
	})
	if err != nil {
		return nil, refusal(err, c.locks)
	}
	for {
		_, err := kv.Create(ctx, name, []byte("held"))
		if err == nil {
			// A lock that is not given up ends by itself.
			return func() { _ = kv.Purge(context.WithoutCancel(ctx), name) }, nil
		}
		if !errors.Is(err, jetstream.ErrKeyExists) {
			return nil, unavailable()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}
