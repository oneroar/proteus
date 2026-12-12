package cli

import (
	"errors"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/session"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

func newRestartCmd() *cobra.Command {
	var setup bool
	cmd := &cobra.Command{
		Use:   "restart <service>",
		Short: "Restart a host service of the running stack",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			file, err := stackFile(cmd)
			if err != nil {
				return err
			}
			s, err := stack.Parse(file)
			if err != nil {
				return err
			}
			reply, err := callFunc(state.For(s).Socket(), session.Request{Cmd: "restart", Service: args[0], Setup: setup})
			if err != nil {
				return notRunning(s.Name)
			}
			if reply.Error != "" {
				return errors.New(reply.Error)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&setup, "setup", false, "run its setup steps even when their inputs are unchanged")
	return cmd
}
