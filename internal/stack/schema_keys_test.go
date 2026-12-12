package stack

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oneroar/proteus/internal/schema"
)

// TestSchemaKeysMatchParser keeps the published JSON Schema and the parser's
// raw types in step: every TOML key one knows, the other knows too.
func TestSchemaKeysMatchParser(t *testing.T) {
	var doc map[string]any
	require.NoError(t, json.Unmarshal(schema.JSON(), &doc))

	fromSchema := map[string]bool{}
	walkSchema(doc, "", fromSchema)
	fromParser := map[string]bool{}
	walkType(reflect.TypeFor[rawStack](), "", fromParser)

	assert.Equal(t, sortedKeys(fromParser), sortedKeys(fromSchema))
}

// walkSchema collects the dotted key paths of the schema's properties. Map
// entries appear as "*"; profiles is a free-form map and stops the walk.
func walkSchema(node map[string]any, prefix string, out map[string]bool) {
	if props, ok := node["properties"].(map[string]any); ok {
		for k, v := range props {
			path := joinPath(prefix, k)
			out[path] = true
			if path != "profiles" {
				walkSchema(v.(map[string]any), path, out)
			}
		}
	}
	if items, ok := node["items"].(map[string]any); ok && items["properties"] != nil {
		path := joinPath(prefix, "[]")
		out[path] = true
		walkSchema(items, path, out)
	}
	if ap, ok := node["additionalProperties"].(map[string]any); ok && ap["properties"] != nil {
		path := joinPath(prefix, "*")
		out[path] = true
		walkSchema(ap, path, out)
	}
}

// walkType collects the dotted TOML key paths reachable from a raw parser
// type, in the same shape as walkSchema. Maps of scalars (env, profiles) are
// leaves.
func walkType(t reflect.Type, prefix string, out map[string]bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		for f := range t.Fields() {
			key := strings.ToLower(f.Name)
			if tag, ok := f.Tag.Lookup("toml"); ok {
				key = tag
			}
			path := joinPath(prefix, key)
			out[path] = true
			walkType(f.Type, path, out)
		}
	case reflect.Slice:
		if elem := t.Elem(); elem.Kind() == reflect.Struct {
			path := joinPath(prefix, "[]")
			out[path] = true
			walkType(elem, path, out)
		}
	case reflect.Map:
		if elem := t.Elem(); elem.Kind() == reflect.Struct {
			path := joinPath(prefix, "*")
			out[path] = true
			walkType(elem, path, out)
		}
	}
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
