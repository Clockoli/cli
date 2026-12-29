package strategyd

import "testing"

func TestTransmissionDistinguishesAPIRoutesFromLocalPaths(t *testing.T) {
	for _, text := range []string{"GET /users/show", "POST /admin/users/edit", "https://example.test/users/index", "Read the `/users/details` endpoint"} {
		if !safeText(text) {
			t.Errorf("API route rejected: %s", text)
		}
	}
	for _, text := range []string{"/Users/example", "Read '/Users/example/file'", "file:///Users/example/file", "config=`/Users/example/file`", "Read ~/Documents/data", "Read (/home/example/private)", "Use /private/var/sensitive"} {
		if safeText(text) {
			t.Errorf("private path accepted: %s", text)
		}
	}
}
