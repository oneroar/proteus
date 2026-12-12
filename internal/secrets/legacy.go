package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
)

// MigrateLegacy moves the secrets an older proteus generated into
// .proteus.env, so they keep their values: every entry of the legacy JSON
// file the env file lacks is appended, then the legacy file is removed. A
// name the env file already holds with a different value keeps the env
// file's value and is returned as a conflict.
func MigrateLegacy(legacy, envFile string) (conflicts []string, err error) {
	data, err := os.ReadFile(legacy)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stored := map[string]string{}
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, fmt.Errorf("read %s: %w", legacy, err)
	}
	existing, err := ReadFile(envFile)
	if err != nil {
		return nil, err
	}
	missing := map[string]string{}
	for name, v := range stored {
		cur, ok := existing[name]
		switch {
		case !ok:
			missing[name] = v
		case cur != v:
			conflicts = append(conflicts, name)
		}
	}
	if err := AppendFile(envFile, missing); err != nil {
		return nil, err
	}
	slices.Sort(conflicts)
	return conflicts, os.Remove(legacy)
}
