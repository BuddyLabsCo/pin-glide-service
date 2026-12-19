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
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/adapters/casdoor"
	"github.com/BuddyLabsCo/pin-glide-service/internal/api"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	Subject      = "4e355fe0-9686-4302-8ade-8f12643ee753"
	ClientID     = "shared-pin-glide-test-id"
	Callback     = "https://sender.example.test/oidc/callback"
	ClientSecret = "synthetic-application-secret"
	HookSecret   = "synthetic-webhook-secret"
)

var pkceVerifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

type Fake struct {
	Server                *httptest.Server
	signer                jose.Signer
	StatusFault           atomic.Value
	RawStatusReply        atomic.Pointer[string]
	StatusLookups         atomic.Int32
	Profile               atomic.Value
	StatusReplyAfter      atomic.Int64
	statusPause           atomic.Pointer[statusLookupPause]
	Fault                 atomic.Value
	UnexpectedKeyRequests atomic.Int32
}

type statusLookupPause struct {
	observed chan struct{}
	release  chan struct{}
}

// PauseNextStatusLookup holds one reply after the fake has captured its status.
func (f *Fake) PauseNextStatusLookup() (<-chan struct{}, func()) {
	pause := &statusLookupPause{observed: make(chan struct{}), release: make(chan struct{})}
	f.statusPause.Store(pause)
	return pause.observed, sync.OnceFunc(func() { close(pause.release) })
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

	fake := &Fake{signer: signer}
	fake.StatusFault.Store("")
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
	mux.HandleFunc("GET /api/get-user", fake.getUser)
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("client_id") != ClientID || query.Get("redirect_uri") != Callback ||
			query.Get("response_type") != "code" || query.Get("scope") != "openid" ||
			query.Get("code_challenge_method") != "S256" || query.Get("state") == "" ||
			query.Get("nonce") == "" || query.Get("code_challenge") == "" {
			http.Error(w, "invalid authorization request", http.StatusBadRequest)
			return
		}
		if query.Has("prompt") || query.Has("max_age") {
			if query.Get("prompt") != "login" || query.Get("max_age") != "0" {
				http.Error(w, "owner authorization requires fresh login", http.StatusBadRequest)
				return
			}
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
		var claims map[string]any
		if query.Get("prompt") == "login" {
			claims = map[string]any{"auth_time": time.Now().Unix()}
		}
		token := fake.IDToken(t, Subject, query.Get("nonce"), claims)
		sendJSON(w, map[string]string{"id_token": token})
	})
	fake.Server = httptest.NewTLSServer(mux)
	t.Cleanup(fake.Server.Close)
	return fake
}

func (f *Fake) getUser(w http.ResponseWriter, r *http.Request) {
	f.StatusLookups.Add(1)
	id, secret, ok := r.BasicAuth()
	subject := r.URL.Query().Get("userId")
	if !ok || id != ClientID || secret != ClientSecret || subject == "" || r.URL.Query().Get("owner") != "buddylabs" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	time.Sleep(time.Until(time.Unix(0, f.StatusReplyAfter.Load())))
	fault := f.StatusFault.Load()
	if pause := f.statusPause.Swap(nil); pause != nil {
		close(pause.observed)
		select {
		case <-pause.release:
		case <-r.Context().Done():
			return
		}
	}
	if raw := f.RawStatusReply.Load(); raw != nil {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(*raw))
		return
	}
	switch fault {
	case "unavailable":
		sendJSON(w, map[string]any{"status": "error", "msg": ClientSecret})
	case "unauthorized":
		w.WriteHeader(http.StatusUnauthorized)
	case "ambiguous":
		sendJSON(w, map[string]any{"status": "ok", "data": map[string]any{"id": subject, "owner": "buddylabs", "isForbidden": true}})
	case "timeout":
		<-r.Context().Done()
	case "absent":
		sendJSON(w, map[string]any{"status": "ok", "data": nil})
	default:
		owner := "buddylabs"
		if fault == "wrong-organization" {
			owner = "other"
		}
		if fault == "wrong-subject" {
			subject = "5081aac8-8c0b-48f6-9e31-f510f66baae2"
		}
		user := map[string]any{
			"id": subject, "owner": owner, "isForbidden": fault == "disabled",
			"isDeleted": fault == "deleted", "name": "reused-name",
		}
		if profile, ok := f.Profile.Load().(map[string]any); ok {
			for field, value := range profile {
				user[field] = value
			}
		}
		sendJSON(w, map[string]any{"status": "ok", "data": user})
	}
}

func sendJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func (f *Fake) Configure(t *testing.T, deps *api.Dependencies) {
	t.Helper()
	discovery := casdoor.NewDiscovery(f.Server.URL, "buddylabs", ClientID, f.Server.Client())
	secretPath := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(secretPath, []byte(ClientSecret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	deps.LoginDiscovery = discovery
	deps.LoginVerifier = casdoor.NewLoginVerifier(discovery, secretPath)
	hookPath := filepath.Join(t.TempDir(), "webhook-secret")
	if err := os.WriteFile(hookPath, []byte(HookSecret+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	deps.CasdoorWebhook = casdoor.NewWebhookSource(discovery, hookPath)
}

func (f *Fake) IDToken(t *testing.T, subject, nonce string, override map[string]any) string {
	t.Helper()
	now := time.Now().Unix()
	claims := map[string]any{
		"iss": f.Server.URL, "sub": subject, "aud": ClientID, "iat": now, "exp": now + 60,
		"nonce": nonce, "tokenType": "id-token", "name": "reused-name",
	}
	for key, value := range override {
		claims[key] = value
	}
	token, err := jwt.Signed(f.signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatalf("sign fixture ID token: %v", err)
	}
	return token
}
