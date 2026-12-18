package strategyd

import (
	"encoding/json"

	"github.com/Clockoli/cli/internal/attributionparity"
)

// SafeForTransmission refuses an entire unsafe packet. It does not change
// candidate ranking, filter turns, or authorize sending private material.
func (p Packet) SafeForTransmission() bool {
	safe := attributionparity.SafeLocalInput
	var tasks map[string]Task
	if json.Unmarshal(p.Tasks, &tasks) != nil {
		return false
	}
	for _, t := range tasks {
		if !safe(t.Title) || !safe(t.Description) {
			return false
		}
	}
	for _, s := range p.Sessions {
		for _, title := range s.Titles {
			if !safe(title) {
				return false
			}
		}
		for _, turns := range [][]Turn{s.Context, s.Evaluate} {
			for _, t := range turns {
				if !safe(t.Text) {
					return false
				}
			}
		}
	}
	return true
}
