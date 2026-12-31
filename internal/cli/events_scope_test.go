package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/cloud"
	"github.com/reliant-labs/forge/pkg/cloudcred"
)

// A session hands out the scopes it is asked for, and the control plane leaves
// a family the token has no scope for out of the answer, with no error. So a
// read that does not ask for obs:read finds no alert, though there is one.
func TestEventsList_AsksItsSignInForTheScopeOfTheTypes(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir) // outside any project
	asked := filepath.Join(dir, "asked")
	helper := filepath.Join(dir, "helper.sh")
	script := `#!/bin/sh
req=$(cat)
printf '%s\n' "$req" >>"` + asked + `"
case "$req" in
*obs:read*) echo '{"version":1,"token":"with-obs","scopes":["obs:read"]}' ;;
*) echo '{"version":1,"token":"without-obs","scopes":["deploy:read"]}' ;;
esac
`
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_HOME", filepath.Join(dir, "home"))
	t.Setenv(cloud.DefaultTokenEnv, "")
	t.Setenv(cloudcred.HelperEnv, cloudcred.FormatCommand([]string{helper}))

	fake, _ := newFakeEventsServer(t, testEvent("alert.firing", time.Now(), map[string]any{"rule": "HighErrors", "severity": "critical"}))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer with-obs" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"events":[],"nextCursor":"0","headCursor":"0"}`))
			return
		}
		fake.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	useUnboundControlPlane(t, srv.URL)

	cmd := newEventsCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"list", "--type", "alert.*", "--json"})
	if err := cmd.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	var doc struct {
		Events []json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Events) != 1 {
		t.Errorf("the firing alert is missing: %s", out.String())
	}
	reqs, err := os.ReadFile(asked)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(reqs), ":write") || strings.Contains(string(reqs), "secret:") || strings.Contains(string(reqs), "deploy:") {
		t.Errorf("asked for more than reading alerts needs: %s", reqs)
	}
}
