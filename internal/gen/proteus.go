// Package gen renders a resolved plan into the files handed to Docker: the
// Compose document and the Proteus engine configuration. It is pure.
package gen

import (
	"bytes"
	"path"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/oneroar/proteus/internal/plan"
	"github.com/oneroar/proteus/internal/stack"
)

const (
	// engineConfigDir holds proteus.toml and the mounted mock files inside the
	// engine container; the image reads /config/proteus.toml.
	engineConfigDir = "/config"
	enginePort      = 8080
)

// mockFile is one of a mock's input files: the key it has in the Proteus
// config, and its host path.
type mockFile struct{ key, host string }

// files lists the mock's set files in a fixed order. Each is mounted as
// <key>-<basename> so files sharing a basename cannot collide, except the
// handlers file: the overlay names it by its own basename, relative to itself.
func files(m stack.Mock) []mockFile {
	var out []mockFile
	for _, f := range []mockFile{{"spec", m.Spec}, {"overlay", m.Overlay}, {"seed", m.Seed}, {"handlers", m.Handlers}} {
		if f.host != "" {
			out = append(out, f)
		}
	}
	return out
}

// containerPath is where a mock's file is visible inside the engine container.
func containerPath(mock string, f mockFile) string {
	name := filepath.Base(f.host)
	if f.key != "handlers" {
		name = f.key + "-" + name
	}
	return path.Join(engineConfigDir, "mocks", mock, name)
}

type serverConfig struct {
	Port int `toml:"port"`
}

// providerConfig mirrors the engine's ProviderConfig; the engine rejects
// unknown keys, so this must not grow fields it does not know.
type providerConfig struct {
	Spec       string `toml:"spec"`
	Overlay    string `toml:"overlay,omitempty"`
	Seed       string `toml:"seed,omitempty"`
	Prefix     string `toml:"prefix"`
	SeedRandom *int   `toml:"seed_random,omitempty"`
	Strict     *bool  `toml:"strict,omitempty"`
}

type proteusConfig struct {
	Server    serverConfig              `toml:"server"`
	Providers map[string]providerConfig `toml:"providers"`
}

// ProteusConfig renders proteus.toml for the plan's needed mocks. File paths
// are those the engine sees inside its container.
func ProteusConfig(p plan.Plan) ([]byte, error) {
	cfg := proteusConfig{
		Server:    serverConfig{Port: enginePort},
		Providers: make(map[string]providerConfig, len(p.Mocks)),
	}
	for _, name := range p.Mocks {
		m := p.Stack.Mocks[name]
		prov := providerConfig{Prefix: "/" + name, SeedRandom: m.SeedRandom, Strict: m.Strict}
		for _, f := range files(m) {
			switch f.key {
			case "spec":
				prov.Spec = containerPath(name, f)
			case "overlay":
				prov.Overlay = containerPath(name, f)
			case "seed":
				prov.Seed = containerPath(name, f)
			}
		}
		cfg.Providers[name] = prov
	}
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
