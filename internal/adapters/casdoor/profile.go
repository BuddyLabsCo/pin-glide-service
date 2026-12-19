package casdoor

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/BuddyLabsCo/pin-glide-service/internal/identity"
)

var casdoorFieldMatching = jsonv2.JoinOptions(jsonv2.MatchCaseInsensitiveNames(true), json.MatchCaseSensitiveDelimiter(true))

func (v *LoginVerifier) LookupActive(ctx context.Context, subject string) (bool, error) {
	user, err := v.lookupActiveUser(ctx, subject)
	return user != nil, err
}

func (v *LoginVerifier) LookupProfile(ctx context.Context, issuer, subject string) (*identity.AccountProfile, error) {
	if issuer != v.issuer {
		return nil, identity.ErrCredentialInvalid
	}
	user, err := v.lookupActiveUser(ctx, subject)
	if err != nil || user == nil {
		return nil, err
	}
	var fields struct {
		DisplayName   string `json:"displayName"`
		Username      string `json:"name"`
		Avatar        string `json:"avatar"`
		Email         string `json:"email"`
		EmailVerified *bool  `json:"emailVerified"`
	}
	if err := jsonv2.Unmarshal(user, &fields, casdoorFieldMatching); err != nil {
		return nil, identity.ErrLoginIntegrationUnavailable
	}
	if fields.Email == "" {
		fields.EmailVerified = nil
	}
	return &identity.AccountProfile{
		Subject: subject, Name: optionalProfileText(fields.DisplayName), PreferredUsername: optionalProfileText(fields.Username),
		Picture: optionalProfileText(fields.Avatar), Email: optionalProfileText(fields.Email), EmailVerified: fields.EmailVerified,
	}, nil
}

func optionalProfileText(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func (v *LoginVerifier) lookupActiveUser(ctx context.Context, subject string) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	contents, err := os.ReadFile(v.secretPath)
	secret := strings.TrimSpace(string(contents))
	if err != nil || secret == "" || v.clientID == "" || v.organization == "" || !subjectUUID.MatchString(subject) {
		return nil, identity.ErrLoginIntegrationUnavailable
	}
	issuer, err := httpsURL(v.issuer)
	if err != nil {
		return nil, identity.ErrLoginIntegrationUnavailable
	}
	endpoint := url.URL{Scheme: issuer.Scheme, Host: issuer.Host, Path: "/api/get-user",
		RawQuery: url.Values{"owner": {v.organization}, "userId": {subject}}.Encode()}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, identity.ErrLoginIntegrationUnavailable
	}
	request.SetBasicAuth(v.clientID, secret)
	var body json.RawMessage
	if !v.readResponse(request, &body) {
		return nil, identity.ErrLoginIntegrationUnavailable
	}
	// Reject duplicate members before interpreting a reply as confirmed inactivity.
	var result struct {
		Status string          `json:"status"`
		Data   json.RawMessage `json:"data"`
	}
	if jsonv2.Unmarshal(body, &result, casdoorFieldMatching) != nil || result.Status != "ok" || result.Data == nil {
		return nil, identity.ErrLoginIntegrationUnavailable
	}
	var user *struct {
		ID        string `json:"id"`
		Owner     string `json:"owner"`
		Forbidden *bool  `json:"isForbidden"`
		Deleted   *bool  `json:"isDeleted"`
	}
	if jsonv2.Unmarshal(result.Data, &user, casdoorFieldMatching) != nil {
		return nil, identity.ErrLoginIntegrationUnavailable
	}
	if user == nil {
		return nil, nil
	}
	if user.Owner != v.organization || !strings.EqualFold(user.ID, subject) || user.Forbidden == nil || user.Deleted == nil {
		return nil, identity.ErrLoginIntegrationUnavailable
	}
	if *user.Forbidden || *user.Deleted {
		return nil, nil
	}
	return result.Data, nil
}
