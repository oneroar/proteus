package stack

import (
	"fmt"
	"os"
	"path/filepath"
)

// Find walks up from start looking for FileName and returns its absolute path.
func Find(start string) (string, error) {
	abs, err := filepath.Abs(start)
	if err != nil {
		return "", err
	}
	for dir := abs; ; dir = filepath.Dir(dir) {
		candidate := filepath.Join(dir, FileName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate, nil
		}
		if filepath.Dir(dir) == dir {
			return "", fmt.Errorf("no %s found in %s or any parent", FileName, start)
		}
	}
}
