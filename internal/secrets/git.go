package secrets

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
)

// UnignoredWarning follows FileName in the warning for an Unignored file.
const UnignoredWarning = "holds your secrets but git does not ignore it; add it to .gitignore"

// Unignored reports whether the secrets file at path exists inside a git work
// tree that does not ignore it, so it could be committed by accident. Without
// git, outside a work tree or on any doubt it reports false.
func Unignored(path string) bool {
	if _, err := os.Stat(path); err != nil {
		return false
	}
	cmd := exec.Command("git", "check-ignore", "-q", filepath.Base(path))
	cmd.Dir = filepath.Dir(path)
	var exit *exec.ExitError
	if err := cmd.Run(); errors.As(err, &exit) {
		return exit.ExitCode() == 1 // 1: not ignored; 128: not a work tree
	}
	return false
}
