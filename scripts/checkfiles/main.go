// Command checkfiles compares the line of a release in pkg/version with the migrations that each product holds.
//
//	go run ./scripts/checkfiles 1.2.3 [product=ref ...]
//
// Without a ref a product is read at the tag of the release. While there is none, it is read at its newest tag of the
// same minor release, since a patch adds no migration, and at main when there is none of these either.
//
// "go run" ends with 1 for every status but 0. The built program tells 1 and 2 apart.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/iRavenIO/odin/pkg/version"
)

const (
	repositories = "https://github.com/iRavenIO/"
	limit        = 5 * time.Minute
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], repositories, os.Stdout))
}

// run gives 0 when every number fits, 1 when one does not, and 2 when that could not be found out.
func run(ctx context.Context, args []string, from string, out io.Writer) int {
	fail := func(err error) int { _, _ = fmt.Fprintln(out, err); return 2 }
	if len(args) == 0 {
		return fail(errors.New("the first argument is a release, such as 1.2.3"))
	}
	release := args[0]
	line := version.Released[version.Minor(release)]
	if line == nil {
		return fail(fmt.Errorf("pkg/version/files.go has no line for release %q", release))
	}
	refs := map[string]string{}
	for _, arg := range args[1:] {
		product, ref, _ := strings.Cut(arg, "=")
		if _, ok := line[product]; !ok || ref == "" || strings.HasPrefix(ref, "-") || refs[product] != "" {
			return fail(fmt.Errorf("%q is not product=ref with a product of this release, once each", arg))
		}
		refs[product] = ref
	}
	status := 0
	for _, product := range slices.Sorted(maps.Keys(line)) {
		have, at, err := count(ctx, from+product, release, refs[product])
		if err != nil {
			return fail(fmt.Errorf("%s could not be read: %w", product, err))
		}
		if want := line[product]; have != want {
			status = 1
			_, _ = fmt.Fprintf(out, "WRONG %s at %s has %d migrations and %d for ClickHouse, pkg/version/files.go says %d and %d\n",
				product, at, have.RQLite, have.ClickHouse, want.RQLite, want.ClickHouse)
			continue
		}
		_, _ = fmt.Fprintf(out, "ok    %s at %s: %d and %d\n", product, at, have.RQLite, have.ClickHouse)
	}
	return status
}

// count reads the names of the files of one commit, and tells which commit that was.
func count(ctx context.Context, repository, release, ref string) (version.Files, string, error) {
	var none version.Files
	dir, err := os.MkdirTemp("", "checkfiles")
	if err != nil {
		return none, "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		var said strings.Builder
		cmd.Stderr = &said
		b, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(said.String()))
		}
		return strings.TrimSpace(string(b)), nil
	}
	if _, err := git("init", "-q"); err != nil {
		return none, "", err
	}
	if ref == "" {
		tags, err := git("ls-remote", "--refs", repository, "refs/tags/"+version.Minor(release)+".*")
		if err != nil {
			return none, "", err
		}
		ref = pick(tags, release)
	}
	if _, err := git("fetch", "-q", "--depth=1", "--filter=blob:none", repository, ref); err != nil {
		return none, "", err
	}
	commit, err := git("rev-parse", "FETCH_HEAD^{commit}")
	if err != nil {
		return none, "", err
	}
	names, err := git("ls-tree", "-r", "--name-only", commit, "--", "migrations")
	if err != nil {
		return none, "", err
	}
	var have version.Files
	for name := range strings.SplitSeq(names, "\n") {
		if path.Ext(name) != ".sql" {
			continue
		}
		switch path.Dir(name) {
		case "migrations":
			have.RQLite++
		case "migrations/clickhouse":
			have.ClickHouse++
		}
	}
	return have, fmt.Sprintf("%s (%.12s)", ref, commit), nil
}

// pick chooses from what "git ls-remote" says of the tags of the minor release.
func pick(tags, release string) string {
	ref, newest := "refs/heads/main", -1
	for line := range strings.SplitSeq(tags, "\n") {
		_, name, _ := strings.Cut(line, "\trefs/tags/")
		if name == release {
			return "refs/tags/" + name
		}
		v, err := version.Parse(name)
		if err == nil && version.Minor(name) == version.Minor(release) && v.Patch > newest {
			ref, newest = "refs/tags/"+name, v.Patch
		}
	}
	return ref
}
