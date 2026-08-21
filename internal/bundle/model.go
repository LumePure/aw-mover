package bundle

import (
	"encoding/json"
	"time"

	"github.com/LumePure/aw-mover/internal/agents"
	"github.com/LumePure/aw-mover/internal/model"
)

const (
	Format              = "aw-mover-session-bundle"
	Version             = 1
	ScopeFullAgentState = "full-agent-state"
)

type ConflictMode string

const (
	ConflictSkip      ConflictMode = "skip"
	ConflictKeepLocal ConflictMode = "keep-local"
	ConflictOverwrite ConflictMode = "overwrite"
)

type Home struct {
	ID         string `json:"id"`
	Agent      string `json:"agent"`
	Kind       string `json:"kind,omitempty"`
	Flavor     string `json:"flavor,omitempty"`
	SourcePath string `json:"sourcePath"`
}

type Location struct {
	HomeID       string `json:"homeId"`
	RelativePath string `json:"relativePath"`
}

type PathMapping struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type Artifact struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Mode   uint32 `json:"mode"`
	SHA256 string `json:"sha256"`
}

type Entry struct {
	ID                string          `json:"id"`
	Agent             string          `json:"agent"`
	Kind              string          `json:"kind"`
	Format            string          `json:"format,omitempty"`
	SessionID         string          `json:"sessionId,omitempty"`
	SourceWorkspaceID string          `json:"sourceWorkspaceId,omitempty"`
	WorkspaceRoot     string          `json:"workspaceRoot,omitempty"`
	Locations         []Location      `json:"locations"`
	PayloadRoot       string          `json:"payloadRoot"`
	Type              string          `json:"type"`
	Mode              uint32          `json:"mode"`
	SHA256            string          `json:"sha256"`
	UpdatedAt         time.Time       `json:"updatedAt"`
	Directories       []string        `json:"directories,omitempty"`
	Artifacts         []Artifact      `json:"artifacts"`
	Metadata          json.RawMessage `json:"metadata,omitempty"`
	PathMappingSafe   bool            `json:"pathMappingSafe"`
}

type Manifest struct {
	Format          string          `json:"format"`
	Version         int             `json:"version"`
	Scope           string          `json:"scope,omitempty"`
	CreatedAt       time.Time       `json:"createdAt"`
	SourceWorkspace string          `json:"sourceWorkspace,omitempty"`
	Mappings        []PathMapping   `json:"mappings,omitempty"`
	Homes           []Home          `json:"homes"`
	Entries         []Entry         `json:"entries"`
	Findings        []model.Finding `json:"findings,omitempty"`
	FileCount       int             `json:"fileCount"`
	TotalBytes      int64           `json:"totalBytes"`
}

type ExportOptions struct {
	Source string
	Output string
	Agents agents.Options
}

type ExportReport struct {
	Path     string
	Entries  int
	Sessions int
	Files    int
	Bytes    int64
	Findings int
	Manifest Manifest
}

type ImportOptions struct {
	Bundle           string
	Target           string
	Agents           agents.Options
	Mode             ConflictMode
	SkipProcessCheck bool
}

type FullExportOptions struct {
	Output           string
	Agents           agents.Options
	Mappings         []PathMapping
	SkipProcessCheck bool
}

type FullImportOptions struct {
	Bundle           string
	Agents           agents.Options
	Mappings         []PathMapping
	Mode             ConflictMode
	SkipProcessCheck bool
}

type FullExportReport struct {
	Path     string
	Entries  int
	Files    int
	Bytes    int64
	Manifest Manifest
}

type FullImportReport struct {
	Bundle      string       `json:"bundle"`
	Transaction string       `json:"transaction"`
	Imported    int          `json:"imported"`
	Skipped     int          `json:"skipped"`
	Files       int          `json:"files"`
	Warnings    []string     `json:"warnings,omitempty"`
	Verified    bool         `json:"verified"`
	RolledBack  bool         `json:"rolledBack,omitempty"`
	Items       []ImportItem `json:"items"`
}

type ImportItem struct {
	EntryID     string `json:"entryId"`
	Agent       string `json:"agent"`
	SessionID   string `json:"sessionId,omitempty"`
	Destination string `json:"destination,omitempty"`
	Action      string `json:"action"`
	Reason      string `json:"reason,omitempty"`
}

type ImportReport struct {
	Bundle      string       `json:"bundle"`
	Target      string       `json:"target"`
	Mode        ConflictMode `json:"mode"`
	Transaction string       `json:"transaction"`
	Imported    int          `json:"imported"`
	Skipped     int          `json:"skipped"`
	Indexes     int          `json:"indexes"`
	Items       []ImportItem `json:"items"`
	Warnings    []string     `json:"warnings,omitempty"`
	Verified    bool         `json:"verified"`
	RolledBack  bool         `json:"rolledBack,omitempty"`
}

type VerifyReport struct {
	Path     string
	Entries  int
	Sessions int
	Files    int
	Bytes    int64
	Manifest Manifest
}
