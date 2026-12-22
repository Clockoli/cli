package clockoligit

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const personalPrefix = "clockoli/users/"
const maxSafeInteger = 9007199254740991

var (
	loginPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	repoPattern  = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)
	hostPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	idPattern    = regexp.MustCompile(`^[1-9][0-9]*$`)
)

type reference struct {
	coordinates string
	remote      string
	host        string
	port        string
	branch      string
}

func parseReference(value string) (reference, error) {
	ref := reference{host: "github.com"}
	invalid := errors.New("enter owner/repository, a GitHub HTTPS repository or storage branch URL, or a Git SSH repository URL")
	if value == "" || strings.ContainsAny(value, "\\?#\x00\r\n\t ") {
		return ref, invalid
	}
	path := value
	sshURL := false
	switch {
	case strings.Contains(value, "://"):
		u, err := url.Parse(value)
		if err != nil || u.Opaque != "" || u.Host == "" || !strings.HasPrefix(u.Path, "/") {
			return ref, invalid
		}
		path = strings.TrimPrefix(u.Path, "/")
		switch u.Scheme {
		case "https":
			if !strings.EqualFold(u.Host, "github.com") || u.User != nil {
				return ref, invalid
			}
			if coordinates, branch, found := strings.Cut(path, "/tree/"); found {
				path, ref.branch = coordinates, strings.TrimSuffix(branch, "/")
				if _, ok := personalID(ref.branch); !ok {
					return ref, errors.New("the branch URL must point directly to an existing clockoli/users/<GitHub ID> branch")
				}
			}
		case "ssh":
			if u.User == nil || u.User.String() != "git" {
				return ref, invalid
			}
			ref.host, ref.port, sshURL = u.Hostname(), u.Port(), true
			if ref.port != "" {
				port, err := strconv.ParseUint(ref.port, 10, 16)
				if err != nil || port == 0 {
					return ref, invalid
				}
			}
		default:
			return ref, invalid
		}
	case strings.HasPrefix(value, "git@"):
		host, name, found := strings.Cut(strings.TrimPrefix(value, "git@"), ":")
		if !found {
			return ref, invalid
		}
		ref.host, path = host, name
	}
	owner, name, found := strings.Cut(strings.TrimSuffix(path, "/"), "/")
	name = strings.TrimSuffix(name, ".git")
	if !found || !loginPattern.MatchString(owner) || !repoPattern.MatchString(name) ||
		name == "." || name == ".." || !hostPattern.MatchString(ref.host) {
		return ref, invalid
	}
	ref.coordinates = owner + "/" + name
	ref.remote = "git@" + ref.host + ":" + ref.coordinates + ".git"
	if sshURL {
		host := ref.host
		if ref.port != "" {
			host += ":" + ref.port
		}
		ref.remote = "ssh://git@" + host + "/" + ref.coordinates + ".git"
	}
	return ref, nil
}

func personalID(branch string) (int64, bool) {
	id, ok := strings.CutPrefix(branch, personalPrefix)
	return parseID(id, ok)
}

func parseID(value string, present bool) (int64, bool) {
	id, err := strconv.ParseInt(value, 10, 64)
	return id, present && err == nil && idPattern.MatchString(value) && id <= maxSafeInteger
}

func (ref reference) String() string {
	return fmt.Sprintf("%s (%s)", ref.coordinates, ref.remote)
}
