package agentscan

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/Q561608501/aw-mover/internal/model"
)

type Result struct {
	Homes      []model.AgentHome
	Assets     []model.Asset
	References []model.Reference
	Findings   []model.Finding
	Candidates []model.Operation
}

func (r *Result) Merge(other Result) {
	r.Homes = append(r.Homes, other.Homes...)
	r.Assets = append(r.Assets, other.Assets...)
	r.References = append(r.References, other.References...)
	r.Findings = append(r.Findings, other.Findings...)
	r.Candidates = append(r.Candidates, other.Candidates...)
}

func StableID(prefix string, values ...string) string {
	hash := sha256.New()
	for _, value := range values {
		_, _ = hash.Write([]byte(value))
		_, _ = hash.Write([]byte{0})
	}
	return strings.TrimSuffix(prefix, "-") + "-" + hex.EncodeToString(hash.Sum(nil))[:12]
}
