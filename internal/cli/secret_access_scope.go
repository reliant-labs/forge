package cli

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Workflow sources an access entry can bind to.
const (
	workflowSourceAccount = "account"
	workflowSourceProject = "project"

	maxAllowedHosts = 20
)

// secretHostlessDeadline is the date after which an access entry with no
// hosts stops resolving, as YYYY-MM-DD. Empty means the date is not scheduled
// yet; the warning then says "in a future release".
const secretHostlessDeadline = ""

var definitionDigestRe = regexp.MustCompile(`^wfc1:[0-9a-fA-F]{64}$`)

// secretHostlessWarning is the stderr notice `secret allow` prints when no
// --host is given.
func secretHostlessWarning(deadline string) string {
	when := "entries without hosts will stop resolving in a future release"
	if deadline != "" {
		when = "values will stop resolving for entries without hosts after " + deadline
	}
	return "warning: secret access without --host is deprecated; " + when + "; add --host"
}

// accessScope is the optional source, ref, digest and hosts of an access
// entry, as given on the command line.
type accessScope struct {
	Source     string
	WorkflowID string
	Path       string
	Digest     string
	Hosts      []string
}

// ref is the source's reference: the draft id (account) or the repo path
// (project).
func (s accessScope) ref() string {
	if s.Source == workflowSourceAccount {
		return s.WorkflowID
	}
	return s.Path
}

// validate mirrors the control plane's checks so a bad value fails before a
// round trip. The control plane stays the authority.
func (s accessScope) validate() error {
	switch s.Source {
	case "", workflowSourceAccount, workflowSourceProject:
	default:
		return fmt.Errorf("--source must be %q or %q, got %q", workflowSourceAccount, workflowSourceProject, s.Source)
	}
	if s.Source == "" {
		switch {
		case s.WorkflowID != "":
			return fmt.Errorf("--workflow-id needs --source account")
		case s.Path != "":
			return fmt.Errorf("--path needs --source project")
		case s.Digest != "":
			return fmt.Errorf("--digest needs --source (and --workflow-id or --path): a digest names one workflow definition")
		}
	}
	switch s.Source {
	case workflowSourceAccount:
		if s.Path != "" {
			return fmt.Errorf("--path is for --source project; an account workflow is named by --workflow-id")
		}
		if strings.TrimSpace(s.WorkflowID) == "" {
			return fmt.Errorf("--source account needs --workflow-id <draft id>")
		}
		if s.WorkflowID != strings.TrimSpace(s.WorkflowID) {
			return fmt.Errorf("--workflow-id %q has leading or trailing whitespace", s.WorkflowID)
		}
	case workflowSourceProject:
		if s.WorkflowID != "" {
			return fmt.Errorf("--workflow-id is for --source account; a project workflow is named by --path")
		}
		if err := validateWorkflowPath(s.Path); err != nil {
			return err
		}
	}
	if s.Digest != "" && !definitionDigestRe.MatchString(s.Digest) {
		return fmt.Errorf("--digest %q is not a workflow definition digest: expected wfc1: followed by 64 hex digits", s.Digest)
	}
	if len(s.Hosts) > maxAllowedHosts {
		return fmt.Errorf("--host given %d times; at most %d hosts per entry", len(s.Hosts), maxAllowedHosts)
	}
	for _, h := range s.Hosts {
		if err := validateAllowedHost(h); err != nil {
			return err
		}
	}
	return nil
}

func validateWorkflowPath(p string) error {
	switch {
	case strings.TrimSpace(p) == "":
		return fmt.Errorf("--source project needs --path <repo-relative path of the workflow file>")
	case strings.HasPrefix(p, "/"):
		return fmt.Errorf("--path %q must be relative to the repository root (no leading /)", p)
	case strings.Contains(p, `\`):
		return fmt.Errorf(`--path %q must use / separators (no \)`, p)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return fmt.Errorf("--path %q must not contain a .. segment", p)
		}
	}
	return nil
}

// validateAllowedHost refuses a host the control plane would. It checks a
// copy: the value sent is the one the user typed, because the control plane
// canonicalizes (IDNA on the raw input, then lower-case) and a client doing it
// in a different order could change what the user meant.
func validateAllowedHost(h string) error {
	bad := func(why string) error { return fmt.Errorf("--host %q: %s", h, why) }
	if h == "" || strings.TrimSpace(h) != h || strings.ContainsAny(h, " \t\r\n") {
		return bad("must be a bare host name with no spaces")
	}
	if strings.ContainsAny(h, "*") {
		return bad("wildcards are not allowed; name each host exactly")
	}
	if strings.Contains(h, "://") || strings.ContainsAny(h, "/?#@") {
		return bad("must be a host name only, not a URL")
	}
	if _, err := netip.ParseAddr(strings.Trim(h, "[]")); err == nil || strings.HasPrefix(h, "[") {
		return bad("IP addresses are not allowed; use a host name")
	}
	if strings.Contains(h, ":") {
		return bad("ports are not allowed; only port 443 is ever used")
	}
	ascii, err := idna.Lookup.ToASCII(h)
	if err != nil {
		return bad("not a valid host name (" + err.Error() + ")")
	}
	ascii = strings.TrimSuffix(strings.ToLower(ascii), ".")
	switch {
	case !strings.Contains(ascii, "."):
		return bad("single-label names are not allowed; use a fully qualified host")
	case ascii == "localhost" || strings.HasSuffix(ascii, ".localhost"):
		return bad("localhost is not allowed")
	case strings.HasSuffix(ascii, ".local"):
		return bad(".local hosts are not allowed")
	case strings.HasSuffix(ascii, ".internal"):
		return bad(".internal hosts are not allowed")
	}
	if suffix, icann := publicsuffix.PublicSuffix(ascii); icann && suffix == ascii {
		return bad("a public suffix names many owners; use the host you call")
	}
	return nil
}

// shortWorkflowDigest is "wfc1:" and the first 12 hex digits, enough to compare by
// eye.
func shortWorkflowDigest(d string) string {
	const prefix = "wfc1:"
	if strings.HasPrefix(d, prefix) && len(d) > len(prefix)+12 {
		return d[:len(prefix)+12] + "…"
	}
	return d
}
