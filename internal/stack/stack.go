// Package stack turns proteus.stack.toml into immutable values consumed by
// validation, planning and generation. It performs no semantic validation.
package stack

import "time"

// FileName is the default stack file name.
const FileName = "proteus.stack.toml"

// Stack is a parsed stack file. Values are never mutated after Parse returns;
// the maps and slices are owned by the Stack.
type Stack struct {
	Name           string
	File           string // absolute path of the stack file
	Dir            string // directory of File
	Profiles       map[string][]string
	DefaultProfile string // "" if unset
	Secrets        map[string]SecretSpec
	Services       map[string]Service
	Infra          map[string]Infra
	Proteus        Proteus
	Mocks          map[string]Mock
}

// SecretSpec describes how a secret is produced; only "hex32" exists in v1.
type SecretSpec struct{ Generate string }

// Service is a host process started from a working directory.
type Service struct {
	Name, Path, Run, Ready string // Path is absolute
	Port                   int    // 0 = none
	Needs                  []string
	ReadyTimeout           time.Duration
	Env                    map[string]string
}

// Infra is a containerised dependency such as a database.
type Infra struct {
	Name, Image, Healthcheck, URL string
	Port, ContainerPort           int
	Env                           map[string]string
	Volumes                       []string // as written, e.g. "pgdata:/var/lib/postgresql/data"
}

// Proteus configures the mock engine container.
type Proteus struct {
	Image string
	Port  int
}

// Mock is a third-party API mocked by the Proteus engine.
type Mock struct {
	Name, Backend       string // Backend defaults to "local"
	Spec, Overlay, Seed string // absolute; Overlay and Seed may be ""
	Handlers            string // absolute Python file the overlay's handlers live in; may be ""
	SeedRandom          *int
	Strict              *bool
}

// ComposeProject is the Docker Compose project the stack's containers run in.
// It is namespaced so `compose down --remove-orphans` can only ever touch
// containers Proteus created, never another project that shares the name.
func (s Stack) ComposeProject() string { return "proteus-" + s.Name }
