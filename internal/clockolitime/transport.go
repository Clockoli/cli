package clockolitime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// RepositoryScope is provenance from the sealed local transport, not an
// authorization to read a remote repository.
type RepositoryScope struct {
	ID           int64  `json:"id"`
	Branch       string `json:"branch"`
	HeadSHA      string `json:"headSha"`
	StorageLogin string `json:"storageLogin"`
}
type TransportSnapshot struct {
	RemoteTimer *Record   // The running record from the sealed Git tree, if present.
	ObservedAt  time.Time // Local timestamp of the validated completion marker.
	Snapshot    AttributionSnapshot
	Repository  RepositoryScope
	Actors      []TransportActor
	Provisional ProvisionalActiveContext
	// RelationshipMetadata is optional, sealed extension-supplied GitHub metadata.
	RelationshipMetadata []byte
	// GitLedgerDestination is set by the verified native Git transport when
	// no legacy numeric GitHub repository scope exists for this ledger.
	GitLedgerDestination string
	// Directory is the validated, sealed generation used by LoadDirectory.
	Directory string
}

func (t TransportSnapshot) LedgerDestination() string {
	if t.GitLedgerDestination != "" {
		return t.GitLedgerDestination
	}
	if t.Repository.ID <= 0 {
		return ""
	}
	return fmt.Sprintf("github:%d:%s", t.Repository.ID, t.Repository.Branch)
}

type TransportActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}
type transportManifest struct {
	Version    int               `json:"version"`
	Nonce      string            `json:"nonce"`
	Repository RepositoryScope   `json:"repository"`
	Actors     []TransportActor  `json:"actors"`
	Files      map[string]string `json:"files"`
}
type transportMarker struct {
	Version        int    `json:"version"`
	Nonce          string `json:"nonce"`
	ManifestSHA256 string `json:"manifestSha256"`
}

var transportNonceRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
var transportHashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
var transportHeadRE = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
var transportBranchRE = regexp.MustCompile(`^clockoli/users/[1-9][0-9]*$`)
var transportMonthRE = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)
var errTransport = errors.New("Clockoli time transport unavailable")

// strictTransportJSON rejects duplicate keys as well as unknown/missing fields.
func strictTransportJSON(b []byte, keys ...string) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if !json.Valid(b) || json.Unmarshal(b, &m) != nil || len(m) != len(keys) {
		return nil, errTransport
	}
	for _, key := range keys {
		if _, ok := m[key]; !ok {
			return nil, errTransport
		}
	}
	// json.Unmarshal otherwise silently accepts duplicate object keys.
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := uniqueTransportTokens(dec); err != nil {
		return nil, errTransport
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errTransport
	}
	return m, nil
}
func uniqueTransportTokens(d *json.Decoder) error {
	token, err := d.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return errTransport
			}
			seen[name] = true
			if err := uniqueTransportTokens(d); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	case '[':
		for d.More() {
			if err := uniqueTransportTokens(d); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	default:
		return errTransport
	}
}
func transportFilePath(path, login string) bool {
	if path == ".clockoli/tasks.json" || path == ".clockoli/attribution-relationships.json" || path == ".clockoli/provisional-active-context.json" || path == "active/"+login+".json" {
		return true
	}
	parts := strings.Split(path, "/")
	return len(parts) == 3 && parts[0] == "times" && transportMonthRE.MatchString(parts[1]) && parts[2] == login+".jsonl"
}
func transportRead(parent *os.Root, name string, limit int64) ([]byte, os.FileInfo, error) {
	file, err := checkedFile(parent, name, "")
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	return transportReadHandle(file, limit)
}
func transportReadHandle(file *os.File, limit int64) ([]byte, os.FileInfo, error) {
	stat, err := file.Stat()
	if err != nil || stat.Size() > limit || stat.Size() < 0 {
		return nil, nil, errTransport
	}
	b, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(b)) != stat.Size() {
		return nil, nil, errTransport
	}
	return b, stat, nil
}
func transportExactFile(b []byte, keys ...string) (map[string]json.RawMessage, error) {
	if len(b) == 0 || b[len(b)-1] != '\n' || len(b) > 1 && b[len(b)-2] == '\n' {
		return nil, errTransport
	}
	return strictTransportJSON(b, keys...)
}
func transportActorSet(actors []TransportActor, login string) (map[TransportActor]bool, error) {
	set := map[TransportActor]bool{}
	for _, a := range actors {
		if a.Kind == "" || a.ID == "" || a.Name != login || set[a] {
			return nil, errTransport
		}
		set[a] = true
	}
	return set, nil
}
func transportActorsFromBytes(path string, b []byte, actors map[TransportActor]bool) error {
	lines := [][]byte{b}
	if strings.HasPrefix(path, "times/") {
		lines = bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n"))
	}
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		var v struct {
			Actor TransportActor `json:"actor"`
		}
		if json.Unmarshal(line, &v) != nil || v.Actor.Kind == "" || v.Actor.ID == "" || v.Actor.Name == "" {
			return errTransport
		}
		actors[v.Actor] = true
	}
	return nil
}

// LoadTransport reads only the explicitly selected bridge root and generation.
// It does not discover generations, write records, or expose local paths on error.
func LoadTransport(bridgeRoot, nonce string) (TransportSnapshot, error) {
	result, err := loadTransport(bridgeRoot, nonce)
	if err != nil {
		return TransportSnapshot{}, errTransport
	}
	return result, nil
}
func loadTransport(bridgeRoot, nonce string) (TransportSnapshot, error) {
	fail := func() (TransportSnapshot, error) { return TransportSnapshot{}, errTransport }
	if !transportNonceRE.MatchString(nonce) || bridgeRoot == "" {
		return fail()
	}
	abs, err := filepath.Abs(bridgeRoot)
	if err != nil {
		return fail()
	}
	bridge, err := authorizedRoot(abs)
	if err != nil {
		return fail()
	}
	defer bridge.Close()
	markerName := nonce + ".complete.json"
	manifestName := nonce + ".manifest.json"
	// Keep the identity pinned through the final reopen. Linux can
	// recycle the inode immediately after an unlink of the last handle.
	markerPin, err := checkedFile(bridge, markerName, "")
	if err != nil {
		return fail()
	}
	defer markerPin.Close()
	markerBytes, markerInfo, err := transportReadHandle(markerPin, 4096)
	if err != nil {
		return fail()
	}
	markerMap, err := transportExactFile(markerBytes, "version", "nonce", "manifestSha256")
	if err != nil {
		return fail()
	}
	_ = markerMap
	var marker transportMarker
	if json.Unmarshal(markerBytes, &marker) != nil || marker.Version != 1 || marker.Nonce != nonce || !transportHashRE.MatchString(marker.ManifestSHA256) {
		return fail()
	}
	// Keep the identity pinned through the final reopen. Linux can
	// recycle the inode immediately after an unlink of the last handle.
	manifestPin, err := checkedFile(bridge, manifestName, "")
	if err != nil {
		return fail()
	}
	defer manifestPin.Close()
	manifestBytes, manifestInfo, err := transportReadHandle(manifestPin, 256<<10)
	if err != nil {
		return fail()
	}
	digest := sha256.Sum256(manifestBytes)
	if hex.EncodeToString(digest[:]) != marker.ManifestSHA256 {
		return fail()
	}
	raw, err := transportExactFile(manifestBytes, "version", "nonce", "repository", "actors", "files")
	if err != nil {
		return fail()
	}
	if _, err = strictTransportJSON(raw["repository"], "id", "branch", "headSha", "storageLogin"); err != nil {
		return fail()
	}
	var manifest transportManifest
	if json.Unmarshal(manifestBytes, &manifest) != nil || manifest.Version != 1 || manifest.Nonce != nonce || manifest.Repository.ID <= 0 || manifest.Repository.ID > 9007199254740991 || !transportBranchRE.MatchString(manifest.Repository.Branch) || !transportHeadRE.MatchString(manifest.Repository.HeadSHA) || !attributionLoginRE.MatchString(manifest.Repository.StorageLogin) || len(manifest.Files) < 1 || len(manifest.Files) > 2000 {
		return fail()
	}
	login := manifest.Repository.StorageLogin
	expected, err := transportActorSet(manifest.Actors, login)
	if err != nil {
		return fail()
	}

	// Inspect original array elements rather than a re-marshaled struct (which drops unknown keys).
	var rawActors []json.RawMessage
	if len(raw["actors"]) == 0 || raw["actors"][0] != '[' || json.Unmarshal(raw["actors"], &rawActors) != nil || len(rawActors) != len(manifest.Actors) {
		return fail()
	}
	for _, a := range rawActors {
		if _, err := strictTransportJSON(a, "kind", "id", "name"); err != nil {
			return fail()
		}
	}
	fileKeys := make([]string, 0, len(manifest.Files))
	for path := range manifest.Files {
		fileKeys = append(fileKeys, path)
	}
	if _, err := strictTransportJSON(raw["files"], fileKeys...); err != nil {
		return fail()
	}
	for path, hash := range manifest.Files {
		if !transportFilePath(path, login) || !transportHashRE.MatchString(hash) {
			return fail()
		}
	}
	if _, ok := manifest.Files[".clockoli/tasks.json"]; !ok {
		return fail()
	}
	generation, err := checkedChild(bridge, nonce, "")
	if err != nil {
		return fail()
	}
	defer generation.Close()
	genInfo, err := generation.Stat(".")
	if err != nil {
		return fail()
	}
	// Enumerate the whole tree with pinned directory handles. Every encountered
	// entry must be a declared file or one of its required ancestor directories.
	allowedDirs := map[string]bool{"times": true}
	for path := range manifest.Files {
		parts := strings.Split(path, "/")
		for i := 1; i < len(parts); i++ {
			allowedDirs[strings.Join(parts[:i], "/")] = true
		}
	}
	infos := map[string]os.FileInfo{}
	seen := map[string]bool{}
	foundActors := map[TransportActor]bool{}
	var relationshipMetadata []byte
	var provisionalMetadata []byte
	var pinnedActive []byte
	var total int64
	var walk func(*os.Root, string) error
	walk = func(dir *os.Root, prefix string) error {
		entries, e := rootEntries(dir)
		if e != nil || len(entries) > 2000 {
			return errTransport
		}
		for _, entry := range entries {
			path := entry.Name()
			if prefix != "" {
				path = prefix + "/" + path
			}
			if entry.IsDir() && entry.Type()&os.ModeSymlink == 0 && allowedDirs[path] {
				child, e := checkedChild(dir, entry.Name(), "")
				if e != nil {
					return errTransport
				}
				info, e := child.Stat(".")
				if e == nil {
					infos[path] = info
					e = walk(child, path)
				}
				child.Close()
				if e != nil {
					return errTransport
				}
			} else if entry.Type().IsRegular() {
				hash, ok := manifest.Files[path]
				if !ok || seen[path] {
					return errTransport
				}
				limit := int64(32 << 20)
				if strings.HasPrefix(path, "active/") {
					limit = 1<<20 + 1
				} else if path == ".clockoli/attribution-relationships.json" {
					limit = 256 << 10
				} else if path == ".clockoli/provisional-active-context.json" {
					limit = 1 << 20
				}
				b, info, e := transportRead(dir, entry.Name(), limit)
				if e != nil {
					return errTransport
				}
				total += int64(len(b))
				if total > 64<<20 {
					return errTransport
				}
				sum := sha256.Sum256(b)
				if hex.EncodeToString(sum[:]) != hash {
					return errTransport
				}
				if path != ".clockoli/tasks.json" {
					if path == ".clockoli/attribution-relationships.json" {
						relationshipMetadata = b
					} else if path == ".clockoli/provisional-active-context.json" {
						provisionalMetadata = b
					} else if e := transportActorsFromBytes(path, b, foundActors); e != nil {
						return e
					}
					if path == "active/"+login+".json" {
						pinnedActive = b
					}
				}
				infos[path] = info
				seen[path] = true
			} else {
				return errTransport
			}
		}
		return nil
	}
	if err := walk(generation, ""); err != nil || len(seen) != len(manifest.Files) || !allowedDirs["times"] {
		return fail()
	}
	// The writer creates times even when no monthly records exist.
	if _, ok := infos["times"]; !ok {
		return fail()
	}
	snapshot, err := LoadDirectory(filepath.Join(abs, nonce), login, Complete)
	if err != nil {
		return fail()
	}
	var remoteTimer *Record
	if len(pinnedActive) != 0 {
		record, err := ParseGitActive(pinnedActive, login)
		if err != nil {
			return fail()
		}
		remoteTimer = &record
	}
	provisional := ProvisionalActiveContext{}
	if len(provisionalMetadata) != 0 {
		provisional, err = DecodeProvisionalActiveContext(provisionalMetadata,
			manifest.Files[".clockoli/provisional-active-context.json"], login, snapshot.Records)
		if err != nil {
			return fail()
		}
		if (len(pinnedActive) == 0) != (provisional.Remote == nil) {
			return fail()
		}
		if provisional.Remote != nil && *remoteTimer != *provisional.Remote {
			return fail()
		}
		for _, record := range []*Record{provisional.Local, provisional.Remote} {
			if record != nil {
				foundActors[TransportActor{record.ActorKind, record.ActorID, login}] = true
			}
		}
	}
	for _, r := range snapshot.Records {
		a := TransportActor{r.ActorKind, r.ActorID, login}
		if !foundActors[a] {
			return fail()
		}
	}
	if len(expected) != len(foundActors) {
		return fail()
	}
	for actor := range expected {
		if !foundActors[actor] {
			return fail()
		}
	}
	// Recheck entry identities and bytes after decoding; reject replacements,
	// in-place mutations, or additional content observed across the read.
	fresh, err := authorizedRoot(abs)
	if err != nil {
		return fail()
	}
	defer fresh.Close()
	before, err := bridge.Stat(".")
	if err != nil {
		return fail()
	}
	after, err := fresh.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		return fail()
	}
	for _, v := range []struct {
		name  string
		info  os.FileInfo
		bytes []byte
		limit int64
	}{{markerName, markerInfo, markerBytes, 4096}, {manifestName, manifestInfo, manifestBytes, 256 << 10}} {
		b, info, e := transportRead(bridge, v.name, v.limit)
		if e != nil || !os.SameFile(info, v.info) || !bytes.Equal(b, v.bytes) {
			return fail()
		}
	}
	reopened, err := checkedChild(bridge, nonce, "")
	if err != nil {
		return fail()
	}
	reopenInfo, e := reopened.Stat(".")
	reopened.Close()
	if e != nil || !os.SameFile(genInfo, reopenInfo) {
		return fail()
	}
	// Rewalk, verifying identities, membership and hashes (not just size/mtime).
	oldInfos := infos
	infos = map[string]os.FileInfo{}
	seen = map[string]bool{}
	foundActors = map[TransportActor]bool{}
	total = 0
	if err := walk(generation, ""); err != nil || len(seen) != len(manifest.Files) || len(infos) != len(oldInfos) {
		return fail()
	}
	for path, info := range oldInfos {
		if !os.SameFile(info, infos[path]) {
			return fail()
		}
	}
	snapshot.bindTask(provisional)
	return TransportSnapshot{RemoteTimer: remoteTimer, ObservedAt: markerInfo.ModTime(), Snapshot: snapshot, Repository: manifest.Repository, Actors: manifest.Actors, Provisional: provisional, RelationshipMetadata: relationshipMetadata, Directory: filepath.Join(abs, nonce)}, nil
}
