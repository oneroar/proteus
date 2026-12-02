package cli

import (
	"context"

	"github.com/oneroar/proteus/internal/docker"
	"github.com/oneroar/proteus/internal/session"
)

// The session and Docker entry points commands call; tests replace them.
var (
	upFunc    = session.Up
	downFunc  = session.Down
	callFunc  = session.Call
	newDocker = func(project, file string) session.Docker {
		return docker.Compose{Project: project, File: file, Exec: docker.OSExec{}}
	}
	newPS = func(project, file string) containerLister {
		return docker.Compose{Project: project, File: file, Exec: docker.OSExec{}}
	}
)

// containerLister is the part of docker.Compose `status` reads.
type containerLister interface {
	PS(ctx context.Context) ([]docker.Container, error)
}
