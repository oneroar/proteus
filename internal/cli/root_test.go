package cli

import (
	"bytes"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersionCommand(t *testing.T) {
	var out bytes.Buffer
	root := NewRoot(&out, io.Discard)
	root.SetArgs([]string{"version"})
	require.NoError(t, root.Execute())
	assert.Equal(t, "proteus dev\n", out.String())
}

func TestResolveVersion(t *testing.T) {
	tests := []struct{ name, stamped, module, want string }{
		{"release build", "0.1.0", "(devel)", "0.1.0"},
		{"stamp wins over module", "0.2.0", "v0.1.0", "0.2.0"},
		{"go install of a tag", "dev", "v0.1.0", "0.1.0"},
		{"go install of a commit", "dev", "v0.1.1-0.20261202170000-c8b20ce4de19", "0.1.1-0.20261202170000-c8b20ce4de19"},
		{"local build", "dev", "(devel)", "dev"},
		{"no build info", "dev", "", "dev"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, resolveVersion(tt.stamped, tt.module))
		})
	}
}

func TestStackFlagIsPersistent(t *testing.T) {
	root := NewRoot(io.Discard, io.Discard)
	assert.NotNil(t, root.PersistentFlags().Lookup("stack"))
}
