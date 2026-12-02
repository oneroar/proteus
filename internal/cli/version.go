package cli

import (
	"fmt"
	"runtime/debug"
	"strings"

	"github.com/spf13/cobra"
)

// Version is the release version, stamped at build time with
// -ldflags "-X github.com/oneroar/proteus/internal/cli.Version=...".
var Version = "dev"

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the proteus version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "proteus %s\n", resolveVersion(Version, moduleVersion()))
			return err
		},
	}
}

// resolveVersion prefers the version stamped by a release build. A binary from
// `go install ...@v0.1.0` has none, so it falls back to the module version Go
// recorded, without its "v" to match release builds. Anything else is "dev".
func resolveVersion(stamped, module string) string {
	switch {
	case stamped != "dev":
		return stamped
	case module != "" && module != "(devel)":
		return strings.TrimPrefix(module, "v")
	default:
		return "dev"
	}
}

func moduleVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	return info.Main.Version
}
