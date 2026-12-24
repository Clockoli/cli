//go:build (!freebsd && !openbsd && !netbsd && !dragonfly) || (freebsd && (amd64 || arm64)) || (openbsd && (amd64 || arm64))

package ai

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	hermesTurnStart = regexp.MustCompile(`^agent\.turn_context: conversation turn: session=([^ ]+) model=([a-zA-Z0-9./_:+-]{1,128}) provider=[^ ]+ platform=[^ ]+ history=[0-9]+(?: |$)`)
	hermesTurnCall  = regexp.MustCompile(`^agent\.conversation_loop: API call #([0-9]+): model=([a-zA-Z0-9./_:+-]{1,128}) provider=[^ ]+ in=[0-9]+ out=[0-9]+ total=[0-9]+ latency=`)
	hermesTurnEnd   = regexp.MustCompile(`^agent\.conversation_loop: Turn ended: reason=text_response\(finish_reason=stop\) model=([a-zA-Z0-9./_:+-]{1,128}) api_calls=([0-9]+)/[0-9]+ .* session=([^ ]+)$`)
)

type hermesTurnModel struct {
	start, end int64
	model      string
	calls      int
	lastCall   int
	invalid    bool
	mixed      bool
}

// The log corroborates a completed SQLite interval. It never supplies
// execution boundaries, billable tokens, or ownership.
func applyHermesTurnModels(ctx context.Context, path string, spans []HermesInterval) {
	eligible := map[string][]int{}
	for i, span := range spans {
		if span.logTurn && len(span.Related) == 0 {
			eligible[span.SessionID] = append(eligible[span.SessionID], i)
		}
	}
	if len(eligible) == 0 {
		return
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return
	}
	defer root.Close()
	dir, err := root.Lstat("logs")
	if err != nil || !dir.IsDir() {
		return
	}
	matches := map[int]hermesTurnModel{}
	ambiguous := map[int]bool{}
	for _, name := range []string{"agent.log.3", "agent.log.2", "agent.log.1", "agent.log"} {
		path := filepath.Join("logs", name)
		info, err := root.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > 16<<20 {
			continue
		}
		f, err := root.Open(path)
		if err != nil {
			continue
		}
		if opened, err := f.Stat(); err == nil && os.SameFile(info, opened) {
			readHermesTurnModels(ctx, io.NewSectionReader(f, 0, info.Size()), time.Local, eligible, func(session string, turn hermesTurnModel) {
				var indices []int
				for _, i := range eligible[session] {
					span := spans[i]
					// The logger records both boundaries shortly after the
					// corresponding native rows have been written.
					if turn.start >= span.Start && turn.start-span.Start <= 1000 &&
						turn.end >= span.End && turn.end-span.End <= 1000 {
						indices = append(indices, i)
					}
				}
				for _, i := range indices {
					if prior, ok := matches[i]; len(indices) != 1 || ok && prior != turn {
						ambiguous[i] = true
					}
					matches[i] = turn
				}
			})
		}
		f.Close()
	}
	for i, turn := range matches {
		if !ambiguous[i] && !turn.invalid {
			spans[i].PrimaryModel = turn.model
			if !turn.mixed {
				spans[i].Model = turn.model
			}
		}
	}
}

func readHermesTurnModels(ctx context.Context, r io.Reader, zone *time.Location, eligible map[string][]int, emit func(string, hermesTurnModel)) {
	active := map[string]hermesTurnModel{}
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), 256<<10)
	for scanner.Scan() && ctx.Err() == nil {
		line := scanner.Text()
		// Hermes uses local timestamps and its logger's bracketed session
		// field. The message preview after history= is never inspected.
		if len(line) < 32 || line[23:30] != " INFO [" {
			continue
		}
		session, message, ok := strings.Cut(line[30:], "] ")
		if !ok || eligible[session] == nil {
			continue
		}
		switch {
		case strings.HasPrefix(message, "agent.turn_context: conversation turn:"):
			delete(active, session)
			m := hermesTurnStart.FindStringSubmatch(message)
			at, err := time.ParseInLocation("2006-01-02 15:04:05,000", line[:23], zone)
			if m != nil && m[1] == session && err == nil {
				active[session] = hermesTurnModel{start: at.UnixMilli(), model: m[2]}
			}
		case strings.HasPrefix(message, "agent.conversation_loop: API call #"):
			turn, ok := active[session]
			if !ok {
				continue
			}
			m := hermesTurnCall.FindStringSubmatch(message)
			if m == nil {
				turn.invalid = true
			} else {
				// Hermes can continue its native API ordinal across turns
				// even though Turn ended reports a count for this turn only.
				call, err := strconv.Atoi(m[1])
				turn.invalid = turn.invalid || err != nil || call <= 0 ||
					turn.calls > 0 && call-1 != turn.lastCall
				turn.mixed = turn.mixed || m[2] != turn.model
				turn.lastCall = call
			}
			turn.calls++
			active[session] = turn
		case strings.HasPrefix(message, "agent.conversation_loop: Turn ended:"):
			turn, ok := active[session]
			delete(active, session)
			if !ok {
				continue
			}
			m := hermesTurnEnd.FindStringSubmatch(message)
			at, err := time.ParseInLocation("2006-01-02 15:04:05,000", line[:23], zone)
			if m != nil && m[3] == session && err == nil && at.UnixMilli() > turn.start {
				turn.end = at.UnixMilli()
				turn.invalid = turn.invalid || turn.calls == 0 || m[2] != strconv.Itoa(turn.calls)
				turn.mixed = turn.mixed || m[1] != turn.model
				emit(session, turn)
			}
		}
	}
}
