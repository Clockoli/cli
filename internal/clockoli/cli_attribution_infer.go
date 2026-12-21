package clockoli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/Clockoli/cli/internal/privatefs"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Clockoli/cli/internal/attributionprovider"
)

type portBatchRecord struct {
	WireSHA256        string                              `json:"wire_sha256"`
	Model             string                              `json:"model"`
	Results           []attributionprovider.BatchDecision `json:"results"`
	InputTokens       int64                               `json:"input_tokens"`
	CachedInputTokens *int64                              `json:"cached_input_tokens,omitempty"`
	OutputTokens      int64                               `json:"output_tokens"`
	LatencyMS         int64                               `json:"latency_ms"`
	Invocations       int                                 `json:"invocations"`
}

func syncPortBatchDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	err = privatefs.SyncDirectory(dir)
	if closeErr := dir.Close(); err == nil {
		err = closeErr
	}
	return err
}

func runAttributionPortInfer(args []string, stdout, stderr io.Writer) int {
	return runAttributionPortInferScoped(args, stdout, stderr, false)
}

func runAttributionPortInferScoped(args []string, stdout, stderr io.Writer, alreadyCacheLocked bool) int {
	flags := flag.NewFlagSet("attribution port-infer", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	prepared := flags.String("prepared", "", "owner-only offline output directory")
	executable := flags.String("codex-executable", "", "absolute path to authenticated Codex CLI")
	model := flags.String("codex-model", "", "explicit model")
	reviewed := flags.String("reviewed-sha256", "", "SHA-256 of the reviewed provider-visible wire")
	consent := flags.Bool("ack-codex-read-only-risk", false, "explicit local-experiment risk acceptance")
	if flags.Parse(args) != nil || flags.NArg() != 0 || !filepath.IsAbs(*prepared) || !filepath.IsAbs(*executable) || *model == "" || len(*reviewed) != 64 || !*consent {
		fmt.Fprintln(stderr, "Port-infer requires --prepared, --codex-executable, --codex-model, --reviewed-sha256 and --ack-codex-read-only-risk")
		return 2
	}
	if !alreadyCacheLocked {
		if cache := managedPreparedCache(*prepared); cache != "" {
			lock, err := lockAttributionCache(cache)
			if err != nil {
				fmt.Fprintln(stderr, "Private preparation cache busy or unavailable")
				return 1
			}
			defer lock.Close()
		}
	}
	batchDir := filepath.Join(*prepared, "batch")
	for _, dir := range []string{*prepared, batchDir} {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || privatefs.Perm(dir, info)&0077 != 0 {
			fmt.Fprintln(stderr, "Port-infer requires owner-only prepared directories")
			return 2
		}
	}
	wirePath := filepath.Join(batchDir, "provider-wire-stdin.txt")
	info, err := os.Lstat(wirePath)
	if err != nil || !info.Mode().IsRegular() || privatefs.Perm(wirePath, info)&0077 != 0 {
		fmt.Fprintln(stderr, "Port-infer requires an owner-only offline batch wire")
		return 2
	}
	wire, err := os.ReadFile(wirePath)
	if err != nil {
		fmt.Fprintln(stderr, "Unable to read offline batch wire")
		return 1
	}
	cases, err := attributionprovider.ValidateBatchWire(wire)
	if err != nil {
		fmt.Fprintln(stderr, "Offline batch wire failed provider validation")
		return 1
	}
	digest := sha256.Sum256(wire)
	fingerprint := hex.EncodeToString(digest[:])
	if *reviewed != fingerprint {
		fmt.Fprintln(stderr, "Provider-visible wire differs from reviewed SHA-256; no invocation")
		return 1
	}
	resultPath := filepath.Join(batchDir, "validated-results.json")
	if info, err := os.Lstat(resultPath); err == nil {
		if !info.Mode().IsRegular() || privatefs.Perm(resultPath, info)&0077 != 0 {
			fmt.Fprintln(stderr, "Existing provider result is not an owner-only regular file")
			return 1
		}
	} else if !os.IsNotExist(err) {
		fmt.Fprintln(stderr, "Unable to inspect existing provider result")
		return 1
	}
	if saved, err := os.ReadFile(resultPath); err == nil {
		var record portBatchRecord
		decoder := json.NewDecoder(bytes.NewReader(saved))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&record) != nil || decoder.Decode(new(any)) != io.EOF || record.WireSHA256 != fingerprint || record.Model != *model || record.Invocations != 1 || record.Results == nil || record.InputTokens < 0 || record.OutputTokens < 0 {
			fmt.Fprintln(stderr, "Existing provider result is invalid or belongs to a different batch")
			return 1
		}
		response, _ := json.Marshal(struct {
			Results []attributionprovider.BatchDecision `json:"results"`
		}{record.Results})
		if _, err := attributionprovider.DecodeBatchResponse(response, cases); err != nil {
			fmt.Fprintln(stderr, "Existing provider result failed option validation")
			return 1
		}
		return portBatchSummary(stdout, "cached", 0, record)
	} else if !os.IsNotExist(err) {
		fmt.Fprintln(stderr, "Unable to inspect existing provider result")
		return 1
	}
	// Exclusive in-progress marker prevents an automatic second invocation after
	// a crash or uncertain provider failure. A successful validated response and
	// its usage are published together into one durable result file.
	pending := filepath.Join(batchDir, ".validated-results.incomplete")
	file, err := os.OpenFile(pending, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		fmt.Fprintln(stderr, "A provider invocation is already pending or incomplete")
		return 1
	}
	if err := file.Sync(); err != nil {
		file.Close()
		fmt.Fprintln(stderr, "Unable to durably mark the provider invocation")
		return 1
	}
	if err := syncPortBatchDir(batchDir); err != nil {
		file.Close()
		fmt.Fprintln(stderr, "Unable to durably mark the provider invocation")
		return 1
	}
	if _, err := os.Lstat(resultPath); err == nil {
		file.Close()
		os.Remove(pending)
		fmt.Fprintln(stderr, "Provider result became available; rerun to validate its cache")
		return 1
	} else if !os.IsNotExist(err) {
		file.Close()
		fmt.Fprintln(stderr, "Unable to inspect concurrent provider result")
		return 1
	}
	provider := attributionprovider.Provider{Executable: *executable, Model: *model}
	var call *syncCall
	if operation != nil {
		operation.Calls = append(operation.Calls, syncCall{Start: time.Now().UnixMilli(), Wire: fingerprint, Bytes: len(wire), Submitted: len(cases)})
		call = &operation.Calls[len(operation.Calls)-1]
	}
	result, err := provider.RunBatch(context.Background(), attributionprovider.BatchRequest{Consent: true, Prompt: wire, Timeout: 2 * time.Minute})
	if err != nil {
		file.Close()
		fmt.Fprintln(stderr, "Provider invocation incomplete; private marker retained for inspection")
		return 1
	}
	if call != nil {
		call.End = time.Now().UnixMilli()
		call.Resolved = len(result.Results)
		for _, r := range result.Results {
			if len(r.SelectedTaskIDs) > 0 {
				call.Assigned++
			}
		}
		call.Input, call.Cached, call.Output = result.InputTokens, result.CachedInputTokens, result.OutputTokens
	}
	record := portBatchRecord{
		WireSHA256: fingerprint, Model: *model, Results: result.Results,
		InputTokens: result.InputTokens, CachedInputTokens: result.CachedInputTokens, OutputTokens: result.OutputTokens,
		LatencyMS: result.Latency.Milliseconds(), Invocations: 1,
	}
	encoded, err := json.Marshal(record)
	if err == nil {
		_, err = file.Write(append(encoded, '\n'))
	}
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		// Hard-link is create-once; rename could overwrite a concurrent result.
		err = os.Link(pending, resultPath)
	}
	if err == nil {
		err = syncPortBatchDir(batchDir)
	}
	if err != nil {
		fmt.Fprintln(stderr, "Validated response could not be published; private marker retained")
		return 1
	}
	if err := os.Remove(pending); err != nil || syncPortBatchDir(batchDir) != nil {
		fmt.Fprintln(stderr, "Validated response published but marker cleanup incomplete; inspect private output")
		return 1
	}
	return portBatchSummary(stdout, "complete", 1, record)
}

func portBatchSummary(stdout io.Writer, state string, calls int, record portBatchRecord) int {
	_ = json.NewEncoder(stdout).Encode(struct {
		State             string `json:"state"`
		ProviderCalls     int    `json:"provider_calls"`
		Cases             int    `json:"cases"`
		InputTokens       int64  `json:"input_tokens"`
		CachedInputTokens *int64 `json:"cached_input_tokens,omitempty"`
		OutputTokens      int64  `json:"output_tokens"`
	}{state, calls, len(record.Results), record.InputTokens, record.CachedInputTokens, record.OutputTokens})
	return 0
}
