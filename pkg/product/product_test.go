package product

import (
	"flag"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "write the files that are made from the table")

// What two products may never share, each with the product that has it.
func shared(products []Product) (names []string) {
	for _, p := range products {
		names = append(names, "product "+p.Name)
		if p.Switch != "" {
			names = append(names, "switch "+p.Switch)
		}
		for _, s := range p.Streams {
			// A stream that takes a part of what another one takes would get its messages.
			names = append(names, "stream "+s.Name, "subject "+strings.TrimSuffix(s.Subject, ".>"))
		}
		for _, r := range p.Roles {
			names = append(names, "role "+r.Name)
		}
	}
	return names
}

func twice(all []string) (out []string) {
	seen := map[string]bool{}
	for _, s := range all {
		if seen[s] {
			out = append(out, s)
		}
		seen[s] = true
	}
	return out
}

func TestTable_NothingIsThereTwice(t *testing.T) {
	require.Empty(t, twice(shared(all)))
	for what, second := range map[string]Product{
		"product saga":                {Name: "saga"},
		"switch odin.forseti.enabled": {Name: "new", Switch: "odin.forseti.enabled"},
		"stream TRACE":                {Name: "new", Streams: []Stream{{Name: "TRACE", Subject: "odin.cmd.new.>"}}},
		"subject odin.cmd.saga":       {Name: "new", Streams: []Stream{{Name: "NEW", Subject: "odin.cmd.saga.>"}}},
		"role vor":                    {Name: "new", Roles: []Role{{Name: "vor"}}},
	} {
		require.Equal(t, []string{what}, twice(shared(append(All(), second))))
	}
}

func TestTable_EachEntryIsWhole(t *testing.T) {
	for _, p := range all {
		require.Regexp(t, `^[a-z]+$`, p.Name)
		require.NotEmpty(t, p.Title, p.Name)
		require.True(t, !p.Always || p.ByDefault, p.Name)
		require.True(t, !p.ByDefault || p.Listed, p.Name)
		require.True(t, p.Listed || p.Switch != "", "%s can be switched on by nothing", p.Name)
		if p.Front {
			require.True(t, !p.Judged && !p.Traces && p.Services == nil && p.Streams == nil && p.Roles == nil, p.Name)
			continue
		}
		require.NotEmpty(t, p.Roles, "%s cannot read its settings", p.Name)
		for _, r := range p.Roles {
			require.True(t, r.Name == p.Name || strings.HasPrefix(r.Name, p.Name+"-"), r.Name)
			require.NotContains(t, r.Seals, Signers, "%s: only Heimdall seals the secrets of signing keys", r.Name)
			require.NotContains(t, r.Opens, Signers, "%s: OpensSigners says it", r.Name)
			require.False(t, r.OpensSigners && p.Name == "heimdall", "Heimdall opens no secret of a signing key")
		}
		for _, s := range p.Streams {
			require.Positive(t, s.Kept, s.Name)
			require.Positive(t, s.SmallBytes, s.Name)
			require.Less(t, s.SmallBytes, s.Bytes, s.Name)
			require.False(t, s.Everywhere && s.Named, s.Name)
			require.True(t, s.Everywhere || strings.HasPrefix(s.Subject, "odin.cmd."+p.Name+"."), s.Subject)
		}
	}
}

// An installation without a list has the same products with each new entry, until the product has a release.
func TestNames_WhatEachListHolds(t *testing.T) {
	require.Equal(t, []string{"heimdall", "odin", "huginn", "saga", "muninn", "vor", "sleipnir", "gleipnir", "dagr", "yggdrasil",
		"draupnir"}, Names(func(p Product) bool { return p.Listed }))
	require.Equal(t, []string{"heimdall", "odin", "huginn", "saga", "muninn", "yggdrasil", "draupnir"},
		Names(func(p Product) bool { return p.ByDefault }))
	require.Equal(t, []string{"heimdall", "odin"}, Names(func(p Product) bool { return p.Always }))
	require.Equal(t, []string{"heimdall", "odin", "huginn", "saga", "muninn"}, Names(func(p Product) bool { return p.Judged }))
	require.Equal(t, []string{"odin", "huginn", "saga", "vor"}, Names(func(p Product) bool { return p.Traces }))
}

func TestNames_AProductComesInByOneEntry(t *testing.T) {
	before, keys := all, keyService()
	t.Cleanup(func() { all = before })
	all = append(All(), Product{Name: "made", Title: "Made", Listed: true, Roles: []Role{both("made", true, "things")}})
	require.Contains(t, Names(func(p Product) bool { return p.Listed }), "made")
	require.NotContains(t, Names(func(p Product) bool { return p.ByDefault }), "made")
	added := strings.Split(keyService(), "\n")
	for _, line := range strings.Split(keys, "\n") {
		i := slices.Index(added, line)
		require.GreaterOrEqual(t, i, 0, line)
		added = slices.Delete(added, i, i+1)
	}
	require.ElementsMatch(t, []string{"key odin-made-settings", "key odin-made-things", "may odin encrypt odin-made-settings",
		"role made", "may made encrypt odin-made-things", "may made decrypt odin-made-things", "may made decrypt odin-made-settings",
		"may made encrypt odin-mail-address"}, added)
}

// A product that takes signing keys says so in one role. Heimdall then seals for it and cannot open, and the role opens
// and cannot seal.
func TestKeyService_TheSecretsOfSigningKeys(t *testing.T) {
	before, keys := all, keyService()
	t.Cleanup(func() { all = before })
	all = append(All(), Product{Name: "made", Title: "Made", Listed: true, Roles: []Role{
		{Name: "made-door", OpensSigners: true}, {Name: "made-api"}}})
	added := strings.Split(keyService(), "\n")
	for _, line := range strings.Split(keys, "\n") {
		i := slices.Index(added, line)
		require.GreaterOrEqual(t, i, 0, line)
		added = slices.Delete(added, i, i+1)
	}
	require.ElementsMatch(t, []string{"key odin-made-settings", "key odin-made-signers", "may odin encrypt odin-made-settings",
		"may heimdall encrypt odin-made-signers", "role made-door", "may made-door decrypt odin-made-signers",
		"may made-door decrypt odin-made-settings", "token made-door", "role made-api", "may made-api decrypt odin-made-settings",
		"token made-api"}, added)

	lines := strings.Split(keyService(), "\n")
	require.Contains(t, lines, "may heimdall encrypt odin-muninn-signers")
	require.Contains(t, lines, "may muninn decrypt odin-muninn-signers")
	for _, line := range lines {
		if strings.HasSuffix(line, "-"+Signers) && strings.HasPrefix(line, "may ") {
			words := strings.Fields(line)
			require.Equal(t, words[1] == "heimdall", words[2] == "encrypt", "%s: who seals does not open", line)
		}
	}
}

// keyService is what the key service of the development stack has: each key, and each role with what it may do.
func keyService() string {
	const mail = "odin-mail-address"
	var keys, roles []string
	add := func(line string) {
		if !slices.Contains(keys, line) {
			keys = append(keys, line)
		}
	}
	for _, p := range all {
		if p.Front {
			continue
		}
		key := func(purpose string) string { return "odin-" + p.Name + "-" + purpose }
		add("key " + key("settings"))
		for _, r := range p.Roles {
			roles = append(roles, "role "+r.Name)
			may := func(act, key string) { roles = append(roles, "may "+r.Name+" "+act+" "+key) }
			for _, purpose := range r.Seals {
				add("key " + key(purpose))
				may("encrypt", key(purpose))
			}
			for _, purpose := range r.Opens {
				add("key " + key(purpose))
				may("decrypt", key(purpose))
			}
			if r.OpensSigners {
				add("key " + key(Signers))
				may("decrypt", key(Signers))
			}
			may("decrypt", key("settings"))
			if r.SealsMail {
				may("encrypt", mail)
			}
			// Heimdall seals the secrets of the signing keys of every product that takes them, and opens none.
			if p.Name == "heimdall" {
				for _, other := range all {
					if slices.ContainsFunc(other.Roles, func(r Role) bool { return r.OpensSigners }) {
						may("encrypt", "odin-"+other.Name+"-"+Signers)
					}
				}
			}
			// Odin seals the settings of every product, and alone opens the addresses of mails.
			if p.Name == "odin" {
				may("decrypt", mail)
				for _, other := range all {
					if !other.Front {
						may("encrypt", "odin-"+other.Name+"-settings")
					}
				}
			}
			// A product with one role uses the root token of the stack.
			if len(p.Roles) > 1 {
				roles = append(roles, "token "+r.Name)
			}
		}
	}
	// The second one is for the tests of pkg/signed.
	keys = append(keys, "key "+mail, "key odin-signed-test")
	return strings.Join(append(keys, roles...), "\n") + "\n"
}

func TestDevelopmentStack_KnowsEveryProduct(t *testing.T) {
	const file = "../../dev/init/keyservice.txt"
	if *update {
		require.NoError(t, os.WriteFile(file, []byte(keyService()), 0o644))
	}
	have, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, keyService(), string(have), "run go test ./pkg/product -update")

	env, err := os.ReadFile("../../dev/stack.env")
	require.NoError(t, err)
	for _, p := range all {
		if p.Front {
			continue
		}
		require.Contains(t, string(env), "\nODIN_"+strings.ToUpper(p.Name)+"_DB_URL=")
		for _, r := range p.Roles {
			if len(p.Roles) > 1 {
				require.Contains(t, string(env), "\nDEV_"+strings.ToUpper(strings.ReplaceAll(r.Name, "-", "_"))+"_TOKEN_FILE=dev/"+r.Name+".token\n")
				token, err := os.ReadFile("../../dev/" + r.Name + ".token")
				require.NoError(t, err)
				require.Equal(t, "odin-dev-"+r.Name, strings.TrimSpace(string(token)))
			}
		}
	}
}
