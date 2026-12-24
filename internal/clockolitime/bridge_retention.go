package clockolitime

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Clockoli/cli/internal/privatefs"
)

const (
	bridgeExportsKept       = 8
	bridgeExportsMinKept    = 2
	bridgeExportMaxAge      = 48 * time.Hour
	bridgeExportReaderGrace = 15 * time.Minute
	bridgeExportPruneLimit  = 16
)

type bridgeExport struct {
	nonce    string
	finished time.Time
}

// PruneBridgeExports reclaims old completed transport snapshots after a
// successful sync. A snapshot copied out for offline replay is outside this
// policy. Never retire an outstanding request or the last usable snapshot.
func PruneBridgeExports(current TransportSnapshot, now time.Time) error {
	bridgePath, nonce := filepath.Dir(current.Directory), filepath.Base(current.Directory)
	if !transportNonceRE.MatchString(nonce) {
		return errBridgeRequest
	}
	root, err := calendarRoot(bridgePath)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := rootEntries(root)
	if err != nil {
		return err
	}
	var exports []bridgeExport
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".complete.json")
		if !ok || !transportNonceRE.MatchString(id) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		manifest, ok := bridgeRetentionManifest(root, id)
		if ok && sameBridgeRetentionScope(manifest.Repository, current.Repository) {
			exports = append(exports, bridgeExport{id, info.ModTime()})
		}
	}
	sort.Slice(exports, func(i, j int) bool { return exports[i].finished.After(exports[j].finished) })
	for i, checked := len(exports)-1, 0; i >= bridgeExportsMinKept && checked < bridgeExportPruneLimit; i-- {
		entry := exports[i]
		age := now.Sub(entry.finished)
		if i < bridgeExportsKept && age <= bridgeExportMaxAge {
			break
		}
		// Keep the newest timestamp as a group. A tie is already ambiguous
		// to the ordinary reader; retention must not turn it into a selection.
		if entry.nonce == nonce || entry.finished.Equal(exports[0].finished) || age < bridgeExportReaderGrace {
			continue
		}
		checked++
		if err := pruneBridgeExport(root, entry.nonce, current.Repository); err != nil {
			return err
		}
	}
	return nil
}

func bridgeExportIsIdle(root *os.Root, nonce string) bool {
	if _, err := root.Lstat("request.json"); os.IsNotExist(err) {
		return true
	}
	pending, _, err := bridgeReadRequest(root)
	return err == nil && pending != nonce
}

func bridgeRetentionManifest(root *os.Root, nonce string) (transportManifest, bool) {
	var manifest transportManifest
	markerBytes, _, err := transportRead(root, nonce+".complete.json", 4096)
	if err != nil {
		return manifest, false
	}
	var marker transportMarker
	if _, err := transportExactFile(markerBytes, "version", "nonce", "manifestSha256"); err != nil ||
		json.Unmarshal(markerBytes, &marker) != nil || marker.Version != 1 || marker.Nonce != nonce {
		return manifest, false
	}
	raw, _, err := transportRead(root, nonce+".manifest.json", 256<<10)
	if err != nil {
		return manifest, false
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != marker.ManifestSHA256 {
		return manifest, false
	}
	if _, err := transportExactFile(raw, "version", "nonce", "repository", "actors", "files"); err != nil ||
		json.Unmarshal(raw, &manifest) != nil || manifest.Version != 1 || manifest.Nonce != nonce ||
		!attributionLoginRE.MatchString(manifest.Repository.StorageLogin) || len(manifest.Files) == 0 || len(manifest.Files) > 2000 {
		return manifest, false
	}
	for file, hash := range manifest.Files {
		if !transportFilePath(file, manifest.Repository.StorageLogin) || !transportHashRE.MatchString(hash) {
			return manifest, false
		}
	}
	return manifest, true
}

func sameBridgeRetentionScope(a, b RepositoryScope) bool {
	return a.ID == b.ID && a.Branch == b.Branch && a.StorageLogin == b.StorageLogin
}

func pruneBridgeExport(root *os.Root, nonce string, scope RepositoryScope) error {
	if !bridgeExportIsIdle(root, nonce) {
		return nil
	}
	manifest, ok := bridgeRetentionManifest(root, nonce)
	if !ok || !sameBridgeRetentionScope(manifest.Repository, scope) {
		return nil
	}
	generation, err := checkedChild(root, nonce, "")
	if err != nil {
		return nil
	}
	defer generation.Close()
	allowedDirs := map[string]bool{"times": true}
	for file := range manifest.Files {
		for parent := path.Dir(file); parent != "."; parent = path.Dir(parent) {
			allowedDirs[parent] = true
		}
	}
	var files, dirs []string
	err = fs.WalkDir(generation.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := privatefs.Perm(filepath.Join(generation.Name(), name), info)
		if info.IsDir() && allowedDirs[name] && mode == 0700 {
			dirs = append(dirs, name)
		} else if info.Mode().IsRegular() && manifest.Files[name] != "" && mode == 0600 {
			files = append(files, name)
		} else {
			return errBridgeRequest
		}
		return nil
	})
	if err != nil || !bridgeExportIsIdle(root, nonce) {
		return nil // Unexpected or newly in-flight generation stays intact.
	}
	// Delete only manifest-listed files and empty directories; the marker
	// remains until the generation is gone, so interruptions are retryable.
	for _, name := range files {
		if err := generation.Remove(name); err != nil {
			return err
		}
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := generation.Remove(dirs[i]); err != nil {
			return err
		}
	}
	if err := generation.Close(); err != nil {
		return err
	}
	if err := root.Remove(nonce); err != nil {
		return err
	}
	if err := root.Remove(nonce + ".complete.json"); err != nil {
		return err
	}
	return root.Remove(nonce + ".manifest.json")
}
