package clockoli

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestCuratedHermesAttestationRejectsChangedSourceAndUnknownFields(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "curated.sqlite")
	if err := os.WriteFile(source, []byte("synthetic source"), 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("synthetic source"))
	manifest := filepath.Join(dir, "allowlist.json")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(manifest, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	valid := fmt.Sprintf(`{"source_sha256":%q,"message_ids":[1]}`, hex.EncodeToString(sum[:]))
	write(valid)
	ids, hash, err := loadCuratedHermesUsers(manifest, source)
	if err != nil || len(ids) != 1 || !ids[1] || len(hash) != 64 {
		t.Fatal("valid attestation rejected")
	}
	for _, malformed := range []string{
		fmt.Sprintf(`{"source_sha256":%q,"message_ids":[1],"extra":true}`, hex.EncodeToString(sum[:])),
		fmt.Sprintf(`{"source_sha256":%q,"message_ids":[1,1]}`, hex.EncodeToString(sum[:])),
		fmt.Sprintf(`{"source_sha256":%q,"message_ids":[0]}`, hex.EncodeToString(sum[:])),
		fmt.Sprintf(`{"source_sha256":%q,"message_ids":[]}`, hex.EncodeToString(sum[:])),
	} {
		write(malformed)
		if _, _, err := loadCuratedHermesUsers(manifest, source); err == nil {
			t.Fatal("malformed attestation accepted")
		}
	}
	write(valid)
	if err := os.WriteFile(source, []byte("changed source"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadCuratedHermesUsers(manifest, source); err == nil {
		t.Fatal("changed source accepted")
	}
}

func TestCuratedHermesAttestationRejectsUncheckpointedWAL(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "curated.sqlite")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{
		"CREATE TABLE messages(id INTEGER PRIMARY KEY, content TEXT)",
		"INSERT INTO messages VALUES (1, 'original synthetic text')",
		"PRAGMA journal_mode=WAL",
		"PRAGMA wal_checkpoint(TRUNCATE)",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(before)
	manifest := filepath.Join(dir, "allowlist.json")
	if err := os.WriteFile(manifest, []byte(fmt.Sprintf(`{"source_sha256":%q,"message_ids":[1]}`, hex.EncodeToString(hash[:]))), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE messages SET content='changed synthetic text' WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(after) != hash {
		t.Fatal("fixture did not retain the same main-file hash")
	}
	if info, err := os.Stat(source + "-wal"); err != nil || info.Size() == 0 {
		t.Fatal("fixture did not produce an uncheckpointed WAL")
	}
	if _, _, err := loadCuratedHermesUsers(manifest, source); err == nil {
		t.Fatal("attestation accepted a different WAL-visible message at the same main-file hash")
	}
}
