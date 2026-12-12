package setup

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/oneroar/proteus/internal/fsutil"
)

// Store keeps the fingerprint of every step that last succeeded, one JSON
// file per service ({step: fingerprint}) under Dir.
type Store struct{ Dir string }

// Load returns the service's stored fingerprints; none is an empty map.
func (s Store) Load(service string) (map[string]string, error) {
	path := s.path(service)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	stored := map[string]string{}
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return stored, nil
}

// Save records step's fingerprint, keeping the service's other steps.
func (s Store) Save(service, step, fingerprint string) error {
	stored, err := s.Load(service)
	if err != nil {
		return err
	}
	stored[step] = fingerprint
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(s.path(service), data, 0o644)
}

// Clear forgets every fingerprint, so every step runs on its next start.
func (s Store) Clear() error { return os.RemoveAll(s.Dir) }

func (s Store) path(service string) string { return filepath.Join(s.Dir, service+".json") }
