package planner

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/LumePure/aw-mover/internal/model"
)

func TestCreateSortsAndValidatesOperations(t *testing.T) {
	report := model.ScanReport{
		SchemaVersion: model.SchemaVersion, ID: "scan", Source: "source", Target: "target",
		Candidates: []model.Operation{
			{ID: "second", Kind: "test", Phase: 20, DependsOn: []string{"first"}, Params: json.RawMessage(`{}`)},
			{ID: "first", Kind: "test", Phase: 10, Params: json.RawMessage(`{}`)},
		},
	}
	plan, err := Create(report)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Operations[0].ID != "first" || plan.Operations[1].ID != "second" {
		t.Fatalf("unexpected order: %#v", plan.Operations)
	}
}

func TestCreateRejectsBlockingFinding(t *testing.T) {
	_, err := Create(model.ScanReport{
		SchemaVersion: model.SchemaVersion, ID: "scan",
		Findings:   []model.Finding{{Code: "blocked", Blocking: true}},
		Candidates: []model.Operation{{ID: "first", Phase: 10}},
	})
	if err == nil {
		t.Fatal("expected blocking finding error")
	}
}

func TestCreateWithResolutionAddsReviewedRewrite(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source")
	path := filepath.Join(source, "config.txt")
	report := model.ScanReport{
		SchemaVersion: model.SchemaVersion, ID: "scan", Source: source, Target: filepath.Join(filepath.Dir(source), "target"),
		References: []model.Reference{{ID: "ref", Path: path, Classification: model.ClassUnknown, Blocking: true}},
		Findings:   []model.Finding{{Code: "unknown-workspace-reference", Paths: []string{path}, Blocking: true}},
		Candidates: []model.Operation{{ID: "workspace-copy", Kind: model.OperationWorkspaceCopy, Phase: 10, Params: json.RawMessage(`{}`)}},
	}
	plan, err := CreateWithResolutions(report, map[string]model.Classification{"ref": model.ClassRewrite})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Operations) != 2 || plan.Operations[1].Kind != model.OperationWorkspaceRewriteText {
		t.Fatalf("unexpected operations: %#v", plan.Operations)
	}
	if len(plan.ReviewedReferences) != 1 || plan.ReviewedReferences[0].Classification != model.ClassRewrite {
		t.Fatalf("expected reviewed reference in plan: %#v", plan.ReviewedReferences)
	}
}
