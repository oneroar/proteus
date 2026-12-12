// Package tmpl parses and renders {{ ref }} template references.
//
// A reference is either a bare field of the current block ({{ port }}) or a
// field of a named scope ({{ postgres.url }}, {{ secrets.jwt }}, {{ env.HOME }}).
// Everything outside braces, including shell syntax such as $HOME, is literal.
package tmpl

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ErrSyntax is wrapped by every error Refs and Render return for malformed templates.
var ErrSyntax = errors.New("template syntax")

// Ref is a parsed template reference.
type Ref struct {
	Scope string // "" for the current block, a component name, "secrets" or "env"
	Field string // "port", "url", a secret name, or an env var name
}

// String returns the reference as written inside the braces, without whitespace.
func (r Ref) String() string {
	if r.Scope == "" {
		return r.Field
	}
	return r.Scope + "." + r.Field
}

// syntaxError reports a malformed template; it matches ErrSyntax.
type syntaxError struct{ msg string }

func (e *syntaxError) Error() string        { return e.msg }
func (e *syntaxError) Is(target error) bool { return target == ErrSyntax }

// segment is either literal text or a reference.
type segment struct {
	text  string
	ref   Ref
	isRef bool
}

// Refs returns the references in s in order of appearance, duplicates kept.
func Refs(s string) ([]Ref, error) {
	segs, err := parse(s)
	if err != nil {
		return nil, err
	}
	var refs []Ref
	for _, seg := range segs {
		if seg.isRef {
			refs = append(refs, seg.ref)
		}
	}
	return refs, nil
}

// Render replaces every reference in s with the value lookup returns for it.
// Lookup failures are returned wrapped with the reference name.
func Render(s string, lookup func(Ref) (string, error)) (string, error) {
	segs, err := parse(s)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, seg := range segs {
		if !seg.isRef {
			b.WriteString(seg.text)
			continue
		}
		v, err := lookup(seg.ref)
		if err != nil {
			return "", fmt.Errorf("%s: %w", seg.ref, err)
		}
		b.WriteString(v)
	}
	return b.String(), nil
}

// parse splits s into literal and reference segments. Error offsets are the
// 0-based byte offset of the opening "{{" of the offending reference.
func parse(s string) ([]segment, error) {
	var segs []segment
	pos := 0
	for {
		open := strings.Index(s[pos:], "{{")
		if open < 0 {
			break
		}
		open += pos
		end := strings.Index(s[open+2:], "}}")
		if end < 0 {
			return nil, &syntaxError{fmt.Sprintf(`unterminated "{{" at offset %d`, open)}
		}
		end += open + 2

		body := strings.TrimSpace(s[open+2 : end])
		if body == "" {
			return nil, &syntaxError{fmt.Sprintf("empty reference at offset %d", open)}
		}
		ref, ok := parseRef(body)
		if !ok {
			return nil, &syntaxError{fmt.Sprintf("invalid reference %q at offset %d", body, open)}
		}
		if open > pos {
			segs = append(segs, segment{text: s[pos:open]})
		}
		segs = append(segs, segment{ref: ref, isRef: true})
		pos = end + 2
	}
	if pos < len(s) {
		segs = append(segs, segment{text: s[pos:]})
	}
	return segs, nil
}

func parseRef(body string) (Ref, bool) {
	scope, field, dotted := strings.Cut(body, ".")
	if !dotted {
		return Ref{Field: body}, isIdent(body)
	}
	return Ref{Scope: scope, Field: field}, isIdent(scope) && isIdent(field)
}

// isIdent reports whether s matches [A-Za-z_][A-Za-z0-9_-]*.
func isIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !letter {
			return false
		}
		if !letter && !(c >= '0' && c <= '9') && c != '-' {
			return false
		}
	}
	return true
}

// SecretRefs returns the secret names referenced as {{secrets.<name>}} in any
// of values, sorted and unique. Values that do not parse are skipped.
func SecretRefs(values ...string) []string {
	seen := map[string]bool{}
	for _, v := range values {
		refs, _ := Refs(v)
		for _, ref := range refs {
			if ref.Scope == "secrets" {
				seen[ref.Field] = true
			}
		}
	}
	return append([]string{}, slices.Sorted(maps.Keys(seen))...)
}
