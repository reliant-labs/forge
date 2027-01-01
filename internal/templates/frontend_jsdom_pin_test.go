package templates

import (
	"regexp"
	"testing"
)

// jsdom below 27.4 takes parse5 7 (GHSA-wp8c-jm64-5g84, high); 29 and later
// ask for a newer Node than the web scaffolds declare.
func TestWebFrontendJSDOMPin(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"nextjs", "vite-spa"} {
		raw, err := templateFS.ReadFile("frontend/" + kind + "/package.json.tmpl")
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(`"jsdom": "([^"]+)"`).FindSubmatch(raw)
		if m == nil || string(m[1]) != "^27.4.0" {
			t.Errorf("%s: jsdom = %q, want ^27.4.0", kind, m)
		}
	}
}
