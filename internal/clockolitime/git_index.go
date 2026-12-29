package clockolitime

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
)

var taskIndexTimestamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,3})?(Z|[+-]\d\d:\d\d)$`)

// ValidateGitTaskIndex checks the stored index without comparing it with monthly
// records. Git initialization validates access without importing task or time data.
func ValidateGitTaskIndex(raw []byte, login string) error {
	raw = bytes.TrimSpace(raw)
	if _, err := validateIndex(raw, login); err != nil {
		return err
	}
	root, _ := object(raw)
	tasks, _ := object(root["tasks"])
	for _, item := range tasks {
		summary, _ := object(item)
		if string(summary["totalSeconds"]) == "null" {
			return errInvalid
		}
		if summary["title"] == nil {
			if len(summary) != 3 {
				return errInvalid
			}
			continue
		}
		var title, source string
		var ids []string
		if json.Unmarshal(summary["title"], &title) != nil || string(summary["title"]) == "null" ||
			title != strings.TrimSpace(title) || strings.ContainsAny(title, "\t\r\n") ||
			strings.Contains(title, "  ") || len(utf16.Encode([]rune(title))) > 300 ||
			json.Unmarshal(summary["titleSourceId"], &source) != nil ||
			json.Unmarshal(summary["recordIds"], &ids) != nil || !slices.Contains(ids, source) {
			return errInvalid
		}
		if summary["titleStartedAt"] == nil {
			if len(summary) != 5 {
				return errInvalid
			}
			continue
		}
		var stamp string
		if len(summary) != 6 || json.Unmarshal(summary["titleStartedAt"], &stamp) != nil || !taskIndexTimestamp.MatchString(stamp) {
			return errInvalid
		}
		if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
			return errInvalid
		}
	}
	return nil
}

// GitTaskSummary contains the stored projection needed to validate a Git tree.
type GitTaskSummary struct {
	TotalSeconds   int64
	RecordIDs      []string
	Title          *string
	TitleSourceID  string
	TitleStartedAt string
}

func ParseGitTaskIndex(raw []byte, login string) (map[string]GitTaskSummary, error) {
	if err := ValidateGitTaskIndex(raw, login); err != nil {
		return nil, err
	}
	var index struct{ Tasks map[string]GitTaskSummary }
	err := json.Unmarshal(raw, &index)
	return index.Tasks, err
}
