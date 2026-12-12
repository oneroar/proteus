package stack

import "fmt"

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
				Message: fmt.Sprintf("%s has no volumes, so its data is lost on every exit; drop inputs so %q runs on every start",
					need, step.Name),
			})
		}
	}
	return findings
}
