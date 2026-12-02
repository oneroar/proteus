package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/stack"
)

// exitError makes Execute exit with code without printing anything further;
// the command has already written its own report.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// stackFile resolves the stack file from --stack, else by walking up from the
// working directory.
func stackFile(cmd *cobra.Command) (string, error) {
	if path, _ := cmd.Flags().GetString("stack"); path != "" {
		return path, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return stack.Find(cwd)
}

// loadStack resolves and fully validates the stack file.
func loadStack(cmd *cobra.Command) (stack.Stack, error) {
	file, err := stackFile(cmd)
	if err != nil {
		return stack.Stack{}, err
	}
	return stack.Load(file)
}

func notRunning(name string) error {
	return fmt.Errorf("stack %q is not running", name)
}

func environMap() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}
