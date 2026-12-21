package activitystore

import (
	"context"
	"database/sql"
	"errors"
)

// Resume only a single unclosed source-owned turn at the exact prior
// generation. Apply's compare-and-swap protects the subsequent batch.
func (s *Store) OpenWireTurn(ctx context.Context, source string, c CursorState) (Turn, error) {
	var t Turn
	rows, e := s.db.QueryContext(ctx, `SELECT t.id,t.session_id,t.started_ms FROM source_turns x
 JOIN turns t ON t.id=x.turn_id JOIN sources s ON s.source_id=x.source_id
 WHERE s.source_id=? AND s.generation=? AND s.fingerprint=? AND s.harness IN ('kimi','kimi-code')
 AND x.status='active' AND t.ended_ms IS NULL LIMIT 2`, source, c.Generation, c.Fingerprint)
	if e != nil {
		return t, e
	}
	defer rows.Close()
	for rows.Next() {
		if t.ID != "" {
			return Turn{}, ErrConflict
		}
		if e = rows.Scan(&t.ID, &t.SessionID, &t.StartedMS); e != nil {
			return Turn{}, e
		}
		t.Status = "active"
	}
	return t, rows.Err()
}

// Cross-check opaque request identity and body before exporting evidence.
func (s *Store) VerifyGenericRequest(ctx context.Context, id, source, session, turn, body string) error {
	var stamp string
	e := s.db.QueryRowContext(ctx, `SELECT o.node_id FROM observations o JOIN sources s ON s.source_id=o.source_id
 WHERE o.id=? AND o.source_id=? AND o.session_id=? AND coalesce(o.turn_id,'')=? AND o.role='user'
 AND s.harness IN ('kimi','kilocode','crush') AND s.status='complete'`, id, source, session, turn).Scan(&stamp)
	if errors.Is(e, sql.ErrNoRows) || e == nil && stamp != s.ScopedID("generic-body", body) {
		return ErrConflict
	}
	return e
}
