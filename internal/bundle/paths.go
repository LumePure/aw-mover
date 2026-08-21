package bundle

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/LumePure/aw-mover/internal/agents"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/pathmap"
)

func buildHomes(items []model.AgentHome) []Home {
	sorted := append([]model.AgentHome(nil), items...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Agent == sorted[j].Agent {
			return pathmap.CompareKey(sorted[i].Path) < pathmap.CompareKey(sorted[j].Path)
		}
		return sorted[i].Agent < sorted[j].Agent
	})
	counts := map[string]int{}
	result := make([]Home, 0, len(sorted))
	for _, item := range sorted {
		flavor := homeFlavor(item.Agent, item.Kind, item.Path)
		key := item.Agent + ":" + flavor
		index := counts[key]
		counts[key]++
		result = append(result, Home{
			ID: fmt.Sprintf("%s-%s-%d", item.Agent, flavor, index), Agent: item.Agent,
			Kind: item.Kind, Flavor: flavor, SourcePath: filepath.Clean(item.Path),
		})
	}
	return result
}

func homeFlavor(agent, kind, path string) string {
	base := strings.ToLower(filepath.Base(filepath.Clean(path)))
	switch agent {
	case "codex":
		if kind != "" {
			return kind
		}
		if strings.Contains(strings.ToLower(filepath.ToSlash(path)), "/orca/") {
			return "orca"
		}
		return "user"
	case "kimicode":
		if base == ".kimi-code" {
			return "v2"
		}
		if base == ".kimi" {
			return "legacy"
		}
		return "custom"
	default:
		return "user"
	}
}

func locationForPath(homes []Home, path string) (Location, error) {
	clean := filepath.Clean(path)
	best := -1
	var selected Home
	var relative string
	for _, home := range homes {
		rel, err := filepath.Rel(home.SourcePath, clean)
		if err != nil || !safeRelative(rel) {
			continue
		}
		if len(home.SourcePath) > best {
			best = len(home.SourcePath)
			selected = home
			relative = rel
		}
	}
	if best < 0 {
		return Location{}, fmt.Errorf("agent asset is outside every detected home: %s", path)
	}
	return Location{HomeID: selected.ID, RelativePath: filepath.ToSlash(relative)}, nil
}

func safeRelative(raw string) bool {
	clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(raw)))
	return clean != "" && clean != "." && !filepath.IsAbs(clean) && clean != ".." &&
		!strings.HasPrefix(clean, ".."+string(filepath.Separator))
}

func findHome(homes []Home, id string) (Home, bool) {
	for _, home := range homes {
		if home.ID == id {
			return home, true
		}
	}
	return Home{}, false
}

func targetHome(source Home, options agents.Options) (string, error) {
	var candidates []string
	switch source.Agent {
	case "claude":
		candidates = options.ClaudeHomes
	case "codex":
		candidates = options.CodexHomes
	case "kimicode":
		candidates = options.KimiHomes
	default:
		return "", fmt.Errorf("unsupported agent home %q", source.Agent)
	}
	for _, candidate := range candidates {
		if homeFlavor(source.Agent, "", candidate) == source.Flavor {
			return filepath.Abs(candidate)
		}
	}
	if len(candidates) == 1 {
		return filepath.Abs(candidates[0])
	}
	return "", fmt.Errorf("no target %s home for flavor %s", source.Agent, source.Flavor)
}

func uniqueLocations(values []Location) []Location {
	seen := map[string]struct{}{}
	result := make([]Location, 0, len(values))
	for _, value := range values {
		key := value.HomeID + "\x00" + strings.ToLower(filepath.ToSlash(value.RelativePath))
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, value)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].HomeID == result[j].HomeID {
			return result[i].RelativePath < result[j].RelativePath
		}
		return result[i].HomeID < result[j].HomeID
	})
	return result
}
