package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"hash"
	"io"
)

// A compaction's replacement history can dwarf ordinary JSONL records. Keep
// only structural JSON and narrowly selected metadata while hashing original
// bytes; never allocate the replacement history or its string values.
const codexProjectedLineLimit = 1024 * 1024

type codexLineProjection struct {
	out                          []byte
	stack                        []byte
	inString, escaped, key, keep bool
	unicodeDigits                int
	lastKey                      []byte
	previous                     byte
}

func (p *codexLineProjection) add(b byte) error {
	if len(p.out) >= codexProjectedLineLimit {
		return ErrClockoliJSONLLineTooLong
	}
	p.out = append(p.out, b)
	return nil
}
func (p *codexLineProjection) feed(chunk []byte) error {
	for _, b := range chunk {
		if p.inString {
			if p.unicodeDigits > 0 {
				if !((b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')) {
					return errors.New("invalid Codex record")
				}
				p.unicodeDigits--
			} else if p.escaped {
				if b == 'u' {
					p.unicodeDigits = 4
				} else if b != '"' && b != '\\' && b != '/' && b != 'b' && b != 'f' && b != 'n' && b != 'r' && b != 't' {
					return errors.New("invalid Codex record")
				}
				p.escaped = false
			} else if b == '\\' {
				p.escaped = true
			} else if b == '"' {
				p.inString = false
				if err := p.add('"'); err != nil {
					return err
				}
				if p.key {
					p.lastKey = append(p.lastKey[:0], p.out[p.keyStart():len(p.out)-1]...)
				}
				p.previous = '"'
				continue
			} else if b < 0x20 {
				return errors.New("invalid Codex record")
			}
			if p.keep {
				if err := p.add(b); err != nil {
					return err
				}
			}
			continue
		}
		if b == '"' {
			p.inString = true
			p.escaped = false
			p.key = len(p.stack) > 0 && p.stack[len(p.stack)-1] == '{' && (p.previous == '{' || p.previous == ',')
			p.keep = p.key || string(p.lastKey) == "type" || string(p.lastKey) == "timestamp" || string(p.lastKey) == "role" || string(p.lastKey) == "turn_id"
			if err := p.add('"'); err != nil {
				return err
			}
			continue
		}
		if b == '{' || b == '[' {
			if len(p.stack) >= 64 {
				return ErrClockoliJSONLLineTooLong
			}
			p.stack = append(p.stack, b)
		}
		if b == '}' || b == ']' {
			if len(p.stack) == 0 {
				return errors.New("invalid Codex record")
			}
			p.stack = p.stack[:len(p.stack)-1]
		}
		if err := p.add(b); err != nil {
			return err
		}
		if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
			p.previous = b
		}
	}
	return nil
}

// keyStart scans only the bounded projection, not the raw input.
func (p *codexLineProjection) keyStart() int {
	for i := len(p.out) - 2; i >= 0; i-- {
		if p.out[i] == '"' {
			return i + 1
		}
	}
	return len(p.out) - 1
}

func clockoliCodexReadLine(ctx context.Context, reader *bufio.Reader, lineLimit int, fingerprint hash.Hash) ([]byte, int, error) {
	var raw []byte
	var p codexLineProjection
	consumed := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, consumed, err
		}
		chunk, err := reader.ReadSlice('\n')
		consumed += len(chunk)
		_, _ = fingerprint.Write(chunk)
		if consumed <= lineLimit {
			raw = append(raw, chunk...)
		} else {
			raw = nil
		}
		if e := p.feed(chunk); e != nil {
			return nil, consumed, e
		}
		if err == nil {
			if consumed <= lineLimit {
				return raw, consumed, nil
			}
			if !json.Valid(p.out) {
				return nil, consumed, errors.New("invalid Codex record")
			}
			if !CodexProjectedRecord(p.out) {
				return nil, consumed, ErrClockoliJSONLLineTooLong
			}
			return p.out, consumed, nil
		}
		if errors.Is(err, io.EOF) {
			return nil, consumed, io.EOF
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, consumed, errors.New("read JSONL source failed")
		}
	}
}

// CodexProjectedRecord admits only records for which dropping large string
// bodies cannot discard user instructions, ownership or usage evidence.
func CodexProjectedRecord(line []byte) bool {
	var v struct {
		Type    string
		Payload struct{ Type string }
	}
	if json.Unmarshal(line, &v) != nil {
		return false
	}
	return v.Type == "compacted" || v.Type == "response_item" && (v.Payload.Type == "function_call_output" || v.Payload.Type == "custom_tool_call_output")
}
