// Scaffolded by forge. Yours to own — forge will not overwrite this file.
//
// Which route group a signed-in or signed-out person belongs in. The root
// layout applies it with expo-router's useSegments(): a signed-out person is
// sent to /sign-in, a signed-in one away from it. Pure, so it is unit-tested
// without a router.
export const SIGN_IN_ROUTE = "sign-in";

/** Routes a signed-out person may see. Everything else needs a session. */
const PUBLIC_ROUTES = new Set<string>([SIGN_IN_ROUTE]);

export type GuardDecision = "stay" | "to-sign-in" | "to-home";

export function guardDecision(segments: readonly string[], opts: { isLoading: boolean; isAuthenticated: boolean }): GuardDecision {
  if (opts.isLoading) return "stay";
  const onPublic = segments.length > 0 && PUBLIC_ROUTES.has(segments[0]);
  if (!opts.isAuthenticated && !onPublic) return "to-sign-in";
  if (opts.isAuthenticated && segments[0] === SIGN_IN_ROUTE) return "to-home";
  return "stay";
}
