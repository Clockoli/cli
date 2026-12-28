package ai

import (
	"encoding/json"
	"time"
)

// Some logs also use "model" for configuration objects. Optional metadata
// must not prevent collection of the remaining events in the source.
type optionalModel string

func (m *optionalModel) UnmarshalJSON(data []byte) error {
	*m = ""
	var name string
	if len(data) <= 256 && json.Unmarshal(data, &name) == nil {
		*m = optionalModel(name)
	}
	return nil
}

// LocalActivitySource is a transient read target. Path is deliberately omitted
// from JSON: the caller must resolve a local source again, not persist a path
// alongside activity observations.
type LocalActivitySource struct {
	Harness string `json:"harness"`
	Type    string `json:"type"`
	Path    string `json:"-"`
	// FileIdentity binds Hermes discovery to the physical main file, not its path.
	// Transient: never include local inode metadata in serialized observations.
	FileIdentity string `json:"-"`
}

// LocalActivityUsage preserves provider counters independently. Nil means
// unknown, not zero. Input/cache and output/reasoning are not universally
// additive across providers or versions; exact totals require coverage proof.
type LocalActivityUsage struct {
	Semantics   string `json:"semantics"` // cumulative or delta
	Input       *int64 `json:"input,omitempty"`
	CachedInput *int64 `json:"cached_input,omitempty"`
	CacheWrite  *int64 `json:"cache_write,omitempty"` // OpenCode native cache.write; not necessarily additive to Input
	Output      *int64 `json:"output,omitempty"`
	Reasoning   *int64 `json:"reasoning,omitempty"`
}

// LocalActivityRecord is one source-line observation, keyed by source and
// byte Offset. NativeKey/TurnID are provider turn IDs where present; neither
// identifies a line. OwnerID is transient coordination metadata, not stored.
// Duplicate lifecycle boundaries are retained as evidence; a coordinator must
// detect conflicts across records. Fork/owner usage dedup across files is NOT
// solved by this adapter: do not sum parent and fork counters blindly.
type LocalActivityRecord struct {
	Effort      string              `json:"-"`
	RequestRef  string              `json:"-"`
	NodeID      string              `json:"-"`
	CompletedMS int64               `json:"-"`
	Model       string              `json:"-"`
	NativeTotal *int64              `json:"-"`
	DurationMS  *int64              `json:"-"`
	ContextOnly bool                `json:"-"`
	Offset      int64               `json:"offset"`
	SessionID   string              `json:"-"`
	TurnID      string              `json:"-"`
	NativeKey   string              `json:"-"`
	Kind        string              `json:"kind"`
	Role        string              `json:"role,omitempty"`
	Status      string              `json:"status,omitempty"`
	Timestamp   time.Time           `json:"timestamp"`
	Usage       *LocalActivityUsage `json:"usage,omitempty"`
	OwnerID     string              `json:"-"`
}

// LocalActivityRead contains accepted metadata records and the cursor to
// commit atomically with them. On Reset, replace prior source observations;
// on Partial, only the prefix ending at Cursor.Offset is accepted. If source
// stability fails, Cursor and Records are discarded rather than persisted.
type LocalActivityRead struct {
	Records      []LocalActivityRecord     `json:"records"`
	Cursor       ClockoliJSONLCursor       `json:"-"`
	Verification ClockoliJSONLVerification `json:"-"`
	// SessionSeed is the last accepted Claude lineage, even when no record
	// was emitted. SessionSeedKnown distinguishes a proven empty lineage from
	// a legacy/unknown cursor requiring strict prefix reconstruction.
	SessionSeed      string `json:"-"`
	SessionSeedKnown bool   `json:"-"`
	// MixedNativeIDs records physical explicit Claude IDs, including lines
	// without projected observations. Never serialize this evidence.
	MixedNativeIDs bool `json:"-"`
	Reset          bool `json:"reset"`
	Partial        bool `json:"partial"`
}
