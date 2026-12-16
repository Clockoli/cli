package ai

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"time"
)

// GenericEvent is local, transient evidence before conversion to a heartbeat.
// Source + Table + Position + Part locate the record in this snapshot. Neither
// a user role nor native counters prove that it belongs to an authorized task.
type GenericEvent struct {
	Source             LocalActivitySource `json:"-"`
	Table              string              `json:"-"`
	Position           string              `json:"-"`
	Part               int                 `json:"-"`
	Record             LocalActivityRecord `json:"-"`
	Text               string              `json:"-"`
	CWD                string              `json:"-"`
	Tool               string              `json:"-"`
	File               string              `json:"-"`
	InputIncludesCache bool                `json:"-"`
	// A container's timestamp cannot establish a child's execution interval.
	ContainerTime bool `json:"-"`
	// A filename can suggest a session but never proves its native identity.
	SessionHint string `json:"-"`
}

// GenericReport is the only public projection of a local scan.
type GenericReport struct {
	Agent        string `json:"agent"`
	Sources      int    `json:"sources"`
	Events       int    `json:"events"`
	Instructions int    `json:"instructions"`
	UsageRecords int    `json:"usage_records"`
	Undated      int    `json:"undated"`
	Partial      bool   `json:"partial"`
}

// Select explicitly. Never invoke the upstream sync/diagnostic pipeline or
// assume a newly added parser is safe to scan without reviewing its contract.
func genericParsers(c ParserConfig) map[string]Parser {
	return map[string]Parser{
		"cline-cli": ClineCLI(c), "codebuff": Codebuff(c), "codewhale": CodeWhale(c),
		"crush": Crush(c), "cursor-agent": CursorAgent(c), "devin": Devin(c),
		"droid": Droid(c), "forge": Forge(c), "ibm-bob": IBMBob(c), "kilo-code": KiloCode(c),
		"kimi": Kimi(c), "kimi-code": KimiCode(c), "lingtai-tui": LingTaiTUI(c),
		"mistral-vibe": MistralVibe(c), "mux": Mux(c), "omp": OMP(c),
		"open-design": OpenDesign(c), "quickdesk": QuickDesk(c), "warp": Warp(c),
		"zcode": ZCode(c), "zed": Zed(c), "zerostack": Zerostack(c),
	}
}

// GenericAgents returns names only. It does not discover any local sources.
func GenericAgents() []string { return slices.Sorted(maps.Keys(genericParsers(ParserConfig{}))) }

type clockoliGenericKey struct{}
type clockoliGenericScan struct {
	report  GenericReport
	visit   func(GenericEvent) error
	since   time.Time
	entered bool
}

var errGenericVisit = errors.New("local event reader stopped")
var errGenericSource = errors.New("generic source incomplete")

// ScanGeneric runs a single provider as an opt-in local snapshot. The caller
// must discard incomplete results before any durable use. A nil visitor only
// counts evidence. No native text, IDs or paths go to the report or errors.
func ScanGeneric(ctx context.Context, name string, since time.Time, visit func(GenericEvent) error) (GenericReport, error) {
	parser := genericParsers(ParserConfig{After: since})[name]
	if parser == nil {
		return GenericReport{}, errors.New("unsupported generic agent")
	}
	s := clockoliGenericScan{report: GenericReport{Agent: name}, visit: visit, since: since}
	if err := ctx.Err(); err != nil {
		return GenericReport{}, err
	}
	_, err := parser.Parse(context.WithValue(ctx, clockoliGenericKey{}, &s))
	if ctx.Err() != nil {
		err = ctx.Err()
	} else if !s.entered || (err != nil && !errors.Is(err, errGenericVisit)) {
		err = errGenericSource
	}
	s.report.Partial = err != nil
	return s.report, err
}

func (s *clockoliGenericScan) read(ctx context.Context, p genericAIProvider) error {
	s.entered = true
	paths, err := p.transcriptPaths()
	for _, path := range paths {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e := s.file(ctx, p, path); e != nil {
			if errors.Is(e, errGenericVisit) {
				return e
			}
			err = errGenericSource
		}
	}
	if len(p.sqliteRoots) > 0 {
		if e := s.sqlite(ctx, p); e != nil {
			return e
		}
	}
	return err
}

type genericStream struct {
	scan      *clockoliGenericScan
	provider  genericAIProvider
	source    LocalActivitySource
	table     string
	sessions  map[string]genericAISessionState
	sessionID string
}

func (s *clockoliGenericScan) source(p genericAIProvider, path, kind string) (*genericStream, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errGenericSource
	}
	s.report.Sources++
	return &genericStream{scan: s, provider: p, source: LocalActivitySource{Harness: s.report.Agent, Type: kind, Path: path},
		sessions: make(map[string]genericAISessionState)}, nil
}

func (st *genericStream) emit(e GenericEvent) error {
	s := st.scan
	r := &e.Record
	if r.Timestamp.IsZero() {
		s.report.Undated++
		if !s.since.IsZero() {
			return nil
		}
	} else if r.Timestamp.Before(s.since) {
		return nil
	}
	e.Source = st.source
	e.Table = st.table
	if r.SessionID == "" && st.source.Type != "sqlite" {
		e.SessionHint = genericAISessionID(st.source.Path)
	}
	if s.visit != nil && s.visit(e) != nil {
		return errGenericVisit
	}
	s.report.Events++
	if e.Text != "" {
		s.report.Instructions++
	}
	if r.Usage != nil {
		s.report.UsageRecords++
	}
	return nil
}
