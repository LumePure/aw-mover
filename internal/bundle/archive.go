package bundle

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/LumePure/aw-mover/internal/digest"
)

const maxManifestBytes = 16 << 20

func Verify(bundlePath string) (VerifyReport, error) {
	var report VerifyReport
	abs, err := filepath.Abs(bundlePath)
	if err != nil {
		return report, err
	}
	manifest, err := verifyAndExtract(abs, "")
	if err != nil {
		return report, err
	}
	report = VerifyReport{
		Path: abs, Entries: len(manifest.Entries), Sessions: sessionCount(manifest.Entries),
		Files: manifest.FileCount, Bytes: manifest.TotalBytes, Manifest: manifest,
	}
	return report, nil
}

func verifyAndExtract(bundlePath, destination string) (Manifest, error) {
	var manifest Manifest
	reader, err := zip.OpenReader(bundlePath)
	if err != nil {
		return manifest, err
	}
	defer reader.Close()

	var manifestFile *zip.File
	seenZip := map[string]struct{}{}
	for _, file := range reader.File {
		name, err := cleanArchiveName(file.Name)
		if err != nil {
			return manifest, err
		}
		if _, exists := seenZip[name]; exists {
			return manifest, fmt.Errorf("bundle contains duplicate archive path: %s", name)
		}
		seenZip[name] = struct{}{}
		if name == "manifest.json" {
			if file.UncompressedSize64 > maxManifestBytes {
				return manifest, fmt.Errorf("bundle manifest exceeds %d bytes", maxManifestBytes)
			}
			manifestFile = file
		}
	}
	if manifestFile == nil {
		return manifest, fmt.Errorf("bundle is missing manifest.json")
	}
	manifestData, err := readZipFile(manifestFile, maxManifestBytes)
	if err != nil {
		return manifest, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(manifestData)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return manifest, fmt.Errorf("decode bundle manifest: %w", err)
	}
	expected, err := validateManifest(manifest)
	if err != nil {
		return manifest, err
	}
	if len(seenZip) != len(expected)+1 {
		return manifest, fmt.Errorf("bundle archive file count does not match manifest: got %d, want %d", len(seenZip)-1, len(expected))
	}

	if destination != "" {
		if err := os.MkdirAll(destination, 0o700); err != nil {
			return manifest, err
		}
		for _, entry := range manifest.Entries {
			root := filepath.Join(destination, filepath.FromSlash(entry.PayloadRoot))
			if err := os.MkdirAll(root, os.FileMode(entry.Mode).Perm()); err != nil {
				return manifest, err
			}
			for _, relative := range entry.Directories {
				if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(relative)), 0o700); err != nil {
					return manifest, err
				}
			}
		}
	}

	for _, file := range reader.File {
		name, _ := cleanArchiveName(file.Name)
		if name == "manifest.json" {
			continue
		}
		artifact, ok := expected[name]
		if !ok {
			return manifest, fmt.Errorf("bundle contains unlisted archive path: %s", name)
		}
		if file.FileInfo().Mode()&os.ModeSymlink != 0 || file.FileInfo().IsDir() {
			return manifest, fmt.Errorf("bundle artifact is not a regular file: %s", name)
		}
		if file.UncompressedSize64 != uint64(artifact.Bytes) {
			return manifest, fmt.Errorf("bundle artifact size mismatch for %s", name)
		}
		if err := verifyZipArtifact(file, artifact, destination); err != nil {
			return manifest, err
		}
	}

	if destination != "" {
		for _, entry := range manifest.Entries {
			root := filepath.Join(destination, filepath.FromSlash(entry.PayloadRoot))
			value := root
			if entry.Type == "file" {
				value = filepath.Join(root, "content")
			}
			actual, err := digest.Path(value)
			if err != nil {
				return manifest, err
			}
			if actual != entry.SHA256 {
				return manifest, fmt.Errorf("bundle entry digest mismatch for %s", entry.ID)
			}
		}
	}
	return manifest, nil
}

func validateManifest(manifest Manifest) (map[string]Artifact, error) {
	if manifest.Format != Format {
		return nil, fmt.Errorf("unsupported bundle format %q", manifest.Format)
	}
	if manifest.Version != Version {
		return nil, fmt.Errorf("unsupported bundle version %d", manifest.Version)
	}
	if manifest.Scope != "" && manifest.Scope != ScopeFullAgentState {
		return nil, fmt.Errorf("unsupported bundle scope %q", manifest.Scope)
	}
	if manifest.Scope != ScopeFullAgentState && strings.TrimSpace(manifest.SourceWorkspace) == "" {
		return nil, fmt.Errorf("bundle source workspace is empty")
	}
	for _, mapping := range manifest.Mappings {
		if strings.TrimSpace(mapping.Source) == "" || strings.TrimSpace(mapping.Target) == "" {
			return nil, fmt.Errorf("bundle contains incomplete path mapping")
		}
	}
	homes := map[string]struct{}{}
	for _, home := range manifest.Homes {
		if home.ID == "" || home.Agent == "" || home.SourcePath == "" {
			return nil, fmt.Errorf("bundle contains incomplete home record")
		}
		if _, exists := homes[home.ID]; exists {
			return nil, fmt.Errorf("bundle contains duplicate home id %s", home.ID)
		}
		homes[home.ID] = struct{}{}
	}
	entries := map[string]struct{}{}
	expected := map[string]Artifact{}
	var total int64
	for _, entry := range manifest.Entries {
		if entry.ID == "" || entry.Agent == "" || (entry.Type != "file" && entry.Type != "directory") {
			return nil, fmt.Errorf("bundle contains incomplete entry")
		}
		if _, exists := entries[entry.ID]; exists {
			return nil, fmt.Errorf("bundle contains duplicate entry id %s", entry.ID)
		}
		entries[entry.ID] = struct{}{}
		wantRoot := "payload/" + entry.ID
		root, err := cleanArchiveName(entry.PayloadRoot)
		if err != nil || root != wantRoot {
			return nil, fmt.Errorf("bundle entry %s has invalid payload root", entry.ID)
		}
		if len(entry.Locations) == 0 {
			return nil, fmt.Errorf("bundle entry %s has no locations", entry.ID)
		}
		for _, location := range entry.Locations {
			if _, exists := homes[location.HomeID]; !exists || !safeRelative(location.RelativePath) {
				return nil, fmt.Errorf("bundle entry %s has invalid location", entry.ID)
			}
		}
		for _, directory := range entry.Directories {
			if !safeRelative(directory) {
				return nil, fmt.Errorf("bundle entry %s has unsafe directory %q", entry.ID, directory)
			}
		}
		for _, artifact := range entry.Artifacts {
			name, err := cleanArchiveName(artifact.Path)
			if err != nil || !strings.HasPrefix(name, root+"/") || artifact.Bytes < 0 || len(artifact.SHA256) != 64 {
				return nil, fmt.Errorf("bundle entry %s has invalid artifact %q", entry.ID, artifact.Path)
			}
			if _, exists := expected[name]; exists {
				return nil, fmt.Errorf("bundle manifest contains duplicate artifact %s", name)
			}
			expected[name] = artifact
			total += artifact.Bytes
		}
		if entry.Type == "file" && len(entry.Artifacts) != 1 {
			return nil, fmt.Errorf("file entry %s must contain exactly one artifact", entry.ID)
		}
	}
	if len(expected) != manifest.FileCount || total != manifest.TotalBytes {
		return nil, fmt.Errorf("bundle manifest totals do not match artifacts")
	}
	return expected, nil
}

func verifyZipArtifact(file *zip.File, artifact Artifact, destination string) error {
	reader, err := file.Open()
	if err != nil {
		return err
	}
	defer reader.Close()
	hash := sha256.New()
	var writer io.Writer = hash
	var output *os.File
	if destination != "" {
		path := filepath.Join(destination, filepath.FromSlash(artifact.Path))
		if err := ensureDescendant(destination, path); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		output, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, os.FileMode(artifact.Mode).Perm())
		if err != nil {
			return err
		}
		defer output.Close()
		writer = io.MultiWriter(hash, output)
	}
	written, err := io.Copy(writer, io.LimitReader(reader, artifact.Bytes+1))
	if err != nil {
		return err
	}
	if written != artifact.Bytes {
		return fmt.Errorf("bundle artifact byte count mismatch for %s", artifact.Path)
	}
	if output != nil {
		if err := output.Sync(); err != nil {
			return err
		}
		if err := output.Close(); err != nil {
			return err
		}
		output = nil
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != artifact.SHA256 {
		return fmt.Errorf("bundle artifact sha256 mismatch for %s", artifact.Path)
	}
	return nil
}

func readZipFile(file *zip.File, limit int64) ([]byte, error) {
	reader, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("zip file %s exceeds size limit", file.Name)
	}
	return data, nil
}

func cleanArchiveName(raw string) (string, error) {
	if raw == "" || strings.Contains(raw, "\\") || strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("unsafe bundle archive path %q", raw)
	}
	clean := path.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || clean != raw {
		return "", fmt.Errorf("unsafe bundle archive path %q", raw)
	}
	return clean, nil
}

func ensureDescendant(root, value string) error {
	relative, err := filepath.Rel(root, value)
	if err != nil || !safeRelative(relative) {
		return fmt.Errorf("bundle extraction path escapes staging root: %s", value)
	}
	return nil
}
