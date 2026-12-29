//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package activitystore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
)

// ReconciliationDecision is experimental opaque cache state. All identity fields
// must be keyed digests; Category/Outcome are categorical, never excerpts.
// The source cursor and task/scope revisions are immutable publication preconditions.
type ReconciliationDecision struct {
	ID, EvidenceID, ContextID, TaskID, CandidateID, CandidateSetID string      `json:"-"`
	ModelID, PromptVersion, AlgorithmVersion                       string      `json:"-"`
	TaskRevision                                                   int64       `json:"-"`
	ScopeID                                                        string      `json:"-"`
	ScopeRevision                                                  int64       `json:"-"`
	SourceID                                                       string      `json:"-"`
	SourceCursor                                                   CursorState `json:"-"`
	Category                                                       string      `json:"category"`
	Outcome                                                        string      `json:"outcome"`
	SemanticState                                                  string      `json:"semantic_state,omitempty"`
	InvocationID                                                   string      `json:"-"` // Existing invocation ledger row; never duplicated per link.
	InvocationContextID                                            string      `json:"-"` // Transient exact ledger context, not persisted in the decision.
	OverrideContextID, OverrideChoiceID                            string      `json:"-"` // Transient manual-choice CAS; empty choice requires absence.
	Links                                                          []string    `json:"-"`
}

// ReconciliationCandidateSet is a complete logical offer set. ExpectedVersion
// is the version read before preparation (zero if absent); exact retries are
// idempotent, while stale versions conflict. Empty decisions supersede too.
type ReconciliationCandidateSet struct {
	ReviewDigest, LocalDisposition                                string                   `json:"-"`
	ReviewedMS                                                    int64                    `json:"-"`
	ScopeID, EvidenceID, AlgorithmVersion, ModelID, PromptVersion string                   `json:"-"`
	ExpectedVersion                                               int64                    `json:"-"`
	CandidateSetID, ContextID, CaseContextID, SourceID            string                   `json:"-"`
	InstructionDigest                                             string                   `json:"-"`
	SourceCursor                                                  CursorState              `json:"-"`
	ScopeRevision                                                 int64                    `json:"-"`
	SemanticState                                                 string                   `json:"-"`
	Activate                                                      bool                     `json:"-"`
	ActiveFromAlgorithm, ActiveFromModel, ActiveFromPrompt        string                   `json:"-"`
	Decisions                                                     []ReconciliationDecision `json:"-"`
}

func validCandidateSetKey(p ReconciliationCandidateSet) bool {
	return digest(p.ScopeID) && digest(p.EvidenceID) && validLabel(p.AlgorithmVersion) && validLabel(p.ModelID) && validLabel(p.PromptVersion)
}

// ReconciliationCandidateSetVersion returns zero when no version exists.
func (s *Store) ReconciliationCandidateSetVersion(ctx context.Context, p ReconciliationCandidateSet) (int64, error) {
	if !validCandidateSetKey(p) {
		return 0, errors.New("activitystore: invalid candidate set key")
	}
	var version int64
	err := s.db.QueryRowContext(ctx, `SELECT version FROM reconciliation_publications WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, p.ScopeID, p.EvidenceID, p.AlgorithmVersion, p.ModelID, p.PromptVersion).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, errors.New("activitystore: candidate set version read failed")
	}
	return version, nil
}

// ReconciliationPublication is the current version for one keyed evidence ID.
// An empty publication is included; unversioned decisions are not publications.
type ReconciliationPublication struct {
	EvidenceID string `json:"-"`
	Version    int64  `json:"-"`
}

// ReconciliationCaseSnapshot is a durable per-instruction cache key. It does
// not expose text, task choices or a packet-local Q/S identity.
type ReconciliationCaseSnapshot struct {
	ReviewDigest, LocalDisposition string `json:"-"`
	ReviewedMS                     int64  `json:"-"`
	Version                        int64  `json:"-"`
	ContextID                      string `json:"-"`
	PacketContextID                string `json:"-"`
	InstructionDigest              string `json:"-"`
	State                          string `json:"-"`
	Retired                        bool   `json:"-"`
	MissingDecisions               bool   `json:"-"`
}

type ReconciliationActiveEngine struct {
	Algorithm, Model, Prompt string `json:"-"`
}

func (s *Store) ReadReconciliationActiveEngine(ctx context.Context, scopeID, evidenceID string) (ReconciliationActiveEngine, bool, error) {
	var v ReconciliationActiveEngine
	if !digest(scopeID) || !digest(evidenceID) {
		return v, false, errors.New("activitystore: invalid active engine key")
	}
	err := s.db.QueryRowContext(ctx, `SELECT algorithm_version,model_id,prompt_version FROM reconciliation_active_engines WHERE scope_id=? AND evidence_id=?`, scopeID, evidenceID).Scan(&v.Algorithm, &v.Model, &v.Prompt)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	if err != nil || !validLabel(v.Algorithm) || !validLabel(v.Model) || !validLabel(v.Prompt) {
		return ReconciliationActiveEngine{}, false, errors.New("activitystore: active engine read failed")
	}
	return v, true, nil
}

func (s *Store) ReadReconciliationCaseSnapshot(ctx context.Context, scopeID, evidenceID, algorithm, model, prompt string) (ReconciliationCaseSnapshot, bool, error) {
	var v ReconciliationCaseSnapshot
	if !digest(scopeID) || !digest(evidenceID) || !validLabel(algorithm) || !validLabel(model) || !validLabel(prompt) {
		return v, false, errors.New("activitystore: invalid reconciliation case key")
	}
	var retired int
	var packetContext, caseContext string
	err := s.db.QueryRowContext(ctx, `SELECT p.version,p.context_id,p.case_context_id,p.instruction_digest,p.semantic_state,p.retired,p.review_digest,p.local_disposition,p.reviewed_ms,
 p.row_count != (SELECT count(*) FROM reconciliation_decisions d WHERE d.scope_id=p.scope_id AND d.evidence_id=p.evidence_id
 AND d.algorithm_version=p.algorithm_version AND d.model_id=p.model_id AND d.prompt_version=p.prompt_version
 AND d.candidate_set_id=p.candidate_set_id AND d.context_id=p.context_id)
 FROM reconciliation_publications p WHERE p.scope_id=? AND p.evidence_id=? AND p.algorithm_version=? AND p.model_id=? AND p.prompt_version=?`,
		scopeID, evidenceID, algorithm, model, prompt).Scan(&v.Version, &packetContext, &caseContext, &v.InstructionDigest, &v.State, &retired, &v.ReviewDigest, &v.LocalDisposition, &v.ReviewedMS, &v.MissingDecisions)
	if errors.Is(err, sql.ErrNoRows) {
		return v, false, nil
	}
	if caseContext == "" {
		caseContext = packetContext
	}
	v.ContextID = caseContext
	v.PacketContextID = packetContext
	if err != nil || !digest(v.ContextID) || v.InstructionDigest != "" && !digest(v.InstructionDigest) || !oneOf(v.State, "legacy_unknown", "assigned", "unrelated", "unresolved", "awaiting_task", "technical_failure") {
		return ReconciliationCaseSnapshot{}, false, errors.New("activitystore: reconciliation case read failed")
	}
	v.Retired = retired != 0
	return v, true, nil
}

// RecordReconciliationReviewAttempt keeps the previous decision active while
// recording when a provider review was attempted. A failed review never
// replaces its confirmed predecessor.
func (s *Store) RecordReconciliationReviewAttempt(ctx context.Context, scope, evidence, model string, version, reviewedMS int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE reconciliation_publications
 SET reviewed_ms=max(reviewed_ms,?) WHERE scope_id=? AND evidence_id=? AND model_id=? AND version=?
 AND algorithm_version='strategy-d' AND prompt_version='session-d' AND retired=0
 AND semantic_state IN ('unrelated','unresolved')`, reviewedMS, scope, evidence, model, version)
	return err
}

// ReconciliationCaseCandidates returns the exact candidate identities from
// the current publication. Callers must keep the publication version for CAS.
func (s *Store) ReconciliationCaseCandidates(ctx context.Context, scope, evidence, algorithm, model, prompt string, version int64) (map[string]bool, error) {
	if !digest(scope) || !digest(evidence) || !validLabel(algorithm) || !validLabel(model) || !validLabel(prompt) || version <= 0 {
		return nil, errors.New("activitystore: invalid reconciliation case key")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.row_count,d.task_id FROM reconciliation_publications p
 LEFT JOIN reconciliation_decisions d ON d.scope_id=p.scope_id AND d.evidence_id=p.evidence_id
 AND d.algorithm_version=p.algorithm_version AND d.model_id=p.model_id AND d.prompt_version=p.prompt_version
 AND d.candidate_set_id=p.candidate_set_id AND d.context_id=p.context_id
 WHERE p.scope_id=? AND p.evidence_id=? AND p.algorithm_version=? AND p.model_id=? AND p.prompt_version=?
 AND p.version=? AND p.retired=0`, scope, evidence, algorithm, model, prompt, version)
	if err != nil {
		return nil, errors.New("activitystore: reconciliation candidates read failed")
	}
	defer rows.Close()
	tasks := map[string]bool{}
	expected := -1
	for rows.Next() {
		var task sql.NullString
		if err := rows.Scan(&expected, &task); err != nil || task.Valid && !digest(task.String) {
			return nil, errors.New("activitystore: reconciliation candidate read failed")
		}
		if task.Valid {
			tasks[task.String] = true
		}
	}
	if rows.Err() != nil {
		return nil, errors.New("activitystore: reconciliation candidates read failed")
	}
	if len(tasks) != expected {
		return nil, ErrConflict
	}
	return tasks, nil
}

// PacketRepairCandidates recovers a missing candidate list from another
// complete, non-retired case validated against the same provider packet.
func (s *Store) PacketRepairCandidates(ctx context.Context, scope, evidence, packet, model string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `WITH siblings AS (
 SELECT p.evidence_id,p.candidate_set_id,p.row_count
 FROM reconciliation_publications p JOIN reconciliation_publications target
 ON p.scope_id=target.scope_id AND p.context_id=target.context_id AND p.model_id=target.model_id
 AND p.algorithm_version=target.algorithm_version AND p.prompt_version=target.prompt_version
 AND p.row_count=target.row_count
 WHERE target.scope_id=?1 AND target.evidence_id=?2 AND target.context_id=?3 AND target.model_id=?4
 AND target.algorithm_version='strategy-d' AND target.prompt_version='session-d'
 AND target.retired=0 AND target.row_count>0 AND p.retired=0 AND p.evidence_id<>target.evidence_id
 ), candidates AS (
 SELECT p.evidence_id,p.row_count,d.task_id FROM siblings p JOIN reconciliation_decisions d
 ON d.evidence_id=p.evidence_id AND d.candidate_set_id=p.candidate_set_id
 WHERE d.scope_id=?1 AND d.context_id=?3 AND d.model_id=?4 AND d.algorithm_version='strategy-d' AND d.prompt_version='session-d'
 ), complete AS (
 SELECT evidence_id FROM candidates GROUP BY evidence_id HAVING count(DISTINCT task_id)=max(row_count)
 )
 SELECT DISTINCT c.task_id,c.row_count FROM candidates c JOIN complete k ON k.evidence_id=c.evidence_id ORDER BY c.task_id`,
		scope, evidence, packet, model)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	var expected int
	for rows.Next() {
		var id string
		if err := rows.Scan(&id, &expected); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) != expected {
		return nil, ErrConflict
	}
	return ids, nil
}

// ListCurrentReconciliationPublications returns all versioned publications for
// live evidence owned by the exact complete source and complete time scope.
// It reads in a single snapshot, pages by evidence ID, and fails (without a
// partial result) above 8192 entries or if legacy unversioned rows exist for
// this source/scope/algorithm/model/prompt. Never infer absence after an error.
func (s *Store) ListCurrentReconciliationPublications(ctx context.Context, sourceID, scopeID, algorithmVersion, modelID, promptVersion string) ([]ReconciliationPublication, error) {
	if !digest(sourceID) || !digest(scopeID) || !validLabel(algorithmVersion) || !validLabel(modelID) || !validLabel(promptVersion) {
		return nil, errors.New("activitystore: invalid reconciliation publication list")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, errors.New("activitystore: reconciliation begin failed")
	}
	defer tx.Rollback()
	var sourceStatus, completeness string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM sources WHERE source_id=?`, sourceID).Scan(&sourceStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConflict
		}
		return nil, errors.New("activitystore: source read failed")
	}
	if err = tx.QueryRowContext(ctx, `SELECT last_completeness FROM time_scopes WHERE id=?`, scopeID).Scan(&completeness); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConflict
		}
		return nil, errors.New("activitystore: scope read failed")
	}
	if sourceStatus != "complete" || completeness != "complete" {
		return nil, ErrConflict
	}
	var legacy int
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM reconciliation_decisions d JOIN observations o ON o.id=d.evidence_id AND o.source_id=? WHERE d.source_id=? AND d.scope_id=? AND d.algorithm_version=? AND d.model_id=? AND d.prompt_version=? AND NOT EXISTS (SELECT 1 FROM reconciliation_publications p WHERE p.scope_id=d.scope_id AND p.evidence_id=d.evidence_id AND p.algorithm_version=d.algorithm_version AND p.model_id=d.model_id AND p.prompt_version=d.prompt_version AND p.candidate_set_id=d.candidate_set_id AND p.context_id=d.context_id))`, sourceID, sourceID, scopeID, algorithmVersion, modelID, promptVersion).Scan(&legacy); err != nil {
		return nil, errors.New("activitystore: reconciliation publication read failed")
	}
	if legacy != 0 {
		return nil, ErrConflict
	}
	const pageSize, maxPublications = 100, 8192
	result := make([]ReconciliationPublication, 0)
	after := ""
	for {
		rows, e := tx.QueryContext(ctx, `SELECT p.evidence_id,p.version FROM reconciliation_publications p JOIN observations o ON o.id=p.evidence_id AND o.source_id=p.source_id WHERE p.source_id=? AND p.retired=0 AND p.scope_id=? AND p.algorithm_version=? AND p.model_id=? AND p.prompt_version=? AND p.evidence_id>? ORDER BY p.evidence_id LIMIT ?`, sourceID, scopeID, algorithmVersion, modelID, promptVersion, after, pageSize)
		if e != nil {
			return nil, errors.New("activitystore: reconciliation publication read failed")
		}
		page := 0
		for rows.Next() {
			var p ReconciliationPublication
			if e = rows.Scan(&p.EvidenceID, &p.Version); e != nil {
				break
			}
			result = append(result, p)
			page++
			if len(result) > maxPublications {
				e = ErrConflict
				break
			}
			after = p.EvidenceID
		}
		if e == nil {
			e = rows.Err()
		}
		rows.Close()
		if e != nil {
			if errors.Is(e, ErrConflict) {
				return nil, ErrConflict
			}
			return nil, errors.New("activitystore: reconciliation publication read failed")
		}
		if page < pageSize {
			break
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, errors.New("activitystore: reconciliation publication read failed")
	}
	return result, nil
}

// PublishReconciliationCandidateSet atomically replaces every derived row for
// this exact key. Do not split a logical set into multiple calls.
func (s *Store) PublishReconciliationCandidateSet(ctx context.Context, p ReconciliationCandidateSet) error {
	return s.PublishReconciliationCandidateSets(ctx, []ReconciliationCandidateSet{p})
}

// PublishReconciliationCandidateSets publishes an entire run in one transaction.
// A conflict or write failure in any set leaves every set unchanged.
func (s *Store) PublishReconciliationCandidateSets(ctx context.Context, sets []ReconciliationCandidateSet) error {
	_, err := s.publishReconciliationCandidateSets(ctx, sets, false)
	return err
}

// ReconciliationManualProtected uses the same manual guard as publication.
// Selection can avoid sending an already corrected instruction to inference;
// publication still checks again in its write transaction.
func (s *Store) ReconciliationManualProtected(ctx context.Context, scopeID, evidenceID string) (bool, error) {
	if !digest(scopeID) || !digest(evidenceID) {
		return false, errors.New("activitystore: invalid manual protection key")
	}
	var manual int
	if err := s.db.QueryRowContext(ctx, reconciliationManualProtectionSQL, evidenceID, scopeID).Scan(&manual); err != nil {
		return false, errors.New("activitystore: manual decision read failed")
	}
	return manual != 0, nil
}

// PublishReconciliationCandidateSetsPreservingManual applies every still
// admissible set atomically. A manual correction made while inference was in
// flight excludes only that evidence; other CAS failures remain conflicts.
func (s *Store) PublishReconciliationCandidateSetsPreservingManual(ctx context.Context, sets []ReconciliationCandidateSet) (int, error) {
	return s.publishReconciliationCandidateSets(ctx, sets, true)
}

const reconciliationManualProtectionSQL = `SELECT EXISTS(SELECT 1 FROM manual_decisions WHERE obs_id=?1) OR EXISTS(SELECT 1 FROM reconciliation_decisions d JOIN attribution_overrides a ON a.context_id=d.context_id AND a.candidate_id=d.candidate_id WHERE d.evidence_id=?1 AND d.scope_id=?2)`

func (s *Store) publishReconciliationCandidateSets(ctx context.Context, sets []ReconciliationCandidateSet, preserveManual bool) (int, error) {
	for _, p := range sets {
		if err := validateReconciliationCandidateSet(p); err != nil {
			return 0, err
		}
	}
	if len(sets) == 0 {
		return 0, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, errors.New("activitystore: reconciliation begin failed")
	}
	defer tx.Rollback()
	published := 0
	for i := range sets {
		p := &sets[i]
		var manual int
		err := tx.QueryRowContext(ctx, reconciliationManualProtectionSQL, p.EvidenceID, p.ScopeID).Scan(&manual)
		if err != nil {
			return 0, errors.New("activitystore: manual decision read failed")
		}
		if manual != 0 {
			if preserveManual {
				continue
			}
			return 0, ErrConflict
		}
		if err := s.publishReconciliationBatchTx(ctx, tx, p.ScopeID, p.Decisions, 0, true, p); err != nil {
			return 0, fmt.Errorf("publication set %d: %w", i, err)
		}
		published++
		if p.Activate {
			var oldAlgorithm, oldModel, oldPrompt string
			err := tx.QueryRowContext(ctx, `SELECT algorithm_version,model_id,prompt_version FROM reconciliation_active_engines WHERE scope_id=? AND evidence_id=?`, p.ScopeID, p.EvidenceID).Scan(&oldAlgorithm, &oldModel, &oldPrompt)
			if errors.Is(err, sql.ErrNoRows) {
				if p.ActiveFromAlgorithm != "" {
					return 0, ErrConflict
				}
				_, err = tx.ExecContext(ctx, `INSERT INTO reconciliation_active_engines(scope_id,evidence_id,algorithm_version,model_id,prompt_version) VALUES(?,?,?,?,?)`, p.ScopeID, p.EvidenceID, p.AlgorithmVersion, p.ModelID, p.PromptVersion)
			} else if err == nil && oldAlgorithm == p.AlgorithmVersion && oldModel == p.ModelID && oldPrompt == p.PromptVersion {
				continue // exact activation retry
			} else if err == nil && oldAlgorithm == p.ActiveFromAlgorithm && oldModel == p.ActiveFromModel && oldPrompt == p.ActiveFromPrompt {
				_, err = tx.ExecContext(ctx, `UPDATE reconciliation_active_engines SET algorithm_version=?,model_id=?,prompt_version=? WHERE scope_id=? AND evidence_id=?`, p.AlgorithmVersion, p.ModelID, p.PromptVersion, p.ScopeID, p.EvidenceID)
			} else {
				return 0, ErrConflict
			}
			if err != nil {
				return 0, errors.New("activitystore: semantic engine activation failed")
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, errors.New("activitystore: reconciliation commit failed")
	}
	return published, nil
}

func validateReconciliationCandidateSet(p ReconciliationCandidateSet) error {
	if !validCandidateSetKey(p) || !digest(p.CandidateSetID) || !digest(p.ContextID) || p.CaseContextID != "" && !digest(p.CaseContextID) || p.InstructionDigest != "" && !digest(p.InstructionDigest) || !digest(p.SourceID) || p.ExpectedVersion < 0 || p.ExpectedVersion == int64(^uint64(0)>>1) || p.ScopeRevision < 0 || p.ScopeRevision == 0 && !oneOf(p.SemanticState, "awaiting_task", "technical_failure") || len(p.Decisions) > 8192 || p.SourceCursor.Status != "complete" || !digest(p.SourceCursor.Fingerprint) || p.SourceCursor.SourceIdentity != "" && !digest(p.SourceCursor.SourceIdentity) || p.SourceCursor.Generation < 1 || p.SourceCursor.Offset < 0 || p.SourceCursor.SourceSize < 0 {
		return errors.New("activitystore: invalid candidate set")
	}
	if p.SemanticState != "" && !oneOf(p.SemanticState, "legacy_unknown", "assigned", "unrelated", "unresolved", "awaiting_task", "technical_failure") {
		return errors.New("activitystore: invalid semantic state")
	}
	if p.Activate && p.SemanticState == "" || p.ActiveFromAlgorithm != "" && (!validLabel(p.ActiveFromAlgorithm) || !validLabel(p.ActiveFromModel) || !validLabel(p.ActiveFromPrompt)) || p.ActiveFromAlgorithm == "" && (p.ActiveFromModel != "" || p.ActiveFromPrompt != "") || !p.Activate && p.ActiveFromAlgorithm != "" {
		return errors.New("activitystore: invalid semantic engine activation")
	}
	excluded := p.LocalDisposition == "excluded_ide" && p.SemanticState == "unrelated" && p.Activate && len(p.Decisions) == 0
	if p.ReviewedMS < 0 || p.ReviewDigest != "" && !digest(p.ReviewDigest) ||
		p.LocalDisposition != "" && !excluded && !(p.LocalDisposition == "validation_v2" && p.SemanticState == "technical_failure") {
		return errors.New("activitystore: invalid local review metadata")
	}
	if !excluded && len(p.Decisions) == 0 && oneOf(p.SemanticState, "assigned", "unrelated", "unresolved") || len(p.Decisions) > 0 && oneOf(p.SemanticState, "awaiting_task", "technical_failure") {
		return errors.New("activitystore: semantic state conflicts with decisions")
	}
	seenID := make(map[string]bool, len(p.Decisions))
	seenCandidate := make(map[string]bool, len(p.Decisions))
	linked := 0
	for _, d := range p.Decisions {
		if !validReconciliation(d) || d.ScopeID != p.ScopeID || d.EvidenceID != p.EvidenceID || d.AlgorithmVersion != p.AlgorithmVersion || d.ModelID != p.ModelID || d.PromptVersion != p.PromptVersion || d.CandidateSetID != p.CandidateSetID || d.ContextID != p.ContextID || d.SourceID != p.SourceID || d.SourceCursor != p.SourceCursor || d.ScopeRevision != p.ScopeRevision || seenID[d.ID] || seenCandidate[d.CandidateID] {
			return errors.New("activitystore: invalid candidate set decisions")
		}
		if p.SemanticState != "" && d.SemanticState != p.SemanticState {
			return errors.New("activitystore: inconsistent semantic state")
		}
		if d.Outcome == "linked" {
			linked++
		}
		seenID[d.ID] = true
		seenCandidate[d.CandidateID] = true
	}
	if p.SemanticState == "assigned" && linked == 0 || oneOf(p.SemanticState, "unrelated", "unresolved", "awaiting_task", "technical_failure") && linked != 0 {
		return errors.New("activitystore: semantic state conflicts with links")
	}
	return nil
}

type ReconciliationObservation struct {
	ID           string      `json:"-"`
	TimestampMS  int64       `json:"-"`
	SourceID     string      `json:"-"`
	SourceCursor CursorState `json:"-"`
	Role, Kind   string      `json:"-"`
}
type ReconciliationTimeEntry struct {
	ID, TaskID     string `json:"-"`
	StartMS, EndMS int64  `json:"-"`
}

func validReconciliation(d ReconciliationDecision) bool {
	if !digest(d.ID) || !digest(d.EvidenceID) || !digest(d.ContextID) || !digest(d.TaskID) || !digest(d.CandidateID) || !digest(d.CandidateSetID) || !digest(d.ScopeID) || !digest(d.SourceID) || !validLabel(d.ModelID) || !validLabel(d.PromptVersion) || !validLabel(d.AlgorithmVersion) || !oneOf(d.Category, "unknown", "explicit", "issue", "repository", "temporal", "semantic", "mixed") || d.TaskRevision < 1 || d.ScopeRevision < 0 || d.SourceCursor.Generation < 1 || d.SourceCursor.Status != "complete" || !digest(d.SourceCursor.Fingerprint) || d.SourceCursor.SourceIdentity != "" && !digest(d.SourceCursor.SourceIdentity) || d.SourceCursor.Offset < 0 || d.SourceCursor.SourceSize < 0 || len(d.Links) > 100 {
		return false
	}
	if d.Outcome != "linked" && d.Outcome != "abstained" || d.Outcome == "abstained" && len(d.Links) != 0 || d.Outcome == "linked" && len(d.Links) == 0 {
		return false
	}
	if d.SemanticState != "" && !oneOf(d.SemanticState, "legacy_unknown", "assigned", "unrelated", "unresolved", "awaiting_task", "technical_failure") {
		return false
	}
	if oneOf(d.SemanticState, "unrelated", "unresolved", "awaiting_task", "technical_failure") && d.Outcome != "abstained" {
		return false
	}
	if d.InvocationID != "" && !digest(d.InvocationID) {
		return false
	}
	if d.InvocationContextID != "" && (d.InvocationID == "" || !digest(d.InvocationContextID)) {
		return false
	}
	if d.OverrideContextID != "" && !digest(d.OverrideContextID) || d.OverrideChoiceID != "" && (d.OverrideContextID == "" || !digest(d.OverrideChoiceID)) {
		return false
	}
	seen := map[string]bool{}
	for _, v := range d.Links {
		if !digest(v) || seen[v] {
			return false
		}
		seen[v] = true
	}
	return true
}

// ReconciliationInvocationContext binds inference to immutable publication
// preconditions without storing source or task text.
func (s *Store) ReconciliationInvocationContext(d ReconciliationDecision) string {
	c := d.SourceCursor
	return s.ScopedID("reconcile-publication-context-v1", d.ContextID, d.CandidateSetID, d.ScopeID, strconv.FormatInt(d.ScopeRevision, 10), d.SourceID, strconv.FormatInt(c.Generation, 10), strconv.FormatInt(c.Offset, 10), c.Fingerprint, c.Status, strconv.FormatInt(c.SourceSize, 10), c.SourceIdentity, d.AlgorithmVersion)
}

// SaveReconciliationDecision atomically publishes one immutable decision and
// consumes exactly one scoped invalidation. A conflict leaves both unchanged.
// Invocation usage must have been written once by SaveAttributionInvocation.
func (s *Store) SaveReconciliationDecision(ctx context.Context, d ReconciliationDecision, invalidationID int64) error {
	if !validReconciliation(d) || invalidationID <= 0 {
		return errors.New("activitystore: invalid reconciliation decision")
	}
	return s.publishReconciliationBatch(ctx, d.ScopeID, []ReconciliationDecision{d}, invalidationID, false, nil)
}

// PublishReconciliationBatch validates every row before writing any decision.
// ScopeID is required even for an empty batch so an acknowledgement cannot be
// detached from its intended actor scope. Zero invalidation means a historical
// sweep; exact replays are harmless and never create another invocation row.
func (s *Store) PublishReconciliationBatch(ctx context.Context, scopeID string, decisions []ReconciliationDecision, invalidationID int64) error {
	return s.publishReconciliationBatch(ctx, scopeID, decisions, invalidationID, true, nil)
}

func (s *Store) publishReconciliationBatch(ctx context.Context, scopeID string, decisions []ReconciliationDecision, invalidationID int64, allowReplay bool, publication *ReconciliationCandidateSet) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: reconciliation begin failed")
	}
	defer tx.Rollback()
	if err := s.publishReconciliationBatchTx(ctx, tx, scopeID, decisions, invalidationID, allowReplay, publication); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return errors.New("activitystore: reconciliation commit failed")
	}
	return nil
}

func (s *Store) publishReconciliationBatchTx(ctx context.Context, tx *sql.Tx, scopeID string, decisions []ReconciliationDecision, invalidationID int64, allowReplay bool, publication *ReconciliationCandidateSet) error {
	if !digest(scopeID) || publication == nil && len(decisions) > 100 || invalidationID < 0 {
		return errors.New("activitystore: invalid reconciliation batch")
	}
	seen := make(map[string]bool, len(decisions))
	contexts := make(map[string]struct{ set, context string }, len(decisions))
	for _, d := range decisions {
		if !validReconciliation(d) || d.ScopeID != scopeID || seen[d.ID] {
			return errors.New("activitystore: invalid reconciliation batch")
		}
		if prior, ok := contexts[d.EvidenceID]; ok && (prior.set != d.CandidateSetID || prior.context != d.ContextID) {
			return errors.New("activitystore: mixed evidence candidate contexts")
		}
		contexts[d.EvidenceID] = struct{ set, context string }{d.CandidateSetID, d.ContextID}
		seen[d.ID] = true
	}
	var err error
	var scopeRev int64
	var scopeCompleteness string
	if err = tx.QueryRowContext(ctx, `SELECT revision,last_completeness FROM time_scopes WHERE id=?`, scopeID).Scan(&scopeRev, &scopeCompleteness); err != nil {
		if errors.Is(err, sql.ErrNoRows) || err == nil {
			return ErrConflict
		}
		return errors.New("activitystore: scope read failed")
	}
	if scopeCompleteness != "complete" {
		return ErrConflict
	}
	var exists int
	sameSetVersion := false
	if publication != nil {
		if scopeRev != publication.ScopeRevision {
			return ErrConflict
		}
		if err = sourceCAS(ctx, tx, publication.SourceID, publication.SourceCursor); err != nil {
			return err
		}
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM observations WHERE id=? AND source_id=?`, publication.EvidenceID, publication.SourceID).Scan(&exists); err != nil {
			return errors.New("activitystore: evidence read failed")
		}
		if exists != 1 {
			return ErrConflict
		}
		var version int64
		var oldSet, oldContext, oldCase, oldState, oldDigest string
		var count int
		var owner sql.NullString
		var retired bool
		e := tx.QueryRowContext(ctx, `SELECT version,candidate_set_id,context_id,case_context_id,row_count,source_id,retired,semantic_state,instruction_digest FROM reconciliation_publications WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, publication.ScopeID, publication.EvidenceID, publication.AlgorithmVersion, publication.ModelID, publication.PromptVersion).Scan(&version, &oldSet, &oldContext, &oldCase, &count, &owner, &retired, &oldState, &oldDigest)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return errors.New("activitystore: candidate set read failed")
		}
		if owner.Valid && owner.String != publication.SourceID || retired && version != publication.ExpectedVersion {
			return ErrConflict
		}
		state := publication.SemanticState
		if state == "" {
			state = "legacy_unknown"
		}
		sameSetVersion = !retired && version > 0 && version == publication.ExpectedVersion && oldSet == publication.CandidateSetID && oldContext == publication.ContextID && oldCase == publication.CaseContextID && count == len(decisions) && oldState == state && oldDigest == publication.InstructionDigest
		if version != publication.ExpectedVersion {
			if version != publication.ExpectedVersion+1 || oldSet != publication.CandidateSetID || oldContext != publication.ContextID || oldCase != publication.CaseContextID || count != len(decisions) || oldState != state || oldDigest != publication.InstructionDigest {
				return ErrConflict
			}
		} else if version == 0 {
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, publication.ScopeID, publication.EvidenceID, publication.AlgorithmVersion, publication.ModelID, publication.PromptVersion).Scan(&count); err != nil {
				return errors.New("activitystore: prior candidate set read failed")
			}
			if count != 0 {
				return ErrConflict
			}
		}
	} else {
		// Legacy batches cannot attest a full set or supersession version.
		for _, d := range decisions {
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_publications WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, d.ScopeID, d.EvidenceID, d.AlgorithmVersion, d.ModelID, d.PromptVersion).Scan(&exists); err != nil {
				return errors.New("activitystore: candidate set read failed")
			}
			if exists != 0 {
				return ErrConflict
			}
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=? AND (candidate_set_id<>? OR context_id<>?)`, d.ScopeID, d.EvidenceID, d.AlgorithmVersion, d.ModelID, d.PromptVersion, d.CandidateSetID, d.ContextID).Scan(&exists); err != nil {
				return errors.New("activitystore: candidate context read failed")
			}
			if exists != 0 {
				return ErrConflict
			}
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=? AND candidate_id=? AND id<>?`, d.ScopeID, d.EvidenceID, d.AlgorithmVersion, d.ModelID, d.PromptVersion, d.CandidateID, d.ID).Scan(&exists); err != nil {
				return errors.New("activitystore: candidate identity read failed")
			}
			if exists != 0 {
				return ErrConflict
			}
		}
	}
	if invalidationID > 0 {
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM time_invalidations WHERE id=? AND scope_id=?`, invalidationID, scopeID).Scan(&exists); err != nil {
			return errors.New("activitystore: invalidation read failed")
		}
		if exists != 1 && len(decisions) == 0 {
			return ErrConflict
		}
	}
	hasInvalidation := exists == 1
	if invalidationID > 0 && !hasInvalidation && !allowReplay {
		return ErrConflict
	}
	allReplayed := len(decisions) > 0
	type prepared struct {
		d      ReconciliationDecision
		links  map[string]int64
		replay bool
	}
	items := make([]prepared, 0, len(decisions))
	for _, d := range decisions {
		if d.ScopeRevision != scopeRev {
			return ErrConflict
		}
		if d.OverrideContextID != "" {
			var choice string
			e := tx.QueryRowContext(ctx, `SELECT choice_id FROM attribution_overrides WHERE context_id=? AND candidate_id=?`, d.OverrideContextID, d.CandidateID).Scan(&choice)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return errors.New("activitystore: manual choice read failed")
			}
			if choice != d.OverrideChoiceID {
				return ErrConflict
			}
		}
		if err = sourceCAS(ctx, tx, d.SourceID, d.SourceCursor); err != nil {
			return err
		}
		var taskRev int64
		if err = tx.QueryRowContext(ctx, `SELECT revision FROM attribution_tasks WHERE id=?`, d.TaskID).Scan(&taskRev); errors.Is(err, sql.ErrNoRows) || err == nil && taskRev != d.TaskRevision {
			return ErrConflict
		} else if err != nil {
			return errors.New("activitystore: task read failed")
		}
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM observations WHERE id=? AND source_id=?`, d.EvidenceID, d.SourceID).Scan(&exists); err != nil {
			return errors.New("activitystore: evidence read failed")
		}
		if exists != 1 {
			return ErrConflict
		}
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM `+authorizedTaskIDs+` WHERE scope_id=? AND task_id=?`, scopeID, d.TaskID).Scan(&exists); err != nil {
			return errors.New("activitystore: time evidence read failed")
		}
		if exists == 0 {
			return ErrConflict
		}
		if d.InvocationID != "" {
			invocationContext := d.ContextID
			if d.InvocationContextID != "" {
				if d.InvocationContextID != s.ReconciliationInvocationContext(d) {
					return ErrConflict
				}
				invocationContext = d.InvocationContextID
			}
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM attribution_usage WHERE id=? AND context_id=? AND model_id=? AND prompt_version=?`, d.InvocationID, invocationContext, d.ModelID, d.PromptVersion).Scan(&exists); err != nil {
				return errors.New("activitystore: invocation read failed")
			}
			if exists != 1 {
				return ErrConflict
			}
		}
		links := make(map[string]int64, len(d.Links))
		for _, v := range d.Links {
			var revision int64
			if err = tx.QueryRowContext(ctx, `SELECT t.revision FROM attribution_tasks t WHERE t.id=? AND EXISTS (SELECT 1 FROM `+authorizedTaskIDs+` te WHERE te.scope_id=? AND te.task_id=t.id)`, v, scopeID).Scan(&revision); errors.Is(err, sql.ErrNoRows) {
				return ErrConflict
			} else if err != nil {
				return errors.New("activitystore: link task read failed")
			}
			links[v] = revision
		}
		replay, e := reconciliationReplay(ctx, tx, d, links)
		if e != nil {
			return e
		}
		if !replay {
			allReplayed = false
		}
		items = append(items, prepared{d, links, replay})
	}
	if invalidationID > 0 && !hasInvalidation && !allReplayed {
		return ErrConflict
	}
	if publication != nil {
		var version int64
		if err = tx.QueryRowContext(ctx, `SELECT version FROM reconciliation_publications WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, publication.ScopeID, publication.EvidenceID, publication.AlgorithmVersion, publication.ModelID, publication.PromptVersion).Scan(&version); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return errors.New("activitystore: candidate set read failed")
		}
		if version == publication.ExpectedVersion+1 {
			if len(decisions) > 0 && !allReplayed {
				return ErrConflict
			}
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, publication.ScopeID, publication.EvidenceID, publication.AlgorithmVersion, publication.ModelID, publication.PromptVersion).Scan(&exists); err != nil || exists != len(decisions) {
				return ErrConflict
			}
			return nil
		}
		if sameSetVersion && (len(decisions) == 0 || allReplayed) {
			if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_decisions WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, publication.ScopeID, publication.EvidenceID, publication.AlgorithmVersion, publication.ModelID, publication.PromptVersion).Scan(&exists); err != nil {
				return errors.New("activitystore: candidate set read failed")
			}
			if exists == len(decisions) {
				return nil
			}
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM reconciliation_decisions WHERE scope_id=? AND evidence_id=? AND algorithm_version=? AND model_id=? AND prompt_version=?`, publication.ScopeID, publication.EvidenceID, publication.AlgorithmVersion, publication.ModelID, publication.PromptVersion); err != nil {
			return errors.New("activitystore: candidate set removal failed")
		}
		state := publication.SemanticState
		if state == "" {
			state = "legacy_unknown"
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO reconciliation_publications(scope_id,evidence_id,algorithm_version,model_id,prompt_version,version,candidate_set_id,context_id,case_context_id,row_count,source_id,semantic_state,instruction_digest,review_digest,local_disposition,reviewed_ms) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(scope_id,evidence_id,algorithm_version,model_id,prompt_version) DO UPDATE SET version=excluded.version,candidate_set_id=excluded.candidate_set_id,context_id=excluded.context_id,case_context_id=excluded.case_context_id,row_count=excluded.row_count,source_id=excluded.source_id,semantic_state=excluded.semantic_state,instruction_digest=excluded.instruction_digest,review_digest=excluded.review_digest,local_disposition=excluded.local_disposition,reviewed_ms=excluded.reviewed_ms,retired=0`, publication.ScopeID, publication.EvidenceID, publication.AlgorithmVersion, publication.ModelID, publication.PromptVersion, publication.ExpectedVersion+1, publication.CandidateSetID, publication.ContextID, publication.CaseContextID, len(decisions), publication.SourceID, state, publication.InstructionDigest, publication.ReviewDigest, publication.LocalDisposition, publication.ReviewedMS); err != nil {
			return errors.New("activitystore: candidate set version write failed")
		}
	}
	for _, item := range items {
		d := item.d
		// A newly prepared candidate set is authoritative for this evidence.
		// A removed task has no replacement row, so pair-only supersession
		// would leave its former decision visible. Preserve manual overrides
		// and usage, but remove obsolete derived rows within this transaction.
		if publication == nil {
			if _, err = tx.ExecContext(ctx, `DELETE FROM reconciliation_decisions WHERE evidence_id=? AND scope_id=? AND algorithm_version=? AND model_id=? AND prompt_version=? AND (candidate_set_id<>? OR context_id<>?)`, d.EvidenceID, d.ScopeID, d.AlgorithmVersion, d.ModelID, d.PromptVersion, d.CandidateSetID, d.ContextID); err != nil {
				return errors.New("activitystore: obsolete candidate removal failed")
			}
		}
		if item.replay && publication == nil {
			continue
		}
		if publication == nil {
			if _, err = tx.ExecContext(ctx, `DELETE FROM reconciliation_decisions WHERE evidence_id=? AND scope_id=? AND task_id=? AND algorithm_version=? AND model_id=? AND prompt_version=? AND id<>?`, d.EvidenceID, d.ScopeID, d.TaskID, d.AlgorithmVersion, d.ModelID, d.PromptVersion, d.ID); err != nil {
				return errors.New("activitystore: superseded decision removal failed")
			}
		}
		var invocation any
		if d.InvocationID != "" {
			invocation = d.InvocationID
		}
		state := d.SemanticState
		if state == "" {
			state = "legacy_unknown"
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO reconciliation_decisions(id,evidence_id,context_id,task_id,candidate_id,candidate_set_id,model_id,prompt_version,algorithm_version,task_revision,scope_id,scope_revision,source_id,source_generation,source_offset,source_fingerprint,source_status,source_size,source_identity,category,outcome,invocation_id,semantic_state) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, d.ID, d.EvidenceID, d.ContextID, d.TaskID, d.CandidateID, d.CandidateSetID, d.ModelID, d.PromptVersion, d.AlgorithmVersion, d.TaskRevision, d.ScopeID, d.ScopeRevision, d.SourceID, d.SourceCursor.Generation, d.SourceCursor.Offset, d.SourceCursor.Fingerprint, d.SourceCursor.Status, d.SourceCursor.SourceSize, d.SourceCursor.SourceIdentity, d.Category, d.Outcome, invocation, state); err != nil {
			return ErrConflict
		}
		for _, v := range d.Links {
			if _, err = tx.ExecContext(ctx, `INSERT INTO reconciliation_links(decision_id,task_id,task_revision) VALUES(?,?,?)`, d.ID, v, item.links[v]); err != nil {
				return errors.New("activitystore: link write failed")
			}
		}
	}
	if invalidationID > 0 && hasInvalidation {
		result, e := tx.ExecContext(ctx, `DELETE FROM time_invalidations WHERE id=? AND scope_id=?`, invalidationID, scopeID)
		if e != nil {
			return errors.New("activitystore: invalidation consume failed")
		}
		n, e := result.RowsAffected()
		if e != nil || n != 1 {
			return ErrConflict
		}
	}
	return nil
}

const reconciliationColumns = `d.id,d.evidence_id,d.context_id,d.task_id,d.candidate_id,d.candidate_set_id,d.model_id,d.prompt_version,d.algorithm_version,d.task_revision,d.scope_id,d.scope_revision,d.source_id,d.source_generation,d.source_offset,d.source_fingerprint,d.source_status,d.source_size,d.source_identity,d.category,d.outcome,d.invocation_id,d.semantic_state`

// ReconciliationSemanticState reads a durable instruction verdict without
// inferring a semantic reason from older abstained candidate rows. An empty
// result means that this context has not been evaluated.
func (s *Store) ReconciliationSemanticState(ctx context.Context, scopeID, evidenceID, contextID string) (string, error) {
	if !digest(scopeID) || !digest(evidenceID) || !digest(contextID) {
		return "", errors.New("activitystore: invalid semantic state key")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.semantic_state FROM reconciliation_publications p JOIN observations o ON o.id=p.evidence_id AND o.source_id=p.source_id JOIN sources so ON so.source_id=p.source_id AND so.status='complete' JOIN time_scopes sc ON sc.id=p.scope_id AND sc.last_completeness='complete' WHERE p.scope_id=? AND p.evidence_id=? AND p.context_id=? AND p.retired=0`, scopeID, evidenceID, contextID)
	if err != nil {
		return "", err
	}
	state := ""
	for rows.Next() {
		var current string
		if err := rows.Scan(&current); err != nil {
			rows.Close()
			return "", err
		}
		if state != "" && state != current {
			rows.Close()
			return "", ErrConflict
		}
		state = current
	}
	err = rows.Err()
	rows.Close()
	if err != nil || state != "" {
		return state, err
	}
	// Pre-versioned historical decisions cannot recover unrelated versus
	// unresolved. Their explicit legacy_unknown marker still distinguishes a
	// prior decision from an instruction that has never been evaluated.
	rows, err = s.db.QueryContext(ctx, `SELECT DISTINCT d.semantic_state FROM reconciliation_decisions d JOIN observations o ON o.id=d.evidence_id AND o.source_id=d.source_id JOIN sources so ON so.source_id=d.source_id AND so.generation=d.source_generation AND so.offset=d.source_offset AND so.fingerprint=d.source_fingerprint AND so.status=d.source_status AND so.source_size=d.source_size AND so.source_identity=d.source_identity JOIN time_scopes sc ON sc.id=d.scope_id AND sc.revision=d.scope_revision AND sc.last_completeness='complete' JOIN attribution_tasks t ON t.id=d.task_id AND t.revision=d.task_revision WHERE d.scope_id=? AND d.evidence_id=? AND d.context_id=? AND NOT EXISTS (SELECT 1 FROM reconciliation_publications p WHERE p.scope_id=d.scope_id AND p.evidence_id=d.evidence_id AND p.algorithm_version=d.algorithm_version AND p.model_id=d.model_id AND p.prompt_version=d.prompt_version)`, scopeID, evidenceID, contextID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var current string
		if err := rows.Scan(&current); err != nil {
			return "", err
		}
		if state != "" && state != current {
			return "", ErrConflict
		}
		state = current
	}
	return state, rows.Err()
}

func readReconciliationRow(rows *sql.Rows) (ReconciliationDecision, error) {
	var d ReconciliationDecision
	var invocation sql.NullString
	err := rows.Scan(&d.ID, &d.EvidenceID, &d.ContextID, &d.TaskID, &d.CandidateID, &d.CandidateSetID, &d.ModelID, &d.PromptVersion, &d.AlgorithmVersion, &d.TaskRevision, &d.ScopeID, &d.ScopeRevision, &d.SourceID, &d.SourceCursor.Generation, &d.SourceCursor.Offset, &d.SourceCursor.Fingerprint, &d.SourceCursor.Status, &d.SourceCursor.SourceSize, &d.SourceCursor.SourceIdentity, &d.Category, &d.Outcome, &invocation, &d.SemanticState)
	d.InvocationID = invocation.String
	return d, err
}

func reconciliationLinks(ctx context.Context, tx *sql.Tx, id string) (map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT task_id,task_revision FROM reconciliation_links WHERE decision_id=?`, id)
	if err != nil {
		return nil, errors.New("activitystore: link read failed")
	}
	defer rows.Close()
	links := map[string]int64{}
	for rows.Next() {
		var id string
		var rev int64
		if err := rows.Scan(&id, &rev); err != nil {
			return nil, errors.New("activitystore: link read failed")
		}
		links[id] = rev
	}
	if rows.Err() != nil {
		return nil, errors.New("activitystore: link read failed")
	}
	return links, nil
}

func reconciliationReplay(ctx context.Context, tx *sql.Tx, want ReconciliationDecision, links map[string]int64) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+reconciliationColumns+` FROM reconciliation_decisions d WHERE d.id=?`, want.ID)
	if err != nil {
		return false, errors.New("activitystore: reconciliation read failed")
	}
	var got ReconciliationDecision
	if rows.Next() {
		got, err = readReconciliationRow(rows)
	}
	rowErr := rows.Err()
	rows.Close()
	if err != nil || rowErr != nil {
		return false, errors.New("activitystore: reconciliation read failed")
	}
	if got.ID == "" {
		return false, nil
	}
	want.Links = nil
	want.InvocationContextID = ""
	want.OverrideContextID, want.OverrideChoiceID = "", ""
	if want.SemanticState == "" {
		want.SemanticState = "legacy_unknown"
	}
	if !reflect.DeepEqual(got, want) {
		return false, ErrConflict
	}
	stored, err := reconciliationLinks(ctx, tx, want.ID)
	if err != nil {
		return false, err
	}
	if len(stored) != len(links) {
		return false, ErrConflict
	}
	for id, rev := range links {
		if stored[id] != rev {
			return false, ErrConflict
		}
	}
	return true, nil
}

// ListReconciliationDecisions returns current, source-live rows only. AtLimit
// signals that more rows exist beyond the bounded result.
func (s *Store) ListReconciliationDecisions(ctx context.Context, scopeID string, n int) ([]ReconciliationDecision, bool, error) {
	if !digest(scopeID) || !limit(n) {
		return nil, false, errors.New("activitystore: invalid reconciliation list")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, errors.New("activitystore: reconciliation begin failed")
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT `+reconciliationColumns+` FROM reconciliation_decisions d JOIN attribution_tasks t ON t.id=d.task_id AND t.revision=d.task_revision JOIN time_scopes sc ON sc.id=d.scope_id AND sc.revision=d.scope_revision AND sc.last_completeness='complete' JOIN sources so ON so.source_id=d.source_id AND so.generation=d.source_generation AND so.offset=d.source_offset AND so.fingerprint=d.source_fingerprint AND so.status=d.source_status AND so.source_size=d.source_size AND so.source_identity=d.source_identity JOIN observations o ON o.id=d.evidence_id AND o.source_id=d.source_id WHERE d.scope_id=? AND so.status='complete' AND NOT EXISTS (SELECT 1 FROM reconciliation_active_engines a WHERE a.scope_id=d.scope_id AND a.evidence_id=d.evidence_id AND (a.algorithm_version<>d.algorithm_version OR a.model_id<>d.model_id OR a.prompt_version<>d.prompt_version)) AND EXISTS (SELECT 1 FROM `+authorizedTaskIDs+` te WHERE te.scope_id=d.scope_id AND te.task_id=d.task_id) AND NOT EXISTS (SELECT 1 FROM reconciliation_links l WHERE l.decision_id=d.id AND NOT EXISTS (SELECT 1 FROM attribution_tasks lt JOIN `+authorizedTaskIDs+` te ON te.task_id=lt.id AND te.scope_id=d.scope_id WHERE lt.id=l.task_id AND lt.revision=l.task_revision)) ORDER BY d.rowid LIMIT ?`, scopeID, n+1)
	if err != nil {
		return nil, false, errors.New("activitystore: reconciliation read failed")
	}
	result := []ReconciliationDecision{}
	for rows.Next() {
		d, e := readReconciliationRow(rows)
		if e != nil {
			err = e
			break
		}
		result = append(result, d)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, false, errors.New("activitystore: reconciliation read failed")
	}
	atLimit := len(result) > n
	if atLimit {
		result = result[:n]
	}
	for i := range result {
		links, e := reconciliationLinks(ctx, tx, result[i].ID)
		if e != nil {
			return nil, false, e
		}
		for id := range links {
			result[i].Links = append(result[i].Links, id)
		}
		sort.Strings(result[i].Links)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, errors.New("activitystore: reconciliation read failed")
	}
	return result, atLimit, nil
}

// TimeScopeRevision exposes only the keyed revision and latest completeness.
func (s *Store) TimeScopeRevision(ctx context.Context, scopeID string) (int64, bool, error) {
	if !digest(scopeID) {
		return 0, false, errors.New("activitystore: invalid scope")
	}
	var rev int64
	var state string
	err := s.db.QueryRowContext(ctx, `SELECT revision,last_completeness FROM time_scopes WHERE id=?`, scopeID).Scan(&rev, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, ErrConflict
	}
	if err != nil {
		return 0, false, errors.New("activitystore: scope read failed")
	}
	return rev, state == "complete", nil
}

func reconciliationCompletionFingerprint(ctx context.Context, tx *sql.Tx, s *Store, id string, c CursorState) (string, error) {
	fingerprint := s.ScopedID("reconciliation-completion-cursor", strconv.FormatInt(c.Generation, 10), strconv.FormatInt(c.Offset, 10), c.Fingerprint, c.Status, strconv.FormatInt(c.SourceSize, 10), c.SourceIdentity)
	// Text-only reindexing can invalidate decisions without advancing the
	// source cursor. A completion recorded before that index change is stale.
	rows, err := tx.QueryContext(ctx, `SELECT id,text FROM attribution_activities WHERE source_id=? ORDER BY id`, id)
	if err != nil {
		return "", errors.New("activitystore: acknowledgement index read failed")
	}
	count := 0
	for rows.Next() {
		var activityID, textDigest string
		if err = rows.Scan(&activityID, &textDigest); err != nil {
			break
		}
		count++
		if count > 10000 {
			err = errors.New("activitystore: acknowledgement index limit")
			break
		}
		fingerprint = s.ScopedID("reconciliation-completion-index", fingerprint, activityID, textDigest)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return "", errors.New("activitystore: acknowledgement index read failed")
	}
	// A second source may finish after task context or verified relationships
	// changed. Its completion must not clear the scope queue while the first
	// source still has decisions made against an older task catalog.
	rows, err = tx.QueryContext(ctx, `SELECT id,revision FROM attribution_tasks ORDER BY id`)
	if err != nil {
		return "", errors.New("activitystore: acknowledgement task read failed")
	}
	count = 0
	for rows.Next() {
		var taskID string
		var revision int64
		if err = rows.Scan(&taskID, &revision); err != nil {
			break
		}
		count++
		if count > 10000 {
			err = errors.New("activitystore: acknowledgement task limit")
			break
		}
		fingerprint = s.ScopedID("reconciliation-completion-task", fingerprint, taskID, strconv.FormatInt(revision, 10))
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return "", errors.New("activitystore: acknowledgement task read failed")
	}
	return fingerprint, nil
}

// SourceMatchingFingerprint binds a complete source cursor to its keyed
// lexical index and task revisions in one read transaction. A cursor alone
// cannot authorize skipping a prior matching run after a text-only reindex.
func (s *Store) SourceMatchingFingerprint(ctx context.Context, sourceID string, expected CursorState) (string, error) {
	if !digest(sourceID) || expected.Status != "complete" || !digest(expected.Fingerprint) {
		return "", ErrConflict
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", errors.New("activitystore: matching fingerprint begin failed")
	}
	defer tx.Rollback()
	if err = sourceCAS(ctx, tx, sourceID, expected); err != nil {
		return "", err
	}
	var sourceType string
	if err = tx.QueryRowContext(ctx, `SELECT type FROM sources WHERE source_id=?`, sourceID).Scan(&sourceType); err != nil {
		return "", errors.New("activitystore: matching source type read failed")
	}
	if expected.Offset != expected.SourceSize && !(sourceType == "sqlite" && expected.Offset == 0) {
		return "", ErrConflict
	}
	return reconciliationCompletionFingerprint(ctx, tx, s, sourceID, expected)
}

// AckReconciledTimeInvalidations consumes only this scope's queue after a
// complete source sweep. Revision and source CAS prevent acknowledging a new
// import or changed source that raced the reconciliation.
func (s *Store) AckReconciledTimeInvalidations(ctx context.Context, scopeID string, revision int64, sourceID string, source CursorState) error {
	if !digest(scopeID) || revision < 1 || !digest(sourceID) || source.Status != "complete" || source.Offset != source.SourceSize || !digest(source.Fingerprint) {
		return errors.New("activitystore: invalid reconciliation acknowledgement")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: acknowledgement begin failed")
	}
	defer tx.Rollback()
	var current int64
	if err = tx.QueryRowContext(ctx, `SELECT revision FROM time_scopes WHERE id=? AND last_completeness='complete'`, scopeID).Scan(&current); errors.Is(err, sql.ErrNoRows) || err == nil && current != revision {
		return ErrConflict
	} else if err != nil {
		return errors.New("activitystore: acknowledgement scope read failed")
	}
	if err = sourceCAS(ctx, tx, sourceID, source); err != nil {
		return err
	}
	// A completion marker is keyed separately from the public sweep cursor.
	// Its source cursor fingerprint and scope revision must both still match at
	// the instant the scope-wide queue is consumed. A partial first source is
	// durable progress, not permission to discard work for another source.
	markerKey := s.ScopedID("reconciliation-source-completion", scopeID, sourceID)
	marker, e := reconciliationCompletionFingerprint(ctx, tx, s, sourceID, source)
	if e != nil {
		return e
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO reconciliation_cursors(scope_id,scope_revision,timestamp_ms,evidence_id) VALUES(?,?,0,?) ON CONFLICT(scope_id) DO UPDATE SET scope_revision=excluded.scope_revision,timestamp_ms=0,evidence_id=excluded.evidence_id WHERE reconciliation_cursors.scope_revision!=excluded.scope_revision OR reconciliation_cursors.evidence_id!=excluded.evidence_id`, markerKey, revision, marker); err != nil {
		return errors.New("activitystore: acknowledgement marker failed")
	}
	rows, e := tx.QueryContext(ctx, `SELECT source_id,generation,offset,fingerprint,status,source_size,source_identity FROM sources`)
	if e != nil {
		return errors.New("activitystore: acknowledgement source read failed")
	}
	type sourceCompletion struct {
		id     string
		cursor CursorState
	}
	var sources []sourceCompletion
	for rows.Next() {
		var v sourceCompletion
		if e = rows.Scan(&v.id, &v.cursor.Generation, &v.cursor.Offset, &v.cursor.Fingerprint, &v.cursor.Status, &v.cursor.SourceSize, &v.cursor.SourceIdentity); e != nil {
			break
		}
		sources = append(sources, v)
		if len(sources) > 10000 {
			e = errors.New("activitystore: acknowledgement source limit")
			break
		}
	}
	if e == nil {
		e = rows.Err()
	}
	rows.Close()
	if e != nil {
		return errors.New("activitystore: acknowledgement source read failed")
	}
	allComplete := true
	for _, v := range sources {
		if v.cursor.Status != "complete" || v.cursor.Offset != v.cursor.SourceSize {
			allComplete = false
			break
		}
		var completed int
		key := s.ScopedID("reconciliation-source-completion", scopeID, v.id)
		fingerprint, e := reconciliationCompletionFingerprint(ctx, tx, s, v.id, v.cursor)
		if e != nil {
			return e
		}
		if e = tx.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_cursors WHERE scope_id=? AND scope_revision=? AND evidence_id=?`, key, revision, fingerprint).Scan(&completed); e != nil {
			return errors.New("activitystore: acknowledgement marker read failed")
		}
		if completed != 1 {
			allComplete = false
			break
		}
	}
	if !allComplete {
		// Preserve this source's completion across CLI process restarts while
		// leaving every pending invalidation untouched.
		if err = tx.Commit(); err != nil {
			return errors.New("activitystore: acknowledgement commit failed")
		}
		return ErrConflict
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM time_invalidations WHERE scope_id=?`, scopeID); err != nil {
		return errors.New("activitystore: acknowledgement failed")
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: acknowledgement commit failed")
	}
	return nil
}

const reconciliationObservationByIDQuery = `SELECT o.id,o.timestamp_ms,o.source_id,o.kind,o.role,s.generation,s.offset,s.fingerprint,s.status,s.source_size,s.source_identity FROM observations o JOIN sources s ON s.source_id=o.source_id WHERE o.id=? AND s.status='complete'`

// ReconciliationObservationByID resolves one live observation through its primary
// key. Missing or non-complete sources do not expose evidence to mapping.
func (s *Store) ReconciliationObservationByID(ctx context.Context, id string) (ReconciliationObservation, bool, error) {
	if !digest(id) {
		return ReconciliationObservation{}, false, errors.New("activitystore: invalid observation ID")
	}
	var v ReconciliationObservation
	err := s.db.QueryRowContext(ctx, reconciliationObservationByIDQuery, id).Scan(&v.ID, &v.TimestampMS, &v.SourceID, &v.Kind, &v.Role, &v.SourceCursor.Generation, &v.SourceCursor.Offset, &v.SourceCursor.Fingerprint, &v.SourceCursor.Status, &v.SourceCursor.SourceSize, &v.SourceCursor.SourceIdentity)
	if errors.Is(err, sql.ErrNoRows) {
		return ReconciliationObservation{}, false, nil
	}
	if err != nil {
		return ReconciliationObservation{}, false, errors.New("activitystore: observation lookup failed")
	}
	return v, true, nil
}

// ListReconciliationObservations is a bounded keyset scan over live complete
// sources. Timestamp and opaque ID together avoid skipped same-ms evidence.
func (s *Store) ListReconciliationObservations(ctx context.Context, afterStamp int64, afterID string, n int) ([]ReconciliationObservation, error) {
	if afterStamp < 0 || afterID != "" && !digest(afterID) || !limit(n) {
		return nil, errors.New("activitystore: invalid observation scan")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.timestamp_ms,o.source_id,o.kind,o.role,s.generation,s.offset,s.fingerprint,s.status,s.source_size,s.source_identity FROM observations o JOIN sources s ON s.source_id=o.source_id WHERE (o.timestamp_ms,o.id)>(?,?) AND s.status='complete' ORDER BY o.timestamp_ms,o.id LIMIT ?`, afterStamp, afterID, n)
	if err != nil {
		return nil, errors.New("activitystore: observation scan failed")
	}
	defer rows.Close()
	result := []ReconciliationObservation{}
	for rows.Next() {
		var v ReconciliationObservation
		if err = rows.Scan(&v.ID, &v.TimestampMS, &v.SourceID, &v.Kind, &v.Role, &v.SourceCursor.Generation, &v.SourceCursor.Offset, &v.SourceCursor.Fingerprint, &v.SourceCursor.Status, &v.SourceCursor.SourceSize, &v.SourceCursor.SourceIdentity); err != nil {
			return nil, errors.New("activitystore: observation scan failed")
		}
		result = append(result, v)
	}
	if rows.Err() != nil {
		return nil, errors.New("activitystore: observation scan failed")
	}
	return result, nil
}

// ReconciliationDecision returns only a still-valid exact cache key. Manual
// candidate overrides remain independent and are never inferred from this cache.
func (s *Store) ReconciliationDecision(ctx context.Context, key ReconciliationDecision) (ReconciliationDecision, bool, error) {
	if !digest(key.EvidenceID) || !digest(key.ContextID) || !digest(key.TaskID) || !digest(key.CandidateID) || !digest(key.CandidateSetID) || !validLabel(key.ModelID) || !validLabel(key.PromptVersion) || !validLabel(key.AlgorithmVersion) || !digest(key.ScopeID) || !digest(key.SourceID) || key.TaskRevision < 1 || key.ScopeRevision < 0 || key.SourceCursor.Generation < 1 || !digest(key.SourceCursor.Fingerprint) || key.SourceCursor.SourceIdentity != "" && !digest(key.SourceCursor.SourceIdentity) {
		return ReconciliationDecision{}, false, errors.New("activitystore: invalid reconciliation key")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ReconciliationDecision{}, false, errors.New("activitystore: reconciliation begin failed")
	}
	defer tx.Rollback()
	var d ReconciliationDecision
	var invocation sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT d.id,d.category,d.outcome,d.invocation_id FROM reconciliation_decisions d JOIN attribution_tasks t ON t.id=d.task_id AND t.revision=d.task_revision JOIN time_scopes sc ON sc.id=d.scope_id AND sc.revision=d.scope_revision AND sc.last_completeness='complete' JOIN sources so ON so.source_id=d.source_id AND so.generation=d.source_generation AND so.offset=d.source_offset AND so.fingerprint=d.source_fingerprint AND so.status=d.source_status AND so.source_size=d.source_size AND so.source_identity=d.source_identity JOIN observations o ON o.id=d.evidence_id AND o.source_id=d.source_id WHERE d.evidence_id=? AND d.context_id=? AND d.task_id=? AND d.candidate_id=? AND d.candidate_set_id=? AND d.model_id=? AND d.prompt_version=? AND d.algorithm_version=? AND d.task_revision=? AND d.scope_id=? AND d.source_id=? AND d.scope_revision=? AND d.source_generation=? AND d.source_offset=? AND d.source_fingerprint=? AND d.source_status=? AND d.source_size=? AND d.source_identity=? AND EXISTS (SELECT 1 FROM `+authorizedTaskIDs+` te WHERE te.scope_id=d.scope_id AND te.task_id=d.task_id) AND NOT EXISTS (SELECT 1 FROM reconciliation_links l WHERE l.decision_id=d.id AND NOT EXISTS (SELECT 1 FROM attribution_tasks lt JOIN `+authorizedTaskIDs+` te ON te.task_id=lt.id AND te.scope_id=d.scope_id WHERE lt.id=l.task_id AND lt.revision=l.task_revision)) ORDER BY d.rowid DESC LIMIT 1`, key.EvidenceID, key.ContextID, key.TaskID, key.CandidateID, key.CandidateSetID, key.ModelID, key.PromptVersion, key.AlgorithmVersion, key.TaskRevision, key.ScopeID, key.SourceID, key.ScopeRevision, key.SourceCursor.Generation, key.SourceCursor.Offset, key.SourceCursor.Fingerprint, key.SourceCursor.Status, key.SourceCursor.SourceSize, key.SourceCursor.SourceIdentity).Scan(&d.ID, &d.Category, &d.Outcome, &invocation)
	if errors.Is(err, sql.ErrNoRows) {
		return ReconciliationDecision{}, false, nil
	}
	if err != nil {
		return ReconciliationDecision{}, false, errors.New("activitystore: reconciliation read failed")
	}
	d.EvidenceID = key.EvidenceID
	d.ContextID = key.ContextID
	d.TaskID = key.TaskID
	d.CandidateID = key.CandidateID
	d.CandidateSetID = key.CandidateSetID
	d.ModelID = key.ModelID
	d.PromptVersion = key.PromptVersion
	d.AlgorithmVersion = key.AlgorithmVersion
	d.TaskRevision = key.TaskRevision
	d.ScopeID = key.ScopeID
	d.ScopeRevision = key.ScopeRevision
	d.SourceID = key.SourceID
	d.SourceCursor = key.SourceCursor
	d.InvocationID = invocation.String
	rows, err := tx.QueryContext(ctx, `SELECT task_id FROM reconciliation_links WHERE decision_id=? ORDER BY task_id`, d.ID)
	if err != nil {
		return ReconciliationDecision{}, false, errors.New("activitystore: link read failed")
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		d.Links = append(d.Links, id)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return ReconciliationDecision{}, false, errors.New("activitystore: link read failed")
	}
	if err = tx.Commit(); err != nil {
		return ReconciliationDecision{}, false, errors.New("activitystore: reconciliation read failed")
	}
	return d, true, nil
}

// ReconciliationIntervals reads only the imported task intervals active at one
// native observation timestamp. It does not cap or duplicate observations at
// that timestamp; the caller paginates them independently by (time, keyed ID).
func (s *Store) ReconciliationIntervals(ctx context.Context, scopeID string, timestampMS int64, n int) ([]ReconciliationTimeEntry, error) {
	if !digest(scopeID) || timestampMS < 0 || !limit(n) {
		return nil, errors.New("activitystore: invalid interval query")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,task_id,start_ms,end_ms FROM time_entries WHERE scope_id=? AND start_ms<=? AND end_ms>? ORDER BY start_ms,id LIMIT ?`, scopeID, timestampMS, timestampMS, n+1)
	if err != nil {
		return nil, errors.New("activitystore: interval read failed")
	}
	defer rows.Close()
	items := []ReconciliationTimeEntry{}
	for rows.Next() {
		var entry ReconciliationTimeEntry
		if err := rows.Scan(&entry.ID, &entry.TaskID, &entry.StartMS, &entry.EndMS); err != nil {
			return nil, errors.New("activitystore: interval read failed")
		}
		items = append(items, entry)
	}
	if rows.Err() != nil {
		return nil, errors.New("activitystore: interval read failed")
	}
	if len(items) > n {
		return nil, ErrConflict
	}
	return items, nil
}

// ReconciliationEvidence reads one half-open window in one read transaction.
// Both opposing time ranges are index-ordered and capped at limit+1; an
// unbounded historical side fails closed rather than returning incomplete work.
func (s *Store) ReconciliationEvidence(ctx context.Context, scopeID string, start, end int64, n int) ([]ReconciliationObservation, []ReconciliationTimeEntry, error) {
	if !digest(scopeID) || start < 0 || end <= start || !limit(n) {
		return nil, nil, errors.New("activitystore: invalid evidence window")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, errors.New("activitystore: evidence begin failed")
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT id,timestamp_ms FROM observations WHERE timestamp_ms>=? AND timestamp_ms<? ORDER BY timestamp_ms,id LIMIT ?`, start, end, n+1)
	if err != nil {
		return nil, nil, errors.New("activitystore: observations read failed")
	}
	obs := []ReconciliationObservation{}
	for rows.Next() {
		var v ReconciliationObservation
		if err = rows.Scan(&v.ID, &v.TimestampMS); err != nil {
			break
		}
		obs = append(obs, v)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, nil, errors.New("activitystore: observations read failed")
	}
	if len(obs) > n {
		return nil, nil, ErrConflict
	}
	// Probe the recent/end side first, falling back to the old/start side.
	var entries []ReconciliationTimeEntry
	complete := false
	for side, query := range []string{`SELECT id,task_id,start_ms,end_ms FROM time_entries WHERE scope_id=? AND end_ms>? ORDER BY end_ms,id LIMIT ?`, `SELECT id,task_id,start_ms,end_ms FROM time_entries WHERE scope_id=? AND start_ms<? ORDER BY start_ms DESC,id DESC LIMIT ?`} {
		boundary := start
		if side == 1 {
			boundary = end
			entries = nil
		}
		rows, err = tx.QueryContext(ctx, query, scopeID, boundary, n+1)
		if err != nil {
			return nil, nil, errors.New("activitystore: time evidence read failed")
		}
		scanned := 0
		for rows.Next() {
			var v ReconciliationTimeEntry
			if err = rows.Scan(&v.ID, &v.TaskID, &v.StartMS, &v.EndMS); err != nil {
				break
			}
			scanned++
			if v.StartMS < end && v.EndMS > start {
				entries = append(entries, v)
			}
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return nil, nil, errors.New("activitystore: time evidence read failed")
		}
		if scanned <= n {
			complete = true
			break
		}
	}
	if !complete {
		return nil, nil, ErrConflict
	}
	if err = tx.Commit(); err != nil {
		return nil, nil, errors.New("activitystore: evidence read failed")
	}
	return obs, entries, nil
}

// AutomaticCompletion uses a separate keyed reconciliation cursor domain. The
// caller supplies the digest of its exact completed input; even an empty offer
// set gets a durable row, but a restored older DB has no row and cannot skip.
func (s *Store) AutomaticCompletion(ctx context.Context, marker string) (bool, error) {
	if !digest(marker) {
		return false, errors.New("activitystore: invalid automatic completion")
	}
	key := s.ScopedID("automatic-matching-completion-v1", marker)
	var found int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM reconciliation_cursors WHERE scope_id=? AND scope_revision=0 AND timestamp_ms=0 AND evidence_id=?`, key, key).Scan(&found); err != nil {
		return false, errors.New("activitystore: automatic completion read failed")
	}
	return found == 1, nil
}

// CommitAutomaticCompletion is called only after successful publication. An
// identical retry is harmless; no ordinary reconciliation cursor is touched.
func (s *Store) CommitAutomaticCompletion(ctx context.Context, marker string) error {
	if !digest(marker) {
		return errors.New("activitystore: invalid automatic completion")
	}
	key := s.ScopedID("automatic-matching-completion-v1", marker)
	if _, err := s.db.ExecContext(ctx, `INSERT INTO reconciliation_cursors(scope_id,scope_revision,timestamp_ms,evidence_id) VALUES(?,0,0,?) ON CONFLICT(scope_id) DO NOTHING`, key, key); err != nil {
		return errors.New("activitystore: automatic completion write failed")
	}
	ok, err := s.AutomaticCompletion(ctx, marker)
	if err != nil {
		return err
	}
	if !ok {
		return ErrConflict
	}
	return nil
}

// ReconciliationCursor is a scoped, revisioned keyset position. The pair
// (TimestampMS,EvidenceID) is ordered by idx_observations_time; a timestamp
// alone would skip evidence sharing that millisecond.
type ReconciliationCursor struct {
	ScopeID       string `json:"-"`
	ScopeRevision int64  `json:"-"`
	TimestampMS   int64  `json:"-"`
	EvidenceID    string `json:"-"`
}

func (s *Store) ReadReconciliationCursor(ctx context.Context, scopeID string) (ReconciliationCursor, bool, error) {
	if !digest(scopeID) {
		return ReconciliationCursor{}, false, errors.New("activitystore: invalid cursor scope")
	}
	var v ReconciliationCursor
	err := s.db.QueryRowContext(ctx, `SELECT scope_id,scope_revision,timestamp_ms,evidence_id FROM reconciliation_cursors WHERE scope_id=?`, scopeID).Scan(&v.ScopeID, &v.ScopeRevision, &v.TimestampMS, &v.EvidenceID)
	if errors.Is(err, sql.ErrNoRows) {
		return ReconciliationCursor{}, false, nil
	}
	if err != nil {
		return ReconciliationCursor{}, false, errors.New("activitystore: reconciliation cursor read failed")
	}
	return v, true, nil
}

// AdvanceReconciliationCursor CASes the exact prior position in one write
// transaction. A newer time revision permits reset, never stale advancement.
// Consume time invalidations separately with SaveReconciliationDecision.
func (s *Store) AdvanceReconciliationCursor(ctx context.Context, expected *ReconciliationCursor, next ReconciliationCursor) error {
	if !digest(next.ScopeID) || !digest(next.EvidenceID) || next.ScopeRevision < 0 || next.TimestampMS < 0 || expected != nil && (!digest(expected.ScopeID) || !digest(expected.EvidenceID) || expected.ScopeID != next.ScopeID) {
		return errors.New("activitystore: invalid reconciliation cursor")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return errors.New("activitystore: cursor begin failed")
	}
	defer tx.Rollback()
	var scopeRevision int64
	if err = tx.QueryRowContext(ctx, `SELECT revision FROM time_scopes WHERE id=?`, next.ScopeID).Scan(&scopeRevision); errors.Is(err, sql.ErrNoRows) || err == nil && scopeRevision != next.ScopeRevision {
		return ErrConflict
	}
	if err != nil {
		return errors.New("activitystore: cursor scope read failed")
	}
	var exists int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM observations WHERE id=? AND timestamp_ms=?`, next.EvidenceID, next.TimestampMS).Scan(&exists); err != nil {
		return errors.New("activitystore: cursor evidence read failed")
	}
	if exists != 1 {
		return ErrConflict
	}
	if expected == nil {
		if _, err = tx.ExecContext(ctx, `INSERT INTO reconciliation_cursors(scope_id,scope_revision,timestamp_ms,evidence_id) VALUES(?,?,?,?)`, next.ScopeID, next.ScopeRevision, next.TimestampMS, next.EvidenceID); err != nil {
			return ErrConflict
		}
	} else {
		if next.ScopeRevision < expected.ScopeRevision || next.ScopeRevision == expected.ScopeRevision && (next.TimestampMS < expected.TimestampMS || next.TimestampMS == expected.TimestampMS && next.EvidenceID <= expected.EvidenceID) {
			return ErrConflict
		}
		result, e := tx.ExecContext(ctx, `UPDATE reconciliation_cursors SET scope_revision=?,timestamp_ms=?,evidence_id=? WHERE scope_id=? AND scope_revision=? AND timestamp_ms=? AND evidence_id=?`, next.ScopeRevision, next.TimestampMS, next.EvidenceID, expected.ScopeID, expected.ScopeRevision, expected.TimestampMS, expected.EvidenceID)
		if e != nil {
			return errors.New("activitystore: cursor write failed")
		}
		n, e := result.RowsAffected()
		if e != nil || n != 1 {
			return ErrConflict
		}
	}
	if err = tx.Commit(); err != nil {
		return errors.New("activitystore: cursor commit failed")
	}
	return nil
}

// ReplayOwner returns the publication which owns an automatic request.
// A stored response alone has no authority to resurrect a retired request,
// override a human choice or replace independent work on another task.
func (s *Store) ReplayOwner(ctx context.Context, k ReconciliationCandidateSet) (int64, string, bool) {
	var v int64
	var original string
	err := s.db.QueryRowContext(ctx, `SELECT p.version,p.context_id FROM reconciliation_publications p
 JOIN observations o ON o.id=p.evidence_id AND o.source_id=p.source_id AND o.role='user'
 WHERE p.evidence_id=? AND p.source_id=? AND p.scope_id=? AND p.algorithm_version=? AND p.model_id=? AND p.prompt_version=?
 AND p.retired=0 AND p.row_count>0
 AND (p.context_id=? OR NOT EXISTS(
   SELECT 1 FROM reconciliation_decisions d JOIN reconciliation_links l ON l.decision_id=d.id
   WHERE d.evidence_id=p.evidence_id AND d.source_id=p.source_id AND d.scope_id=p.scope_id
   AND d.context_id=p.context_id AND d.candidate_set_id=p.candidate_set_id))
 AND NOT EXISTS(SELECT 1 FROM manual_decisions m WHERE m.obs_id=p.evidence_id)
 AND NOT EXISTS(SELECT 1 FROM attribution_overrides a WHERE a.context_id=?)`, k.EvidenceID, k.SourceID, k.ScopeID, k.AlgorithmVersion, k.ModelID, k.PromptVersion, k.ContextID, s.ScopedID("port-override-v4", k.ScopeID, k.EvidenceID)).Scan(&v, &original)
	return v, original, err == nil
}
