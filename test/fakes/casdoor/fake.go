// Package casdoor supplies an isolated HTTPS OIDC server for integration tests.
package casdoor

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	ClientID     = "shared-pin-glide-test-id"
	Callback     = "https://sender.example.test/oidc/callback"
	ClientSecret = "synthetic-application-secret"
	HookSecret   = "synthetic-webhook-secret"
)

var pkceVerifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

type Fake struct {
	Server                *httptest.Server
	Fault                 atomic.Value
	UnexpectedKeyRequests atomic.Int32
}

func New(t *testing.T) *Fake {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", "test-signing-key"))
	if err != nil {
		t.Fatal(err)
	}
	keys := jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
		Key: &key.PublicKey, KeyID: "test-signing-key", Use: "sig", Algorithm: "RS256",
	}}}

	fake := &Fake{}
	fake.Fault.Store("")
	var authorization atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/pin-glide/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		issuer := "https://" + r.Host
		discoveredIssuer, keyURL := issuer, issuer+"/.well-known/pin-glide/jwks"
		switch fake.Fault.Load() {
		case "issuer":
			discoveredIssuer = "https://different.example.test"
		case "source":
			keyURL = issuer + "/unexpected-keys"
		}
		sendJSON(w, map[string]any{
			"issuer": discoveredIssuer, "jwks_uri": keyURL,
			"authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token",
			"code_challenge_methods_supported": []string{"S256"},
			"client_secret":                    ClientSecret,
			"webhook_secret":                   HookSecret,
		})
	})
	mux.HandleFunc("GET /unexpected-keys", func(w http.ResponseWriter, _ *http.Request) {
		fake.UnexpectedKeyRequests.Add(1)
		sendJSON(w, keys)
	})
	mux.HandleFunc("GET /.well-known/pin-glide/jwks", func(w http.ResponseWriter, _ *http.Request) {
		switch fake.Fault.Load() {
		case "outage":
			http.Error(w, ClientSecret+" "+HookSecret, http.StatusBadGateway)
			return
		case "encryption":
			sendJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
				Key: &key.PublicKey, Algorithm: "RSA-OAEP",
			}}})
			return
		case "mismatched-algorithm":
			sendJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
				Key: &key.PublicKey, Use: "sig", Algorithm: "ES256",
			}}})
			return
		case "key-ops-encrypt", "key-ops-verify", "key-ops-empty", "key-ops-null":
			var operations []string
			switch fake.Fault.Load() {
			case "key-ops-encrypt":
				operations = []string{"encrypt"}
			case "key-ops-verify":
				operations = []string{"verify"}
			case "key-ops-empty":
				operations = []string{}
			}
			sendJSON(w, map[string]any{"keys": []map[string]any{{
				"kty": "RSA", "kid": "test-signing-key",
				"n":       base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e":       base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
				"key_ops": operations,
			}}})
			return
		case "keys":
			sendJSON(w, jose.JSONWebKeySet{})
			return
		}
		sendJSON(w, keys)
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("client_id") != ClientID || query.Get("redirect_uri") != Callback ||
			query.Get("response_type") != "code" || query.Get("scope") != "openid" ||
			query.Get("code_challenge_method") != "S256" || query.Get("state") == "" ||
			query.Get("nonce") == "" || query.Get("code_challenge") == "" {
			http.Error(w, "invalid authorization request", http.StatusBadRequest)
			return
		}
		authorization.Store(query)
		callback := Callback + "?" + url.Values{"code": {"browser-code"}, "state": {query.Get("state")}}.Encode()
		http.Redirect(w, r, callback, http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		query, _ := authorization.Load().(url.Values)
		verifier := r.FormValue("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		if r.FormValue("code") != "browser-code" || r.FormValue("grant_type") != "authorization_code" ||
			r.FormValue("client_id") != ClientID || r.FormValue("redirect_uri") != Callback ||
			!pkceVerifier.MatchString(verifier) || r.Form.Has("client_secret") || r.Header.Get("Authorization") != "" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != query.Get("code_challenge") {
			http.Error(w, "invalid code exchange", http.StatusBadRequest)
			return
		}
		token, signErr := jwt.Signed(signer).Claims(jwt.Claims{
			Issuer: "https://" + r.Host, Subject: "synthetic-casdoor-user",
			Audience: jwt.Audience{ClientID}, Expiry: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		}).Claims(map[string]any{"nonce": query.Get("nonce")}).Serialize()
		if signErr != nil {
			t.Errorf("sign mock ID token: %v", signErr)
			http.Error(w, "could not sign fixture", http.StatusInternalServerError)
			return
		}
		sendJSON(w, map[string]string{"id_token": token})
	})
	fake.Server = httptest.NewTLSServer(mux)
	t.Cleanup(fake.Server.Close)
	return fake
}

func sendJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
