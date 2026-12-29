package clockoli

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/privatefs"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type strategyAttemptCase struct {
	Evidence, Context string
	CaseContext       string `json:",omitempty"`
}
type strategyAttemptMarker struct {
	RequestSHA string `json:"request_sha256"`
	StartedMS  int64  `json:"started_ms"`
	Directory  string `json:"directory,omitempty"`
}

func strategyAttemptDirectoryKey(model, requestSHA string) string {
	return sumD([]byte("strategy-d-attempt-v2\x00" + model + "\x00" + requestSHA))
}

func strategyInvocationID(model, requestSHA, eventsSHA string) string {
	return sumD([]byte("strategy-d-invocation-v2\x00" + model + "\x00" + requestSHA + "\x00" + eventsSHA))
}

func strategyAttemptRoot(root string) (string, error) {
	path := filepath.Join(root, "strategy-d-attempts")
	if err := privatefs.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if !privateDirectory(path) {
		return "", errors.New("unsafe semantic attempt directory")
	}
	return path, nil
}

func strategyWriteOnce(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	parent, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	err = privatefs.SyncDirectory(parent)
	if closeErr := parent.Close(); err == nil {
		err = closeErr
	}
	return err
}

type strategyRecoveredPacket struct {
	results map[string]strategyIncrementalResult
	err     error
}

// strategyRecoverCase validates the original packet and usage receipt before
// returning a per-instruction result. Submitted attempts without a verified
// receipt stay blocked. The pass shares a cache across cases in the same packet.
func strategyRecoverCase(root, evidence, attemptID, model string, cache map[string]strategyRecoveredPacket) (strategyIncrementalResult, bool, error) {
	var out strategyIncrementalResult
	base, err := strategyAttemptRoot(root)
	if err != nil {
		return out, false, err
	}
	markerRaw, err := readStrategyAttemptFile(filepath.Join(base, attemptID+".json"), 512)
	if errors.Is(err, os.ErrNotExist) {
		return out, false, nil
	}
	var marker strategyAttemptMarker
	if err != nil || !ap.UniqueJSON(markerRaw) || json.Unmarshal(markerRaw, &marker) != nil ||
		!strategyAttemptDigest(marker.RequestSHA) || marker.StartedMS <= 0 ||
		marker.Directory != "" && !strategyAttemptDigest(marker.Directory) {
		return out, true, errors.New("invalid semantic attempt marker")
	}
	key := marker.Directory
	if key == "" {
		key = strategyAttemptDirectoryKey(model, marker.RequestSHA)
	}
	cacheKey := key + ":" + marker.RequestSHA
	cached, ok := cache[cacheKey]
	if !ok {
		cached.results, cached.err = readStrategyPacket(filepath.Join(base, key), model, marker.RequestSHA)
		if cache != nil {
			cache[cacheKey] = cached
		}
	}
	if cached.err != nil {
		return out, true, cached.err
	}
	out, ok = cached.results[evidence]
	if !ok || (attemptID != out.AttemptID && attemptID != out.CaseContext) {
		return strategyIncrementalResult{}, true, errors.New("native case absent from semantic attempt")
	}
	out.StartedMS = marker.StartedMS
	return out, true, nil
}

func strategyAttemptDigest(value string) bool {
	_, err := hex.DecodeString(value)
	return len(value) == 64 && err == nil && strings.ToLower(value) == value
}

func readStrategyAttemptFile(path string, limit int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || privatefs.Perm(path, info) != 0600 || info.Size() > limit {
		return nil, errors.New("unsafe semantic attempt file")
	}
	return os.ReadFile(path)
}

func readStrategyPacket(dir, model, sha string) (map[string]strategyIncrementalResult, error) {
	if !privateDirectory(dir) {
		return nil, badReceipt
	}
	request, err := readStrategyAttemptFile(filepath.Join(dir, "request"), 8<<20)
	if err != nil || sumD(request) != sha {
		return nil, badReceipt
	}
	data, structured := bytes.CutPrefix(request, []byte(d.IncrementalPrefix()))
	schema := d.IncrementalResponseSchema
	if !structured {
		var legacy bool
		data, legacy = bytes.CutPrefix(request, []byte(d.Prefix()))
		if !legacy {
			return nil, badReceipt
		}
		schema = d.Schema
	}
	var packet d.Packet
	if !ap.UniqueJSON(data) || json.Unmarshal(data, &packet) != nil {
		return nil, badReceipt
	}
	rc, response, _, err := readSemanticReceipt(dir, schema, func(raw []byte) bool { return bytes.Equal(raw, request) })
	if err != nil || rc.Model != model {
		return nil, badReceipt
	}
	owners, err := packet.ValidateIncremental(response, structured)
	if err != nil {
		return nil, err
	}
	caseRaw, err := readStrategyAttemptFile(filepath.Join(dir, "cases.json"), 8<<20)
	var cases map[string]strategyAttemptCase
	if err != nil || rc.Checksums["cases.json"] != sumD(caseRaw) || !ap.UniqueJSON(caseRaw) || json.Unmarshal(caseRaw, &cases) != nil {
		return nil, badReceipt
	}
	return strategyPacketResults(rc, owners, cases, filepath.Base(dir))
}

func strategyPacketResults(rc semanticReceipt, owners map[string]string, cases map[string]strategyAttemptCase, directory string) (map[string]strategyIncrementalResult, error) {
	if len(cases) != len(owners) {
		return nil, badReceipt
	}
	results := make(map[string]strategyIncrementalResult, len(cases))
	invocation := activitystore.AttributionInvocation{ID: strategyInvocationID(rc.Model, rc.Checksums["request"], rc.Checksums["events.jsonl"]), ContextID: rc.Checksums["request"], ModelID: rc.Model, PromptVersion: "session-d", InputTokens: rc.Usage.Input, OutputTokens: rc.Usage.Output}
	if directory != strategyAttemptDirectoryKey(rc.Model, rc.Checksums["request"]) {
		invocation.ContextID = sumD([]byte(invocation.ContextID + "\x00" + directory))
		invocation.ID = strategyInvocationID(rc.Model, invocation.ContextID, rc.Checksums["events.jsonl"])
	}
	for q, c := range cases {
		if owners[q] == "" || !strategyAttemptDigest(c.Evidence) || !strategyAttemptDigest(c.Context) || results[c.Evidence].Owner != "" {
			return nil, badReceipt
		}
		caseContext := c.CaseContext
		if caseContext == "" {
			caseContext = c.Context
		} else if !strategyAttemptDigest(caseContext) {
			return nil, badReceipt
		}
		results[c.Evidence] = strategyIncrementalResult{Owner: owners[q], Invocation: invocation, AttemptID: c.Context, CaseContext: caseContext}
	}
	return results, nil
}

func strategySealPacketResponse(dir string, rc semanticReceipt, files map[string][]byte, caseRaw []byte) error {
	rc.Checksums["cases.json"] = sumD(caseRaw)
	receipt, err := json.Marshal(rc)
	if err != nil {
		return err
	}
	for _, name := range []string{"response", "events.jsonl"} {
		if err := strategyWriteOnce(filepath.Join(dir, name), files[name]); err != nil {
			return err
		}
	}
	// Commit the receipt only after the unmodified response and stream.
	return strategyWriteOnce(filepath.Join(dir, "receipt.json"), receipt)
}

// strategyRunPacket reserves every case before handing bytes to the provider.
// The caller holds the ordinary sync lock. No automatic retry follows an
// uncertain invocation, including a process crash after submission.
func strategyRunPacket(ctx context.Context, runner ap.StructuredRunner, model, root string, packet d.Packet, events map[string]d.Event, selection strategyCaseSelection) (map[string]strategyIncrementalResult, error) {
	if !packet.SafeForTransmission() {
		return nil, ap.ErrConsentRequired
	}
	base, err := strategyAttemptRoot(root)
	if err != nil {
		return nil, err
	}
	request := packet.IncrementalRequest()
	sha := sumD(request)
	cases := map[string]strategyAttemptCase{}
	var retryIDs []string
	for _, session := range packet.Sessions {
		for _, turn := range session.Evaluate {
			e := events[turn.ID]
			attemptID := selection.attemptID(e.Evidence)
			if e.Evidence == "" || attemptID == "" {
				return nil, errors.New("semantic packet case unavailable")
			}
			cases[turn.ID] = strategyAttemptCase{Evidence: e.Evidence, Context: attemptID}
			if attemptID != selection.ContextIDs[e.Evidence] {
				cases[turn.ID] = strategyAttemptCase{Evidence: e.Evidence, Context: attemptID, CaseContext: selection.ContextIDs[e.Evidence]}
				retryIDs = append(retryIDs, attemptID)
			}
		}
	}
	if len(cases) == 0 {
		return nil, errors.New("empty semantic packet")
	}
	key := strategyAttemptDirectoryKey(model, sha)
	marker := strategyAttemptMarker{RequestSHA: sha, StartedMS: time.Now().UnixMilli()}
	if len(retryIDs) > 0 {
		sort.Strings(retryIDs)
		key = sumD([]byte(key + "\x00retry\x00" + strings.Join(retryIDs, "\x00")))
		marker.Directory = key
	}
	dir := filepath.Join(base, key)
	if err := privatefs.Mkdir(dir, 0700); err != nil {
		return nil, errors.New("semantic packet already attempted")
	}
	if !privateDirectory(dir) {
		return nil, errors.New("unsafe semantic attempt directory")
	}
	submitted := false
	var reserved []string
	defer func() {
		if submitted {
			return
		}
		for _, marker := range reserved {
			_ = os.Remove(marker)
		}
		_ = os.RemoveAll(dir)
	}()
	caseRaw, _ := json.Marshal(cases)
	for name, body := range map[string][]byte{"request": request, "schema.json": []byte(d.IncrementalResponseSchema), "cases.json": caseRaw} {
		if err := strategyWriteOnce(filepath.Join(dir, name), body); err != nil {
			return nil, err
		}
	}
	markerRaw, _ := json.Marshal(marker)
	for _, c := range cases {
		identities := []string{c.Context}
		if selection.ReviewAttempts[c.Evidence] != "" {
			// Keep the exact receipt address used for published-decision
			// repair, alongside the stable reservation for this review.
			identities = append(identities, c.CaseContext)
		}
		for _, identity := range identities {
			path := filepath.Join(base, identity+".json")
			if err := strategyWriteOnce(path, markerRaw); err != nil {
				return nil, errors.New("semantic case already attempted")
			}
			reserved = append(reserved, path)
		}
	}
	if err := strategyWriteOnce(filepath.Join(dir, "submitted"), []byte("1\n")); err != nil {
		return nil, err
	}
	submitted = true
	var stats *syncCall
	if operation != nil {
		now := time.Now().UnixMilli()
		if operation.Eligible == 0 {
			operation.Eligible = now
		}
		operation.Prepared += len(cases)
		operation.Calls = append(operation.Calls, syncCall{Start: now, Wire: sha, Bytes: len(request), Submitted: len(cases)})
		stats = &operation.Calls[len(operation.Calls)-1]
	}
	rc, response, files, err := callSemanticPacket(ctx, runner, request, d.IncrementalResponseSchema, model)
	if stats != nil && err == nil {
		stats.End, stats.Input, stats.Cached, stats.Output = time.Now().UnixMilli(), rc.Usage.Input, rc.Usage.Cached, rc.Usage.Output
	}
	if err != nil {
		if errors.Is(err, ap.ErrUnavailable) && len(files) == 0 || errors.Is(err, ap.ErrAuthenticationRejected) {
			// A confirmed pre-execution rejection leaves no uncertain or
			// billable attempt. It can be submitted after a new login.
			submitted = false
			return nil, err
		}
		for name, body := range files {
			if strings.HasPrefix(name, "failed-") {
				_ = strategyWriteOnce(filepath.Join(dir, name), body)
			}
		}
		_ = strategyWriteOnce(filepath.Join(dir, "failure.json"), []byte(fmt.Sprintf("%q\n", failedPacketStatus(err))))
		return nil, err
	}
	owners, err := packet.ValidateIncremental(response, true)
	if err != nil {
		// The provider may have completed and billed this invocation even
		// though the answer cannot be applied. Preserve its native receipt;
		// never silently retry an invalid or partial semantic answer.
		for _, name := range []string{"response", "events.jsonl"} {
			if body := files[name]; len(body) != 0 {
				_ = strategyWriteOnce(filepath.Join(dir, "failed-"+name), body)
			}
		}
		usage, _ := json.Marshal(rc.Usage)
		_ = strategyWriteOnce(filepath.Join(dir, "failed-usage.json"), usage)
		_ = strategyWriteOnce(filepath.Join(dir, "failure.json"), []byte("\"response_invalid\"\n"))
		return nil, err
	}
	if stats != nil {
		for _, owner := range owners {
			if owner != d.TechnicalFailure {
				stats.Resolved++
				if owner != "unrelated" && owner != "unresolved" {
					stats.Assigned++
				}
			}
		}
	}
	if err := strategySealPacketResponse(dir, rc, files, caseRaw); err != nil {
		return nil, err
	}
	return strategyPacketResults(rc, owners, cases, filepath.Base(dir))
}
