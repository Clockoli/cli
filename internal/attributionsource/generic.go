package attributionsource

import (
	"errors"
	"time"
)

// These in-memory inputs are derived from a verified store observation.
// They are never decoded from an externally supplied inventory or task map.
type GenericSegment struct {
	ID, Source, Agent, Repository, Text, Turn, Fingerprint string
	Start, End                                             time.Time
}

func (GenericSegment) MarshalJSON() ([]byte, error) { return nil, errors.New("local evidence") }
func (r GenericSegment) Allowed() bool {
	return (r.Agent == "kimi" || r.Agent == "kilocode" || r.Agent == "crush") && r.Text != "" && r.Repository != "" && !r.Start.IsZero() && len(r.Source) == 64 && len(r.ID) == 64
}
func (r GenericSegment) Stamp() string { return r.Start.UTC().Format("2006-01-02T15:04:05.000Z") }
func (b *builder) generic(input []GenericSegment) error {
	seen := map[string]GenericSegment{}
	for _, r := range input {
		if !r.Allowed() {
			return errors.New("invalid generic evidence")
		}
		if !r.Start.Before(b.cutoff) || r.Start.Before(b.cohortStart) {
			continue
		}
		if old, ok := seen[r.Source]; ok {
			if old.Agent != r.Agent || old.Repository != r.Repository || old.Fingerprint != r.Fingerprint {
				return errors.New("mixed generic session")
			}
		} else {
			seen[r.Source] = r
			if e := b.source(r.Source, r.Agent, r.Stamp(), "", nil, r.Repository, nil, r.Source, nil, r.Fingerprint); e != nil {
				return e
			}
		}
		if e := b.request(r.Source, r.Agent, r.ID, r.Stamp(), "corroborated", r.Text, "", nil); e != nil {
			return e
		}
	}
	return nil
}
