package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/pkg/version"
)

const release = "0.6.9"

// products makes a repository for each product of the release, with the files that its line says.
func products(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for product, files := range version.Released["0.6"] {
		dir := filepath.Join(root, product)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		git(t, dir, "init", "-q", "-b", "main")
		for i := range files.RQLite {
			write(t, dir, fmt.Sprintf("migrations/%04d_a.sql", i+1))
		}
		for i := range files.ClickHouse {
			write(t, dir, fmt.Sprintf("migrations/clickhouse/%04d_a.sql", i+1))
		}
		write(t, dir, "migrations/README.md")
		write(t, dir, "migrations/released.txt")
		commit(t, dir)
	}
	return root + "/"
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := c.CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name string) {
	t.Helper()
	p := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
}

func commit(t *testing.T, dir string) string {
	t.Helper()
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "x")
	return git(t, dir, "rev-parse", "HEAD")
}

func check(t *testing.T, from string, args ...string) (int, string) {
	t.Helper()
	var out strings.Builder
	status := run(t.Context(), args, from, &out)
	return status, out.String()
}

func TestCheck_NumbersThatFit(t *testing.T) {
	status, out := check(t, products(t), release)
	require.Zero(t, status, out)
	require.Equal(t, len(version.Released["0.6"]), strings.Count(out, "ok "))
	require.Contains(t, out, "refs/heads/main")
}

func TestCheck_AFileMoreOrLess(t *testing.T) {
	for _, folder := range []string{"migrations", "migrations/clickhouse"} {
		from := products(t)
		saga := from + "saga"
		write(t, saga, folder+"/0099_b.sql")
		commit(t, saga)
		status, out := check(t, from, release)
		require.Equal(t, 1, status, out)
		require.Contains(t, out, "WRONG saga")
		require.Equal(t, 1, strings.Count(out, "WRONG"), "the others are still told")

		require.NoError(t, os.Remove(filepath.Join(saga, folder, "0099_b.sql")))
		require.NoError(t, os.Remove(filepath.Join(saga, folder, "0001_a.sql")))
		commit(t, saga)
		status, out = check(t, from, release)
		require.Equal(t, 1, status, out)
	}
}

func TestCheck_WhichCommitIsRead(t *testing.T) {
	from := products(t)
	saga := from + "saga"
	good := git(t, saga, "rev-parse", "HEAD")
	write(t, saga, "migrations/0099_b.sql")
	commit(t, saga)
	status, out := check(t, from, release, "saga="+good)
	require.Zero(t, status, out)
	require.Contains(t, out, good[:12])
	status, _ = check(t, from, release)
	require.Equal(t, 1, status, "main")
	git(t, saga, "tag", "-a", "-m", "x", release, good)
	status, out = check(t, from, release)
	require.Zero(t, status, "the tag comes before main: %s", out)
	status, _ = check(t, from, release, "saga=main")
	require.Equal(t, 1, status)
}

func TestCheck_APatchBeforeTheOthersHaveTheirTag(t *testing.T) {
	from := products(t)
	saga := from + "saga"
	bad := func(tag string) {
		write(t, saga, "migrations/"+tag+".sql")
		commit(t, saga)
		git(t, saga, "tag", tag)
	}
	git(t, saga, "tag", "0.6.8")
	bad("0.6.10x")
	bad("0.60.1")
	bad("0.7.0")
	status, out := check(t, from, release)
	require.Zero(t, status, out)
	require.Contains(t, out, "saga at refs/tags/0.6.8 ")
	bad("0.6.10")
	status, out = check(t, from, "0.6.11")
	require.Equal(t, 1, status, "10 is newer than 8: %s", out)
}

func TestCheck_WhatCannotBeReadNeverPasses(t *testing.T) {
	from := products(t)
	for _, args := range [][]string{nil, {"x"}, {"9.9.9"}, {release, "saga"}, {release, "saga="}, {release, "other=main"},
		{release, "saga=--upload-pack=x"}, {release, "saga=main", "saga=main"}, {release, "saga=not-there"}} {
		status, out := check(t, from, args...)
		require.Equal(t, 2, status, "%q: %s", args, out)
	}
	require.NoError(t, os.RemoveAll(from+"saga"))
	status, out := check(t, from, release)
	require.Equal(t, 2, status)
	require.Contains(t, out, "saga could not be read")
}
