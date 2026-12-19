package casdoor

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const ClientSecretPath = "/run/secrets/casdoor_client_secret"

var subjectUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type LoginVerifier struct {
	*Discovery
	secretPath string
}

func NewLoginVerifier(discovery *Discovery, secretPath string) *LoginVerifier {
	return &LoginVerifier{Discovery: discovery, secretPath: secretPath}
}

func (v *LoginVerifier) VerifyLogin(ctx context.Context, rawToken, nonceDigest string) (identity.VerifiedLogin, error) {
	var proof identity.VerifiedLogin
	token, err := jwt.ParseSigned(rawToken, []jose.SignatureAlgorithm{
		jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512,
		jose.ES256, jose.ES384, jose.ES512, jose.EdDSA, jose.MLDSA44, jose.MLDSA65, jose.MLDSA87,
	})
	if err != nil {
		return proof, identity.ErrCredentialInvalid
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_, keys, err := v.signingKeys(ctx)
	if err != nil {
		return proof, identity.ErrLoginIntegrationUnavailable
	}
	header := token.Headers[0]
	var trusted jose.JSONWebKeySet
	for _, key := range keys {
		if key.Algorithm == "" || key.Algorithm == header.Algorithm {
			trusted.Keys = append(trusted.Keys, key)
		}
	}
	var claims jwt.Claims
	var oidc struct {
		Nonce     string           `json:"nonce"`
		AuthTime  *jwt.NumericDate `json:"auth_time"`
		TokenType string           `json:"tokenType"`
		Party     string           `json:"azp"`
	}
	now := time.Now()
	if err := token.Claims(trusted, &claims, &oidc); err != nil ||
		claims.ValidateWithLeeway(jwt.Expected{Issuer: v.issuer, Time: now}, 0) != nil ||
		len(claims.Audience) != 1 || claims.Audience[0] != v.clientID ||
		(oidc.Party != "" && oidc.Party != v.clientID) || oidc.TokenType != "id-token" ||
		claims.IssuedAt == nil || claims.Expiry == nil || !claims.Expiry.Time().After(now) ||
		!subjectUUID.MatchString(claims.Subject) || oidc.Nonce == "" {
		return proof, identity.ErrCredentialInvalid
	}
	nonceHash := sha256.Sum256([]byte(oidc.Nonce))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(nonceHash[:])), []byte(nonceDigest)) != 1 {
		return proof, identity.ErrCredentialInvalid
	}
	var authenticatedAt time.Time
	if oidc.AuthTime != nil && !oidc.AuthTime.Time().After(claims.IssuedAt.Time()) {
		authenticatedAt = oidc.AuthTime.Time()
	}
	return identity.VerifiedLogin{
		AuthenticatedAt: authenticatedAt,
		Issuer:          claims.Issuer, Subject: strings.ToLower(claims.Subject), ExpiresAt: claims.Expiry.Time(),
	}, nil
}

func (v *LoginVerifier) LookupActive(ctx context.Context, subject string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	contents, err := os.ReadFile(v.secretPath)
	secret := strings.TrimSpace(string(contents))
	if err != nil || secret == "" {
		return false, identity.ErrLoginIntegrationUnavailable
	}
	issuer, err := httpsURL(v.issuer)
	if err != nil {
		return false, identity.ErrLoginIntegrationUnavailable
	}
	endpoint := url.URL{Scheme: issuer.Scheme, Host: issuer.Host, Path: "/api/get-user",
		RawQuery: url.Values{"owner": {v.organization}, "userId": {subject}}.Encode()}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return false, identity.ErrLoginIntegrationUnavailable
	}
	request.SetBasicAuth(v.clientID, secret)
	var result struct {
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
	}
	if !v.readResponse(request, &result) || result.Status != "ok" || result.Data == nil {
		return false, identity.ErrLoginIntegrationUnavailable
	}
	var user *struct {
		ID        string `json:"id"`
		Owner     string `json:"owner"`
		Forbidden *bool  `json:"isForbidden"`
		Deleted   *bool  `json:"isDeleted"`
	}
	if json.Unmarshal(result.Data, &user) != nil {
		return false, identity.ErrLoginIntegrationUnavailable
	}
	if user == nil {
		return false, nil
	}
	if user.Owner != v.organization || !strings.EqualFold(user.ID, subject) || user.Forbidden == nil || user.Deleted == nil {
		return false, identity.ErrLoginIntegrationUnavailable
	}
	return !*user.Forbidden && !*user.Deleted, nil
}
