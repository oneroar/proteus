package stack

import (
	"sort"
	"strings"
)

// Problem is one stack-file problem located by its dotted TOML path. The path
// is empty for problems that concern the whole file, such as syntax errors.
type Problem struct{ Path, Message string }

func (p Problem) String() string {
	if p.Path == "" {
		return p.Message
	}
	return p.Path + ": " + p.Message
}

// Errors collects every problem found in a stack file so they are reported
// together.
type Errors struct{ Problems []Problem }

// newErrors returns the problems sorted by path, or nil when there are none.
func newErrors(problems []Problem) error {
	if len(problems) == 0 {
		return nil
	}
	sorted := append([]Problem(nil), problems...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	return &Errors{Problems: sorted}
}

// Error renders one "path: message" line per problem.
func (e *Errors) Error() string {
	lines := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}
