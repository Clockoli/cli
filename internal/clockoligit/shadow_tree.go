package clockoligit

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/Clockoli/cli/internal/clockolitime"
)

const sharedMarker = ".clockoli/config.json"

var monthlyPath = regexp.MustCompile(`^times/([0-9]{4}-(0[1-9]|1[0-2]))/([^/]+)\.jsonl$`)

// Read tree paths and blob IDs from immutable commits. Never use a Git path
// supplied by a time record, and never checkout content.
func (g gitClient) shadowPaths(ctx context.Context, cfg configuration, heads shadowRevisions) (map[string]string, error) {
	paths := map[string]string{}
	for _, tree := range []struct {
		head  string
		paths []string
	}{{heads.shared, []string{sharedMarker}}, {heads.personal, []string{".clockoli/user.json", ".clockoli/tasks.json", "times", "active"}}} {
		args := []string{"--no-lazy-fetch", "ls-tree", "-r", "-z", tree.head, "--"}
		raw, err := g.gitBounded(ctx, 1<<20, append(args, tree.paths...)...)
		if err != nil {
			return nil, err
		}
		for _, entry := range strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00") {
			if entry == "" {
				continue
			}
			fields, path, found := strings.Cut(entry, "\t")
			meta := strings.Fields(fields)
			if !found || len(meta) != 3 || meta[1] != "blob" ||
				(meta[0] != "100644" && meta[0] != "100755") || !oidPattern.MatchString(meta[2]) {
				return nil, errors.New("invalid storage tree blob")
			}
			if path == "active/.gitkeep" || path == "times/.gitkeep" {
				continue
			}
			match := monthlyPath.FindStringSubmatch(path)
			if path != sharedMarker && path != ".clockoli/user.json" && path != ".clockoli/tasks.json" &&
				path != "active/"+cfg.StorageLogin+".json" && (len(match) == 0 || match[3] != cfg.StorageLogin) {
				return nil, errors.New("unexpected owner or path in personal storage")
			}
			if _, dup := paths[path]; dup || len(paths) >= 2000 {
				return nil, errors.New("invalid Git storage tree cardinality")
			}
			paths[path] = meta[2]
		}
	}
	for _, path := range []string{sharedMarker, ".clockoli/tasks.json", ".clockoli/user.json"} {
		if paths[path] == "" {
			return nil, errors.New("required Clockoli blob missing")
		}
	}
	return paths, nil
}

func (g gitClient) blobSize(ctx context.Context, oid string) (int64, error) {
	raw, err := g.git(ctx, "--no-lazy-fetch", "cat-file", "-s", oid)
	if err != nil {
		return 0, err
	}
	size, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err == nil && size < 0 {
		err = errors.New("invalid blob size")
	}
	return size, err
}

func normalizeGitFile(cfg configuration, path, oid string, raw []byte) (cachedFile, error) {
	f := cachedFile{OID: oid, Bytes: int64(len(raw))}
	switch path {
	case sharedMarker:
		if len(raw) > markerLimit || !validRepositoryMarker(raw) {
			return f, errors.New("invalid_repository_marker")
		}
	case ".clockoli/user.json":
		owner, err := parseOwner(raw, cfg.PersonalBranch)
		if len(raw) > markerLimit || err != nil || owner.GitHubUserID != cfg.GitHubUserID || owner.StorageLogin != cfg.StorageLogin {
			return f, errors.New("branch_ownership_changed")
		}
	case ".clockoli/tasks.json":
		index, err := clockolitime.ParseGitTaskIndex(raw, cfg.StorageLogin)
		if err != nil {
			return f, errors.New("invalid_task_index")
		}
		f.Index = index
	case "active/" + cfg.StorageLogin + ".json":
		active, err := clockolitime.ParseGitActive(raw, cfg.StorageLogin)
		if err != nil {
			return f, errors.New("invalid_active_timer")
		}
		f.Active = &active
	default:
		match := monthlyPath.FindStringSubmatch(path)
		if len(match) == 0 {
			return f, errors.New("invalid_monthly_path")
		}
		records, err := clockolitime.ParseGitMonth(raw, match[1], cfg.StorageLogin)
		if err != nil {
			return f, errors.New("invalid_monthly_records")
		}
		f.Records = records
	}
	return f, nil
}
