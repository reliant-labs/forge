package cli

import (
	"fmt"
	"net"
	"net/netip"
	"path"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

// Workflow sources an access entry can bind to.
const (
	workflowSourceAccount = "account"
	workflowSourceProject = "project"

	maxAllowedHosts = 20
	maxHostLen      = 253
	maxHostLabelLen = 63
)

// secretHostlessDeadline is the date after which an access entry with no
// hosts stops resolving, as YYYY-MM-DD. Empty means the date is not scheduled
// yet; the warning then says "in a future release".
const secretHostlessDeadline = ""

var definitionDigestRe = regexp.MustCompile(`^wfc1:[0-9a-f]{64}$`)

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
//
// A flag value can be a pasted credential, so no error here repeats one: each
// names the flag and, for a repeated flag, the position of the offending
// value.
func (s accessScope) validate() error {
	switch s.Source {
	case "", workflowSourceAccount, workflowSourceProject:
	default:
		return fmt.Errorf("--source must be %q or %q", workflowSourceAccount, workflowSourceProject)
	}
	if s.Source == "" {
		switch {
		case s.WorkflowID != "":
			return fmt.Errorf("--workflow-id needs --source account")
		case s.Path != "":
			return fmt.Errorf("--path needs --source project")
		case s.Digest != "":
			return fmt.Errorf("--digest needs --source (and --workflow-id or --path): a digest names one workflow version")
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
			return fmt.Errorf("--workflow-id has leading or trailing whitespace")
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
		return fmt.Errorf("--digest is not a workflow version digest: expected wfc1: followed by 64 lower-case hex digits")
	}
	if len(s.Hosts) > maxAllowedHosts {
		return fmt.Errorf("--host given %d times; at most %d hosts per entry", len(s.Hosts), maxAllowedHosts)
	}
	for i, h := range s.Hosts {
		if _, err := canonicalHost(h); err != nil {
			return fmt.Errorf("--host #%d: %w", i+1, err)
		}
	}
	return nil
}

// validateWorkflowPath requires the path the control plane stores: it cleans a
// project ref with path.Clean, so only a path that Clean leaves alone names
// the same entry on both sides.
func validateWorkflowPath(p string) error {
	switch {
	case strings.TrimSpace(p) == "":
		return fmt.Errorf("--source project needs --path <repo-relative path of the workflow file>")
	case strings.HasPrefix(p, "/"):
		return fmt.Errorf("--path must be relative to the repository root (no leading /)")
	case strings.Contains(p, `\`):
		return fmt.Errorf(`--path must use / separators (no \)`)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return fmt.Errorf("--path must not contain a .. segment")
		}
	}
	if p == "." || path.Clean(p) != p {
		return fmt.Errorf("--path must be a clean path: no ./ segments, no // and no trailing /")
	}
	return nil
}

// canonicalHost applies the control plane's host rules and returns the
// canonical form: IDNA on the input as given, lower-cased afterwards, one
// trailing dot trimmed. Doing IDNA first matters: lower-casing first would
// change what some characters (U+0130) map to. The error names a rule and
// never the value.
func canonicalHost(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("empty entry")
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", fmt.Errorf("whitespace, control and invisible characters are not allowed")
		}
	}
	switch {
	case strings.Contains(s, "://"):
		return "", fmt.Errorf("a scheme is not allowed; give a bare host name")
	case strings.Contains(s, "@"):
		return "", fmt.Errorf("userinfo (@) is not allowed")
	case strings.ContainsAny(s, "/\\"):
		return "", fmt.Errorf("a path is not allowed; give a bare host name")
	case strings.Contains(s, "?"):
		return "", fmt.Errorf("a query is not allowed")
	case strings.Contains(s, "#"):
		return "", fmt.Errorf("a fragment is not allowed")
	case strings.Contains(s, "*"):
		return "", fmt.Errorf("wildcards are not allowed; name each host")
	case strings.ContainsAny(s, "[]") || strings.Count(s, ":") > 1:
		return "", fmt.Errorf("IP addresses are not allowed; use a DNS name")
	case strings.Contains(s, "%"):
		return "", fmt.Errorf("percent-encoding is not allowed")
	case strings.Contains(s, ":"):
		return "", fmt.Errorf("a port or scheme is not allowed; only port 443 is used")
	}
	ascii, err := idna.Lookup.ToASCII(s)
	if err != nil {
		return "", fmt.Errorf("not a valid host name")
	}
	ascii = strings.TrimSuffix(strings.ToLower(ascii), ".")
	if again, err := idna.Lookup.ToASCII(ascii); err != nil || !strings.EqualFold(again, ascii) {
		return "", fmt.Errorf("not a valid host name")
	}
	if err := checkHostDNS(ascii); err != nil {
		return "", err
	}
	if hostIsIPLike(ascii) {
		return "", fmt.Errorf("IP addresses are not allowed; use a DNS name")
	}
	switch {
	case ascii == "localhost" || strings.HasSuffix(ascii, ".localhost"):
		return "", fmt.Errorf("localhost names are not allowed")
	case !strings.Contains(ascii, "."):
		return "", fmt.Errorf("single-label host names are not allowed")
	case strings.HasSuffix(ascii, ".local"):
		return "", fmt.Errorf("*.local names are not allowed")
	case ascii == "metadata.google.internal":
		return "", fmt.Errorf("cloud metadata hosts are not allowed")
	case strings.HasSuffix(ascii, ".internal"):
		return "", fmt.Errorf("*.internal names are not allowed")
	}
	// Any suffix on its own, private ones (github.io) included: it names many
	// owners, so it cannot pin a credential to one.
	if suffix, _ := publicsuffix.PublicSuffix(ascii); suffix == ascii {
		return "", fmt.Errorf("a public suffix on its own is not allowed; name a host under it")
	}
	return ascii, nil
}

func checkHostDNS(host string) error {
	labels := strings.Split(host, ".")
	for _, label := range labels {
		switch {
		case label == "":
			return fmt.Errorf("empty label")
		case label[0] == '-' || label[len(label)-1] == '-':
			return fmt.Errorf("a label cannot start or end with a hyphen")
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return fmt.Errorf("only letters, digits, hyphens and dots are allowed")
			}
		}
	}
	if len(host) > maxHostLen {
		return fmt.Errorf("host is longer than %d characters", maxHostLen)
	}
	for _, label := range labels {
		if len(label) > maxHostLabelLen {
			return fmt.Errorf("a label is longer than %d characters", maxHostLabelLen)
		}
	}
	return nil
}

// hostIsIPLike reports names a resolver could read as an address: anything
// ParseIP accepts, plus shorthand, decimal, octal and hex IPv4 spellings,
// which all end in a numeric label.
func hostIsIPLike(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if last == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(last, "0x"); ok {
		return strings.Trim(rest, "0123456789abcdef") == ""
	}
	return strings.Trim(last, "0123456789") == ""
}

// shortWorkflowDigest is "wfc1:" and the first 12 hex digits, enough to
// compare by eye.
func shortWorkflowDigest(d string) string {
	const prefix = "wfc1:"
	if strings.HasPrefix(d, prefix) && len(d) > len(prefix)+12 {
		return d[:len(prefix)+12] + "…"
	}
	return d
}
