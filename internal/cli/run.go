package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/LumePure/aw-mover/internal/agents"
	"github.com/LumePure/aw-mover/internal/bundle"
	"github.com/LumePure/aw-mover/internal/model"
	"github.com/LumePure/aw-mover/internal/planner"
	"github.com/LumePure/aw-mover/internal/scanner"
	"github.com/LumePure/aw-mover/internal/state"
	"github.com/LumePure/aw-mover/internal/transaction"
)

const Version = "0.1.0-dev"

type stringList []string

type resolutionMap map[string]model.Classification

func (values *stringList) String() string { return strings.Join(*values, ",") }
func (values *stringList) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func (values *resolutionMap) String() string {
	parts := make([]string, 0, len(*values))
	for id, classification := range *values {
		parts = append(parts, id+"="+string(classification))
	}
	return strings.Join(parts, ",")
}

func (values *resolutionMap) Set(value string) error {
	id, classification, ok := strings.Cut(value, "=")
	if !ok || strings.TrimSpace(id) == "" || strings.TrimSpace(classification) == "" {
		return fmt.Errorf("resolution must be REF_ID=rewrite|historical|external")
	}
	if *values == nil {
		*values = resolutionMap{}
	}
	(*values)[strings.TrimSpace(id)] = model.Classification(strings.TrimSpace(classification))
	return nil
}

func Run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return fmt.Errorf("missing command")
	}
	switch args[0] {
	case "scan":
		return runScan(ctx, args[1:], stdout, stderr)
	case "plan":
		return runPlan(args[1:], stdout, stderr)
	case "apply":
		return runApply(ctx, args[1:], stdout, stderr)
	case "verify":
		return runVerify(ctx, args[1:], stdout, stderr)
	case "undo":
		return runUndo(ctx, args[1:], stdout, stderr)
	case "backup":
		return runBackup(ctx, args[1:], stdout, stderr)
	case "restore":
		return runRestore(ctx, args[1:], stdout, stderr)
	case "version", "--version", "-version":
		_, _ = fmt.Fprintln(stdout, Version)
		return nil
	case "help", "--help", "-h":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func runScan(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("scan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	source := flags.String("source", "", "source workspace directory")
	target := flags.String("target", "", "target workspace directory")
	out := flags.String("out", "", "scan report path")
	mergeExisting := flags.Bool("merge-existing", false, "preserve target-only entries and merge source entries")
	var excludes, claudeHomes, codexHomes, kimiHomes stringList
	flags.Var(&excludes, "exclude", "source-relative path to exclude (repeatable)")
	flags.Var(&claudeHomes, "claude-home", "override Claude Code home (repeatable)")
	flags.Var(&codexHomes, "codex-home", "override Codex home (repeatable)")
	flags.Var(&kimiHomes, "kimi-home", "override KimiCode home (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *source == "" || *target == "" {
		return fmt.Errorf("scan requires --source and --target")
	}
	homes, err := agents.DefaultOptions()
	if err != nil {
		return err
	}
	if len(claudeHomes) > 0 {
		homes.ClaudeHomes = claudeHomes
	}
	if len(codexHomes) > 0 {
		homes.CodexHomes = codexHomes
	}
	if len(kimiHomes) > 0 {
		homes.KimiHomes = kimiHomes
	}
	report, err := scanner.Scan(ctx, scanner.Options{
		Source: *source, Target: *target, Excludes: excludes, MergeExisting: *mergeExisting, Agents: homes,
	})
	if err != nil {
		return err
	}
	path := *out
	if path == "" {
		path, err = state.ArtifactPath("scan", report.ID)
		if err != nil {
			return err
		}
	}
	if err := state.WriteJSONAtomic(path, report); err != nil {
		return err
	}
	blocking := 0
	for _, finding := range report.Findings {
		if finding.Blocking {
			blocking++
		}
	}
	_, _ = fmt.Fprintf(stdout, "scan: %s\nfiles: %d  bytes: %d  assets: %d  operations: %d  blocking: %d\n",
		path, len(report.Workspace.Files), report.Workspace.Bytes, len(report.Assets), len(report.Candidates), blocking)
	return nil
}

func runPlan(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("plan", flag.ContinueOnError)
	flags.SetOutput(stderr)
	scanPath := flags.String("scan", "", "scan report path")
	out := flags.String("out", "", "plan path")
	resolutions := resolutionMap{}
	flags.Var(&resolutions, "resolve", "reviewed reference REF_ID=rewrite|historical|external (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *scanPath == "" {
		return fmt.Errorf("plan requires --scan")
	}
	var report model.ScanReport
	if err := state.ReadJSON(*scanPath, &report); err != nil {
		return err
	}
	plan, err := planner.CreateWithResolutions(report, resolutions)
	if err != nil {
		return err
	}
	path := *out
	if path == "" {
		path, err = state.ArtifactPath("plan", plan.ID)
		if err != nil {
			return err
		}
	}
	if err := state.WriteJSONAtomic(path, plan); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "plan: %s\noperations: %d\n", path, len(plan.Operations))
	return nil
}

func runApply(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("apply", flag.ContinueOnError)
	flags.SetOutput(stderr)
	planPath := flags.String("plan", "", "plan path")
	skip := flags.Bool("skip-process-check", false, "allow apply while agent processes are detected")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *planPath == "" {
		return fmt.Errorf("apply requires --plan")
	}
	journalPath, journal, err := transaction.Apply(ctx, *planPath, transaction.ApplyOptions{SkipProcessCheck: *skip})
	if journalPath != "" {
		_, _ = fmt.Fprintf(stdout, "journal: %s\nstate: %s\n", journalPath, journal.State)
	}
	return err
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("verify", flag.ContinueOnError)
	flags.SetOutput(stderr)
	journalPath := flags.String("journal", "", "transaction journal path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *journalPath == "" {
		return fmt.Errorf("verify requires --journal")
	}
	if err := transaction.Verify(ctx, *journalPath); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout, "verification: ok")
	return nil
}

func runUndo(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("undo", flag.ContinueOnError)
	flags.SetOutput(stderr)
	journalPath := flags.String("journal", "", "transaction journal path")
	force := flags.Bool("force", false, "restore even when migrated paths changed")
	skip := flags.Bool("skip-process-check", false, "allow undo while agent processes are detected")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *journalPath == "" {
		return fmt.Errorf("undo requires --journal")
	}
	journal, err := transaction.Undo(ctx, *journalPath, transaction.UndoOptions{Force: *force, SkipProcessCheck: *skip})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "journal: %s\nstate: %s\n", *journalPath, journal.State)
	return nil
}

func runBackup(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	flags.SetOutput(stderr)
	out := flags.String("out", "", "full agent-state bundle path")
	skip := flags.Bool("skip-process-check", false, "allow backup while agent processes are detected")
	var mappings, claudeHomes, codexHomes, kimiHomes stringList
	flags.Var(&mappings, "map", "workspace mapping SOURCE=TARGET (repeatable)")
	flags.Var(&claudeHomes, "claude-home", "override Claude Code home (repeatable)")
	flags.Var(&codexHomes, "codex-home", "override Codex home (repeatable)")
	flags.Var(&kimiHomes, "kimi-home", "override KimiCode home (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return fmt.Errorf("backup requires --out")
	}
	homes, err := configuredHomes(claudeHomes, codexHomes, kimiHomes)
	if err != nil {
		return err
	}
	parsed, err := parseMappings(mappings)
	if err != nil {
		return err
	}
	report, err := bundle.ExportFull(ctx, bundle.FullExportOptions{Output: *out, Agents: homes, Mappings: parsed, SkipProcessCheck: *skip})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "backup: %s\nentries: %d  files: %d  bytes: %d\n", report.Path, report.Entries, report.Files, report.Bytes)
	return nil
}

func runRestore(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.SetOutput(stderr)
	bundlePath := flags.String("bundle", "", "full agent-state bundle path")
	mode := flags.String("mode", string(bundle.ConflictSkip), "conflict mode: skip|keep-local|overwrite")
	skip := flags.Bool("skip-process-check", false, "allow restore while agent processes are detected")
	var mappings, claudeHomes, codexHomes, kimiHomes stringList
	flags.Var(&mappings, "map", "workspace mapping SOURCE=TARGET (repeatable)")
	flags.Var(&claudeHomes, "claude-home", "override Claude Code home (repeatable)")
	flags.Var(&codexHomes, "codex-home", "override Codex home (repeatable)")
	flags.Var(&kimiHomes, "kimi-home", "override KimiCode home (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *bundlePath == "" {
		return fmt.Errorf("restore requires --bundle")
	}
	homes, err := configuredHomes(claudeHomes, codexHomes, kimiHomes)
	if err != nil {
		return err
	}
	parsed, err := parseMappings(mappings)
	if err != nil {
		return err
	}
	report, err := bundle.ImportFull(ctx, bundle.FullImportOptions{Bundle: *bundlePath, Agents: homes, Mappings: parsed, Mode: bundle.ConflictMode(*mode), SkipProcessCheck: *skip})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "restore: %s\nimported: %d  skipped: %d  files: %d\n", report.Transaction, report.Imported, report.Skipped, report.Files)
	return nil
}

func configuredHomes(claudeHomes, codexHomes, kimiHomes stringList) (agents.Options, error) {
	homes, err := agents.DefaultOptions()
	if err != nil {
		return homes, err
	}
	if len(claudeHomes) > 0 {
		homes.ClaudeHomes = claudeHomes
	}
	if len(codexHomes) > 0 {
		homes.CodexHomes = codexHomes
	}
	if len(kimiHomes) > 0 {
		homes.KimiHomes = kimiHomes
	}
	return homes, nil
}

func parseMappings(values stringList) ([]bundle.PathMapping, error) {
	result := make([]bundle.PathMapping, 0, len(values))
	for _, raw := range values {
		source, target, ok := strings.Cut(raw, "=")
		if !ok || strings.TrimSpace(source) == "" || strings.TrimSpace(target) == "" {
			return nil, fmt.Errorf("mapping must be SOURCE=TARGET")
		}
		result = append(result, bundle.PathMapping{Source: strings.TrimSpace(source), Target: strings.TrimSpace(target)})
	}
	return result, nil
}

func printUsage(output io.Writer) {
	_, _ = fmt.Fprintln(output, `awm - migrate a workspace and its agent sessions

Usage:
	awm scan   --source PATH --target PATH [--merge-existing] [--exclude REL ...]
  awm plan   --scan SCAN.json [--resolve REF_ID=rewrite|historical|external ...]
  awm apply  --plan PLAN.json
	awm verify --journal JOURNAL.json
	awm undo   --journal JOURNAL.json
	awm backup --out FULL-BACKUP.zip [--map SOURCE=TARGET ...]
	awm restore --bundle FULL-BACKUP.zip [--map SOURCE=TARGET ...] [--mode skip|keep-local|overwrite]
	awm version`)
}

func Main(args []string) int {
	if err := Run(context.Background(), args, os.Stdout, os.Stderr); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	return 0
}
