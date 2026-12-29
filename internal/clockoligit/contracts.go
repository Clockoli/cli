package clockoligit

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const markerLimit = 64 << 10

type ownerMarker struct {
	Version      int    `json:"version"`
	GitHubUserID int64  `json:"githubUserId"`
	StorageLogin string `json:"storageLogin"`
}

func exactObject(raw []byte, keys ...string) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil || len(m) != len(keys) {
		return nil, false
	}
	for _, key := range keys {
		if m[key] == nil {
			return nil, false
		}
	}
	return m, true
}

func parseOwner(raw []byte, branch string) (ownerMarker, error) {
	var owner ownerMarker
	if _, ok := exactObject(raw, "version", "githubUserId", "storageLogin"); !ok ||
		json.Unmarshal(raw, &owner) != nil || owner.Version != 1 ||
		owner.GitHubUserID <= 0 || owner.GitHubUserID > maxSafeInteger || !loginPattern.MatchString(owner.StorageLogin) {
		return owner, errors.New("malformed .clockoli/user.json")
	}
	if id, ok := personalID(branch); !ok || id != owner.GitHubUserID {
		return owner, errors.New("numeric owner ID in .clockoli/user.json disagrees with the branch name")
	}
	return owner, nil
}

var createdAtPattern = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{3})?Z$`)

func validRepositoryMarker(raw []byte) bool {
	m, ok := exactObject(raw, "repositoryFormatVersion", "createdAt", "createdBy", "users")
	if !ok || string(m["repositoryFormatVersion"]) != "1" {
		return false
	}
	creator, ok := exactObject(m["createdBy"], "id", "login")
	if !ok {
		return false
	}
	var login, createdAt string
	var users map[string]string
	id := string(creator["id"])
	if _, ok := parseID(id, true); !ok ||
		json.Unmarshal(creator["login"], &login) != nil ||
		json.Unmarshal(m["createdAt"], &createdAt) != nil || !createdAtPattern.MatchString(createdAt) ||
		json.Unmarshal(m["users"], &users) != nil || len(users) == 0 || len(users) > 1000 || users[id] != login {
		return false
	}
	if stamp, err := time.Parse(time.RFC3339Nano, createdAt); err != nil || stamp.Year() == 0 {
		return false
	}
	seen := make(map[string]bool, len(users))
	for id, login := range users {
		folded := strings.ToLower(login)
		if _, ok := parseID(id, true); !ok || !loginPattern.MatchString(login) || seen[folded] {
			return false
		}
		seen[folded] = true
	}
	return loginPattern.MatchString(login)
}

func branchForID(id int64) string { return personalPrefix + strconv.FormatInt(id, 10) }
