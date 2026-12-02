package gen

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/oneroar/proteus/internal/plan"
)

const proteusService = "proteus"

// Compose renders the Compose document for the plan's infra and, when mocks
// are needed, the Proteus engine. proteusConfigPath is the host path of the
// file ProteusConfig produced. Services are sorted by name with proteus last;
// keys within a service keep a fixed order, so output is stable.
func Compose(p plan.Plan, r plan.Resolution, proteusConfigPath string) ([]byte, error) {
	infra := slices.Clone(r.Infra)
	sort.Slice(infra, func(i, j int) bool { return infra[i].Name < infra[j].Name })

	services := mapping()
	named := map[string]bool{}
	for _, i := range infra {
		node, err := infraService(p.Stack.Dir, i, named)
		if err != nil {
			return nil, fmt.Errorf("infra %s: %w", i.Name, err)
		}
		add(services, i.Name, node)
	}
	if p.NeedsProteus() {
		add(services, proteusService, proteusServiceNode(p, proteusConfigPath))
	}

	doc := mapping()
	add(doc, "services", services)
	if len(named) > 0 {
		names := make([]string, 0, len(named))
		for n := range named {
			names = append(names, n)
		}
		sort.Strings(names)
		volumes := mapping()
		for _, n := range names {
			add(volumes, n, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Style: yaml.FlowStyle})
		}
		add(doc, "volumes", volumes)
	}
	return marshal(doc)
}

func infraService(stackDir string, i plan.ResolvedInfra, named map[string]bool) (*yaml.Node, error) {
	svc := mapping()
	add(svc, "image", str(i.Image))
	if len(i.Env) > 0 {
		env := mapping()
		keys := make([]string, 0, len(i.Env))
		for k := range i.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			add(env, k, str(i.Env[k]))
		}
		add(svc, "environment", env)
	}
	if i.Port > 0 {
		add(svc, "ports", seq(fmt.Sprintf("127.0.0.1:%d:%d", i.Port, i.ContainerPort)))
	}
	if len(i.Volumes) > 0 {
		vols := make([]string, len(i.Volumes))
		for n, v := range i.Volumes {
			resolved, volName, err := resolveVolume(stackDir, v)
			if err != nil {
				return nil, err
			}
			if volName != "" {
				named[volName] = true
			}
			vols[n] = resolved
		}
		add(svc, "volumes", seq(vols...))
	}
	if i.Healthcheck != "" {
		hc := mapping()
		add(hc, "test", flowSeq("CMD-SHELL", i.Healthcheck))
		add(hc, "interval", str("2s"))
		add(hc, "timeout", str("3s"))
		add(hc, "retries", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "30"})
		add(svc, "healthcheck", hc)
	}
	return svc, nil
}

func proteusServiceNode(p plan.Plan, configPath string) *yaml.Node {
	svc := mapping()
	add(svc, "image", str(p.Stack.Proteus.Image))
	add(svc, "ports", seq(fmt.Sprintf("127.0.0.1:%d:%d", p.Stack.Proteus.Port, enginePort)))
	vols := []string{fmt.Sprintf("%s:%s/proteus.toml:ro", configPath, engineConfigDir)}
	for _, name := range p.Mocks {
		for _, f := range files(p.Stack.Mocks[name]) {
			vols = append(vols, fmt.Sprintf("%s:%s:ro", f.host, containerPath(name, f)))
		}
	}
	add(svc, "volumes", seq(vols...))
	return svc
}

// resolveVolume turns a volume as written ("src:dst[:mode]") into its Compose
// form. A source with no slash that does not start with "." or "~" is a named
// volume, returned as the second value. Any other source is a bind mount:
// "~" expands to the home directory, relative paths resolve against stackDir,
// and the result is absolute.
func resolveVolume(stackDir, v string) (string, string, error) {
	src, rest, ok := strings.Cut(v, ":")
	if !ok {
		return "", "", fmt.Errorf("volume %q is not of the form source:target", v)
	}
	if !strings.ContainsRune(src, '/') && !strings.HasPrefix(src, ".") && !strings.HasPrefix(src, "~") {
		return v, src, nil
	}
	if src == "~" || strings.HasPrefix(src, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", fmt.Errorf("volume %q: %w", v, err)
		}
		src = filepath.Join(home, strings.TrimPrefix(src, "~"))
	}
	if !filepath.IsAbs(src) {
		src = filepath.Join(stackDir, src)
	}
	return filepath.Clean(src) + ":" + rest, "", nil
}

func marshal(doc *yaml.Node) ([]byte, error) {
	var buf strings.Builder
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return []byte(buf.String()), nil
}

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func add(m *yaml.Node, key string, value *yaml.Node) {
	m.Content = append(m.Content, str(key), value)
}

// str is a string scalar; the encoder quotes it when plain style would read
// back as another type, such as "true" or "5432".
func str(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

func seq(items ...string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, s := range items {
		n.Content = append(n.Content, str(s))
	}
	return n
}

func flowSeq(items ...string) *yaml.Node {
	n := seq(items...)
	n.Style = yaml.FlowStyle
	return n
}
