// Package schema publishes the JSON Schema for proteus.stack.toml, so editors
// and agents can validate and complete stack files.
package schema

import _ "embed"

// URL is where the canonical schema is published; it is the schema's $id.
const URL = "https://raw.githubusercontent.com/oneroar/proteus/main/schema/proteus.stack.schema.json"

// The canonical copy lives in the repo's schema/ directory, which go:embed
// cannot reach; `make schema` keeps this one identical to it.
//
//go:embed proteus.stack.schema.json
var schemaJSON []byte

// JSON returns the schema document. The caller owns the returned slice.
func JSON() []byte { return append([]byte(nil), schemaJSON...) }
