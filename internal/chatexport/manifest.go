package chatexport

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const maxClaudeArchiveBytes = 512 << 20

var claudePartName = regexp.MustCompile(`^conversations-[0-9]+\.zip$`)

type claudeManifest struct {
	DataFiles []struct {
		Category  string `json:"category"`
		Filename  string `json:"filename"`
		ExportURL string `json:"export_url"`
	} `json:"data_files"`
}

// PrepareSource resolves a Claude manifest or ZIP to private temporary JSON
// files. A cached or adjacent archive is preferred, so a one-use export link
// is never fetched again on an unchanged import. The returned cleanup must be
// called after the import. Ordinary JSON/HTML sources are returned unchanged.
func PrepareSource(ctx context.Context, source, cacheRoot string, dry bool) (string, func(), error) {
	noop := func() {}
	info, err := os.Lstat(source)
	if err != nil {
		return "", noop, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", noop, errors.New("chat export source cannot be a symlink")
	}
	if info.IsDir() {
		entries, err := os.ReadDir(source)
		if err != nil {
			return "", noop, err
		}
		var manifests []string
		for _, entry := range entries {
			if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), "manifest-") && strings.HasSuffix(entry.Name(), ".json") {
				manifests = append(manifests, filepath.Join(source, entry.Name()))
			}
			if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), "conversations") && strings.HasSuffix(entry.Name(), ".json") {
				return source, noop, nil
			}
		}
		if len(manifests) == 1 {
			source = manifests[0]
		} else if len(manifests) > 1 {
			return "", noop, errors.New("multiple Claude manifests; select one manifest file")
		} else {
			return source, noop, nil
		}
	}
	if !strings.HasSuffix(strings.ToLower(source), ".zip") && !strings.HasPrefix(filepath.Base(source), "manifest-") {
		return source, noop, nil
	}
	work, err := os.MkdirTemp("", "clockoli-chat-export-")
	if err != nil {
		return "", noop, err
	}
	cleanup := func() { _ = os.RemoveAll(work) }
	if err = os.Chmod(work, 0700); err != nil {
		cleanup()
		return "", noop, err
	}
	var parts []string
	if strings.HasSuffix(strings.ToLower(source), ".zip") {
		parts = []string{source}
	} else {
		parts, err = prepareClaudeManifest(ctx, source, cacheRoot, work, dry)
		if err != nil {
			cleanup()
			return "", noop, err
		}
	}
	for i, part := range parts {
		name := fmt.Sprintf("conversations-%06d.json", i)
		if err = extractClaudePart(part, filepath.Join(work, name)); err != nil {
			cleanup()
			return "", noop, fmt.Errorf("%s: %w", filepath.Base(part), err)
		}
	}
	return work, cleanup, nil
}

func prepareClaudeManifest(ctx context.Context, path, cacheRoot, work string, dry bool) ([]string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(body) > 1<<20 {
		return nil, errors.New("Claude manifest exceeds size limit")
	}
	var manifest claudeManifest
	if err = json.Unmarshal(body, &manifest); err != nil {
		return nil, fmt.Errorf("invalid Claude manifest: %w", err)
	}
	var entries []struct{ name, link string }
	for _, item := range manifest.DataFiles {
		if item.Category != "conversations" {
			continue
		}
		if !claudePartName.MatchString(item.Filename) || !validClaudeExportURL(item.ExportURL) {
			return nil, errors.New("invalid Claude conversation archive reference")
		}
		entries = append(entries, struct{ name, link string }{item.Filename, item.ExportURL})
	}
	if len(entries) == 0 {
		return nil, errors.New("Claude manifest contains no conversation archives")
	}
	if len(entries) > 64 {
		return nil, errors.New("Claude manifest contains too many conversation archives")
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		if seen[entry.name] {
			return nil, errors.New("duplicate Claude conversation archive name")
		}
		seen[entry.name] = true
	}
	digest := sha256.Sum256(body)
	cache := filepath.Join(cacheRoot, "chat-exports", hex.EncodeToString(digest[:]))
	var parts []string
	for _, entry := range entries {
		adjacent := filepath.Join(filepath.Dir(path), entry.name)
		cached := filepath.Join(cache, entry.name)
		if regularClaudeArchive(cached) {
			parts = append(parts, cached)
			continue
		}
		if regularClaudeArchive(adjacent) {
			if dry {
				parts = append(parts, adjacent)
				continue
			}
			if err := os.MkdirAll(cache, 0700); err != nil {
				return nil, err
			}
			if err := copyClaudeArchiveFile(adjacent, cached); err != nil {
				return nil, fmt.Errorf("%s: cannot cache local archive: %w", entry.name, err)
			}
			parts = append(parts, cached)
			continue
		}
		dir := cache
		if dry {
			dir = work
		} else if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		target := filepath.Join(dir, entry.name)
		err := downloadClaudePart(ctx, entry.link, target)
		if errors.Is(err, errClaudeBrowserRequired) {
			err = browserFetchClaudePart(ctx, entry.link, entry.name, filepath.Dir(path), target)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.name, err)
		}
		parts = append(parts, target)
	}
	return parts, nil
}

var errClaudeBrowserRequired = errors.New("Claude export requires an authenticated browser or a fresh link")
var errClaudeLinkExpired = errors.New("Claude export link expired or was already used; request a fresh export")

func regularClaudeArchive(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= maxClaudeArchiveBytes
}

func downloadClaudePart(ctx context.Context, link, target string) error {
	client := &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 5 || req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Hostname() != "claude.ai" && req.URL.Hostname() != "storage.googleapis.com" {
			return errors.New("unsafe Claude export redirect")
		}
		return nil
	}}
	return downloadClaudePartWithClient(ctx, client, link, target)
}

func downloadClaudePartWithClient(ctx context.Context, client *http.Client, link, target string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return errors.New("invalid Claude export request")
	}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("Claude export download unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errClaudeBrowserRequired
	}
	if resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusNotFound {
		return errClaudeLinkExpired
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Claude export returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxClaudeArchiveBytes {
		return errors.New("Claude archive exceeds size limit")
	}
	return copyClaudeArchive(resp.Body, target)
}

func copyClaudeArchive(input io.Reader, target string) error {
	file, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".partial-")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer os.Remove(tmp)
	n, copyErr := io.Copy(file, io.LimitReader(input, maxClaudeArchiveBytes+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || n > maxClaudeArchiveBytes {
		return errors.New("Claude archive download failed or exceeded size limit")
	}
	return os.Rename(tmp, target)
}

func browserFetchClaudePart(ctx context.Context, link, name, manifestDir, target string) error {
	var command []string
	switch runtime.GOOS {
	case "darwin":
		command = []string{"open", link}
	case "windows":
		command = []string{"rundll32", "url.dll,FileProtocolHandler", link}
	default:
		command = []string{"xdg-open", link}
	}
	started := time.Now()
	if err := exec.CommandContext(ctx, command[0], command[1:]...).Run(); err != nil {
		return errors.New("Claude export requires an authenticated browser; browser launch failed")
	}
	locations := []string{manifestDir}
	if home, err := os.UserHomeDir(); err == nil {
		locations = append(locations, filepath.Join(home, "Downloads"))
	}
	if custom := os.Getenv("CLOCKOLI_CHAT_EXPORT_DOWNLOAD_DIR"); custom != "" && filepath.IsAbs(custom) {
		locations = append(locations, custom)
	}
	timer := time.NewTimer(45 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		for _, dir := range locations {
			path := filepath.Join(dir, name)
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxClaudeArchiveBytes || info.ModTime().Before(started) {
				continue
			}
			if err := copyClaudeArchiveFile(path, target); err == nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("Claude browser download did not complete; link may be expired or already used")
		case <-tick.C:
		}
	}
}

func copyClaudeArchiveFile(path, target string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return copyClaudeArchive(f, target)
}

func validClaudeExportURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() == "claude.ai" && u.User == nil && strings.HasPrefix(u.Path, "/export/")
}

func extractClaudePart(path, output string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxClaudeArchiveBytes {
		return errors.New("Claude archive missing, unsafe or oversized")
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer z.Close()
	if len(z.File) != 1 || z.File[0].Name != "conversations.json" || z.File[0].UncompressedSize64 > maxClaudeArchiveBytes || !z.File[0].Mode().IsRegular() {
		return errors.New("Claude archive must contain only conversations.json")
	}
	in, err := z.File[0].Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(out, io.LimitReader(in, maxClaudeArchiveBytes+1))
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil || n > maxClaudeArchiveBytes {
		return errors.New("Claude archive extraction failed or exceeded size limit")
	}
	return nil
}
