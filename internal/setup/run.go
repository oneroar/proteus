package setup

import (
	"context"
	"fmt"

	"github.com/oneroar/proteus/internal/stack"
)

// Exec runs one step's command to completion.
type Exec func(ctx context.Context, step stack.SetupStep) error

// Decision is what Run would do with one step.
type Decision struct {
	Step   string
	Run    bool
	Reason string
}

// Reasons a Decision gives.
const (
	ReasonNoInputs  = "no inputs"
	ReasonNeverRun  = "never run"
	ReasonChanged   = "inputs changed"
	ReasonUnchanged = "unchanged"
)

// Run executes spec's steps in order. A step with inputs whose fingerprint
// matches the stored one is skipped, unless force. After such a step
// succeeds its fingerprint is taken again and stored, so a step that rewrites
// its own inputs (npm install and package-lock.json) settles instead of
// re-running. A step without inputs always runs and is never stored. The
// first failure stops the run; nothing after it runs.
func Run(ctx context.Context, spec Spec, store Store, force bool, exec Exec, note func(string)) error {
	stored, err := store.Load(spec.Service)
	if err != nil {
		return err
	}
	for _, step := range spec.Steps {
		if !force {
			d, err := decide(spec, step, stored)
			if err != nil {
				return err
			}
			if !d.Run {
				note(fmt.Sprintf("setup: %s (unchanged)", step.Name))
				continue
			}
		}
		if err := exec(ctx, step); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("setup step %q failed: %w", step.Name, err)
		}
		if len(step.Inputs) == 0 {
			continue
		}
		fp, err := Fingerprint(spec, step)
		if err != nil {
			return err
		}
		if err := store.Save(spec.Service, step.Name, fp); err != nil {
			return err
		}
	}
	return nil
}

// Preview says what Run would do with each step, without running or storing
// anything.
func Preview(spec Spec, store Store) ([]Decision, error) {
	stored, err := store.Load(spec.Service)
	if err != nil {
		return nil, err
	}
	decisions := make([]Decision, 0, len(spec.Steps))
	for _, step := range spec.Steps {
		d, err := decide(spec, step, stored)
		if err != nil {
			return nil, err
		}
		decisions = append(decisions, d)
	}
	return decisions, nil
}

func decide(spec Spec, step stack.SetupStep, stored map[string]string) (Decision, error) {
	d := Decision{Step: step.Name, Run: true}
	if len(step.Inputs) == 0 {
		d.Reason = ReasonNoInputs
		return d, nil
	}
	prev, ok := stored[step.Name]
	if !ok {
		d.Reason = ReasonNeverRun
		return d, nil
	}
	fp, err := Fingerprint(spec, step)
	if err != nil {
		return Decision{}, err
	}
	if fp == prev {
		d.Run, d.Reason = false, ReasonUnchanged
	} else {
		d.Reason = ReasonChanged
	}
	return d, nil
}
