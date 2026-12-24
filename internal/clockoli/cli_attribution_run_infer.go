package clockoli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

// runAttributionValidatedBatch consumes an exact reviewed wire, private v2
// consent, or a caller-supplied synthetic test response. The Codex path delegates to the
// existing durable incomplete marker and validated-results cache. No retry is
// attempted after an uncertain invocation.
func runAttributionValidatedBatch(c attributionRunFlags, port, fingerprint string, cases []attributionprovider.BatchCase) (portBatchRecord, int, error) {
	if c.provider == "test" {
		info, err := os.Lstat(c.testResponse)
		if err != nil || !info.Mode().IsRegular() || privatefs.Perm(c.testResponse, info)&0077 != 0 {
			return portBatchRecord{}, 0, errors.New("test response must be an owner-only regular file")
		}
		raw, err := os.ReadFile(c.testResponse)
		if err != nil {
			return portBatchRecord{}, 0, errors.New("test response unavailable")
		}
		decisions, err := attributionprovider.DecodeBatchResponse(raw, cases)
		if err != nil {
			return portBatchRecord{}, 0, errors.New("test response invalid for exact offers")
		}
		return portBatchRecord{WireSHA256: fingerprint, Model: "synthetic-test", Results: decisions}, 0, nil
	}
	// Recheck immediately before the durable invocation. Preparation may have
	// outlived a revoked consent. Reviewed diagnostics require their exact hash.
	if c.provider != "codex" || (c.acknowledge && c.reviewedSHA != fingerprint) || (!c.acknowledge && (c.reviewedSHA != "" || !attributionRunHasConsent())) {
		return portBatchRecord{}, 0, errors.New("Codex inference is not authorized")
	}
	if operation != nil {
		operation.Eligible = time.Now().UnixMilli()
	}
	var summary, inferDiagnostic bytes.Buffer
	if runAttributionPortInferScoped([]string{"--prepared", port, "--codex-executable", c.codexExecutable, "--codex-model", c.codexModel, "--reviewed-sha256", fingerprint, "--ack-codex-read-only-risk"}, &summary, &inferDiagnostic, true) != 0 {
		// Only classify known constant diagnostics. Never forward provider output,
		// paths, or an unforeseen error from the lower-level CLI.
		switch strings.TrimSpace(inferDiagnostic.String()) {
		case "Offline batch wire failed provider validation":
			return portBatchRecord{}, 0, errors.New("prepared batch wire invalid")
		case "A provider invocation is already pending or incomplete":
			return portBatchRecord{}, 0, errors.New("prior provider invocation incomplete")
		case "Existing provider result is invalid or belongs to a different batch", "Existing provider result failed option validation":
			return portBatchRecord{}, 0, errors.New("cached provider result invalid")
		default:
			return portBatchRecord{}, 0, errors.New("inference incomplete; private marker or validated result retained")
		}
	}
	var outcome struct {
		ProviderCalls int `json:"provider_calls"`
	}
	if json.Unmarshal(summary.Bytes(), &outcome) != nil || outcome.ProviderCalls < 0 || outcome.ProviderCalls > 1 {
		return portBatchRecord{}, 0, errors.New("invalid inference summary")
	}
	info, err := os.Lstat(filepath.Join(port, "batch", "validated-results.json"))
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(filepath.Join(port, "batch", "validated-results.json"), info)&0077 != 0 {
		return portBatchRecord{}, 0, errors.New("validated inference result unavailable")
	}
	raw, err := os.ReadFile(filepath.Join(port, "batch", "validated-results.json"))
	if err != nil {
		return portBatchRecord{}, 0, errors.New("validated inference result unavailable")
	}
	var record portBatchRecord
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&record) != nil || d.Decode(new(any)) != io.EOF || record.WireSHA256 != fingerprint || record.Model != c.codexModel || record.Invocations != 1 || record.InputTokens < 0 || record.OutputTokens < 0 {
		return portBatchRecord{}, 0, errors.New("validated result does not belong to the prepared batch")
	}
	response, err := json.Marshal(struct {
		Results []attributionprovider.BatchDecision `json:"results"`
	}{record.Results})
	if err != nil {
		return portBatchRecord{}, 0, err
	}
	if _, err := attributionprovider.DecodeBatchResponse(response, cases); err != nil {
		return portBatchRecord{}, 0, errors.New("validated result does not match exact offers")
	}
	return record, outcome.ProviderCalls, nil
}

func attributionRunHasConsent() bool {
	path, err := attributionConsentPath()
	if err != nil {
		return false
	}
	allowed, err := attributionHistoryConsent(path, false)
	return err == nil && allowed
}

func attributionBatchFailure(err error) string {
	// Only these locally produced errors may reach CLI diagnostics. Unknown
	// errors must not disclose a filesystem path or provider response.
	switch err.Error() {
	case "prepared batch wire invalid":
		return "Prepared batch wire invalid; no provider invocation"
	case "prior provider invocation incomplete":
		return "Prior provider invocation incomplete; inspect private marker before retry"
	case "cached provider result invalid":
		return "Cached provider result invalid; no reinference"
	case "Codex inference is not authorized":
		return "Codex inference authorization revoked; no provider invocation"
	default:
		return "Validated batch unavailable; no publication attempted"
	}
}

func runAttributionTestResponseDigest(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(path, info)&0077 != 0 {
		return "", errors.New("private test response unavailable")
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) > 8<<20 {
		return "", errors.New("private test response unavailable")
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
