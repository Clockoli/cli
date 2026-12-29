package clockoli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/Clockoli/cli/internal/attributionprovider"
	"github.com/Clockoli/cli/internal/attributionsource"
)

// incrementalPlan never changes Python retrieval or ranking. It only removes
// exact reusable decisions from the one provider call, keeping its original
// catalog and relationship context. New model usage remains one durable batch.
func incrementalPlan(c attributionRunFlags, prepared AttributionRunPrepared, p *attributionRunPublication, inventory map[string]attributionsource.Entry, wire []byte, cases []attributionprovider.BatchCase, fingerprint string) ([]attributionprovider.BatchCase, string, string, error) {
	if c.provider == "test" {
		p.providerSource = "synthetic-test"
	} else {
		digest, err := runPreparationHash(c.codexExecutable)
		if err != nil {
			// A review-only run need not have an executable installed. Never
			// reuse choices without a verified provider binary identity.
			return cases, fingerprint, prepared.Port, nil
		}
		p.providerSource = c.codexExecutable + ":" + digest
	}
	reused, err := incrementalReuse(c.cacheRoot, p, prepared, wire, inventory, c.prepare.HermesState)
	if err != nil {
		return nil, "", "", err
	}
	if c.provider == "test" {
		fixture, err := runPrivateJSON(c.testResponse)
		if err != nil {
			return nil, "", "", err
		}
		if supplied, err := attributionprovider.DecodeBatchResponse(fixture, cases); err == nil {
			for _, decision := range supplied {
				if prior, ok := reused[decision.ID]; ok {
					a, _ := json.Marshal(prior)
					b, _ := json.Marshal(decision)
					if string(a) != string(b) {
						delete(reused, decision.ID)
					}
				}
			}
		}
	}
	if len(reused) == 0 && len(p.retained) == 0 {
		return cases, fingerprint, prepared.Port, nil
	}
	p.reused = reused
	fresh := make([]attributionprovider.BatchCase, 0, len(cases))
	needed := map[string]bool{}
	for _, candidate := range cases {
		if _, ok := p.retained[candidate.ID]; ok {
			continue
		}
		if _, ok := reused[candidate.ID]; !ok {
			fresh = append(fresh, candidate)
			needed[candidate.ID] = true
		}
	}
	if len(p.retained) > 0 {
		all, original := p.fullCases, p.query.Cases
		p.fullCases = nil
		p.query.Cases = nil
		for i, c := range all {
			if _, keep := p.retained[c.ID]; keep {
				continue
			}
			p.fullCases = append(p.fullCases, c)
			p.query.Cases = append(p.query.Cases, original[i])
		}
	}
	if len(fresh) == 0 {
		p.cases = nil
		p.query.Cases = nil
		p.input.InvocationID = ""
		return fresh, fingerprint, prepared.Port, nil
	}
	subset, err := incrementalWire(wire, needed)
	if err != nil {
		return nil, "", "", err
	}
	digest := sha256.Sum256(subset)
	fingerprint = hex.EncodeToString(digest[:])
	// The subset wire and pending marker are outside the sealed Python-port
	// workspace; an exact retry must see identical bytes or stop before inference.
	port := filepath.Join(c.cacheRoot, ".incremental-batches-v1", filepath.Base(prepared.Workspace))
	batch := filepath.Join(port, "batch")
	for _, dir := range []string{filepath.Dir(port), port, batch} {
		if err := incrementalPrivateDir(dir); err != nil {
			return nil, "", "", err
		}
	}
	path := filepath.Join(batch, "provider-wire-stdin.txt")
	if _, err := os.Lstat(path); err == nil {
		prior, err := runPrivateJSON(path)
		if err != nil {
			return nil, "", "", err
		}
		if string(prior) != string(subset) {
			return nil, "", "", errors.New("existing incremental wire differs")
		}
	} else if os.IsNotExist(err) {
		f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return nil, "", "", e
		}
		if _, e = f.Write(subset); e != nil {
			f.Close()
			return nil, "", "", e
		}
		if e = f.Sync(); e != nil {
			f.Close()
			return nil, "", "", e
		}
		if e = f.Close(); e != nil {
			return nil, "", "", e
		}
	} else {
		return nil, "", "", err
	}
	p.cases = fresh
	originalCases := p.query.Cases
	p.query.Cases = nil
	for i, candidate := range p.fullCases {
		if needed[candidate.ID] {
			p.query.Cases = append(p.query.Cases, originalCases[i])
		}
	}
	p.query.ID = p.store.ScopedID("python-port-incremental-invocation-v1", p.query.ContextID, p.model, fingerprint)
	p.input.InvocationID = p.query.ID
	return fresh, fingerprint, port, nil
}

func incrementalTestResponse(c attributionRunFlags, fingerprint string, full, fresh []attributionprovider.BatchCase) (portBatchRecord, int, error) {
	raw, err := runPrivateJSON(c.testResponse)
	if err != nil {
		return portBatchRecord{}, 0, err
	}
	// A test fixture may describe either the full prepared run or just the
	// reduced provider call. Both paths validate exact offers before selection.
	decisions, err := attributionprovider.DecodeBatchResponse(raw, fresh)
	if err != nil {
		all, e := attributionprovider.DecodeBatchResponse(raw, full)
		if e != nil {
			return portBatchRecord{}, 0, errors.New("synthetic response differs from exact offers")
		}
		wanted := map[string]bool{}
		for _, v := range fresh {
			wanted[v.ID] = true
		}
		decisions = make([]attributionprovider.BatchDecision, 0, len(fresh))
		for _, v := range all {
			if wanted[v.ID] {
				decisions = append(decisions, v)
			}
		}
		body, _ := json.Marshal(struct {
			Results []attributionprovider.BatchDecision `json:"results"`
		}{decisions})
		if decisions, err = attributionprovider.DecodeBatchResponse(body, fresh); err != nil {
			return portBatchRecord{}, 0, err
		}
	}
	return portBatchRecord{WireSHA256: fingerprint, Model: "synthetic-test", Results: decisions}, 0, nil
}
