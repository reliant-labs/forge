package cli

// The platform of an issue raised by a mobile app (forge.ClientApp).
//
// An app's records carry no browser session (rum.sessionId), so both backends
// group them with the server's: the local sfp1 grouping, and the control
// plane's IssuesService, whose platforms are server and browser. What makes
// an issue an app's is the service it came from: an app reports under its
// declared name (on Reliant Cloud the platform stamps service.name from the
// app's ingest key, so no other sender can claim it). So `forge obs issues`
// labels an issue of a declared app's service with that app's platform, and
// `--platform ios|android|react-native` lists the issues of the env's apps of
// that platform, on either backend, with no backend-side platform of its own.

import (
	"slices"

	"github.com/reliant-labs/forge/internal/obsbackend"
)

// isClientPlatform reports whether p names a forge.ClientApp platform.
func isClientPlatform(p string) bool { return slices.Contains(clientAppPlatforms, p) }

// clientAppServices are the service names of the env's apps of platform.
func clientAppServices(apps []obsbackend.ClientApp, platform string) []string {
	var out []string
	for _, a := range apps {
		if a.Platform == platform {
			out = append(out, a.Name)
		}
	}
	return out
}

// clientAppOf is the declared app a service is, if any.
func clientAppOf(apps []obsbackend.ClientApp, service string) (obsbackend.ClientApp, bool) {
	for _, a := range apps {
		if a.Name == service {
			return a, true
		}
	}
	return obsbackend.ClientApp{}, false
}

// labelClientIssue gives an issue of a declared app's service the app's
// platform. Only a server-side issue is relabelled: a browser issue is a page's.
func labelClientIssue(i *obsbackend.Issue, apps []obsbackend.ClientApp) {
	if i.Platform != "" && i.Platform != obsbackend.PlatformServer {
		return
	}
	if a, ok := clientAppOf(apps, i.Service); ok {
		i.Platform = a.Platform
	}
}

// narrowToClientPlatform turns `--platform <client platform>` into the
// services of the env's apps of that platform, intersected with any --service
// already given. It refuses when the env declares no such app, or when the
// services asked for are none of them: a list that can only be empty is a
// mistake in the request, not an answer.
func narrowToClientPlatform(n *obsbackend.Narrow, apps []obsbackend.ClientApp, env, platform string) error {
	services := clientAppServices(apps, platform)
	if len(services) == 0 {
		return obsbackend.Wrong("env %s declares no %s app: --platform %s lists the issues of the env's forge.ClientApps of that platform (Observability.client_apps)", env, platform, platform)
	}
	if len(n.Services) == 0 {
		n.Services = services
		return nil
	}
	var both []string
	for _, s := range n.Services {
		if slices.Contains(services, s) {
			both = append(both, s)
		}
	}
	if len(both) == 0 {
		return obsbackend.Wrong("--service %v names no %s app of env %s (its %s apps: %v)", n.Services, platform, env, platform, services)
	}
	n.Services = both
	return nil
}

// labelClientIssues labels a page of issues (labelClientIssue). Asked for
// server issues, it drops the declared apps' own: on the backends they are
// server-side, but a person asking for the server's issues is not asking for
// the app's. The page keeps its token, so the next page is unaffected.
func labelClientIssues(issues []obsbackend.Issue, apps []obsbackend.ClientApp, platform string) []obsbackend.Issue {
	out := issues[:0]
	for _, i := range issues {
		labelClientIssue(&i, apps)
		if platform == obsbackend.PlatformServer && i.Platform != obsbackend.PlatformServer {
			continue
		}
		out = append(out, i)
	}
	return out
}
