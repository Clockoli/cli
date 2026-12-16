package ai

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func genericHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, k := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "WAKATIME_HOME", "XDG_DATA_HOME"} {
		t.Setenv(k, home)
	}
	for _, k := range strings.Fields("CODEBUFF_DATA_DIR CLINE_DIR CLINE_SESSION_DATA_DIR CODEWHALE_HOME FACTORY_DIR KIMI_SHARE_DIR KIMI_CODE_HOME LINGTAI_HOME LINGTAI_TUI_HOME CRUSH_DATA_DIR QUICKWORK_HOME ZS_DATA_DIR VIBE_HOME MUX_ROOT") {
		t.Setenv(k, "")
	}
	return home
}

func genericFixture(t *testing.T, home, path, content string) string {
	t.Helper()
	path = filepath.Join(home, filepath.FromSlash(path))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	return path
}

func readGenericFixture(t *testing.T, name string, since time.Time) ([]GenericEvent, GenericReport) {
	t.Helper()
	var events []GenericEvent
	report, err := ScanGeneric(t.Context(), name, since, func(e GenericEvent) error { events = append(events, e); return nil })
	require.NoError(t, err)
	return events, report
}

func TestGenericClockoliDroid(t *testing.T) {
	home := genericHome(t)
	path := genericFixture(t, home, ".factory/sessions/test.jsonl", strings.Join([]string{
		`{"timestamp":101,"type":"session","id":"work","cwd":"/sensitive/work"}`,
		`{"timestamp":102,"type":"message","message":{"role":"user","id":"a","content":[{"type":"text","text":"Fix billing"},{"type":"tool_result","text":"private leak"},{"type":"text","text":"and test"}]}}`,
		`{"timestamp":103,"type":"message","message":{"role":"assistant","model":"model-secret","content":"response","usage":{"input_tokens":100,"cache_read_input_tokens":5,"output_tokens":12}}}`,
	}, "\n")+"\n")
	ev, r := readGenericFixture(t, "droid", time.Time{})
	require.Len(t, ev, 2)
	require.Equal(t, 1, r.Instructions)
	require.Equal(t, "Fix billing\nand test", ev[0].Text)
	require.Equal(t, "work", ev[0].Record.SessionID)
	require.Equal(t, "a", ev[0].Record.NativeKey)
	require.Equal(t, path, ev[0].Source.Path)
	require.Equal(t, "/sensitive/work", ev[0].CWD)
	require.Equal(t, "model-secret", ev[1].Record.Model)
	require.Empty(t, ev[1].Text)
	require.EqualValues(t, 100, *ev[1].Record.Usage.Input)
	require.EqualValues(t, 5, *ev[1].Record.Usage.CachedInput)
	require.EqualValues(t, 12, *ev[1].Record.Usage.Output)
	require.Nil(t, ev[1].Record.DurationMS)
	again, _ := readGenericFixture(t, "droid", time.Unix(102, 0))
	require.Equal(t, ev, again)
	require.NotEqual(t, ev[0].Position, ev[1].Position)
	b, err := json.Marshal(ev)
	require.NoError(t, err)
	require.JSONEq(t, "[{},{}]", string(b))
	// The unmodified WakaTime path still returns normal heartbeats after a local scan.
	beats, err := (Droid{}).Parse(t.Context())
	require.NoError(t, err)
	require.NotEmpty(t, beats)
}

func TestGenericClockoliRejectsNonUser(t *testing.T) {
	home := genericHome(t)
	genericFixture(t, home, ".factory/sessions/test.jsonl", strings.Join([]string{
		`{"title":"secret","request":"secret","prompt":"secret"}`,
		`{"role":"assistant","prompt":"secret","message":{"role":"user","content":"secret"}}`,
		`{"type":"tool_result","message":{"role":"user","content":"secret"}}`,
		`{"role":"user","content":[{"type":"tool_result","content":"secret"}]}`,
		`{"role":"system","user_input":"secret"}`,
		`{"role":"user","synthetic":true,"text":"secret"}`,
		`{"role":"user","content":"<system-reminder>secret</system-reminder>"}`,
		`{"role":"user","content":["yes",{"type":"image","text":"secret"},{"type":"text","text":"more"}]}`,
	}, "\n")+"\n")
	ev, r := readGenericFixture(t, "droid", time.Time{})
	require.Len(t, ev, 1)
	require.Equal(t, 1, r.Instructions)
	require.Equal(t, "yes\nmore", ev[0].Text)
	require.True(t, ev[0].Record.Timestamp.IsZero())
}

func TestGenericClockoliStop(t *testing.T) {
	home := genericHome(t)
	genericFixture(t, home, ".factory/sessions/a.jsonl", strings.Repeat("{\"role\":\"user\",\"text\":\"private\"}\n", 3))
	count := 0
	_, err := ScanGeneric(t.Context(), "droid", time.Time{}, func(GenericEvent) error { count++; return errors.New("private") })
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private")
	require.Equal(t, 1, count)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = ScanGeneric(ctx, "droid", time.Time{}, nil)
	require.ErrorIs(t, err, context.Canceled)
	_, err = ScanGeneric(t.Context(), "unknown-private-name", time.Time{}, nil)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "private")
}

func TestGenericClockoliStreamPartial(t *testing.T) {
	home := genericHome(t)
	msg := `{"role":"user","text":"same","timestamp":100}` + "\n"
	genericFixture(t, home, ".factory/sessions/a.jsonl", msg+strings.Repeat("x", maxTranscriptLineSize+1)+"\n{bad}\n"+msg)
	genericFixture(t, home, ".factory/sessions/b.jsonl", msg)
	var positions []string
	report, err := ScanGeneric(t.Context(), "droid", time.Time{}, func(e GenericEvent) error {
		positions = append(positions, e.Source.Path+"#"+e.Position)
		return nil
	})
	require.Error(t, err)
	require.True(t, report.Partial)
	require.Equal(t, 3, report.Instructions)
	require.NotEqual(t, positions[0], positions[1])
	require.NotEqual(t, positions[0], positions[2])
}

func TestGenericClockoliMetadata(t *testing.T) {
	home := genericHome(t)
	genericFixture(t, home, ".vibe/logs/session/work/meta.json", `{"session_id":"work","title":"not a request","end_time":1776162400,"stats":{"session_prompt_tokens":2000,"session_completion_tokens":3000,"session_cached_tokens":400}}`)
	ev, r := readGenericFixture(t, "mistral-vibe", time.Time{})
	require.Equal(t, 0, r.Instructions)
	require.Len(t, ev, 1)
	require.True(t, ev[0].InputIncludesCache)
	require.Equal(t, "cumulative", ev[0].Record.Usage.Semantics)
	require.EqualValues(t, 2000, *ev[0].Record.Usage.Input)
	require.EqualValues(t, 400, *ev[0].Record.Usage.CachedInput)
	require.Nil(t, ev[0].Record.Usage.Reasoning)
	genericFixture(t, home, ".mux/sessions/a/chat.jsonl", `{"role":"user","content":"<system-reminder>omit</system-reminder> Test","timestamp":100}
{"type":"tool_result","content":{"input_tokens":500,"session_id":"forged","role":"user","text":"skip"}}
{"role":"assistant","content":"nothing","usage":{"output_tokens":0}}
{"role":"user","content":"unknown"}
`)
	ev, r = readGenericFixture(t, "mux", time.Unix(100, 0))
	require.Equal(t, 1, r.Instructions)
	require.Equal(t, 2, r.Undated)
	require.Len(t, ev, 1)
	require.Equal(t, "Test", ev[0].Text)
	ev, r = readGenericFixture(t, "mux", time.Time{})
	require.Equal(t, 1, r.UsageRecords)
	require.EqualValues(t, 0, *ev[1].Record.Usage.Output)
	require.Nil(t, ev[1].Record.Usage.Input)
}

func TestGenericClockoliContainers(t *testing.T) {
	home := genericHome(t)
	genericFixture(t, home, ".cline/data/sessions/work.messages.json", `{"conversation_id":"a","updated_at":110,"messages":[
 {"role":"user","content":"first","timestamp":98},
 {"role":"assistant","content":"not a message","timestamp":105},
 {"role":"user","content":"next"},
 {"role":"user","content":"next","timestamp":120}]}`)
	genericFixture(t, home, ".cline/data/sessions/tool.messages.json", `{"type":"tool_result","messages":[{"role":"user","content":"private","timestamp":102}]}`)
	ev, r := readGenericFixture(t, "cline-cli", time.Unix(100, 0))
	require.Equal(t, 2, r.Instructions)
	require.Equal(t, "a", ev[0].Record.SessionID)
	require.Equal(t, 2, ev[0].Part)
	require.Equal(t, 3, ev[1].Part)
	require.True(t, ev[0].ContainerTime)
	require.False(t, ev[1].ContainerTime)
}

func TestGenericClockoliSessionScope(t *testing.T) {
	home := genericHome(t)
	genericFixture(t, home, ".factory/sessions/s.jsonl", `{"type":"session","id":"parent","cwd":"/work"}
{"type":"message","id":"response","role":"assistant","usage":{"input_tokens":42}}
{"type":"message","role":"user","text":"example","id":"request"}
`)
	ev, _ := readGenericFixture(t, "droid", time.Time{})
	require.Len(t, ev, 2)
	require.Equal(t, "response", ev[0].Record.NativeKey)
	require.Equal(t, "parent", ev[0].Record.SessionID)
	require.Equal(t, "/work", ev[0].CWD)
	require.Equal(t, "parent", ev[1].Record.SessionID)
	genericFixture(t, home, ".factory/sessions/other.jsonl", `{"sessionId":"another","cwd":"/home","messages":[{"role":"user","content":"one"}]}
{"messages":[{"role":"user","content":"two"}]}
`)
	ev, _ = readGenericFixture(t, "droid", time.Time{})
	require.Len(t, ev, 4)
	require.Equal(t, "another", ev[0].Record.SessionID)
	require.Empty(t, ev[1].CWD)
	require.NotEqual(t, "another", ev[1].Record.SessionID)
}
