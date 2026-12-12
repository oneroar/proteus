// Package state owns the per-stack state directory: the run lock, the record
// of the running session, generated secrets and the paths other packages
// write generated files to.
package state

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/oneroar/proteus/internal/stack"
)

// Dir is a stack's state directory, <stack dir>/.proteus/<stack name>.
type Dir struct{ Root string }

// For returns the state directory of a stack.
func For(s stack.Stack) Dir {
	return Dir{Root: filepath.Join(s.Dir, ".proteus", s.Name)}
}

// ComposeFile is where the generated compose file lives.
func (d Dir) ComposeFile() string { return filepath.Join(d.Root, "compose.yaml") }

// ProteusConfig is where the generated Proteus engine config lives.
func (d Dir) ProteusConfig() string { return filepath.Join(d.Root, "proteus", "proteus.toml") }

// LogDir holds the per-service log files.
func (d Dir) LogDir() string { return filepath.Join(d.Root, "logs") }

// Socket is the control socket path. It lives under the temp directory with a
// hash of Root in its name because macOS caps socket paths at 104 bytes,
// which deep project paths easily exceed.
func (d Dir) Socket() string {
	sum := sha256.Sum256([]byte(d.Root))
	return filepath.Join(os.TempDir(), "proteus-"+hex.EncodeToString(sum[:4])+".sock")
}

func (d Dir) path(name string) string { return filepath.Join(d.Root, name) }

// SetupDir holds the fingerprints of the setup steps that last succeeded.
func (d Dir) SetupDir() string { return d.path("setup") }
