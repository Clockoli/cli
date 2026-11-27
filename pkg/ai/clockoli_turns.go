package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"time"

	"github.com/Clockoli/cli/pkg/log"
)

var ErrUnknownLocalHarness = errors.New("unknown harness")

// LocalTurn contains only explicit Codex lifecycle evidence. Incomplete or
// conflicting boundaries are never turned into a completed time interval.
type LocalTurn struct {
	SessionID string
	TurnID    string
	Start     time.Time
	End       time.Time
	Status    string
}

type lifecycleLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Payload   struct {
		Type   string `json:"type"`
		TurnID string `json:"turn_id"`
	} `json:"payload"`
}

func readLifecycle(ctx context.Context, path string, session codexSessionState, since time.Time) ([]LocalTurn, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 32*1024*1024)
	turns := map[string]LocalTurn{}
	var scanErr error
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var line lifecycleLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			scanErr = errors.Join(scanErr, err)
			continue
		}
		if line.Type != "event_msg" || line.Payload.TurnID == "" || line.Timestamp.IsZero() {
			continue
		}
		if session.parentID != "" && !session.created.IsZero() && line.Timestamp.Before(session.created) {
			continue
		}
		id := line.Payload.TurnID
		turn := turns[id]
		turn.SessionID, turn.TurnID = session.id, id
		switch line.Payload.Type {
		case "task_started":
			if !turn.Start.IsZero() && !turn.Start.Equal(line.Timestamp) {
				turn.Status = "conflicting"
			}
			turn.Start = line.Timestamp
		case "task_complete", "turn_aborted":
			status := "completed"
			if line.Payload.Type == "turn_aborted" {
				status = "aborted"
			}
			if (!turn.End.IsZero() && (!turn.End.Equal(line.Timestamp) || turn.Status != status)) || turn.Status == "conflicting" {
				turn.Status = "conflicting"
			} else {
				turn.Status = status
			}
			turn.End = line.Timestamp
		default:
			continue
		}
		turns[id] = turn
	}
	scanErr = errors.Join(scanErr, scanner.Err())
	result := make([]LocalTurn, 0, len(turns))
	for _, turn := range turns {
		if turn.Status == "conflicting" || (!turn.Start.IsZero() && !turn.End.IsZero() && turn.End.Before(turn.Start)) {
			turn.Status = "conflicting"
		} else if turn.Start.IsZero() || turn.End.IsZero() {
			turn.Status = "incomplete"
		}
		if turn.Start.Before(since) && turn.End.Before(since) {
			continue
		}
		result = append(result, turn)
	}
	return result, scanErr
}

// LocalCodexTurns reuses WakaTime's root, archive and internal-session discovery.
func LocalCodexTurns(ctx context.Context, since time.Time) ([]LocalTurn, int, error) {
	ctx = context.WithValue(ctx, wslHomesKey{}, wslHomes(ctx))
	parser := Codex(ParserConfig{After: since})
	sources, err := parser.discoverTranscripts(ctx)
	if err != nil {
		return nil, 0, err
	}
	result := map[[2]string]LocalTurn{}
	skipped := 0
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return nil, skipped, err
		}
		f, err := os.Open(source.path)
		if err != nil {
			skipped++
			continue
		}
		session, err := parser.readSessionState(log.Extract(ctx), f, source.path)
		f.Close()
		if err != nil || session.id == "" {
			skipped++
			continue
		}
		if session.internal {
			continue
		}
		turns, err := readLifecycle(ctx, source.path, session, since)
		if err != nil {
			skipped++
		}
		for _, turn := range turns {
			key := [2]string{turn.SessionID, turn.TurnID}
			if old, ok := result[key]; ok && old != turn {
				old.Status = "conflicting"
				result[key] = old
			} else {
				result[key] = turn
			}
		}
	}
	out := make([]LocalTurn, 0, len(result))
	for _, turn := range result {
		out = append(out, turn)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.Before(out[j].Start)
		}
		if out[i].SessionID != out[j].SessionID {
			return out[i].SessionID < out[j].SessionID
		}
		return out[i].TurnID < out[j].TurnID
	})
	return out, skipped, nil
}
