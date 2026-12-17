package adminaction

import (
	"fmt"

	"github.com/reliant-labs/forge/pkg/svcerr"
)

// Reasons a call is refused. Each is the svcerr reason (svcerr.ReasonOf, and
// the x-forge-error-reason header on the wire) of the refusal, so the control
// plane and tests route on it rather than on message text.
const (
	// ReasonMissingToken: no "Authorization: Bearer" operator token.
	ReasonMissingToken = "operator_token_missing"
	// ReasonMalformed: not a well-formed JWS, or claims of the wrong shape.
	ReasonMalformed = "token_malformed"
	// ReasonType: the typ header is not forge-operator+jwt.
	ReasonType = "typ_invalid"
	// ReasonAlgorithm: alg is not ES256 (none, HS256 and RS256 included).
	ReasonAlgorithm = "alg_invalid"
	// ReasonUnknownKey: no delivered key has the token's kid (another env's
	// key, a retired one, or none named).
	ReasonUnknownKey = "kid_unknown"
	// ReasonSignature: the signature does not verify.
	ReasonSignature = "signature_invalid"
	// ReasonKeysUnavailable: no fresh JWKS snapshot (absent, stale,
	// malformed): admin access is off until keys are delivered.
	ReasonKeysUnavailable = "admin_keys_stale"
	// ReasonIssuer: iss is not this env's admin-actions issuer.
	ReasonIssuer = "iss_mismatch"
	// ReasonAudience: aud is not this env.
	ReasonAudience = "aud_mismatch"
	// ReasonExpired: exp has passed (beyond the leeway).
	ReasonExpired = "token_expired"
	// ReasonNotYetValid: nbf or iat lies in the future beyond the leeway.
	ReasonNotYetValid = "token_not_yet_valid"
	// ReasonLifetime: exp − iat is more than MaxTTL, or a required time
	// claim is missing.
	ReasonLifetime = "token_lifetime_invalid"
	// ReasonProcedure: the token is for another procedure than the one called.
	ReasonProcedure = "proc_mismatch"
	// ReasonNotAdmin: the procedure is not an admin action.
	ReasonNotAdmin = "proc_not_admin"
	// ReasonBodyHash: the request body is not the one the token was minted for.
	ReasonBodyHash = "req_hash_mismatch"
	// ReasonReleaseSkew: the token was minted from another release's manifest.
	ReasonReleaseSkew = "release_skew"
	// ReasonInstance: the token was minted for another pod.
	ReasonInstance = "inst_mismatch"
	// ReasonReplay: the token's jti was already used.
	ReasonReplay = "jti_reused"
	// ReasonReplayCacheFull: the single-use cache is full; refused rather
	// than evicting a live jti.
	ReasonReplayCacheFull = "jti_cache_full"
	// ReasonImpersonation: the token impersonates a user and the procedure
	// or the env does not allow it.
	ReasonImpersonation = "impersonation_not_allowed"
	// ReasonRole: none of the operator's roles may run the procedure.
	ReasonRole = "role_not_allowed"
	// ReasonDryRun: the dry-run header and the token's dry claim disagree,
	// or the procedure does not support dry runs.
	ReasonDryRun = "dry_run_invalid"
	// ReasonRequest: the request is not a POST of uncompressed
	// application/json within the size limit.
	ReasonRequest = "admin_request_invalid"
	// ReasonUserCredential: the call also carries a user's credential.
	ReasonUserCredential = "user_credential_on_admin_call"
)

func unauthenticated(reason, format string, args ...any) error {
	return svcerr.WithReason(svcerr.Unauthenticated(fmt.Sprintf(format, args...)), reason)
}

func permissionDenied(reason, format string, args ...any) error {
	return svcerr.WithReason(svcerr.PermissionDenied(fmt.Sprintf(format, args...)), reason)
}

func failedPrecondition(reason, format string, args ...any) error {
	return svcerr.WithReason(svcerr.FailedPrecondition(fmt.Sprintf(format, args...)), reason)
}

func invalidArgument(reason, format string, args ...any) error {
	return svcerr.WithReason(svcerr.InvalidArgument(fmt.Sprintf(format, args...)), reason)
}

func unavailable(reason, format string, args ...any) error {
	return svcerr.WithReason(svcerr.Unavailable(fmt.Sprintf(format, args...)), reason)
}
