package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/reliant-labs/forge/internal/cloud"
)

// A hosted secret's ACCESS LIST says which principals may use it: today, a
// Reliant workflow, named by (reliant project id, workflow name). The list is
// stored by the control plane (SecretStoreService); forge only edits and reads
// it. A workflow that references the secret in a run is authorized against this
// list, never against anything in the workflow file.

const (
	procAllowSecretUse      = "controlplane.v1.SecretStoreService/AllowSecretUse"
	procDenySecretUse       = "controlplane.v1.SecretStoreService/DenySecretUse"
	procListSecretAccess    = "controlplane.v1.SecretStoreService/ListSecretAccess"
	secretPrincipalWorkflow = "workflow"
)

// hostedSecretAccess is the access-list half of a hosted secret store. It is
// asserted on the writer newHostedSecretWriter returns instead of widening
// hostedSecretWriter: stores that hold values but have no access lists (and
// their test fakes) are not asked to implement it.
type hostedSecretAccess interface {
	Allow(ctx context.Context, name string, p secretPrincipal) error
	Deny(ctx context.Context, name string, p secretPrincipal) error
	// Access returns the active entries for one secret, or for every secret in
	// the env when name is empty.
	Access(ctx context.Context, name string) ([]secretAccessEntry, error)
}

// secretPrincipal is one thing that may use a secret. Only workflows exist.
type secretPrincipal struct {
	Kind         string `json:"kind"`
	ProjectID    string `json:"projectId"`
	WorkflowName string `json:"workflowName"`
	// Optional binding: the workflow's source and ref (draft id or repo
	// path), the definition digest it was approved at, and the hosts the
	// secret may be sent to. Empty fields are omitted from the request.
	WorkflowSource   string   `json:"workflowSource,omitempty"`
	WorkflowRef      string   `json:"workflowRef,omitempty"`
	DefinitionDigest string   `json:"definitionDigest,omitempty"`
	AllowedHosts     []string `json:"allowedHosts,omitempty"`
}

func (s accessScope) principal(project, workflow string) secretPrincipal {
	return secretPrincipal{
		Kind: secretPrincipalWorkflow, ProjectID: project, WorkflowName: workflow,
		WorkflowSource: s.Source, WorkflowRef: s.ref(), DefinitionDigest: s.Digest, AllowedHosts: s.Hosts,
	}
}

// secretAccessEntry is one row of a secret's access list, in the shape
// `forge secret access --json` and `forge secret list --json` emit. Nothing in
// it can carry a secret value.
type secretAccessEntry struct {
	SecretName   string `json:"secret_name"`
	Kind         string `json:"kind"`
	ProjectID    string `json:"project_id"`
	WorkflowName string `json:"workflow_name"`
	// WorkflowSource, WorkflowRef, DefinitionDigest and AllowedHosts are
	// empty for an entry made before bindings existed.
	WorkflowSource   string   `json:"workflow_source,omitempty"`
	WorkflowRef      string   `json:"workflow_ref,omitempty"`
	DefinitionDigest string   `json:"definition_digest,omitempty"`
	AllowedHosts     []string `json:"allowed_hosts,omitempty"`
	CreatedBy        string   `json:"created_by,omitempty"`
	CreatedAt        string   `json:"created_at,omitempty"`
}

func (w cloudSecretWriter) Allow(ctx context.Context, name string, p secretPrincipal) error {
	return w.client.Call(ctx, procAllowSecretUse, accessChangeRequest(w.environmentID, name, p), nil)
}

func (w cloudSecretWriter) Deny(ctx context.Context, name string, p secretPrincipal) error {
	return w.client.Call(ctx, procDenySecretUse, accessChangeRequest(w.environmentID, name, p), nil)
}

func accessChangeRequest(envID, name string, p secretPrincipal) map[string]any {
	return map[string]any{"environmentId": envID, "secretName": name, "principal": p}
}

func (w cloudSecretWriter) Access(ctx context.Context, name string) ([]secretAccessEntry, error) {
	var resp struct {
		Entries []struct {
			SecretName string          `json:"secretName"`
			Principal  secretPrincipal `json:"principal"`
			CreatedBy  string          `json:"createdBy"`
			CreatedAt  string          `json:"createdAt"`
		} `json:"entries"`
	}
	req := map[string]any{"environmentId": w.environmentID, "secretName": name}
	if err := w.client.Call(ctx, procListSecretAccess, req, &resp); err != nil {
		return nil, err
	}
	out := make([]secretAccessEntry, 0, len(resp.Entries))
	for _, e := range resp.Entries {
		out = append(out, secretAccessEntry{
			SecretName: e.SecretName, Kind: e.Principal.Kind, ProjectID: e.Principal.ProjectID,
			WorkflowName: e.Principal.WorkflowName, WorkflowSource: e.Principal.WorkflowSource,
			WorkflowRef: e.Principal.WorkflowRef, DefinitionDigest: e.Principal.DefinitionDigest,
			AllowedHosts: e.Principal.AllowedHosts, CreatedBy: e.CreatedBy, CreatedAt: e.CreatedAt,
		})
	}
	sortAccessEntries(out)
	return out, nil
}

func sortAccessEntries(es []secretAccessEntry) {
	sort.SliceStable(es, func(i, j int) bool {
		a, b := es[i], es[j]
		if a.SecretName != b.SecretName {
			return a.SecretName < b.SecretName
		}
		if a.ProjectID != b.ProjectID {
			return a.ProjectID < b.ProjectID
		}
		if a.WorkflowName != b.WorkflowName {
			return a.WorkflowName < b.WorkflowName
		}
		if a.WorkflowSource != b.WorkflowSource {
			return a.WorkflowSource < b.WorkflowSource
		}
		return a.WorkflowRef < b.WorkflowRef
	})
}

// openHostedSecretAccess renders the env, refuses an env with no control
// plane (access lists live on the control plane; a FileSecrets store has
// none), and opens the access half of its writer.
//
// The list belongs to the env's control-plane environment, not to its
// secret_provider: an env whose deploys read an external store (OpenBao) can
// still keep workflow secrets on the control plane, and refusing it there
// left `forge secret allow` unusable for exactly those secrets. ensure follows
// the hosted rule: allow creates a forge.HostedSecrets env by name so access
// can be granted before the first deploy, as `forge secret set` can; any
// other env must already exist on the control plane; deny and access are not
// creators.
func openHostedSecretAccess(ctx context.Context, envName string, ensure bool) (hostedSecretAccess, cloud.Endpoint, error) {
	entities, err := renderEntitiesForSecrets(ctx, envName)
	if err != nil {
		return nil, cloud.Endpoint{}, fmt.Errorf("render KCL: %w", err)
	}
	hosted := isHostedSecretEnv(entities)
	if !hosted && (entities == nil || entities.ControlPlane == nil) {
		provider := "no secret_provider"
		if entities != nil && entities.SecretProvider != nil {
			provider = fmt.Sprintf("a %q secret_provider", entities.SecretProvider.Type)
		}
		return nil, cloud.Endpoint{}, fmt.Errorf(
			"env %q declares %s and no control_plane: secret access lists are a control-plane feature\n"+
				"fix: they exist for envs bound to a control plane (forge.HostedSecrets, or a control_plane = forge.ControlPlane {} env "+
				"whose workflow secrets are stored there); a local FileSecrets store has no access list", envName, provider)
	}
	w, ep, err := newHostedSecretWriter(ctx, envName, entities, ensure && hosted)
	if err != nil {
		return nil, ep, err
	}
	acc, ok := w.(hostedSecretAccess)
	if !ok {
		return nil, ep, fmt.Errorf("the secret store of env %q does not support access lists", envName)
	}
	return acc, ep, nil
}

// requireAccessProject resolves the Reliant project id. There is no reliable
// ambient source for it: a checkout can be registered as several Reliant
// projects (each worktree is its own), and forge may not call into Reliant
// to ask. So it is always named.
func requireAccessProject(project, usage string) (string, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return "", fmt.Errorf("--project is required: the Reliant project id that owns the workflow\n"+
			"fix: find it with `reliant project list` (the ID column; pick the project whose PATH is the checkout holding "+
			".reliant/workflows/<name>.yaml), then forge secret %s", usage)
	}
	return project, nil
}

func requireAccessWorkflow(workflow, usage string) (string, error) {
	workflow = strings.TrimSpace(workflow)
	if workflow == "" {
		return "", fmt.Errorf("--workflow is required: the name of the workflow to allow (the `name:` in its .reliant/workflows/<name>.yaml)\n"+
			"fix: forge secret %s", usage)
	}
	return workflow, nil
}

func runSecretAllow(ctx context.Context, envName, name, workflow, project string, scope accessScope, out io.Writer) error {
	acc, ep, err := openHostedSecretAccess(ctx, envName, true)
	if err != nil {
		return err
	}
	if err := acc.Allow(ctx, name, scope.principal(project, workflow)); err != nil {
		return err
	}
	if err := verifyRecordedBinding(ctx, acc, envName, name, project, workflow, scope); err != nil {
		return err
	}
	fmt.Fprintf(out, "allowed workflow %q (Reliant project %s%s) to use %s in hosted env %q at %s\n", workflow, project, scope.describe(), name, envName, ep.URL)
	if len(scope.Hosts) > 0 {
		fmt.Fprintf(out, "  only toward: %s\n", strings.Join(scope.Hosts, ", "))
	}
	return nil
}

// verifyRecordedBinding reads the entry back after an allow that asked for a
// source, digest or hosts. A server that predates those fields accepts the
// request and drops them, which would leave the user believing the entry is
// pinned when it is not. Nothing is denied automatically.
func verifyRecordedBinding(ctx context.Context, acc hostedSecretAccess, envName, name, project, workflow string, scope accessScope) error {
	if scope.Source == "" && scope.Digest == "" && len(scope.Hosts) == 0 {
		return nil
	}
	denyCmd := scope.denyCommand(envName, name, project, workflow)
	entries, err := acc.Access(ctx, name)
	if err != nil {
		return fmt.Errorf("the server accepted the allow, but reading the entry back to confirm the binding failed: %w\n"+
			"check it with `%s secret access --env %s %s`; to remove the entry run `%s`",
			err, Name(), shellArg(envName), shellArg(name), denyCmd)
	}
	var found *secretAccessEntry
	for i, e := range entries {
		if e.SecretName == name && e.ProjectID == project && e.WorkflowName == workflow &&
			e.WorkflowSource == scope.Source && e.WorkflowRef == scope.ref() {
			found = &entries[i]
			break
		}
	}
	var missing []string
	switch {
	case found == nil:
		if scope.Source != "" {
			missing = append(missing, "source")
		} else {
			missing = append(missing, "entry")
		}
		// No entry carries the requested source, so a source-scoped deny would
		// match nothing; the unscoped one revokes whatever the server stored.
		denyCmd = accessScope{}.denyCommand(envName, name, project, workflow)
	default:
		if scope.Digest != "" && found.DefinitionDigest != scope.Digest {
			missing = append(missing, "digest")
		}
		if len(scope.Hosts) > 0 && !hostsRecorded(scope.Hosts, found.AllowedHosts) {
			missing = append(missing, "hosts")
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("the server did not record the binding; the entry, if any, is unpinned (the server may predate host-pinned secret access)\n"+
		"not recorded: %s\n"+
		"fix: run `%s`, then retry the allow after the server is upgraded", strings.Join(missing, ", "), denyCmd)
}

// denyCommand is the exact `secret deny` that removes the entry this scope
// names. With no source it revokes every entry of the workflow name.
func (s accessScope) denyCommand(envName, name, project, workflow string) string {
	parts := []string{Name(), "secret", "deny", "--env", shellArg(envName), "--workflow", shellArg(workflow), "--project", shellArg(project)}
	switch s.Source {
	case workflowSourceAccount:
		parts = append(parts, "--source", "account", "--workflow-id", shellArg(s.WorkflowID))
	case workflowSourceProject:
		parts = append(parts, "--source", "project", "--path", shellArg(s.Path))
	}
	return strings.Join(append(parts, shellArg(name)), " ")
}

var plainShellArg = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// shellArg quotes s for a copy-pasteable command line only when it needs it.
func shellArg(s string) string {
	if plainShellArg.MatchString(s) {
		return s
	}
	return shellQuote(s)
}

// hostsRecorded reports whether the server's host list is the set that was
// asked for. Both sides are canonical: the asked hosts go through the same
// rule the server applies (IDNA on the input as given, then lower-case, then
// one trailing dot trimmed), and the server also sorts and de-duplicates.
func hostsRecorded(asked, got []string) bool {
	if len(got) == 0 {
		return false
	}
	want := map[string]bool{}
	for _, h := range asked {
		c, err := canonicalHost(h)
		if err != nil {
			return false
		}
		want[c] = true
	}
	have := map[string]bool{}
	for _, h := range got {
		have[strings.TrimSuffix(strings.ToLower(h), ".")] = true
	}
	if len(want) != len(have) {
		return false
	}
	for h := range want {
		if !have[h] {
			return false
		}
	}
	return true
}

// describe is the ", source ref" suffix of an allow/deny message.
func (s accessScope) describe() string {
	if s.Source == "" {
		return ""
	}
	return fmt.Sprintf(", %s %s", s.Source, s.ref())
}

func runSecretDeny(ctx context.Context, envName, name, workflow, project string, scope accessScope, out io.Writer) error {
	acc, ep, err := openHostedSecretAccess(ctx, envName, false)
	if errors.Is(err, errHostedEnvNotFound) {
		fmt.Fprintf(out, "hosted env %q is unknown to the control plane: nothing to deny\n", envName)
		return nil
	}
	if err != nil {
		return err
	}
	if err := acc.Deny(ctx, name, scope.principal(project, workflow)); err != nil {
		return err
	}
	which := ""
	if scope.Source == "" {
		which = " (every entry of that workflow name)"
	}
	fmt.Fprintf(out, "denied workflow %q (Reliant project %s%s) use of %s in hosted env %q at %s%s\n", workflow, project, scope.describe(), name, envName, ep.URL, which)
	return nil
}

// secretAccessReport is the `forge secret access --json` document.
type secretAccessReport struct {
	Env     string              `json:"env"`
	Secret  string              `json:"secret,omitempty"`
	Entries []secretAccessEntry `json:"entries"`
}

func runSecretAccess(ctx context.Context, envName, name string, jsonOut bool, out io.Writer) error {
	report := secretAccessReport{Env: envName, Secret: name, Entries: []secretAccessEntry{}}
	acc, ep, err := openHostedSecretAccess(ctx, envName, false)
	switch {
	case errors.Is(err, errHostedEnvNotFound):
		// A read: an env the control plane has not seen has no access entries.
	case err != nil:
		return err
	default:
		if report.Entries, err = acc.Access(ctx, name); err != nil {
			return err
		}
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}
	where := ""
	if ep.URL != "" {
		where = " at " + ep.URL
	}
	subject := "every secret"
	if name != "" {
		subject = name
	}
	fmt.Fprintf(out, "access to %s in hosted env %q%s\n\n", subject, envName, where)
	if len(report.Entries) == 0 {
		fmt.Fprintln(out, "no access entries: no workflow may use it")
		fmt.Fprintf(out, "fix: forge secret allow --env %s --workflow <name> --project <reliant project id> --host <host> %s\n", envName, orPlaceholder(name))
		return nil
	}
	writeAccessEntries(out, report.Entries, name == "", "  ")
	return nil
}

func orPlaceholder(name string) string {
	if name == "" {
		return "<NAME>"
	}
	return name
}

// bindingSuffix renders the source, ref, short digest and hosts an entry is
// bound to. An entry with no hosts is the deprecated shape and says so.
func (e secretAccessEntry) bindingSuffix() string {
	var b strings.Builder
	if e.WorkflowSource != "" {
		fmt.Fprintf(&b, " source %s", e.WorkflowSource)
		if e.WorkflowRef != "" {
			fmt.Fprintf(&b, " %q", e.WorkflowRef)
		}
	}
	if e.DefinitionDigest != "" {
		b.WriteString(" digest " + shortWorkflowDigest(e.DefinitionDigest))
	}
	if len(e.AllowedHosts) > 0 {
		b.WriteString(" hosts " + strings.Join(e.AllowedHosts, ","))
	} else {
		b.WriteString(" hosts none (deprecated)")
	}
	return b.String()
}

// writeAccessEntries prints entries, one per line. withSecret prefixes the
// secret name for listings that span several secrets.
func writeAccessEntries(out io.Writer, entries []secretAccessEntry, withSecret bool, indent string) {
	for _, e := range entries {
		line := fmt.Sprintf("%s%s %q (project %s)", indent, e.Kind, e.WorkflowName, e.ProjectID)
		if withSecret {
			line = fmt.Sprintf("%s%-34s %s %q (project %s)", indent, e.SecretName, e.Kind, e.WorkflowName, e.ProjectID)
		}
		line += e.bindingSuffix()
		if e.CreatedBy != "" {
			line += " granted by " + e.CreatedBy
		}
		if e.CreatedAt != "" {
			line += " at " + e.CreatedAt
		}
		fmt.Fprintln(out, line)
	}
}

func newSecretAllowCmd() *cobra.Command {
	var env, workflow, project string
	var scope accessScope
	cmd := &cobra.Command{
		Use:   "allow --env <environment> --workflow <name> --project <id> [--host <host>]... [--source account|project (--workflow-id <id> | --path <path>)] [--digest wfc1:<hex>] <NAME>",
		Short: "Allow a workflow to use a hosted secret",
		Args:  cobra.ExactArgs(1),
		Long: `Add a workflow to a hosted secret's access list. A Reliant workflow that
references the secret ({{ secrets.NAME }} in an http/request header) runs only
if an entry matches its project and workflow name (and, when the entry names a
source, the workflow's source and ref). An entry is keyed by (project, workflow
name, source, ref): allowing the same key again is a no-op, or updates the
entry's digest and hosts when you give them.

Narrow an entry with any of:

  --host <host>        a destination the secret may be sent to. Repeat it for
                       several (1-20). Exact host names only: no wildcards,
                       ports, IP addresses, single-label names, localhost,
                       .local, .internal or bare public suffixes. Without a
                       host the secret may go anywhere the workflow calls;
                       that is deprecated.
  --source <s>         bind the entry to ONE workflow, not every workflow of
                       that name: 'account' (an account workflow, named by
                       --workflow-id <draft id>) or 'project' (a workflow file
                       in the project's repository, named by --path <repo
                       path>: relative and clean, with no '..', './', '//' or trailing '/').
  --digest wfc1:…      the digest of a workflow version (wfc1:, then 64
                       lower-case hex digits; needs --source). Editing the
                       workflow then needs a new allow.

An allow never drops a binding you leave out; values you give replace the old
ones. To remove a binding, deny the entry and allow it again. Only one entry
per workflow name can be active (for now), so an entry of another source for
the same name must be denied first; the control plane says so if it refuses.

Only org owners and admins may edit the list, and a protected environment asks
for step-up; the control plane's refusal is printed as it is sent.

  forge secret allow --env staging --workflow trader-bot --project <id> \
      --host api.example.com TRADER_KEY
  forge secret allow --env staging --workflow trader-bot --project <id> \
      --source project --path .reliant/workflows/trader-bot.yaml \
      --host api.example.com --host eu.example.com TRADER_KEY

--project is the Reliant project id that owns the workflow (find it with
` + "`reliant project list`" + `). Hosted secrets only: a FileSecrets store has no access
lists.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSecretAccessChange(cmd, "allow", env, workflow, project, args[0], scope, runSecretAllow)
		},
	}
	addSecretEnvFlag(cmd, &env)
	addAccessPrincipalFlags(cmd, &workflow, &project)
	addAccessSourceFlags(cmd, &scope)
	cmd.Flags().StringArrayVar(&scope.Hosts, "host", nil, "Host the secret may be sent to (repeatable, 1-20; exact name, no wildcard or port)")
	cmd.Flags().StringVar(&scope.Digest, "digest", "", "Digest of a workflow version (wfc1:<64 lower-case hex>; needs --source)")
	return cmd
}

func newSecretDenyCmd() *cobra.Command {
	var env, workflow, project string
	var scope accessScope
	cmd := &cobra.Command{
		Use:   "deny --env <environment> --workflow <name> --project <id> [--source account|project (--workflow-id <id> | --path <path>)] <NAME>",
		Short: "Revoke a workflow's use of a hosted secret",
		Args:  cobra.ExactArgs(1),
		Long: `Remove a workflow from a hosted secret's access list. Its runs lose the
secret at their next use. The same authorization as 'allow'.

With --source and --workflow-id or --path, only that one entry is revoked, and
the control plane refuses if no active entry has that source. Without
--source, EVERY entry of the workflow name is revoked, whatever its source,
digest or hosts; that form is idempotent.

  forge secret deny --env staging --workflow trader-bot --project <id> TRADER_KEY
  forge secret deny --env staging --workflow trader-bot --project <id> \
      --source account --workflow-id <draft id> TRADER_KEY`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runSecretAccessChange(cmd, "deny", env, workflow, project, args[0], scope, runSecretDeny)
		},
	}
	addSecretEnvFlag(cmd, &env)
	addAccessPrincipalFlags(cmd, &workflow, &project)
	addAccessSourceFlags(cmd, &scope)
	return cmd
}

func addAccessPrincipalFlags(cmd *cobra.Command, workflow, project *string) {
	cmd.Flags().StringVar(workflow, "workflow", "", "Workflow name (required)")
	cmd.Flags().StringVar(project, "project", "", "Reliant project id that owns the workflow (required; run 'reliant project list')")
}

func addAccessSourceFlags(cmd *cobra.Command, scope *accessScope) {
	cmd.Flags().StringVar(&scope.Source, "source", "", "Bind to one workflow source: account or project (needs --workflow-id or --path)")
	cmd.Flags().StringVar(&scope.WorkflowID, "workflow-id", "", "Draft id of the account workflow (with --source account)")
	cmd.Flags().StringVar(&scope.Path, "path", "", "Repo-relative path of the project workflow file (with --source project)")
}

func runSecretAccessChange(cmd *cobra.Command, verb, env, workflow, project, name string, scope accessScope,
	run func(ctx context.Context, envName, name, workflow, project string, scope accessScope, out io.Writer) error) error {
	usage := verb + " --env <env> --workflow <name> --project <id> " + name
	envName, err := requireSecretEnv(env, usage)
	if err != nil {
		return err
	}
	if workflow, err = requireAccessWorkflow(workflow, usage); err != nil {
		return err
	}
	if project, err = requireAccessProject(project, usage); err != nil {
		return err
	}
	if err := scope.validate(); err != nil {
		return err
	}
	if verb == "allow" && len(scope.Hosts) == 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), secretHostlessWarning(secretHostlessDeadline))
	}
	return run(cmd.Context(), envName, name, workflow, project, scope, cmd.OutOrStdout())
}

func newSecretAccessCmd() *cobra.Command {
	var (
		env     string
		jsonOut bool
	)
	cmd := &cobra.Command{
		Use:   "access --env <environment> [NAME]",
		Short: "Show who may use a hosted secret",
		Args:  cobra.MaximumNArgs(1),
		Long: `Show the access list of one hosted secret, or of every secret in the env
when NAME is omitted. Metadata only; values are never printed.

  forge secret access --env staging TRADER_KEY
  forge secret access --env staging --json`,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			envName, err := requireSecretEnv(env, "access --env <env> "+name)
			if err != nil {
				return err
			}
			return runSecretAccess(cmd.Context(), envName, name, jsonOut, cmd.OutOrStdout())
		},
	}
	addSecretEnvFlag(cmd, &env)
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Emit machine-readable JSON")
	return cmd
}
