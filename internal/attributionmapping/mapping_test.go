package attributionmapping

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Clockoli/cli/internal/activitystore"
	"github.com/Clockoli/cli/internal/attributioncorpus"
	"github.com/Clockoli/cli/pkg/ai"
	_ "modernc.org/sqlite"
)

func TestExactCodexAndHermes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := activitystore.Open(ctx, activitystore.Options{ConfigDir: private})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	codex := filepath.Join(dir, "codex.jsonl")
	lines := []string{`{"type":"session_meta","payload":{"id":"native-session","source":"cli"}}`, `{"timestamp":"2026-11-25T10:00:01Z","type":"event_msg","payload":{"type":"task_started","turn_id":"native-turn"}}`, `{"timestamp":"2026-11-25T10:00:02Z","type":"response_item","payload":{"type":"message","role":"user"}}`}
	data := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(codex, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	hermes := filepath.Join(dir, "state.sqlite")
	hdb, err := sql.Open("sqlite", hermes)
	if err != nil {
		t.Fatal(err)
	}
	_, err = hdb.Exec(`create table messages(id integer,session_id text,timestamp real,message_uid text,role text); create table sessions(id text); insert into sessions values('native-h'),('native-child'); insert into messages values(7,'native-h',1795600802,'uid-7','user'),(8,'native-child',1795600802,'uid-7','user');`)
	if err != nil {
		t.Fatal(err)
	}
	hdb.Close()
	activity := filepath.Join(dir, "activity.sqlite")
	adb, err := sql.Open("sqlite", activity)
	if err != nil {
		t.Fatal(err)
	}
	_, err = adb.Exec(`create table activities(activity_alias text,event_alias text,agent text,logical_alias text,utc text,native_turn_alias text,source_id text);`)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("identity-key")
	alias := []byte("alias-key")
	cs, err := store.SourceID("codex", "jsonl", codex)
	if err != nil {
		t.Fatal(err)
	}
	hs, err := store.SourceID("hermes", "sqlite", hermes)
	if err != nil {
		t.Fatal(err)
	}
	eventC := attributioncorpus.IdentityEvent(key, "codex", "C1", "line:3")
	eventH := attributioncorpus.IdentityEvent(key, "hermes", "H1", "row:7")
	aC := attributioncorpus.DigestAlias(alias, "E", eventC)
	aH := attributioncorpus.DigestAlias(alias, "E", eventH)
	activityAlias := func(event string) string {
		mac := hmac.New(sha256.New, alias)
		mac.Write([]byte("activity\x00" + event))
		return "A" + hex.EncodeToString(mac.Sum(nil))[:24]
	}
	turnMac := hmac.New(sha256.New, alias)
	turnMac.Write([]byte("native_codex_turn\x00native-session\x00native-turn"))
	turnAlias := "T" + hex.EncodeToString(turnMac.Sum(nil))[:24]
	logicalMac := hmac.New(sha256.New, alias)
	logicalMac.Write([]byte("native_codex_session\x00native-session"))
	logicalAlias := "S" + hex.EncodeToString(logicalMac.Sum(nil))[:24]
	ac, ah := activityAlias(aC), activityAlias(aH)
	for _, v := range []struct{ alias, event, agent, source, utc, turn string }{{ac, aC, "codex", "C1", "2026-11-25T10:00:02.000Z", turnAlias}, {ah, aH, "hermes", "H1", "2026-11-25T10:00:02.000Z", ""}} {
		logical := "S1"
		if v.agent == "codex" {
			logical = logicalAlias
		}
		if _, err = adb.Exec(`insert into activities values(?,?,?,?,?,?,?)`, v.alias, v.event, v.agent, logical, v.utc, v.turn, v.source); err != nil {
			t.Fatal(err)
		}
	}
	adb.Close()
	cID := store.ScopedID("observation", cs, strconv.Itoa(len(lines[0])+len(lines[1])+2), "message", "user")
	hID := store.ScopedID("observation", hs, "uid:uid-7", "user", "1795600802000")
	for _, v := range []struct{ src, id, session string }{{cs, cID, store.ScopedID("session", "codex", "native-session")}, {hs, hID, store.ScopedID("session", "hermes", hs, "native-h")}} {
		stamp := int64(1795600802000)
		cursor := activitystore.CursorState{Generation: 1, Offset: 1, Fingerprint: store.ScopedID("fingerprint", v.src), Status: "complete", SourceSize: 1}
		if v.src == cs {
			h := sha256.Sum256([]byte(data))
			cursor.Offset = int64(len(data))
			cursor.SourceSize = int64(len(data))
			cursor.Fingerprint = hex.EncodeToString(h[:])
			read, e := ai.ReadClockoliJSONLSource(ctx, codex, ai.ClockoliJSONLCursor{}, func(int64, bool, []byte) error { return nil })
			if e != nil {
				t.Fatal(e)
			}
			cursor.SourceIdentity = read.Cursor.SourceID
		}
		if v.src == hs {
			st, e := os.Stat(hermes)
			if e != nil {
				t.Fatal(e)
			}
			cursor.Offset = st.Size()
			cursor.SourceSize = st.Size()
			var physical string
			if e := ai.StreamLocalHermesSnapshotWithInfo(ctx, hermes, func(info ai.LocalHermesSnapshotInfo) error { physical = info.SourceIdentity; return nil }, func([]ai.LocalHermesRow) error { return nil }, func([]ai.LocalHermesSessionRow) error { return nil }); e != nil {
				t.Fatal("synthetic Hermes snapshot unreadable")
			}
			cursor.SourceIdentity = store.ScopedID("hermes-file", physical)
		}
		err = store.Apply(ctx, activitystore.Batch{Source: activitystore.Source{ID: v.src, Harness: map[bool]string{true: "codex", false: "hermes"}[v.src == cs], Type: map[bool]string{true: "jsonl", false: "sqlite"}[v.src == cs], CursorState: cursor}, Outcome: activitystore.ScanOutcome{Status: "complete"}, Sessions: []activitystore.Session{{ID: v.session, Status: "unknown"}}, Observations: []activitystore.Observation{{ID: v.id, SessionID: v.session, Kind: "message", Role: "user", TimestampMS: stamp}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Irrelevant evidence must not affect the one selected native activity.
	// The store lookup test also checks the ID-index query plan, not just output.
	noiseSource, err := store.SourceID("codex", "jsonl", filepath.Join(dir, "irrelevant.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	noiseSession := store.ScopedID("session", "irrelevant")
	noise := activitystore.Batch{Source: activitystore.Source{ID: noiseSource, Harness: "codex", Type: "jsonl", CursorState: activitystore.CursorState{Generation: 1, Offset: 1, SourceSize: 1, Fingerprint: store.ScopedID("fingerprint", "irrelevant"), Status: "complete"}}, Outcome: activitystore.ScanOutcome{Status: "complete"}, Sessions: []activitystore.Session{{ID: noiseSession, Status: "unknown"}}}
	for i := 0; i < 1200; i++ {
		noise.Observations = append(noise.Observations, activitystore.Observation{ID: store.ScopedID("irrelevant", strconv.Itoa(i)), SessionID: noiseSession, Kind: "message", Role: "user", TimestampMS: 1795600802000 + int64(i)})
	}
	if err := store.Apply(ctx, noise); err != nil {
		t.Fatal(err)
	}
	hash := func(path string) string {
		b, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		h := sha256.Sum256(b)
		return hex.EncodeToString(h[:])
	}
	config := Config{ActivityDB: activity, ActivitySHA256: hash(activity), Store: store, IdentityKey: key, AliasKey: alias, Sources: map[string]Source{"C1": {Agent: "codex", SourcePath: codex, SHA256: hash(codex)}, "H1": {Agent: "hermes", SourcePath: hermes, NativeSessionID: "native-h", SHA256: hash(hermes)}}}
	mapped, err := Build(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	if len(mapped) != 2 || mapped[ac].EvidenceID != cID || mapped[ah].EvidenceID != hID || mapped[ac].NativeTurnAlias != turnAlias || mapped[ah].NativeTurnAlias != "" || mapped[ac].SourceID != cs || mapped[ah].SourceID != hs {
		t.Fatal("incorrect exact mapping or lineage")
	}
	encoded, e := json.Marshal(mapped)
	if e != nil || strings.Contains(string(encoded), cID) || strings.Contains(string(encoded), hID) || strings.Contains(string(encoded), cs) || strings.Contains(string(encoded), hs) {
		t.Fatal("mapping serialized private identities")
	}
	// A same-timestamp alias with a different native locator cannot borrow evidence.
	mutate := func(query string, args ...any) {
		d, e := sql.Open("sqlite", activity)
		if e != nil {
			t.Fatal(e)
		}
		defer d.Close()
		if _, e = d.Exec(query, args...); e != nil {
			t.Fatal(e)
		}
	}
	mutate(`update activities set event_alias='Ewrong' where activity_alias=?`, ac)
	config.ActivitySHA256 = hash(activity)
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatal("same-time unrelated event accepted")
	}
	mutate(`update activities set event_alias=? where activity_alias=?`, aC, ac)
	config.ActivitySHA256 = hash(activity)
	mutate(`update activities set native_turn_alias='Twrong' where activity_alias=?`, ac)
	config.ActivitySHA256 = hash(activity)
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatal("fabricated Codex continuation accepted")
	}
	mutate(`update activities set native_turn_alias=? where activity_alias=?`, turnAlias, ac)
	config.ActivitySHA256 = hash(activity)
	mutate(`update activities set logical_alias='Swrong' where activity_alias=?`, ac)
	config.ActivitySHA256 = hash(activity)
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatal("fabricated Codex session lineage accepted")
	}
	mutate(`update activities set logical_alias=? where activity_alias=?`, logicalAlias, ac)
	config.ActivitySHA256 = hash(activity)
	mutate(`update activities set native_turn_alias='Twrong' where activity_alias=?`, ah)
	config.ActivitySHA256 = hash(activity)
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatal("fabricated Hermes turn accepted")
	}
	mutate(`update activities set native_turn_alias=null where activity_alias=?`, ah)
	config.ActivitySHA256 = hash(activity)
	mutate(`update activities set activity_alias='Awrong' where event_alias=?`, aC)
	config.ActivitySHA256 = hash(activity)
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatal("fabricated activity alias accepted")
	}
	mutate(`update activities set activity_alias=? where event_alias=?`, ac, aC)
	config.ActivitySHA256 = hash(activity)
	mutate(`insert into activities values(?,?,?,?,?,?,?)`, "A3", aC, "codex", "S1", "2026-11-25T10:00:02.000Z", turnAlias, "C1")
	config.ActivitySHA256 = hash(activity)
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatal("ambiguous duplicate evidence accepted")
	}
	mutate(`delete from activities where activity_alias='A3'`)
	config.ActivitySHA256 = hash(activity)
	delete(config.Sources, "H1")
	if got, e := Build(ctx, config); !errors.Is(e, ErrUnsupported) || got != nil {
		t.Fatal("missing source map accepted")
	}
	config.Sources["H1"] = Source{Agent: "hermes", SourcePath: hermes, NativeSessionID: "native-h", SHA256: hash(hermes)}
	// A compression child has its own native event alias, but the same copied
	// UID resolves to the parent's one collected observation. Two activities
	// may not independently claim that evidence identity.
	childEvent := attributioncorpus.IdentityEvent(key, "hermes", "H2", "row:8")
	childAlias := attributioncorpus.DigestAlias(alias, "E", childEvent)
	mutate(`insert into activities values(?,?,?,?,?,?,?)`, activityAlias(childAlias), childAlias, "hermes", "S1", "2026-11-25T10:00:02.000Z", nil, "H2")
	config.Sources["H2"] = Source{Agent: "hermes", SourcePath: hermes, NativeSessionID: "native-child", SHA256: hash(hermes)}
	config.ActivitySHA256 = hash(activity)
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatal("ambiguous copied-UID continuation accepted")
	}
	mutate(`delete from activities where source_id='H1'`)
	config.ActivitySHA256 = hash(activity)
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatal("child-only copied UID borrowed parent's observation")
	}
	mutate(`delete from activities where source_id='H2'`)
	delete(config.Sources, "H2")
	config.ActivitySHA256 = hash(activity)
	config.Sources["C1"] = Source{Agent: "codex", SourcePath: codex, SHA256: strings.Repeat("0", 64)}
	if got, e := Build(ctx, config); e == nil || got != nil {
		t.Fatal("unsealed source accepted")
	}
	config.Sources["C1"] = Source{Agent: "codex", SourcePath: codex, SHA256: hash(codex)}
	mutate(`insert into activities values(?,?,?,?,?,?,?)`, ah, aH, "hermes", "S1", "2026-11-25T10:00:02.000Z", nil, "H1")
	config.ActivitySHA256 = hash(activity)
	old, ok, err := store.Cursor(ctx, hs)
	if err != nil || !ok {
		t.Fatalf("Hermes cursor: %v %v", ok, err)
	}
	replacement := activitystore.Batch{Source: activitystore.Source{ID: hs, Harness: "hermes", Type: "sqlite", CursorState: old}, Expected: &old, Replace: true, Outcome: activitystore.ScanOutcome{Status: "complete"}, Sessions: []activitystore.Session{{ID: store.ScopedID("session", "hermes", hs, "native-h"), Status: "unknown"}}}
	replacement.Source.Generation++
	replacement.Observations = []activitystore.Observation{{ID: store.ScopedID("replacement", "unrelated"), SessionID: replacement.Sessions[0].ID, Kind: "message", Role: "user", TimestampMS: 1795600802000}}
	if err := store.Apply(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if got, e := Build(ctx, config); !errors.Is(e, ErrMismatch) || got != nil {
		t.Fatalf("replaced evidence accepted: %v", e)
	}
}
