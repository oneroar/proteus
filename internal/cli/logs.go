package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

const (
	logSuffix    = ".log"
	followPeriod = 200 * time.Millisecond
)

func newLogsCmd() *cobra.Command {
	var (
		follow bool
		lines  int
	)
	cmd := &cobra.Command{
		Use:   "logs [name]",
		Short: "Print the last lines of a component's log, or of all of them",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			file, err := stackFile(cmd)
			if err != nil {
				return err
			}
			s, err := stack.Parse(file)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			return showLogs(ctx, cmd.OutOrStdout(), state.For(s).LogDir(), s.Name, args, lines, follow)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new lines")
	cmd.Flags().IntVarP(&lines, "lines", "n", 100, "number of lines to print per log")
	return cmd
}

// showLogs prints the tail of the named log, or of every log in dir with a
// "name | " prefix, and with follow keeps printing what is appended until ctx
// is cancelled.
func showLogs(ctx context.Context, out io.Writer, dir, stackName string, names []string, n int, follow bool) error {
	names, err := logNames(dir, names)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return fmt.Errorf("no logs for %q", stackName)
	}
	prefix := prefixer(names, len(names) > 1)

	offsets := make(map[string]int64, len(names))
	for _, name := range names {
		data, err := os.ReadFile(logPath(dir, name))
		if err != nil {
			return err
		}
		offsets[name] = int64(len(data))
		for _, line := range lastLines(string(data), n) {
			fmt.Fprintln(out, prefix(name)+line)
		}
	}
	if !follow {
		return nil
	}
	return followLogs(ctx, out, dir, offsets, prefix, len(names) == 1)
}

// logNames returns the requested log names, or every log in dir when none is
// requested. A requested log that does not exist is an error. The detached
// supervisor's log repeats every component's lines, so it is shown only on
// request.
func logNames(dir string, requested []string) ([]string, error) {
	if len(requested) > 0 {
		if _, err := os.Stat(logPath(dir, requested[0])); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("no logs for %q", requested[0])
			}
			return nil, err
		}
		return requested, nil
	}
	matches, err := filepath.Glob(filepath.Join(dir, "*"+logSuffix))
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(matches))
	for _, m := range matches {
		if name := strings.TrimSuffix(filepath.Base(m), logSuffix); name != supervisorLog {
			names = append(names, name)
		}
	}
	return names, nil
}

func logPath(dir, name string) string { return filepath.Join(dir, name+logSuffix) }

// prefixer returns a function giving each name's line prefix, padded so the
// separators align; with enabled false the prefix is empty.
func prefixer(names []string, enabled bool) func(string) string {
	width := 0
	for _, n := range names {
		width = max(width, len(n))
	}
	return func(name string) string {
		if !enabled {
			return ""
		}
		return fmt.Sprintf("%-*s | ", width, name)
	}
}

// lastLines returns the final n lines of text; n <= 0 returns none.
func lastLines(text string, n int) []string {
	text = strings.TrimSuffix(text, "\n")
	if text == "" || n <= 0 {
		return nil
	}
	lines := strings.Split(text, "\n")
	return lines[max(0, len(lines)-n):]
}

// followLogs polls the logs for appended complete lines. In multi-log mode it
// also picks up logs created after it started. A shrunken file is read again
// from its start.
func followLogs(ctx context.Context, out io.Writer, dir string, offsets map[string]int64, prefix func(string) string, single bool) error {
	partial := map[string]string{}
	ticker := time.NewTicker(followPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		names := sortedKeys(offsets)
		if !single {
			if all, err := logNames(dir, nil); err == nil {
				names = all
				prefix = prefixer(all, true)
			}
		}
		for _, name := range names {
			chunk, size, err := readFrom(logPath(dir, name), offsets[name])
			if err != nil {
				continue
			}
			offsets[name] = size
			text := partial[name] + chunk
			complete, rest, _ := lastCut(text, "\n")
			partial[name] = rest
			if complete == "" {
				continue
			}
			for _, line := range strings.Split(strings.TrimSuffix(complete, "\n"), "\n") {
				fmt.Fprintln(out, prefix(name)+line)
			}
		}
	}
}

// readFrom returns what was appended to path after offset and the new size.
func readFrom(path string, offset int64) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", offset, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", offset, err
	}
	if info.Size() < offset {
		offset = 0
	}
	data := make([]byte, info.Size()-offset)
	if _, err := f.ReadAt(data, offset); err != nil && !errors.Is(err, io.EOF) {
		return "", offset, err
	}
	return string(data), info.Size(), nil
}

// lastCut splits s after its last sep: the complete part, ending in sep, and
// the unterminated remainder.
func lastCut(s, sep string) (complete, rest string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", s, false
	}
	return s[:i+len(sep)], s[i+len(sep):], true
}
