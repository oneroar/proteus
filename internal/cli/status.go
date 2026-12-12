package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/docker"
	"github.com/oneroar/proteus/internal/session"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

const (
	kindService    = "service"
	kindInfra      = "infra"
	kindMock       = "mock"
	stateAbsent    = "absent"
	stateStarting  = "starting"
	stateSettingUp = "setting up"
	proteusName    = "proteus"
)

// statusRow is one component of the status table. Port and PID are 0 when the
// component has none; the table renders that as "-".
type statusRow struct {
	Name, Kind, State string
	Port, PID         int
}

func newStatusCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the state of every component of the running stack",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, err := stackFile(cmd)
			if err != nil {
				return err
			}
			s, err := stack.Parse(file)
			if err != nil {
				return err
			}
			dir := state.For(s)
			reply, err := callFunc(dir.Socket(), session.Request{Cmd: "status"})
			if err != nil {
				if asJSON {
					return writeJSON(cmd.OutOrStdout(), statusJSON(s.Name, false, nil))
				}
				fmt.Fprintf(cmd.OutOrStdout(), "stack %q is not running\n", s.Name)
				return nil
			}
			if reply.Error != "" {
				return fmt.Errorf("%s", reply.Error)
			}
			rows := collectStatus(cmd.Context(), cmd.ErrOrStderr(), s, reply)
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), statusJSON(s.Name, true, rows))
			}
			writeTable(cmd.OutOrStdout(), rows)
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the status as JSON")
	return cmd
}

// printStatus writes the status table for the session's reply.
func printStatus(ctx context.Context, out, errOut io.Writer, s stack.Stack, reply session.Reply) {
	writeTable(out, collectStatus(ctx, errOut, s, reply))
}

// collectStatus builds the status rows for the session's reply, reading
// containers from compose; a compose failure is reported on errOut.
func collectStatus(ctx context.Context, errOut io.Writer, s stack.Stack, reply session.Reply) []statusRow {
	dir := state.For(s)
	rec, _, _ := dir.ReadRunning()
	var containers []docker.Container
	var psErr error
	if len(s.Infra)+len(s.Mocks) > 0 {
		containers, psErr = newPS(s.ComposeProject(), dir.ComposeFile()).PS(ctx)
		if psErr != nil {
			fmt.Fprintf(errOut, "! %v\n", psErr)
		}
	}
	return statusRows(s, reply, rec, containers, psErr != nil)
}

// statusRows builds the table: services from the session's reply, then infra
// and the Proteus engine from the compose containers. Components the session
// reports as failed to start are absent; otherwise with dockerFailed their
// state is unknown rather than absent.
func statusRows(s stack.Stack, reply session.Reply, rec state.Running, containers []docker.Container, dockerFailed bool) []statusRow {
	var rows []statusRow
	for _, name := range sortedKeys(s.Services) {
		st, ok := reply.Services[name]
		if !ok {
			st = stateAbsent
		}
		pid := 0
		if p, ok := rec.Procs[name]; ok && st != stateAbsent {
			pid = p.PID
		}
		rows = append(rows, statusRow{name, kindService, st, s.Services[name].Port, pid})
	}
	containerState := func(name string) string {
		if slices.Contains(reply.Failed, name) {
			return stateAbsent
		}
		if dockerFailed {
			return "unknown"
		}
		for _, c := range containers {
			if c.Service == name {
				if c.Health != "" {
					return c.State + " (" + c.Health + ")"
				}
				return c.State
			}
		}
		return stateAbsent
	}
	for _, name := range sortedKeys(s.Infra) {
		rows = append(rows, statusRow{name, kindInfra, containerState(name), s.Infra[name].Port, 0})
	}
	if len(s.Mocks) > 0 {
		rows = append(rows, statusRow{proteusName, kindMock, containerState(proteusName), s.Proteus.Port, 0})
	}
	return rows
}

func writeTable(w io.Writer, rows []statusRow) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tKIND\tSTATE\tPORT\tPID")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", r.Name, r.Kind, r.State, dashIfZero(r.Port), dashIfZero(r.PID))
	}
	tw.Flush()
}

func dashIfZero(n int) string {
	if n == 0 {
		return "-"
	}
	return strconv.Itoa(n)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
