package clockoli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/activitystore"
	ap "github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/privatefs"
	d "github.com/Clockoli/cli/internal/strategyd"
)

type strategyAttemptCase struct{ Evidence, Context string }
type strategyAttemptMarker struct {
	RequestSHA string `json:"request_sha256"`
	StartedMS  int64  `json:"started_ms"`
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

// strategyRecoverCase validates the original packet and usage receipt before
// returning a per-instruction result. A submitted but unreceipted invocation
// remains blocked: its actual token consumption is unknown.
func strategyRecoverCase(root, evidence, caseContext, model string) (strategyIncrementalResult, bool, error) {
	var out strategyIncrementalResult
	base, err := strategyAttemptRoot(root)
	if err != nil {
		return out, false, err
	}
	markerPath := filepath.Join(base, caseContext+".json")
	info, err := os.Lstat(markerPath)
	if errors.Is(err, os.ErrNotExist) {
		return out, false, nil
	}
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(markerPath, info) != 0600 || info.Size() > 512 {
		return out, true, errors.New("unsafe semantic attempt marker")
	}
	raw, err := os.ReadFile(markerPath)
	var marker strategyAttemptMarker
	if err != nil || !ap.UniqueJSON(raw) || json.Unmarshal(raw, &marker) != nil || len(marker.RequestSHA) != 64 || marker.StartedMS <= 0 {
		return out, true, errors.New("invalid semantic attempt marker")
	}
	dir := filepath.Join(base, strategyAttemptDirectoryKey(model, marker.RequestSHA))
	if !privateDirectory(dir) {
		return out, true, errors.New("semantic attempt directory unavailable")
	}
	request, err := os.ReadFile(filepath.Join(dir, "request"))
	if err != nil || sumD(request) != marker.RequestSHA {
		return out, true, errors.New("semantic attempt request unavailable")
	}
	data, ok := bytes.CutPrefix(request, []byte(d.Prefix()))
	var packet d.Packet
	if !ok || !ap.UniqueJSON(data) || json.Unmarshal(data, &packet) != nil {
		return out, true, errors.New("invalid semantic attempt request")
	}
	rc, response, _, err := replayD(dir, packet, false)
	if err != nil {
		return out, true, errors.New("semantic attempt outcome uncertain")
	}
	owners, err := packet.Validate(response)
	if err != nil {
		return out, true, err
	}
	caseRaw, err := os.ReadFile(filepath.Join(dir, "cases.json"))
	var cases map[string]strategyAttemptCase
	if err != nil || rc.Checksums["cases.json"] != sumD(caseRaw) || !ap.UniqueJSON(caseRaw) || json.Unmarshal(caseRaw, &cases) != nil {
		return out, true, errors.New("invalid semantic attempt map")
	}
	for q, c := range cases {
		if c.Evidence == evidence && c.Context == caseContext {
			if owners[q] == "" || rc.Model != model {
				return out, true, errors.New("semantic attempt identity changed")
			}
			out.Owner = owners[q]
			out.Invocation = activitystore.AttributionInvocation{ID: strategyInvocationID(model, rc.Checksums["request"], rc.Checksums["events.jsonl"]), ContextID: rc.Checksums["request"], ModelID: model, PromptVersion: "session-d", InputTokens: rc.Usage.Input, OutputTokens: rc.Usage.Output}
			return out, true, nil
		}
	}
	return out, true, errors.New("native case absent from semantic attempt")
}

// strategyRunPacket reserves every case before handing bytes to the provider.
// The caller holds the ordinary sync lock. No automatic retry follows an
// uncertain invocation, including a process crash after submission.
func strategyRunPacket(ctx context.Context, runner ap.StructuredRunner, model, root string, packet d.Packet, events map[string]d.Event, selection strategyCaseSelection) (map[string]strategyIncrementalResult, error) {
	result := map[string]strategyIncrementalResult{}
	if !packet.SafeForTransmission() {
		return nil, ap.ErrConsentRequired
	}
	base, err := strategyAttemptRoot(root)
	if err != nil {
		return nil, err
	}
	request := packet.Request()
	sha := sumD(request)
	dir := filepath.Join(base, strategyAttemptDirectoryKey(model, sha))
	if err := privatefs.Mkdir(dir, 0700); err != nil {
		return nil, errors.New("semantic packet already attempted")
	}
	if !privateDirectory(dir) {
		return nil, errors.New("unsafe semantic packet directory")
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
	cases := map[string]strategyAttemptCase{}
	for _, session := range packet.Sessions {
		for _, turn := range session.Evaluate {
			e := events[turn.ID]
			if e.Evidence == "" || selection.ContextIDs[e.Evidence] == "" {
				return nil, errors.New("semantic packet case unavailable")
			}
			cases[turn.ID] = strategyAttemptCase{e.Evidence, selection.ContextIDs[e.Evidence]}
		}
	}
	if len(cases) == 0 {
		return nil, errors.New("empty semantic packet")
	}
	caseRaw, _ := json.Marshal(cases)
	for name, body := range map[string][]byte{"request": request, "schema.json": []byte(d.Schema), "cases.json": caseRaw} {
		if err := strategyWriteOnce(filepath.Join(dir, name), body); err != nil {
			return nil, err
		}
	}
	marker, _ := json.Marshal(strategyAttemptMarker{sha, time.Now().UnixMilli()})
	for _, c := range cases {
		path := filepath.Join(base, c.Context+".json")
		if err := strategyWriteOnce(path, marker); err != nil {
			return nil, errors.New("semantic case already attempted")
		}
		reserved = append(reserved, path)
	}
	if err := strategyWriteOnce(filepath.Join(dir, "submitted"), []byte("1\n")); err != nil {
		return nil, err
	}
	submitted = true
	rc, response, files, err := liveD(ctx, runner, packet, model)
	if err != nil {
		for name, body := range files {
			if strings.HasPrefix(name, "failed-") {
				_ = strategyWriteOnce(filepath.Join(dir, name), body)
			}
		}
		_ = strategyWriteOnce(filepath.Join(dir, "failure.json"), []byte(fmt.Sprintf("%q\n", failedPacketStatus(err))))
		return nil, err
	}
	owners, err := packet.Validate(response)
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
	rc.Checksums["cases.json"] = sumD(caseRaw)
	files["receipt.json"], err = json.Marshal(rc)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"response", "events.jsonl", "receipt.json"} {
		if err := strategyWriteOnce(filepath.Join(dir, name), files[name]); err != nil {
			return nil, err
		}
	}
	for q, c := range cases {
		result[c.Evidence] = strategyIncrementalResult{Owner: owners[q], Invocation: activitystore.AttributionInvocation{ID: strategyInvocationID(model, rc.Checksums["request"], rc.Checksums["events.jsonl"]), ContextID: rc.Checksums["request"], ModelID: model, PromptVersion: "session-d", InputTokens: rc.Usage.Input, OutputTokens: rc.Usage.Output}}
	}
	return result, nil
}
