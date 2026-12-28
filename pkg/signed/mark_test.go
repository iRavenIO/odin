package signed

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var testPlace = Place{Issuer: "https://odin.example.com/thing", Name: "main", Person: "usr_a"}

func markAt(revision int64) Mark { return Mark{V: version, Place: testPlace, Revision: revision} }

// put writes the file of the place as somebody who can write the folder.
func put(t *testing.T, f *FileMarks, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, fileOf(testPlace)), []byte(content), 0o600))
}

func putMark(t *testing.T, f *FileMarks, m Mark) {
	t.Helper()
	b, err := json.Marshal(m)
	require.NoError(t, err)
	put(t, f, string(b))
}

func newMarks(t *testing.T) *FileMarks {
	t.Helper()
	f, err := NewFileMarks(t.TempDir())
	require.NoError(t, err)
	return f
}

func TestForget_ARevisionThatNoDeviceWrote(t *testing.T) {
	for name, content := range map[string]string{
		"no number":  `"zzzz"`,
		"none":       `0`,
		"negative":   `-1`,
		"too long":   `9999999999999999`,
		"highest":    fmt.Sprint(int64(largest)),
		"believable": fmt.Sprint(int64(believed + 1)),
	} {
		t.Run(name, func(t *testing.T) {
			f := newMarks(t)
			put(t, f, fmt.Sprintf(`{"iss":%q,"name":"main","sub":"usr_a","v":1,"revision":%s}`, testPlace.Issuer, content))
			before, _ := f.Load(t.Context(), testPlace)
			n, err := f.Forget(t.Context(), testPlace.Issuer)
			require.NoError(t, err)
			require.Equal(t, 1, n)
			m, err := f.Load(t.Context(), testPlace)
			require.NoError(t, err)
			require.True(t, m.Forgotten)
			require.Greater(t, m.Revision, int64(believed/4))
			require.LessOrEqual(t, m.Revision, int64(believed/2))
			if before != nil {
				wrote, err := f.Save(t.Context(), markAt(before.Revision+1))
				require.NoError(t, err)
				require.False(t, wrote, "a call from before")
			}
			wrote, err := f.Save(t.Context(), markAt(m.Revision+1))
			require.NoError(t, err)
			require.True(t, wrote)
		})
	}
}

// Only the exact file that Forget writes counts as forgotten. Another one can say so and still hold something of a person.
func TestForget_AFalseForgottenMark(t *testing.T) {
	for _, content := range []string{`{"v":1,"revision":5,"forgotten":true}`, `{"forgotten":true}`, `{"v":2,"revision":5,"forgotten":true}`,
		`{"iss":"a","name":"b","sub":"usr_a","v":1,"revision":5,"forgotten":true}`} {
		f := newMarks(t)
		put(t, f, content)
		for _, want := range []int{1, 0} {
			n, err := f.Forget(t.Context(), testPlace.Issuer)
			require.NoError(t, err)
			require.Equal(t, want, n, content)
		}
		m, err := f.Load(t.Context(), testPlace)
		require.NoError(t, err)
		require.True(t, m.Forgotten && m.V == version, "%+v", m)
		b, err := os.ReadFile(filepath.Join(f.dir, fileOf(testPlace)))
		require.NoError(t, err)
		require.NotContains(t, string(b), "usr_a")
	}
}

func TestForget_LeavesOtherFiles(t *testing.T) {
	f := newMarks(t)
	other := filepath.Join(f.dir, ofIssuer(testPlace.Issuer)+"x"+markEnd)
	require.NoError(t, os.WriteFile(other, nil, 0o600))
	n, err := f.Forget(t.Context(), testPlace.Issuer)
	require.NoError(t, err)
	require.Zero(t, n)
	require.FileExists(t, other)
}

// Every call waits while another one works in the folder, and gives up with its context.
func TestFileMarks_OneCallAtATime(t *testing.T) {
	f := newMarks(t)
	other, err := NewFileMarks(f.dir)
	require.NoError(t, err)
	putMark(t, f, markAt(1))
	for name, call := range map[string]func(context.Context) error{
		"load":   func(ctx context.Context) error { _, err := f.Load(ctx, testPlace); return err },
		"save":   func(ctx context.Context) error { _, err := f.Save(ctx, markAt(2)); return err },
		"forget": func(ctx context.Context) error { _, err := f.Forget(ctx, testPlace.Issuer); return err },
	} {
		release, err := other.lock(t.Context())
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), 4*lockPoll)
		require.ErrorIs(t, call(ctx), context.DeadlineExceeded, name)
		cancel()
		m, err := other.read(testPlace)
		require.NoError(t, err)
		require.True(t, m.Revision == 1 && !m.Forgotten, name)
		release()
	}
	require.NoError(t, func() error { _, err := f.Load(t.Context(), testPlace); return err }())
}

// Whatever the order of the calls, a revision is written once, and nothing from before a Forget comes back after it.
func TestFileMarks_ManySaveAndForget(t *testing.T) {
	f := newMarks(t)
	putMark(t, f, markAt(believed+1))
	const callers, rounds = 6, 20
	var all sync.WaitGroup
	var mu sync.Mutex
	written := map[int64]int{}
	errs := make([]error, callers+1)
	for i := range callers {
		all.Go(func() {
			own, err := NewFileMarks(f.dir)
			for n := 0; err == nil && n < rounds; n++ {
				var m *Mark
				if m, err = own.Load(context.Background(), testPlace); err != nil {
					break
				}
				var wrote bool
				if wrote, err = own.Save(context.Background(), markAt(m.Revision+1)); wrote {
					mu.Lock()
					written[m.Revision+1]++
					mu.Unlock()
				}
			}
			errs[i] = err
		})
	}
	all.Go(func() { _, errs[callers] = f.Forget(context.Background(), testPlace.Issuer) })
	all.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	for revision, times := range written {
		require.Equal(t, 1, times, revision)
	}
	m, err := f.Load(t.Context(), testPlace)
	require.NoError(t, err)
	require.Less(t, m.Revision, int64(believed), "the forged mark did not come back")
}

// The system gives back the lock of a program that was killed.
func TestFileMarks_ADeadProgramHoldsNoLock(t *testing.T) {
	const variable = "SIGNED_TEST_HOLD"
	if dir := os.Getenv(variable); dir != "" {
		f, err := NewFileMarks(dir)
		require.NoError(t, err)
		_, err = f.lock(t.Context())
		require.NoError(t, err)
		fmt.Println("held")
		time.Sleep(time.Hour)
	}
	f := newMarks(t)
	child := exec.Command(os.Args[0], "-test.run=^TestFileMarks_ADeadProgramHoldsNoLock$")
	child.Env = append(os.Environ(), variable+"="+f.dir)
	out, err := child.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, child.Start())
	t.Cleanup(func() { _ = child.Process.Kill() })
	line, err := bufio.NewReader(out).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "held\n", line)
	ctx, cancel := context.WithTimeout(t.Context(), 4*lockPoll)
	defer cancel()
	_, err = f.Load(ctx, testPlace)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NoError(t, child.Process.Kill())
	_ = child.Wait()
	wrote, err := f.Save(t.Context(), markAt(1))
	require.NoError(t, err)
	require.True(t, wrote)
}
