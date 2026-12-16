package attributionparity

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A desktop-generated attachment directory is a container, not a Git
// repository. Never reinterpret an arbitrary suffix, Git checkout or branch.
func DesktopContainer(path, session string) string {
	if session == "" {
		return ""
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return ""
	}
	f, e := os.Open(path)
	if e != nil {
		return ""
	}
	defer f.Close()
	line, e := bufio.NewReaderSize(f, 256<<10).ReadSlice('\n')
	var h struct {
		Type    string
		Payload struct {
			ID, Originator, CWD string
			Roots               []string `json:"runtime_workspace_roots"`
			Git                 json.RawMessage
		}
	}
	if e != nil || json.Unmarshal(line, &h) != nil || h.Type != "session_meta" {
		return ""
	}
	m := h.Payload
	if m.ID != session || m.Originator != "Codex Desktop" || len(m.Git) != 0 || !filepath.IsAbs(m.CWD) || len(m.Roots) != 1 || filepath.Dir(filepath.Dir(m.CWD)) != m.Roots[0] {
		return ""
	}
	if _, e = time.Parse("2006-01-02", filepath.Base(filepath.Dir(m.CWD))); e != nil {
		return ""
	}
	folder := filepath.Base(m.CWD)
	if !strings.HasPrefix(folder, "files-pasted-by-the-user-") {
		return ""
	}
	return folder
}

func desktopTurns(db *sql.DB, containers map[string]string) (map[string]string, error) {
	names := map[string]string{}
	if len(containers) == 0 {
		return names, nil
	}
	rows, e := db.Query("select activity_alias,source_id from activities where agent='codex'")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var alias, source string
		if e = rows.Scan(&alias, &source); e != nil {
			return nil, e
		}
		if folder := containers[source]; folder != "" {
			names[alias] = folder
		}
	}
	return names, rows.Err()
}

// Require corroboration from the human-supplied heading and a unique
// catalog project. A neutral container never grants scope by itself.
func resolveContainer(a *turnEvidence, folder string, projects map[string]string) {
	if a.Row.Agent != "codex" || !a.Safe || folder == "" || a.Row.Repository.String != folder || a.Row.Branch.String != "" {
		return
	}
	name := strings.TrimPrefix(folder, "files-pasted-by-the-user-")
	if projects[name] == "" || len(name) < 4 {
		return
	}
	a.Project = name
}
func registerProject(m map[string]string, url string) {
	p := strings.Split(strings.ToLower(url), "/")
	if len(p) < 7 {
		return
	}
	name := strings.TrimSuffix(p[4], "-issues")
	if owner, ok := m[name]; ok && owner != p[3] {
		m[name] = ""
	} else {
		m[name] = p[3]
	}
}
