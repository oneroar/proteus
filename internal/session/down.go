//go:build unix

package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/oneroar/proteus/internal/runner"
	"github.com/oneroar/proteus/internal/setup"
	"github.com/oneroar/proteus/internal/stack"
	"github.com/oneroar/proteus/internal/state"
)

// liveStopTimeout bounds how long Down waits for a live `up` to tear down:
// room for a few levels of services each using the 10s stop grace, plus the
// compose project coming down.
const (
	liveStopTimeout = 90 * time.Second
	lockPoll        = 100 * time.Millisecond
)

// Down stops the stack. A live `up` is sent SIGINT so it tears down itself;
// what a dead one left behind is cleaned up here. With volumes, the compose
// project's volumes are removed as well, and so are the setup fingerprints:
// a migration recorded against a database that is gone must run again.
func Down(ctx context.Context, stackFile string, volumes bool, d Deps) (err error) {
	out := d.Out
	if out == nil {
		out = io.Discard
	}
	s, err := stack.Parse(stackFile)
	if err != nil {
		return err
	}
	dir := state.For(s)
	if volumes {
		defer func() {
			if err == nil {
				err = setup.Store{Dir: dir.SetupDir()}.Clear()
			}
		}()
	}
	_, recorded, rerr := dir.ReadRunning()
	if !recorded && rerr == nil && !exists(dir.ComposeFile()) {
		fmt.Fprintf(out, "stack %q is not running\n", s.Name)
		return nil
	}

	release, err := dir.Lock()
	if errors.Is(err, state.ErrLocked) {
		if err := stopLive(ctx, dir, s.Name); err != nil {
			return err
		}
		if !volumes {
			return nil
		}
		release, err = dir.Lock()
	}
	if err != nil {
		return err
	}
	defer release()

	rec, stale := staleRecord(dir)
	if err := reclaim(ctx, dir, s.ComposeProject(), rec, volumes, defaultStopGrace, d); err != nil {
		return err
	}
	if stale {
		fmt.Fprintln(out, "cleaned up a previous run that did not exit cleanly")
	}
	return nil
}

// stopLive interrupts the `up` holding the lock and waits for it to let go.
// A recorded PID that is no longer alive may have been reused by an unrelated
// process, so it is never signalled; the lock is still polled until it frees.
func stopLive(ctx context.Context, dir state.Dir, name string) error {
	rec, ok, err := dir.ReadRunning()
	if err != nil || !ok {
		return fmt.Errorf("stack %q is held by another proteus that has not recorded its pid; try again", name)
	}
	if state.Alive(rec.PID) {
		if err := syscall.Kill(rec.PID, syscall.SIGINT); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("signal up (pid %d): %w", rec.PID, err)
		}
	}
	deadline := time.Now().Add(liveStopTimeout)
	for {
		release, err := dir.Lock()
		if err == nil {
			release()
			return nil
		}
		if !errors.Is(err, state.ErrLocked) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("stack %q is still up after %s (pid %d)", name, liveStopTimeout, rec.PID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// staleRecord returns the run record when it was left by an `up` that is no
// longer alive. Callers hold the run lock, which already proves no `up` runs;
// the PID check additionally guards against a record naming a live process,
// whose recorded groups are then never touched. A corrupt record counts as
// stale with no processes.
func staleRecord(dir state.Dir) (state.Running, bool) {
	rec, ok, err := dir.ReadRunning()
	if err != nil {
		return state.Running{}, true
	}
	if !ok || state.Alive(rec.PID) {
		return state.Running{}, false
	}
	return rec, true
}

// reclaim kills the process groups in rec unless the system rebooted since
// they were recorded, brings the compose project down when a compose file
// exists or volumes were asked for (a clean stop removes the file, but its
// volumes remain) and clears the run record. The record is kept when compose
// down fails, so a later attempt can retry.
func reclaim(ctx context.Context, dir state.Dir, project string, rec state.Running, volumes bool, grace time.Duration, d Deps) error {
	if killsStaleGroups(rec, state.BootTime) {
		var wg sync.WaitGroup
		for _, p := range rec.Procs {
			wg.Go(func() { runner.KillGroup(p.PGID, grace) })
		}
		wg.Wait()
	}
	if exists(dir.ComposeFile()) || volumes {
		if err := d.Docker(project, dir.ComposeFile()).Down(ctx, volumes); err != nil {
			return err
		}
		if err := removeGenerated(dir); err != nil {
			return err
		}
	}
	return dir.ClearRunning()
}

// killsStaleGroups reports whether a dead run's recorded process groups may
// still be its own. A reboot since the run started ended them all, and their
// ids may since have been reused by unrelated processes, so they are left
// alone. When the boot time or the start time is unknown the groups are
// killed, as before boot times were consulted.
func killsStaleGroups(rec state.Running, boot func() (time.Time, error)) bool {
	if rec.Started.IsZero() {
		return true
	}
	booted, err := boot()
	if err != nil {
		return true
	}
	return !rec.Started.Before(booted)
}

// removeGenerated deletes the generated compose file and Proteus config once
// the project is down, so a stopped stack reads as not running.
func removeGenerated(dir state.Dir) error {
	var err error
	for _, path := range []string{dir.ComposeFile(), dir.ProteusConfig()} {
		if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	return err
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
