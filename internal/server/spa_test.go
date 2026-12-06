package server

import (
	"encoding/json"
	"strings"
	"testing"
)

type spaBootstrapEnvelope struct {
	Page      string          `json:"page"`
	Title     string          `json:"title"`
	AdminPath string          `json:"admin_path"`
	Data      json.RawMessage `json:"data"`
}

func extractBootstrap(t *testing.T, body string) spaBootstrapEnvelope {
	t.Helper()
	const startMarker = `<script id="litepay-bootstrap" type="application/json">`
	const endMarker = `</script>`
	i := strings.Index(body, startMarker)
	if i < 0 {
		t.Fatalf("missing litepay-bootstrap script in response:\n%s", body)
	}
	rest := body[i+len(startMarker):]
	j := strings.Index(rest, endMarker)
	if j < 0 {
		t.Fatalf("unterminated litepay-bootstrap script in response")
	}
	var env spaBootstrapEnvelope
	if err := json.Unmarshal([]byte(rest[:j]), &env); err != nil {
		t.Fatalf("unmarshal bootstrap JSON: %v\nraw=%s", err, rest[:j])
	}
	return env
}

func decodeBootstrapData[T any](t *testing.T, body string) (spaBootstrapEnvelope, T) {
	t.Helper()
	env := extractBootstrap(t, body)
	var dst T
	if err := json.Unmarshal(env.Data, &dst); err != nil {
		t.Fatalf("decode bootstrap data for page %q: %v\nraw=%s", env.Page, err, string(env.Data))
	}
	return env, dst
}
