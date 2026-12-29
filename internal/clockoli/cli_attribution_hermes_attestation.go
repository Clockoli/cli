package clockoli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/Clockoli/cli/pkg/ai"
)

// This opt-in attestation is for a private, independently reviewed local replay
// input only. A file hash and integer IDs bind it to the exact curated SQLite
// source; they do not prove that the original messages came from a human.
func loadCuratedHermesUsers(path, source string) (map[int64]bool, string, error) {
	manifest, err := os.ReadFile(path)
	if err != nil || len(manifest) > 65536 {
		return nil, "", errors.New("invalid curated Hermes attestation")
	}
	var v struct {
		SourceSHA256 string  `json:"source_sha256"`
		MessageIDs   []int64 `json:"message_ids"`
	}
	d := json.NewDecoder(bytes.NewReader(manifest))
	d.DisallowUnknownFields()
	if d.Decode(&v) != nil || d.Decode(new(any)) != io.EOF || len(v.MessageIDs) == 0 || len(v.MessageIDs) > 8192 || len(v.SourceSHA256) != 64 {
		return nil, "", errors.New("invalid curated Hermes attestation")
	}
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 {
		return nil, "", errors.New("invalid curated Hermes source")
	}
	if err := ai.CheckHermesSourceSealed(source); err != nil {
		return nil, "", err
	}
	content, err := os.ReadFile(source)
	hashSource := sha256.Sum256(content)
	if err != nil || hex.EncodeToString(hashSource[:]) != v.SourceSHA256 {
		return nil, "", errors.New("curated Hermes source changed")
	}
	if err := ai.CheckHermesSourceSealed(source); err != nil {
		return nil, "", err
	}
	allowed := make(map[int64]bool, len(v.MessageIDs))
	for _, id := range v.MessageIDs {
		if id <= 0 || allowed[id] {
			return nil, "", errors.New("invalid curated Hermes message ID")
		}
		allowed[id] = true
	}
	hash := sha256.Sum256(manifest)
	return allowed, hex.EncodeToString(hash[:]), nil
}
