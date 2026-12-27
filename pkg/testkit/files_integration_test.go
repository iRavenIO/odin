//go:build integration

package testkit

import "testing/fstest"

type fileMap map[string]string

func (m fileMap) fs() fstest.MapFS {
	out := fstest.MapFS{}
	for name, text := range m {
		out[name] = &fstest.MapFile{Data: []byte(text)}
	}
	return out
}
