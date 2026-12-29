package clockolitime

import (
	"strings"
	"testing"
)

func TestValidateGitTaskIndex(t *testing.T) {
	const valid = `{"version":1,"storageLogin":"user","tasks":{"https://github.com/team/repo/issues/12":{"totalSeconds":42,"sessionCount":1,"recordIds":["01ARZ3NDEKTSV4RRFFQ69G5FAV"],"title":"An issue","titleSourceId":"01ARZ3NDEKTSV4RRFFQ69G5FAV"}}}`
	if err := ValidateGitTaskIndex([]byte("\n"+valid), "user"); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, from, to string }{
		{"wrong owner", `"user"`, `"other"`},
		{"null total", `:42`, `:null`},
		{"negative total", `:42`, `:-1`},
		{"wrong count", `"sessionCount":1`, `"sessionCount":2`},
		{"orphan title source", `"title":"An issue",`, ""},
		{"unknown title source", `"titleSourceId":"01ARZ3NDEKTSV4RRFFQ69G5FAV"`, `"titleSourceId":"01ARZ3NDEKTSV4RRFFQ69G5FAW"`},
		{"null title", `"title":"An issue"`, `"title":null`},
		{"unknown summary field", `"title":"An issue"`, `"title":"An issue","extra":true`},
		{"duplicate record across tasks", `"https://github.com/team/repo/issues/12":{`,
			`"https://github.com/team/repo/issues/13":{"totalSeconds":1,"sessionCount":1,"recordIds":["01ARZ3NDEKTSV4RRFFQ69G5FAV"]},"https://github.com/team/repo/issues/12":{`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := strings.Replace(valid, tt.from, tt.to, 1)
			if err := ValidateGitTaskIndex([]byte(raw), "user"); err == nil {
				t.Fatalf("accepted invalid task index: %s", raw)
			}
		})
	}
}
