package schema_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/schema"
)

func compile(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema.JSON()))
	require.NoError(t, err)
	c := jsonschema.NewCompiler()
	require.NoError(t, c.AddResource(schema.URL, doc))
	s, err := c.Compile(schema.URL)
	require.NoError(t, err)
	return s
}

func decode(t *testing.T, src string) map[string]any {
	t.Helper()
	var m map[string]any
	_, err := toml.Decode(src, &m)
	require.NoError(t, err)
	// The validator wants JSON-shaped numbers, not int64.
	data, err := json.Marshal(m)
	require.NoError(t, err)
	out, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	require.NoError(t, err)
	return out.(map[string]any)
}

func TestSchemaIsValidJSONSchema(t *testing.T) {
	assert.NotNil(t, compile(t))
}

func TestSchemaAcceptsKnownStacks(t *testing.T) {
	s := compile(t)
	files, err := filepath.Glob("testdata/*.toml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			src, err := os.ReadFile(f)
			require.NoError(t, err)
			assert.NoError(t, s.Validate(decode(t, string(src))))
		})
	}
	t.Run("init starter", func(t *testing.T) {
		src, err := os.ReadFile("../cli/templates/starter.stack.toml")
		require.NoError(t, err)
		starter := strings.Replace(string(src), "__NAME__", "demo", 1)
		assert.NoError(t, s.Validate(decode(t, starter)))
	})
}

func TestSchemaRejectsInvalidStacks(t *testing.T) {
	s := compile(t)
	cases := map[string]struct{ src, at string }{
		"unknown service key": {"[services.a]\ncolour = \"red\"", "/services/a"},
		"bad port":            {"[infra.db]\nimage = \"x\"\nport = 70000", "/infra/db/port"},
		"bad backend":         {"[mocks.m]\nspec = \"s\"\nbackend = \"cloud\"", "/mocks/m/backend"},
		"bad generate":        {"[secrets]\nk = { generate = \"uuid\" }", "/secrets/k/generate"},
		"profile not a list":  {"[profiles]\nweb = \"api\"", "/profiles/web"},
		"default not string":  {"[profiles]\ndefault = [\"api\"]", "/profiles/default"},
		"both secret sources": {"[secrets]\nk = { generate = \"hex32\", command = \"x\" }", "/secrets/k"},
		"empty command":       {"[secrets]\nk = { command = \"\" }", "/secrets/k/command"},
		"step without run":    {"[[services.a.setup]]\nname = \"i\"", "/services/a/setup/0"},
		"unknown step key":    {"[[services.a.setup]]\nname = \"i\"\nrun = \"x\"\ntimeout = \"1m\"", "/services/a/setup/0"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := s.Validate(decode(t, c.src))
			var verr *jsonschema.ValidationError
			require.ErrorAs(t, err, &verr)
			assert.Contains(t, leafLocations(verr), c.at)
		})
	}
}

func TestCommittedSchemaMatchesEmbedded(t *testing.T) {
	committed, err := os.ReadFile("../../schema/proteus.stack.schema.json")
	require.NoError(t, err)
	assert.Equal(t, string(committed), string(schema.JSON()), "run `make schema`")
}

func leafLocations(e *jsonschema.ValidationError) []string {
	if len(e.Causes) == 0 {
		return []string{"/" + strings.Join(e.InstanceLocation, "/")}
	}
	var out []string
	for _, c := range e.Causes {
		out = append(out, leafLocations(c)...)
	}
	return out
}
