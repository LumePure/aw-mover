package agents

import (
	"context"
	"os"
	"path/filepath"
	"sort"

	"github.com/LumePure/aw-mover/internal/agents/claude"
	"github.com/LumePure/aw-mover/internal/agents/codex"
	"github.com/LumePure/aw-mover/internal/agents/kimi"
	"github.com/LumePure/aw-mover/internal/agentscan"
	"github.com/LumePure/aw-mover/internal/pathmap"
)

type Options struct {
	ClaudeHomes   []string
	CodexHomes    []string
	KimiHomes     []string
	ExcludedRoots []string
}

func DefaultOptions() (Options, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Options{}, err
	}
	options := Options{
		ClaudeHomes: []string{filepath.Join(home, ".claude")},
		CodexHomes:  []string{filepath.Join(home, ".codex")},
		KimiHomes: []string{
			filepath.Join(home, ".kimi-code"),
			filepath.Join(home, ".kimi"),
		},
	}
	if configured := os.Getenv("CODEX_HOME"); configured != "" {
		options.CodexHomes = append(options.CodexHomes, configured)
	}
	if roaming := os.Getenv("APPDATA"); roaming != "" {
		options.CodexHomes = append(options.CodexHomes, filepath.Join(roaming, "orca", "codex-runtime-home", "home"))
	}
	options.ClaudeHomes = normalizeHomes(options.ClaudeHomes)
	options.CodexHomes = normalizeHomes(options.CodexHomes)
	options.KimiHomes = normalizeHomes(options.KimiHomes)
	return options, nil
}

func Scan(ctx context.Context, source, target string, options Options) (agentscan.Result, error) {
	var result agentscan.Result
	for _, home := range normalizeHomes(options.ClaudeHomes) {
		part, err := claude.Scan(home, source, target, options.ExcludedRoots...)
		if err != nil {
			return result, err
		}
		result.Merge(part)
	}
	part, err := codex.Scan(ctx, normalizeHomes(options.CodexHomes), source, target, options.ExcludedRoots...)
	if err != nil {
		return result, err
	}
	result.Merge(part)
	for _, home := range normalizeHomes(options.KimiHomes) {
		part, err := kimi.Scan(home, source, target, options.ExcludedRoots...)
		if err != nil {
			return result, err
		}
		result.Merge(part)
	}
	return result, nil
}

func normalizeHomes(homes []string) []string {
	seen := map[string]struct{}{}
	var result []string
	for _, home := range homes {
		if home == "" {
			continue
		}
		abs, err := filepath.Abs(home)
		if err != nil {
			continue
		}
		key := pathmap.CompareKey(abs)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, abs)
	}
	sort.Strings(result)
	return result
}
