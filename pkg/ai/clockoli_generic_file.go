package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Read a snapshot once. Unlike heartbeat sync, a local instruction scan must
// not silently truncate a large JSONL source to its tail.
func (s *clockoliGenericScan) file(ctx context.Context, p genericAIProvider, path string) error {
	ext := strings.ToLower(filepath.Ext(path))
	st, err := s.source(p, path, strings.TrimPrefix(ext, "."))
	if err != nil {
		return err
	}
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errGenericSource
	}
	r := io.LimitReader(f, info.Size())
	if ext == ".jsonl" {
		return st.lines(ctx, bufio.NewReaderSize(r, 64*1024))
	}
	if info.Size() > maxTranscriptLineSize {
		return errGenericSource
	}
	data, err := io.ReadAll(r)
	if err != nil || int64(len(data)) != info.Size() {
		return errGenericSource
	}
	if ext == ".txt" {
		return st.plain(ctx, string(data))
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if !json.Valid(data) {
		return errGenericSource
	}
	values, err := genericAIJSONValues(data)
	if err != nil {
		return err
	}
	for i, value := range values {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := st.values(ctx, strconv.Itoa(i), value); err != nil {
			return err
		}
	}
	return nil
}

func (st *genericStream) lines(ctx context.Context, r *bufio.Reader) error {
	var partial error
	var offset int64
	for {
		start := offset
		var line []byte
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			piece, err := r.ReadSlice('\n')
			offset += int64(len(piece))
			if offset-start <= maxTranscriptLineSize {
				line = append(line, piece...)
			}
			if err == bufio.ErrBufferFull {
				continue
			}
			if err == io.EOF && offset == start {
				return partial
			}
			if err != nil && err != io.EOF {
				return err
			}
			break
		}
		if offset-start > maxTranscriptLineSize {
			partial = errGenericSource
			continue
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var value any
		if json.Unmarshal(line, &value) != nil {
			partial = errGenericSource
			continue
		}
		if err := st.values(ctx, strconv.FormatInt(start, 10), value); err != nil {
			return err
		}
	}
}

// Cursor plain text has neither verified timestamps nor measured tokens.
// Only explicit user sections qualify. Never use the whole transcript.
func (st *genericStream) plain(ctx context.Context, text string) error {
	for i := 0; ; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		prefix, rest, found := strings.Cut(text, "<user_query>")
		if !found {
			return nil
		}
		prompt, tail, ok := strings.Cut(rest, "</user_query>")
		if !ok {
			return errGenericSource
		}
		text = tail
		prefix = strings.TrimSpace(prefix)
		if prefix != "user:" && !strings.HasSuffix(prefix, "\nuser:") {
			continue
		}
		msg := genericTextBlocks(prompt)
		if msg == "" {
			continue
		}
		e := GenericEvent{Position: strconv.Itoa(i), Text: msg, Record: LocalActivityRecord{SessionID: st.sessionID, Kind: "message", Role: "user"}}
		if err := st.emit(e); err != nil {
			return err
		}
	}
}
