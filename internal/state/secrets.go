package state

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/oneroar/proteus/internal/stack"
)

// Secrets returns the stack's secrets, generating any that are missing and
// persisting them to secrets.json (mode 0600) so they stay stable across
// runs. Existing values are never regenerated; stored secrets no longer
// declared in specs are kept on disk but not returned.
func (d Dir) Secrets(specs map[string]stack.SecretSpec) (map[string]string, error) {
	stored, err := d.readSecrets()
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(specs))
	generated := false
	for name := range specs {
		if v, ok := stored[name]; ok {
			out[name] = v
			continue
		}
		v, err := generateHex32()
		if err != nil {
			return nil, err
		}
		stored[name], out[name] = v, v
		generated = true
	}
	if generated {
		data, err := json.MarshalIndent(stored, "", "  ")
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(d.path("secrets.json"), data, 0o600); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (d Dir) readSecrets() (map[string]string, error) {
	data, err := os.ReadFile(d.path("secrets.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	stored := map[string]string{}
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("read %s: %w", d.path("secrets.json"), err)
	}
	return stored, nil
}

func generateHex32() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
