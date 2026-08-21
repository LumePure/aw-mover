package operations

type FileDigest struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type WorkspaceCopyParams struct {
	Source        string   `json:"source"`
	Target        string   `json:"target"`
	Excludes      []string `json:"excludes,omitempty"`
	MergeExisting bool     `json:"mergeExisting,omitempty"`
}

type WorkspaceRewriteTextParams struct {
	TargetRoot    string   `json:"targetRoot"`
	RelativePaths []string `json:"relativePaths"`
	OldRoot       string   `json:"oldRoot"`
	NewRoot       string   `json:"newRoot"`
}

type ClaudeSessionParams struct {
	Home             string   `json:"home"`
	SessionID        string   `json:"sessionId"`
	SourceFile       string   `json:"sourceFile"`
	TargetFile       string   `json:"targetFile"`
	SourceSidecar    string   `json:"sourceSidecar,omitempty"`
	TargetSidecar    string   `json:"targetSidecar,omitempty"`
	OldRoot          string   `json:"oldRoot"`
	NewRoot          string   `json:"newRoot"`
	BeforeSHA256     string   `json:"beforeSha256"`
	ExpectedRewrites int      `json:"expectedRewrites"`
	ExcludedRoots    []string `json:"excludedRoots,omitempty"`
}

type ClaudeMemoryParams struct {
	SourceDir string `json:"sourceDir"`
	TargetDir string `json:"targetDir"`
}

type CodexRolloutParams struct {
	Primary          string   `json:"primary"`
	Aliases          []string `json:"aliases"`
	OldRoot          string   `json:"oldRoot"`
	NewRoot          string   `json:"newRoot"`
	BeforeSHA256     string   `json:"beforeSha256"`
	ExpectedRewrites int      `json:"expectedRewrites"`
	ExcludedRoots    []string `json:"excludedRoots,omitempty"`
}

type CodexGlobalStateParams struct {
	Path             string   `json:"path"`
	Aliases          []string `json:"aliases,omitempty"`
	OldRoot          string   `json:"oldRoot"`
	NewRoot          string   `json:"newRoot"`
	BeforeSHA256     string   `json:"beforeSha256"`
	ExpectedRewrites int      `json:"expectedRewrites"`
	ExcludedRoots    []string `json:"excludedRoots,omitempty"`
}

type CodexSQLiteRow struct {
	ID     string `json:"id"`
	OldCWD string `json:"oldCwd"`
	NewCWD string `json:"newCwd"`
}

type CodexSQLiteParams struct {
	Path        string           `json:"path"`
	BeforeFiles []FileDigest     `json:"beforeFiles"`
	Rows        []CodexSQLiteRow `json:"rows"`
}

type KimiSessionParams struct {
	Format           string   `json:"format"`
	Home             string   `json:"home"`
	SessionID        string   `json:"sessionId"`
	OldWorkspaceID   string   `json:"oldWorkspaceId"`
	NewWorkspaceID   string   `json:"newWorkspaceId"`
	SourceDir        string   `json:"sourceDir"`
	TargetDir        string   `json:"targetDir"`
	OldRoot          string   `json:"oldRoot"`
	NewRoot          string   `json:"newRoot"`
	BeforeDigest     string   `json:"beforeDigest"`
	ExpectedRewrites int      `json:"expectedRewrites,omitempty"`
	ExcludedRoots    []string `json:"excludedRoots,omitempty"`
}

type KimiIndexRecord struct {
	SessionID  string `json:"sessionId"`
	SessionDir string `json:"sessionDir"`
	WorkDir    string `json:"workDir"`
}

type KimiWorkspaceMapping struct {
	OldRoot         string   `json:"oldRoot"`
	NewRoot         string   `json:"newRoot"`
	OldWorkspaceIDs []string `json:"oldWorkspaceIds"`
	NewWorkspaceID  string   `json:"newWorkspaceId"`
}

type KimiRegistryParams struct {
	Format               string                 `json:"format"`
	Home                 string                 `json:"home"`
	RegistryPath         string                 `json:"registryPath"`
	IndexPath            string                 `json:"indexPath,omitempty"`
	BeforeRegistrySHA256 string                 `json:"beforeRegistrySha256"`
	BeforeIndexSHA256    string                 `json:"beforeIndexSha256,omitempty"`
	Mappings             []KimiWorkspaceMapping `json:"mappings"`
	IndexRecords         []KimiIndexRecord      `json:"indexRecords,omitempty"`
	ExcludedRoots        []string               `json:"excludedRoots,omitempty"`
}
