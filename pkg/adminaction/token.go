package adminaction

import (
	"crypto/sha256"
	"encoding/base64"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	// TokenType is the JOSE typ header every operator token carries.
	TokenType = "forge-operator+jwt"
	// Algorithm is the only signing algorithm an operator token may use.
	Algorithm = "ES256"
	// MaxTTL bounds an operator token's lifetime, exp − iat.
	MaxTTL = 60 * time.Second
	// DefaultLeeway is the clock skew a verifier allows on exp, nbf and iat.
	DefaultLeeway = 30 * time.Second
	// MaxLeeway is the most clock skew a verifier may be configured with.
	MaxLeeway = 60 * time.Second
	// MaxReasonLen bounds the reason claim, in characters.
	MaxReasonLen = 512
	// AudiencePrefix starts every operator token's audience.
	AudiencePrefix = "forge-admin:"
	// DryRunHeader is the request header asking for a dry run ("1"). It must
	// agree with the token's dry claim.
	DryRunHeader = "Forge-Admin-Dry-Run"
)

// AudienceFor is the audience of operator tokens for env envID:
// "forge-admin:<env_id>". A token minted for one env is refused by every
// other env's app.
func AudienceFor(envID string) string { return AudiencePrefix + envID }

// BodyHash is the req claim for body: the unpadded base64url SHA-256 of the
// exact bytes sent as the HTTP request body.
func BodyHash(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Claims are an operator token's claims. [Mint] signs them; [Verifier.Verify]
// returns the [Operator] they describe.
type Claims struct {
	// Issuer is the control plane's admin-actions issuer (iss).
	Issuer string
	// Audience is AudienceFor(env) (aud).
	Audience string
	// Subject is the operator, or, when Actor is set, the app user the call
	// runs as (sub).
	Subject string
	// Actor, when set, is the operator impersonating Subject (RFC 8693 act.sub).
	Actor string
	// Operator describes the operator (opr).
	Operator OperatorInfo

	// Procedure is the one rpc the token authorizes, "/pkg.Service/Method" (proc).
	Procedure string
	// RequestSHA256 is BodyHash of the request body (req).
	RequestSHA256 string
	// Release is the release the action's manifest came from (rel).
	Release string
	// Instance is the pod the token is for (inst); empty when the caller
	// cannot know it (the CLI's port-forward path).
	Instance string
	// Reason, ApprovalID and IdempotencyKey are exposed to the handler
	// (rsn, apr, idk).
	Reason         string
	ApprovalID     string
	IdempotencyKey string
	// DryRun is true for a dry run (dry).
	DryRun bool

	// ID is the single-use token id (jti); Mint draws 128 random bits when
	// it is empty.
	ID string
	// IssuedAt, NotBefore and ExpiresAt are iat, nbf and exp. Mint sets
	// IssuedAt to now and ExpiresAt to IssuedAt + MaxTTL when they are zero.
	IssuedAt  time.Time
	NotBefore time.Time
	ExpiresAt time.Time
}

// OperatorInfo is the opr claim: who the operator is, as the control plane
// resolved them.
type OperatorInfo struct {
	Email   string   `json:"email,omitempty"`
	Name    string   `json:"name,omitempty"`
	Roles   []string `json:"roles,omitempty"`
	Via     string   `json:"via,omitempty"`
	RunID   string   `json:"run_id,omitempty"`
	BatchID string   `json:"batch_id,omitempty"`
}

// actor is the RFC 8693 act claim.
type actor struct {
	Subject string `json:"sub"`
}

// wireClaims is the JSON payload. aud is a single string, never an array.
type wireClaims struct {
	Issuer         string           `json:"iss"`
	Audience       string           `json:"aud"`
	Subject        string           `json:"sub"`
	Actor          *actor           `json:"act,omitempty"`
	Operator       OperatorInfo     `json:"opr"`
	Procedure      string           `json:"proc"`
	RequestSHA256  string           `json:"req"`
	Release        string           `json:"rel,omitempty"`
	Instance       string           `json:"inst,omitempty"`
	Reason         string           `json:"rsn,omitempty"`
	ApprovalID     string           `json:"apr,omitempty"`
	IdempotencyKey string           `json:"idk,omitempty"`
	DryRun         bool             `json:"dry,omitempty"`
	ID             string           `json:"jti"`
	IssuedAt       *jwt.NumericDate `json:"iat"`
	NotBefore      *jwt.NumericDate `json:"nbf,omitempty"`
	ExpiresAt      *jwt.NumericDate `json:"exp"`
}

func (c Claims) wire() wireClaims {
	w := wireClaims{
		Issuer:         c.Issuer,
		Audience:       c.Audience,
		Subject:        c.Subject,
		Operator:       c.Operator,
		Procedure:      c.Procedure,
		RequestSHA256:  c.RequestSHA256,
		Release:        c.Release,
		Instance:       c.Instance,
		Reason:         c.Reason,
		ApprovalID:     c.ApprovalID,
		IdempotencyKey: c.IdempotencyKey,
		DryRun:         c.DryRun,
		ID:             c.ID,
		IssuedAt:       jwt.NewNumericDate(c.IssuedAt),
		ExpiresAt:      jwt.NewNumericDate(c.ExpiresAt),
	}
	if c.Actor != "" {
		w.Actor = &actor{Subject: c.Actor}
	}
	if !c.NotBefore.IsZero() {
		w.NotBefore = jwt.NewNumericDate(c.NotBefore)
	}
	return w
}

func (w *wireClaims) claims() Claims {
	c := Claims{
		Issuer:         w.Issuer,
		Audience:       w.Audience,
		Subject:        w.Subject,
		Operator:       w.Operator,
		Procedure:      w.Procedure,
		RequestSHA256:  w.RequestSHA256,
		Release:        w.Release,
		Instance:       w.Instance,
		Reason:         w.Reason,
		ApprovalID:     w.ApprovalID,
		IdempotencyKey: w.IdempotencyKey,
		DryRun:         w.DryRun,
		ID:             w.ID,
	}
	if w.Actor != nil {
		c.Actor = w.Actor.Subject
	}
	if w.IssuedAt != nil {
		c.IssuedAt = w.IssuedAt.Time
	}
	if w.NotBefore != nil {
		c.NotBefore = w.NotBefore.Time
	}
	if w.ExpiresAt != nil {
		c.ExpiresAt = w.ExpiresAt.Time
	}
	return c
}

// jwt.Claims, so the parser runs its own exp/nbf/iat/iss/aud checks.

func (w *wireClaims) GetExpirationTime() (*jwt.NumericDate, error) { return w.ExpiresAt, nil }
func (w *wireClaims) GetIssuedAt() (*jwt.NumericDate, error)       { return w.IssuedAt, nil }
func (w *wireClaims) GetNotBefore() (*jwt.NumericDate, error)      { return w.NotBefore, nil }
func (w *wireClaims) GetIssuer() (string, error)                   { return w.Issuer, nil }
func (w *wireClaims) GetSubject() (string, error)                  { return w.Subject, nil }
func (w *wireClaims) GetAudience() (jwt.ClaimStrings, error) {
	if w.Audience == "" {
		return nil, nil
	}
	return jwt.ClaimStrings{w.Audience}, nil
}
