package apps

import (
	"net/http"
	"testing"
)

// An app's JSON error body is cut down to its own words; a body in no known shape
// is kept as it came.
func TestHTTPErrorKeepsTheAppsOwnWords(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"seerr", `{"message":"request/body/id is read-only","errors":[{"path":"/body/id","message":"is read-only","errorCode":"readOnly.openapi.validation"}]}`,
			"PUT http://seerr:5055/api/v1/settings/radarr/0: 400 Bad Request: request/body/id is read-only"},
		{"error string", `{"error":"invalid credentials"}`,
			"PUT http://seerr:5055/api/v1/settings/radarr/0: 400 Bad Request: invalid credentials"},
		{"problem details", `{"title":"One or more validation errors occurred.","errors":{"Port":["must be a number"],"Host":["is required"]}}`,
			"PUT http://seerr:5055/api/v1/settings/radarr/0: 400 Bad Request: One or more validation errors occurred.; Host: is required; Port: must be a number"},
		{"arr validation", `[{"propertyName":"Path","errorMessage":"Folder is not writable"}]`,
			"PUT http://seerr:5055/api/v1/settings/radarr/0: 400 Bad Request: Path: Folder is not writable"},
		{"plain text", "nope\n  not today",
			"PUT http://seerr:5055/api/v1/settings/radarr/0: 400 Bad Request: nope not today"},
		{"json in no known shape", `{"code":7}`,
			`PUT http://seerr:5055/api/v1/settings/radarr/0: 400 Bad Request: {"code":7}`},
		{"empty", "", "PUT http://seerr:5055/api/v1/settings/radarr/0: 400 Bad Request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := &HTTPError{Method: http.MethodPut, URL: "http://seerr:5055/api/v1/settings/radarr/0", Status: http.StatusBadRequest, Body: tc.body}
			if got := err.Error(); got != tc.want {
				t.Fatalf("Error() = %q, want %q", got, tc.want)
			}
		})
	}
}
