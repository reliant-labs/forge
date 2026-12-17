// Package adminaction mints and verifies operator tokens: single-use,
// short-lived credentials that let an operator of a deployment (a person in
// the Forge console, a CLI user, a workflow) run ONE admin rpc, with ONE
// request body, against ONE env's app.
//
// The control plane decides who may act (env grant, role, reason, approval)
// and mints the token; the app verifies it and runs the handler. Nothing in
// the app trusts the caller's word: everything the control plane decided is
// either bound into the token or re-checked here.
//
// # The token
//
// A JWS compact token, alg ES256, header typ "forge-operator+jwt" (RFC 8725
// explicit typing: the verifier refuses every other typ, so no other JWT can
// be confused for one) and kid "<env_id>.<generation>.<version>". Its claims
// ([Claims]):
//
//	iss    the control plane's admin-actions issuer       == VerifierConfig.Issuer
//	aud    "forge-admin:<env_id>" (AudienceFor)            == VerifierConfig.Audience
//	sub    the operator, or the impersonated app user
//	act    {sub: operator}, only when impersonating        proc must allow it, env too
//	opr    {email, name, roles, via, run_id, batch_id}
//	proc   "/pkg.Service/Method"                           == the request path
//	req    base64url(sha256(raw HTTP body)) (BodyHash)     == the bytes received
//	rel    release id                                     == VerifierConfig.Release when both set
//	inst   target pod                                     == VerifierConfig.Instance when both set
//	rsn, apr, idk   reason, approval id, idempotency key   exposed to the handler
//	dry    a dry run                                      == the Forge-Admin-Dry-Run header
//	jti, iat, nbf, exp   exp − iat ≤ 60s, 30s skew        jti single use (JTIStore)
//
// The body is bound by the hash of the exact bytes on the wire, not of a
// re-encoded message: no canonicalisation, no descriptors in the control
// plane, any language can verify it, and a reordered field or added space
// fails the hash.
//
// # Minting (the control plane)
//
// [Mint] takes a [Signer], so the private key can live in OpenBao transit,
// a KMS or a local file; [NewKeySigner] wraps an in-process P-256 key.
// A Signer returns an ASN.1 DER ECDSA signature (what transit, KMSes and
// crypto/ecdsa.SignASN1 produce); Mint converts it to JOSE r‖s. Mint refuses
// a token without a procedure, a body hash or an audience, or one living
// longer than [MaxTTL], so no wildcard or long-lived operator token can
// exist. [KeySet] and [NewJWK] build the JWKS snapshot document the app
// verifies against.
//
// # Verifying (the app)
//
// [NewVerifier] checks tokens against a JWKS snapshot delivered out of band
// (forge/pkg/auth.SnapshotKeys): no live issuer, and it never refuses to
// start. Absent or stale keys (older than 7 days by default) make every
// call fail Unavailable, so a control plane that stops refreshing them
// disables admin access on its own.
//
// An app mounts two pieces, in this order:
//
//  1. [NewGuard], an http.Handler in front of the admin routes. It answers
//     404 for any path not in the admin [Table], requires a POST of
//     uncompressed application/json no larger than MaxBodyBytes, verifies
//     the bearer token against the request path and the sha256 of the body,
//     restores the body and puts the [Operator] on the request context.
//  2. [NewInterceptor], the connect-go v2 auth slot of the admin chain. It
//     refuses any call the guard did not admit, re-checks the procedure,
//     enforces the table's per-procedure policy (impersonation, dry run,
//     roles), installs the impersonated user's claims when both the rpc and
//     the env allow impersonation, and redacts responses ([Redact]).
//
// Handlers read the operator with authn.GetOperator (re-exported as the
// project's middleware.GetOperator). authn.GetUser returns no user on an
// operator call unless it impersonates one; then it returns the user's
// claims with Claims.ImpersonatedBy set. [IsDryRun] reports a dry run.
//
// Every refusal carries a stable reason (the Reason* constants) as
// svcerr.ReasonOf / the x-forge-error-reason header, and the handler never
// runs.
package adminaction
