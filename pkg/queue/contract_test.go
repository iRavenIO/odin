package queue

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/require"

	"github.com/iRavenIO/odin/contracts"
)

// The envelope that this package writes and reads is the contract event-envelope, in the version of Contract.
func TestEnvelope_IsTheContract(t *testing.T) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(contracts.Schema("event-envelope", Contract)))
	require.NoError(t, err)
	c := jsonschema.NewCompiler()
	require.NoError(t, c.AddResource("schema.json", doc))
	schema, err := c.Compile("schema.json")
	require.NoError(t, err)

	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.FixedZone("", 3600))
	for name, made := range map[string]func() (Message, error){
		"an event by a user": func() (Message, error) {
			return Envelope("tnt_01j00000000000000000000000", "odin.odin.settings.changed", Actor{Kind: "user", ID: "usr_1"}, map[string]string{"a": "b"}, now)
		},
		"an event by nobody": func() (Message, error) {
			return Envelope("tnt_01j00000000000000000000000", "odin.odin.alert.raised", Actor{}, nil, now)
		},
		"a command": func() (Message, error) {
			return Envelope("tnt_01j00000000000000000000000", "odin.cmd.mail.send", Actor{Kind: "service", ID: "heimdall"}, []int{1}, now)
		},
		"one that tells": func() (Message, error) {
			return EnvelopeTold("tnt_01j00000000000000000000000", "odin.bifrost.source.told", Actor{}, nil,
				Told{&About{Source: "code", Kind: Opened}, &Cause{"run_1", 1}}, now)
		},
	} {
		m, err := made()
		require.NoError(t, err, name)
		b, err := json.Marshal(m)
		require.NoError(t, err, name)
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
		require.NoError(t, err, name)
		require.NoError(t, schema.Validate(v), "%s: %s", name, b)
	}

	pass := contracts.Pass("event-envelope", Contract)
	require.NotEmpty(t, pass)
	for _, e := range pass {
		var m Message
		dec := json.NewDecoder(bytes.NewReader(e.JSON))
		dec.DisallowUnknownFields()
		require.NoError(t, dec.Decode(&m), e.Name)
		require.Equal(t, Form, m.V, e.Name)
		again, err := json.Marshal(m)
		require.NoError(t, err, e.Name)
		require.JSONEq(t, string(e.JSON), string(again), "%s: read and written again, it is the same", e.Name)
		_, err = Envelope(m.Tenant, "odin."+m.Type, Actor{}, nil, now)
		require.NoError(t, err, "%s: its type is a subject", e.Name)
	}

	// What the form refuses for its type, this package does not write.
	fail := contracts.Fail("event-envelope", Contract)
	require.NotEmpty(t, fail)
	refused := 0
	for _, e := range fail {
		var m Message
		if json.Unmarshal(e.JSON, &m) != nil || m.Type == "" {
			continue
		}
		if _, err := Envelope("tnt_1", "odin."+m.Type, Actor{}, nil, now); err != nil {
			require.ErrorIs(t, err, errSubject, e.Name)
			refused++
		}
	}
	require.Equal(t, 3, refused, "the three examples with a wrong type")
}
