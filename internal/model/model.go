package model

import (
	"encoding/json"
	"time"
)

const SchemaVersion = 1

type Relation string

const (
	RelationSource     Relation = "source"
	RelationDescendant Relation = "descendant"
	RelationTarget     Relation = "target"
	RelationExternal   Relation = "external"
)

type Classification string

const (
	ClassRewrite    Classification = "rewrite"
	ClassConflict   Classification = "conflict"
	ClassExternal   Classification = "external"
	ClassGenerated  Classification = "generated"
	ClassHistorical Classification = "historical"
	ClassUnknown    Classification = "unknown"
)

type Severity string

const (
	SeverityInfo    Severity = "info"
	SeverityWarning Severity = "warning"
	SeverityError   Severity = "error"
)

type FileEntry struct {
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	Mode         uint32 `json:"mode"`
	SHA256       string `json:"sha256"`
	FileID       string `json:"fileId,omitempty"`
	LinkCount    uint64 `json:"linkCount,omitempty"`
	InternalRefs int    `json:"internalRefs,omitempty"`
}

type SymlinkEntry struct {
	Path       string `json:"path"`
	Target     string `json:"target"`
	Relation   string `json:"relation"`
	Absolute   bool   `json:"absolute"`
	TargetPath string `json:"targetPath,omitempty"`
}

type WorkspaceManifest struct {
	Files             []FileEntry    `json:"files"`
	Symlinks          []SymlinkEntry `json:"symlinks,omitempty"`
	DirectoryPaths    []string       `json:"directoryPaths,omitempty"`
	Directories       int            `json:"directories"`
	Bytes             int64          `json:"bytes"`
	HardlinkPaths     int            `json:"hardlinkPaths"`
	HardlinkGroups    int            `json:"hardlinkGroups"`
	ExternalHardlinks int            `json:"externalHardlinks"`
	TreeDigest        string         `json:"treeDigest"`
}

type AgentHome struct {
	Agent string `json:"agent"`
	Path  string `json:"path"`
	Kind  string `json:"kind,omitempty"`
}

type Asset struct {
	ID       string          `json:"id"`
	Agent    string          `json:"agent,omitempty"`
	Kind     string          `json:"kind"`
	Path     string          `json:"path"`
	Aliases  []string        `json:"aliases,omitempty"`
	SHA256   string          `json:"sha256,omitempty"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

type Locator struct {
	Line        int    `json:"line,omitempty"`
	JSONPointer string `json:"jsonPointer,omitempty"`
	Table       string `json:"table,omitempty"`
	Row         string `json:"row,omitempty"`
	Column      string `json:"column,omitempty"`
}

type Reference struct {
	ID             string         `json:"id"`
	AssetID        string         `json:"assetId,omitempty"`
	Agent          string         `json:"agent,omitempty"`
	Path           string         `json:"path"`
	Locator        Locator        `json:"locator,omitempty"`
	Value          string         `json:"value"`
	Proposed       string         `json:"proposed,omitempty"`
	Relation       Relation       `json:"relation"`
	Classification Classification `json:"classification"`
	Occurrences    int            `json:"occurrences,omitempty"`
	Blocking       bool           `json:"blocking,omitempty"`
}

type Finding struct {
	Code       string   `json:"code"`
	Severity   Severity `json:"severity"`
	Message    string   `json:"message"`
	Paths      []string `json:"paths,omitempty"`
	AssetIDs   []string `json:"assetIds,omitempty"`
	Blocking   bool     `json:"blocking,omitempty"`
	Resolution string   `json:"resolution,omitempty"`
}

type Operation struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Agent     string          `json:"agent,omitempty"`
	Phase     int             `json:"phase"`
	DependsOn []string        `json:"dependsOn,omitempty"`
	Params    json.RawMessage `json:"params"`
}

// ReviewedReference records a blocking workspace reference that was explicitly
// classified while creating the plan. Apply uses it to validate the same
// source state without asking the reviewer to repeat the decision.
type ReviewedReference struct {
	ID             string         `json:"id"`
	Path           string         `json:"path"`
	Classification Classification `json:"classification"`
}

type ScanReport struct {
	SchemaVersion int               `json:"schemaVersion"`
	ID            string            `json:"id"`
	CreatedAt     time.Time         `json:"createdAt"`
	Source        string            `json:"source"`
	Target        string            `json:"target"`
	Excludes      []string          `json:"excludes,omitempty"`
	MergeExisting bool              `json:"mergeExisting,omitempty"`
	Workspace     WorkspaceManifest `json:"workspace"`
	AgentHomes    []AgentHome       `json:"agentHomes,omitempty"`
	Assets        []Asset           `json:"assets,omitempty"`
	References    []Reference       `json:"references,omitempty"`
	Findings      []Finding         `json:"findings,omitempty"`
	Candidates    []Operation       `json:"candidates,omitempty"`
}

func (r ScanReport) HasBlockingFindings() bool {
	for _, finding := range r.Findings {
		if finding.Blocking {
			return true
		}
	}
	return false
}

type Plan struct {
	SchemaVersion      int                 `json:"schemaVersion"`
	ID                 string              `json:"id"`
	ScanID             string              `json:"scanId"`
	CreatedAt          time.Time           `json:"createdAt"`
	Source             string              `json:"source"`
	Target             string              `json:"target"`
	Excludes           []string            `json:"excludes,omitempty"`
	MergeExisting      bool                `json:"mergeExisting,omitempty"`
	Workspace          WorkspaceManifest   `json:"workspace"`
	AgentHomes         []AgentHome         `json:"agentHomes,omitempty"`
	ReviewedReferences []ReviewedReference `json:"reviewedReferences,omitempty"`
	Findings           []Finding           `json:"findings,omitempty"`
	Operations         []Operation         `json:"operations"`
}

func (p Plan) HasBlockingFindings() bool {
	for _, finding := range p.Findings {
		if finding.Blocking {
			return true
		}
	}
	return false
}

type BackupEntry struct {
	Path         string   `json:"path"`
	BackupPath   string   `json:"backupPath,omitempty"`
	Kind         string   `json:"kind"`
	Existed      bool     `json:"existed"`
	BeforeDigest string   `json:"beforeDigest,omitempty"`
	AfterDigest  string   `json:"afterDigest,omitempty"`
	Aliases      []string `json:"aliases,omitempty"`
}

type StepRecord struct {
	OperationID string        `json:"operationId"`
	Status      string        `json:"status"`
	StartedAt   time.Time     `json:"startedAt,omitempty"`
	FinishedAt  time.Time     `json:"finishedAt,omitempty"`
	Backups     []BackupEntry `json:"backups,omitempty"`
	Error       string        `json:"error,omitempty"`
}

type Journal struct {
	SchemaVersion int          `json:"schemaVersion"`
	ID            string       `json:"id"`
	PlanID        string       `json:"planId"`
	PlanPath      string       `json:"planPath"`
	PlanSHA256    string       `json:"planSha256"`
	CreatedAt     time.Time    `json:"createdAt"`
	UpdatedAt     time.Time    `json:"updatedAt"`
	State         string       `json:"state"`
	Source        string       `json:"source"`
	Target        string       `json:"target"`
	Steps         []StepRecord `json:"steps"`
	Error         string       `json:"error,omitempty"`
}

const (
	OperationWorkspaceCopy            = "workspace-copy"
	OperationWorkspaceRewriteText     = "workspace-rewrite-text"
	OperationWorkspaceRewriteReviewed = "workspace-rewrite-reviewed-paths"
	OperationClaudeSession            = "claude-session-relocate"
	OperationClaudeMemory             = "claude-memory-relocate"
	OperationCodexRollout             = "codex-rollout-rewrite"
	OperationCodexGlobalState         = "codex-global-state-rewrite"
	OperationCodexSQLite              = "codex-sqlite-update"
	OperationKimiSession              = "kimi-session-relocate"
	OperationKimiRegistry             = "kimi-registry-update"
)
