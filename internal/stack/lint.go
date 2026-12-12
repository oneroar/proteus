package stack

import (
	"fmt"

	"github.com/oneroar/proteus/internal/tmpl"
)

// Lint returns advisory findings: things that work but are likely to
// surprise. They never fail a run, so Load and Validate leave them out.
func Lint(s Stack) []Problem {
	var findings []Problem
	for _, name := range keys(s.Services) {
		findings = append(findings, volumelessSetup(s, s.Services[name])...)
	}
	return findings
}

// volumelessSetup flags fingerprinted steps of a service that needs infra
// without volumes: that infra starts empty on every run, but an unchanged
// fingerprint would skip the step (a migration, say) against it.
func volumelessSetup(s Stack, svc Service) []Problem {
	var findings []Problem
	for _, need := range svc.Needs {
		infra, ok := s.Infra[need]
		if !ok || len(infra.Volumes) > 0 {
			continue
		}
		for i, step := range svc.Setup {
			if len(step.Inputs) == 0 {
				continue
			}
			findings = append(findings, Problem{
				Path: fmt.Sprintf("%s.%s.setup[%d].inputs", sectionService, svc.Name, i),
				Message: fmt.Sprintf("%s has no volumes, so its data is lost on every exit; if %q writes to it, drop its inputs so it runs on every start",
					need, step.Name),
			})
		}
	}
	return findings
}

// ReferencedSecrets returns the secrets any template of the stack refers to,
// sorted and unique. Unparseable templates are skipped; validation reports them.
func ReferencedSecrets(s Stack) []string {
	var values []string
	for _, svc := range s.Services {
		values = append(values, svc.Run, svc.Ready)
		values = append(values, mapValues(svc.Env)...)
		for _, step := range svc.Setup {
			values = append(values, step.Run)
		}
	}
	for _, i := range s.Infra {
		values = append(values, i.URL)
		values = append(values, mapValues(i.Env)...)
	}
	return tmpl.SecretRefs(values...)
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
