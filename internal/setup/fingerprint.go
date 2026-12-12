package setup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/oneroar/proteus/internal/stack"
)

// Spec is one service's setup, resolved: step runs are rendered and Env is
// the service's stack-declared env (not the inherited shell environment, so a
// change to PATH does not re-run anything).
type Spec struct {
	Service, Dir string
	Env          map[string]string
	Steps        []stack.SetupStep
}

// Fingerprint identifies what a step would do: its command, the service's
// env, and the path and contents of every file its inputs match.
func Fingerprint(spec Spec, step stack.SetupStep) (string, error) {
	files, err := Match(spec.Dir, step.Inputs)
	if err != nil {
		return "", err
	}
	return fingerprintFiles(spec, step, files)
}

// fingerprintFiles hashes the given matched files. A file that cannot be read
// because it is gone (deleted since matching, or a broken symlink) counts by
// its path alone.
func fingerprintFiles(spec Spec, step stack.SetupStep, files []string) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00", step.Run)
	for _, k := range slices.Sorted(maps.Keys(spec.Env)) {
		fmt.Fprintf(h, "%s=%s\x00", k, spec.Env[k])
	}
	for _, rel := range files {
		fmt.Fprintf(h, "%s\x00", rel)
		if err := hashFile(h, filepath.Join(spec.Dir, filepath.FromSlash(rel))); err != nil {
			return "", err
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func hashFile(h hash.Hash, path string) error {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return err
	}
	h.Write(sum.Sum(nil))
	return nil
}
