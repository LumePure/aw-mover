package agents

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/LumePure/aw-mover/internal/pathmap"
)

func TestDefaultOptionsIncludeCurrentAndLegacyKimiHomes(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	options, err := DefaultOptions()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(home, ".kimi-code"), filepath.Join(home, ".kimi")}
	for _, expected := range want {
		found := false
		for _, actual := range options.KimiHomes {
			if pathmap.CompareKey(actual) == pathmap.CompareKey(expected) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("KimiHomes=%#v missing %s", options.KimiHomes, expected)
		}
	}
}
