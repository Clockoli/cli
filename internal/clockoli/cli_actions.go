package clockoli

import (
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var storageSlug = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99}$`)
var actionRunPath = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9][a-zA-Z0-9-]{0,38}/[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,99})/actions/runs/([1-9][0-9]{0,18})(/job/[1-9][0-9]{0,18})?/?$`)
var gitObject = regexp.MustCompile(`^[a-f0-9]{40}$`)

type actionRun struct {
	ID     int64
	Event  string
	SHA    string `json:"head_sha"`
	Branch string `json:"head_branch"`
	Repo   struct {
		Name string `json:"full_name"`
	} `json:"repository"`
	PRs []struct {
		Number int64
		Head   struct{ Ref string }
		Base   struct{ Repo struct{ URL string } }
	} `json:"pull_requests"`
}

func actionProof(body []byte, repo, id, task string) string {
	var v actionRun
	if json.Unmarshal(body, &v) != nil || strconv.FormatInt(v.ID, 10) != id || v.Event != "pull_request" || !strings.EqualFold(v.Repo.Name, repo) || !gitObject.MatchString(v.SHA) || len(v.PRs) != 1 {
		return ""
	}
	p := v.PRs[0]
	// The PR's current head SHA may advance after this run. Record the
	// immutable run SHA and require the explicit, unique base PR identity.
	if p.Number <= 0 || v.Branch == "" || p.Head.Ref != v.Branch || !strings.EqualFold(p.Base.Repo.URL, "https://api.github.com/repos/"+repo) || !strings.EqualFold(task, "https://github.com/"+repo+"/pull/"+strconv.FormatInt(p.Number, 10)) {
		return ""
	}
	return v.SHA
}

// Only the scheduled path with an authenticated snapshot supplies this
// callback. No token is accessed by Clockoli. No run data goes to inference.
func githubRunLookup(ctx context.Context, login, destination string) func(string, string) string {
	// The existing numeric bridge scope has no authenticated slug. Never
	// guess from login, branch, task text or a run URL. No remote discovery.
	storage, _, _ := strings.Cut(strings.TrimPrefix(destination, "github:"), ":")
	if !strings.HasPrefix(destination, "github:") || !storageSlug.MatchString(storage) {
		return nil
	}

	checked, authorized := false, false
	remaining := 4
	read := func(path string) []byte {
		c, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(c, "gh", "api", "--hostname", "github.com", "--method", "GET", path)
		rd, e := cmd.StdoutPipe()
		if e != nil || cmd.Start() != nil {
			return nil
		}
		buf, e := io.ReadAll(io.LimitReader(rd, 256<<10))
		if e != nil || len(buf) >= 256<<10 {
			cancel()
			_ = cmd.Wait()
			return nil
		}
		if cmd.Wait() != nil {
			return nil
		}
		return buf
	}
	return func(run, pr string) string {
		m := actionRunPath.FindStringSubmatch(run)
		if m == nil || remaining <= 0 || strings.EqualFold(m[1], storage) || !strings.HasPrefix(strings.ToLower(pr), "https://github.com/"+strings.ToLower(m[1])+"/pull/") {
			return ""
		}
		if !checked {
			checked = true
			var user struct{ Login string }
			authorized = json.Unmarshal(read("user"), &user) == nil && login != "" && strings.EqualFold(user.Login, login)
		}
		if !authorized {
			return ""
		}
		remaining--
		return actionProof(read("repos/"+m[1]+"/actions/runs/"+m[2]), m[1], m[2], pr)
	}
}
