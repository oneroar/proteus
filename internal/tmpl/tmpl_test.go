package tmpl

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRefs(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []Ref
	}{
		{"current block", "run {{port}}", []Ref{{"", "port"}}},
		{"scoped with spaces", "{{ postgres.url }}", []Ref{{"postgres", "url"}}},
		{"secrets and env", "{{secrets.jwt}}-{{env.HOME}}", []Ref{{"secrets", "jwt"}, {"env", "HOME"}}},
		{"shell variables untouched", "$HOME {{port}}", []Ref{{"", "port"}}},
		{"duplicates kept", "{{port}}{{port}}", []Ref{{"", "port"}, {"", "port"}}},
		{"hyphenated idents", "{{my-db.url_2}}", []Ref{{"my-db", "url_2"}}},
		{"no refs", "no refs", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Refs(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestRefsSyntaxErrors(t *testing.T) {
	tests := []struct {
		in  string
		msg string
	}{
		{"{{port", `unterminated "{{" at offset 0`},
		{"ab {{port", `unterminated "{{" at offset 3`},
		{"{{}}", `empty reference at offset 0`},
		{"x {{a.b.c}}", `invalid reference "a.b.c" at offset 2`},
		{"{{ a. }}", `invalid reference "a." at offset 0`},
		{"{{1a}}", `invalid reference "1a" at offset 0`},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			_, err := Refs(tt.in)
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrSyntax)
			assert.Equal(t, tt.msg, err.Error())
		})
	}
}

func TestRefString(t *testing.T) {
	assert.Equal(t, "port", Ref{Field: "port"}.String())
	assert.Equal(t, "postgres.url", Ref{"postgres", "url"}.String())
	assert.Equal(t, "secrets.jwt", Ref{"secrets", "jwt"}.String())
}

func TestRender(t *testing.T) {
	lookup := func(r Ref) (string, error) {
		switch r.String() {
		case "port":
			return "8000", nil
		case "postgres.url":
			return "postgres://x", nil
		}
		return "", errors.New("unknown")
	}

	got, err := Render("run :{{port}} {{ postgres.url }} $HOME", lookup)
	require.NoError(t, err)
	assert.Equal(t, "run :8000 postgres://x $HOME", got)

	got, err = Render("plain", lookup)
	require.NoError(t, err)
	assert.Equal(t, "plain", got)
}

func TestRenderLookupError(t *testing.T) {
	boom := errors.New("boom")
	_, err := Render("{{ a.b }}", func(Ref) (string, error) { return "", boom })
	require.Error(t, err)
	assert.ErrorIs(t, err, boom)
	assert.Contains(t, err.Error(), "a.b")
}

func TestRenderSyntaxError(t *testing.T) {
	_, err := Render("{{port", func(Ref) (string, error) { return "", nil })
	assert.ErrorIs(t, err, ErrSyntax)
}

func TestSecretRefs(t *testing.T) {
	got := SecretRefs("a {{secrets.b}} {{ secrets.a }}", "{{env.X}} {{db.url}}", "{{secrets.b}}", "{{ broken")

	assert.Equal(t, []string{"a", "b"}, got)
	assert.Equal(t, []string{}, SecretRefs())
}
