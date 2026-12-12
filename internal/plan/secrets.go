package plan

import (
	"maps"
	"slices"

	"github.com/oneroar/proteus/internal/tmpl"
)

// SecretRefs returns the secrets p's templates reference, sorted and unique:
// those of every service in p.Order (run, ready, env and, unless External,
// setup runs) and of every infra entry in p.Infra (url, env). Absent services
// are not consulted, so a secret only they use is never fetched.
func SecretRefs(p Plan) []string {
	var values []string
	for _, name := range p.Order {
		svc := p.Stack.Services[name]
		values = append(values, svc.Run, svc.Ready)
		values = append(values, slices.Collect(maps.Values(svc.Env))...)
		if p.States[name] == External {
			continue
		}
		for _, step := range svc.Setup {
			values = append(values, step.Run)
		}
	}
	for _, name := range p.Infra {
		i := p.Stack.Infra[name]
		values = append(values, i.URL)
		values = append(values, slices.Collect(maps.Values(i.Env))...)
	}
	return tmpl.SecretRefs(values...)
}
