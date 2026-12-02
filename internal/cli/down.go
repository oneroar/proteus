package cli

import (
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/session"
)

func newDownCmd() *cobra.Command {
	var volumes bool
	cmd := &cobra.Command{
		Use:   "down",
		Short: "Stop the stack, or clean up after one that died",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, err := stackFile(cmd)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return downFunc(ctx, file, volumes, session.Deps{
				Docker:  newDocker,
				Out:     cmd.OutOrStdout(),
				Environ: os.Environ(),
			})
		},
	}
	cmd.Flags().BoolVar(&volumes, "volumes", false, "also remove the compose project's volumes")
	return cmd
}
