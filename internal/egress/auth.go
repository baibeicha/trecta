package egress

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/baibeicha/flecta/auth/apikey"
	fjwt "github.com/baibeicha/flecta/auth/jwt"
	"github.com/baibeicha/trectacore/inbound"
	"github.com/baibeicha/trectacore/pipeline"
)

// AuthConfig configures incoming workload authentication for the Egress Gateway.
type AuthConfig struct {
	APIKeyAuth     *apikey.Authenticator
	StaticAPIKeys  map[string]string // raw key -> subject ID
	JWTSigner      *fjwt.Signer
	JWTIssuer      string
	JWTAudience    string
	OIDCVerifier   func(ctx context.Context, token string) (string, error)
	Users          []inbound.UserSpec
	AllowAnonymous bool
}

// WorkloadAuthenticator authenticates incoming microservice/agent requests via
// client mTLS certificates, flecta/auth/apikey, flecta/auth/jwt, OIDC, or static tokens.
type WorkloadAuthenticator struct {
	apiKeyAuth     *apikey.Authenticator
	staticAPIKeys  map[string]string
	jwtSigner      *fjwt.Signer
	jwtIssuer      string
	jwtAudience    string
	oidcVerifier   func(ctx context.Context, token string) (string, error)
	users          []inbound.UserSpec
	allowAnonymous bool
}

// NewWorkloadAuthenticator constructs a WorkloadAuthenticator from cfg.
func NewWorkloadAuthenticator(cfg AuthConfig) *WorkloadAuthenticator {
	staticCopy := make(map[string]string, len(cfg.StaticAPIKeys))
	for k, v := range cfg.StaticAPIKeys {
		if k != "" && v != "" {
			staticCopy[k] = v
		}
	}
	return &WorkloadAuthenticator{
		apiKeyAuth:     cfg.APIKeyAuth,
		staticAPIKeys:  staticCopy,
		jwtSigner:      cfg.JWTSigner,
		jwtIssuer:      strings.TrimSpace(cfg.JWTIssuer),
		jwtAudience:    strings.TrimSpace(cfg.JWTAudience),
		oidcVerifier:   cfg.OIDCVerifier,
		users:          slices.Clone(cfg.Users),
		allowAnonymous: cfg.AllowAnonymous,
	}
}

// Authenticate verifies caller credentials on r and returns the resolved Subject.
func (a *WorkloadAuthenticator) Authenticate(r *http.Request) (pipeline.Subject, bool, error) {
	if r == nil {
		return pipeline.Subject{}, false, errors.New("egress: nil request")
	}

	// 1. Verified client mTLS certificate.
	if r.TLS != nil && len(r.TLS.VerifiedChains) > 0 && len(r.TLS.PeerCertificates) > 0 {
		cert := r.TLS.PeerCertificates[0]
		id := strings.TrimSpace(cert.Subject.CommonName)
		if id == "" && len(cert.DNSNames) > 0 {
			id = strings.TrimSpace(cert.DNSNames[0])
		}
		if id == "" && cert.SerialNumber != nil {
			id = cert.SerialNumber.String()
		}
		if id != "" {
			return pipeline.Subject{ID: id, AuthMethod: "mtls"}, true, nil
		}
	}

	if a == nil {
		return pipeline.Subject{}, false, nil
	}

	// 2. API Key header (flecta/auth/apikey or static keys).
	apiKeyHeader := "X-API-Key"
	if a.apiKeyAuth != nil {
		apiKeyHeader = a.apiKeyAuth.Header()
	}
	rawKey := strings.TrimSpace(r.Header.Get(apiKeyHeader))
	if rawKey == "" {
		if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(authHdr), "apikey ") {
			rawKey = strings.TrimSpace(authHdr[len("apikey "):])
		}
	}
	if rawKey != "" {
		if a.apiKeyAuth != nil {
			if p, err := a.apiKeyAuth.Verify(r.Context(), rawKey); err == nil && p != nil {
				return pipeline.Subject{
					ID:         p.Subject,
					AuthMethod: "apikey",
				}, true, nil
			}
		}
		if id, ok := matchStaticKey(a.staticAPIKeys, rawKey); ok {
			return pipeline.Subject{
				ID:         id,
				AuthMethod: "apikey",
			}, true, nil
		}
		return pipeline.Subject{}, false, errors.New("egress: invalid api key")
	}

	// 3. Bearer JWT / OIDC / static user token.
	if authHdr := strings.TrimSpace(r.Header.Get("Authorization")); authHdr != "" {
		if scheme, token, ok := strings.Cut(authHdr, " "); ok && strings.EqualFold(scheme, "bearer") {
			token = strings.TrimSpace(token)
			if token == "" {
				return pipeline.Subject{}, false, errors.New("egress: empty bearer token")
			}
			if a.jwtSigner != nil {
				claims, err := a.jwtSigner.Verify(token)
				if err == nil && claims != nil {
					if err := validateJWTClaims(claims, a.jwtIssuer, a.jwtAudience); err != nil {
						return pipeline.Subject{}, false, err
					}
					return pipeline.Subject{
						ID:         claims.Subject,
						AuthMethod: "jwt",
					}, true, nil
				}
			}
			if a.oidcVerifier != nil {
				if sub, err := a.oidcVerifier(r.Context(), token); err == nil && strings.TrimSpace(sub) != "" {
					return pipeline.Subject{
						ID:         strings.TrimSpace(sub),
						AuthMethod: "oidc",
					}, true, nil
				}
			}
			for _, u := range a.users {
				if u.Token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(u.Token)) == 1 {
					id := u.ID
					if id == "" {
						id = u.Username
					}
					if id == "" {
						id = "bearer"
					}
					return pipeline.Subject{
						ID:         id,
						AuthMethod: "bearer",
						Tags:       u.Tags,
					}, true, nil
				}
			}
			return pipeline.Subject{}, false, errors.New("egress: invalid bearer token")
		}
	}

	if a.allowAnonymous {
		return pipeline.Subject{ID: "anonymous", AuthMethod: "anonymous"}, true, nil
	}
	return pipeline.Subject{}, false, errors.New("egress: authentication required")
}

func matchStaticKey(keys map[string]string, candidate string) (string, bool) {
	var matchedID string
	matched := false
	for k, id := range keys {
		if len(k) == len(candidate) && subtle.ConstantTimeCompare([]byte(k), []byte(candidate)) == 1 {
			matchedID = id
			matched = true
		}
	}
	return matchedID, matched
}

func validateJWTClaims(claims *fjwt.Claims, wantIssuer, wantAudience string) error {
	now := time.Now()
	if !claims.ExpiresAt.IsZero() && now.After(claims.ExpiresAt) {
		return fjwt.ErrExpired
	}
	if !claims.NotBefore.IsZero() && now.Before(claims.NotBefore) {
		return fjwt.ErrNotYetValid
	}
	if wantIssuer != "" && claims.Issuer != wantIssuer {
		return fjwt.ErrIssuer
	}
	if wantAudience != "" && !slices.Contains(claims.Audience, wantAudience) {
		return fjwt.ErrAudience
	}
	if strings.TrimSpace(claims.Subject) == "" {
		return errors.New("egress: jwt missing subject")
	}
	return nil
}

// IsSubjectAllowed reports whether subj.ID is permitted by allowedSubjects.
// An empty allowedSubjects slice permits all authenticated subjects.
func IsSubjectAllowed(subj pipeline.Subject, allowedSubjects []string) bool {
	if len(allowedSubjects) == 0 {
		return true
	}
	for _, allowed := range allowedSubjects {
		if allowed == "*" || allowed == subj.ID {
			return true
		}
	}
	return false
}
