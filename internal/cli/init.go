package cli

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/stack"
)

const (
	nameMarker   = "__NAME__"
	stateIgnore  = ".proteus/"
	fallbackName = "stack"
)

//go:embed templates/starter.stack.toml
var starterStack string

var nonNameChars = regexp.MustCompile(`[^a-z0-9_-]+`)

func newInitCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write a starter " + stack.FileName + " in the current directory",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			if name == "" {
				name = filepath.Base(cwd)
			}
			return initStack(cwd, slug(name))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "stack name (default: the folder name)")
	return cmd
}

// initStack writes the starter stack file into dir and, when dir has a
// .gitignore that lacks it, adds the state directory to it.
func initStack(dir, name string) error {
	path := filepath.Join(dir, stack.FileName)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists", stack.FileName)
	}
	if err != nil {
		return err
	}
	_, werr := f.WriteString(strings.Replace(starterStack, nameMarker, name, 1))
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	return ignoreState(filepath.Join(dir, ".gitignore"))
}

func ignoreState(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == stateIgnore {
			return nil
		}
	}
	entry := stateIgnore + "\n"
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		entry = "\n" + entry
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(entry)
	return errors.Join(werr, f.Close())
}

// slug lowercases s into a valid stack name: runs of other characters become
// "-" and leading and trailing separators are dropped.
func slug(s string) string {
	s = nonNameChars.ReplaceAllString(strings.ToLower(s), "-")
	if s = strings.Trim(s, "-_"); s == "" {
		return fallbackName
	}
	return s
}
