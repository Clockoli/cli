package clockolitime

import (
	"bytes"
	"errors"
	"time"
)

// ParseGitMonth uses the same record parser and bounds as the sealed bridge.
func ParseGitMonth(raw []byte, month, login string) ([]Record, error) {
	var out AttributionSnapshot
	var size, count int64
	seen := map[string]bool{}
	if err := readMonthly(bytes.NewReader(raw), month, login, &out, seen, &size, &count); err != nil {
		return nil, err
	}
	if int64(len(out.Records)) != count {
		return nil, errors.New("monthly file contains a non-completed record")
	}
	return out.Records, nil
}

func ParseGitActive(raw []byte, login string) (Record, error) {
	if len(raw) < 2 || len(raw) > maxRecordBytes+1 || raw[len(raw)-1] != '\n' {
		return Record{}, errors.New("invalid active timer document")
	}
	record, err := parseAttributionRecord(raw, "", login)
	if err != nil || !record.running {
		return Record{}, errors.New("invalid running timer")
	}
	return record, nil
}

// ValidateGitHistory checks the complete current index against the records,
// including historical edits and deletions, before any reporting window applies.
func ValidateGitHistory(index map[string]GitTaskSummary, records []Record, activeID string) error {
	if len(records) > maxSnapshotRecords {
		return ErrSnapshotLimit
	}
	byID := make(map[string]Record, len(records))
	for _, record := range records {
		if _, seen := byID[record.ID]; seen || record.ID == activeID {
			return errors.New("duplicate work record")
		}
		byID[record.ID] = record
	}
	for task, summary := range index {
		var sum int64
		for _, id := range summary.RecordIDs {
			record, ok := byID[id]
			if !ok || !indexedIdentity(record, task) {
				return errors.New("task index and monthly records disagree")
			}
			seconds := record.EndUTC.Unix() - record.StartUTC.Unix()
			if record.EndUTC.Nanosecond() < record.StartUTC.Nanosecond() {
				seconds--
			}
			sum += seconds
			if id == summary.TitleSourceID && summary.Title != nil {
				if record.Title != *summary.Title {
					return errors.New("task index title and source record disagree")
				}
				if summary.TitleStartedAt != "" {
					started, err := time.Parse(time.RFC3339Nano, summary.TitleStartedAt)
					if err != nil || !started.Equal(record.StartUTC) {
						return errors.New("task index title timestamp and source record disagree")
					}
				}
			}
			delete(byID, id)
		}
		if sum != summary.TotalSeconds {
			return errors.New("task index total and records disagree")
		}
	}
	if len(byID) != 0 {
		return errors.New("completed work absent from the task index")
	}
	return nil
}

// GitRunningRecord restores the running marker on an already validated cached
// active record. It stays separate from completed time and browser-local pins.
func GitRunningRecord(record Record) *Record {
	record.running = true
	return &record
}
