// Package casdoor checks the public Casdoor metadata used to start Sender login.
package casdoor

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
	"github.com/go-jose/go-jose/v4"
)

const applicationPath = "/.well-known/pin-glide/"

type Discovery struct {
	issuer       string
	organization string
	clientID     string
	client       http.Client
}

// NewDiscovery configures the public login metadata without contacting Casdoor.
func NewDiscovery(issuer, organization, clientID string, client *http.Client) *Discovery {
	discovery := &Discovery{issuer: issuer, organization: organization, clientID: clientID}
	if client != nil {
		discovery.client.Transport = client.Transport
	}
	discovery.client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return discovery
}

// LoginConfiguration checks the application metadata and its signing-key source
// within one deadline. Errors contain no upstream payloads or URLs.
func (d *Discovery) LoginConfiguration(ctx context.Context) (identity.LoginConfiguration, error) {
	configuration, _, err := d.signingKeys(ctx)
	return configuration, err
}

func (d *Discovery) signingKeys(ctx context.Context) (identity.LoginConfiguration, []jose.JSONWebKey, error) {
	issuer, err := httpsURL(d.issuer)
	if err != nil || issuer.RawQuery != "" || issuer.ForceQuery || d.organization == "" || d.clientID == "" {
		return identity.LoginConfiguration{}, nil, errors.New("invalid or missing Casdoor login configuration")
	}
	origin := (&url.URL{Scheme: issuer.Scheme, Host: issuer.Host}).String()
	discoveryURL := origin + applicationPath + "openid-configuration"

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var metadata struct {
		Issuer                string   `json:"issuer"`
		AuthorizationEndpoint string   `json:"authorization_endpoint"`
		TokenEndpoint         string   `json:"token_endpoint"`
		JWKSURI               string   `json:"jwks_uri"`
		ChallengeMethods      []string `json:"code_challenge_methods_supported"`
	}
	if !d.readJSON(ctx, discoveryURL, &metadata) {
		return identity.LoginConfiguration{}, nil, errors.New("could not read Casdoor discovery")
	}
	_, authorizationErr := httpsURL(metadata.AuthorizationEndpoint)
	_, tokenErr := httpsURL(metadata.TokenEndpoint)
	if metadata.Issuer != d.issuer || metadata.JWKSURI != origin+applicationPath+"jwks" ||
		authorizationErr != nil || tokenErr != nil || !slices.Contains(metadata.ChallengeMethods, "S256") {
		return identity.LoginConfiguration{}, nil, errors.New("unexpected Casdoor discovery metadata")
	}

	var keys struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if !d.readJSON(ctx, metadata.JWKSURI, &keys) {
		return identity.LoginConfiguration{}, nil, errors.New("could not read Casdoor signing keys")
	}
	var signingKeys []jose.JSONWebKey
	for _, raw := range keys.Keys {
		var key jose.JSONWebKey
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &key) != nil || json.Unmarshal(raw, &fields) != nil {
			return identity.LoginConfiguration{}, nil, errors.New("could not read Casdoor signing keys")
		}
		// The JOSE decoder does not retain key_ops.
		if operations, declared := fields["key_ops"]; declared {
			var allowed []string
			if json.Unmarshal(operations, &allowed) != nil || !slices.Contains(allowed, "verify") {
				continue
			}
		}
		if isPublicSigningKey(key) {
			signingKeys = append(signingKeys, key)
		}
	}
	if len(signingKeys) != 0 {
		return identity.LoginConfiguration{Issuer: d.issuer, ClientID: d.clientID, DiscoveryURL: discoveryURL}, signingKeys, nil
	}
	return identity.LoginConfiguration{}, nil, errors.New("no public signing key in Casdoor JWKS")
}

func isPublicSigningKey(key jose.JSONWebKey) bool {
	if !key.IsPublic() || !key.Valid() || (key.Use != "" && key.Use != "sig") {
		return false
	}
	alg := jose.SignatureAlgorithm(key.Algorithm)
	if alg == "" {
		return true
	}
	switch public := key.Key.(type) {
	case *rsa.PublicKey:
		switch alg {
		case jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512:
			return true
		}
	case *ecdsa.PublicKey:
		return (alg == jose.ES256 && public.Curve == elliptic.P256()) ||
			(alg == jose.ES384 && public.Curve == elliptic.P384()) ||
			(alg == jose.ES512 && public.Curve == elliptic.P521())
	case ed25519.PublicKey:
		return alg == jose.EdDSA
	case *mldsa.PublicKey:
		return (alg == jose.MLDSA44 && public.Parameters() == mldsa.MLDSA44()) ||
			(alg == jose.MLDSA65 && public.Parameters() == mldsa.MLDSA65()) ||
			(alg == jose.MLDSA87 && public.Parameters() == mldsa.MLDSA87())
	}
	return false
}

func httpsURL(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("invalid HTTPS URL")
	}
	return u, nil
}

func (d *Discovery) readJSON(ctx context.Context, endpoint string, target any) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false
	}
	return d.readResponse(request, target)
}

func (d *Discovery) readResponse(request *http.Request, target any) bool {
	response, err := d.client.Do(request)
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return false
	}
	const maxMetadataBytes = 1 << 20
	contents, err := io.ReadAll(io.LimitReader(response.Body, maxMetadataBytes+1))
	return err == nil && len(contents) <= maxMetadataBytes && json.Unmarshal(contents, target) == nil
}
