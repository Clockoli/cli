package clockolitime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
)

// ProvisionalActiveContext contains running observations, never completed time.
// Local comes from the extension store; Remote comes from the pinned Git tree.
type ProvisionalActiveContext struct{ Local, Remote *Record }

var errProvisional = errors.New("provisional active context unavailable")

// DecodeProvisionalActiveContext requires the hash of an already validated
// bridge manifest and keeps both running records outside Snapshot.Records.
func DecodeProvisionalActiveContext(data []byte, expectedSHA256, login string, completed []Record) (ProvisionalActiveContext, error) {
	fail := func() (ProvisionalActiveContext, error) { return ProvisionalActiveContext{}, errProvisional }
	if len(data) == 0 || len(data) > 1<<20 || !transportHashRE.MatchString(expectedSHA256) || !attributionLoginRE.MatchString(login) {
		return fail()
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != expectedSHA256 || data[len(data)-1] != '\n' {
		return fail()
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	start, e := decoder.Token()
	if e != nil || start != json.Delim('{') {
		return fail()
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, e := decoder.Token()
		if e != nil {
			return fail()
		}
		key, ok := token.(string)
		if !ok || key != "version" && key != "local" && key != "remote" {
			return fail()
		}
		if _, exists := fields[key]; exists {
			return fail()
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return fail()
		}
		fields[key] = value
	}
	end, e := decoder.Token()
	if e != nil || end != json.Delim('}') {
		return fail()
	}
	if _, e = decoder.Token(); e != io.EOF || len(fields) != 3 || string(fields["version"]) != "1" {
		return fail()
	}
	seen := make(map[string]bool, len(completed))
	for _, r := range completed {
		if r.ID == "" || seen[r.ID] {
			return fail()
		}
		seen[r.ID] = true
	}
	result := ProvisionalActiveContext{}
	for _, part := range []struct {
		raw json.RawMessage
		out **Record
	}{{fields["local"], &result.Local}, {fields["remote"], &result.Remote}} {
		if bytes.Equal(part.raw, []byte("null")) {
			continue
		}
		if len(part.raw) == 0 || len(part.raw) > maxRecordBytes || part.raw[0] != '{' {
			return fail()
		}
		r, e := parseAttributionRecord(part.raw, "", login)
		if e != nil || !r.running || seen[r.ID] {
			return fail()
		}
		*part.out = &r
	}
	if result.Local == nil && result.Remote == nil {
		return fail()
	}
	return result, nil
}

// A verified running task is catalog evidence only. Both sides must agree
// with the same sealed actor and record. Never promote a local-only timer.
func (s *AttributionSnapshot) bindTask(p ProvisionalActiveContext) {
	r := p.Remote
	if r == nil || p.Local == nil || *p.Local != *r || !r.running || r.URL == "" || r.TaskID != "url:"+r.URL || s.Completeness != Complete {
		return
	}
	for _, old := range s.Records {
		if old.URL == r.URL || old.TaskID == r.TaskID {
			return
		}
	}
	s.pinned = &Record{ActorKind: r.ActorKind, ActorID: r.ActorID, TaskKind: r.TaskKind, TaskID: r.TaskID, URL: r.URL, Title: r.Title}
}

// PinnedTask returns a copy without timer IDs, descriptions or timestamps.
func (s AttributionSnapshot) PinnedTask() *Record {
	if s.pinned == nil {
		return nil
	}
	r := *s.pinned
	return &r
}
func (s AttributionSnapshot) CatalogRecords() []Record {
	if s.pinned == nil {
		return s.Records
	}
	return append(s.Records[:len(s.Records):len(s.Records)], *s.pinned)
}
