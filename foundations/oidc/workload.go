package oidc

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	provider "github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// WorkloadVerifier verifies assertions against one issuer and one intended audience.
type WorkloadVerifier struct {
	// The provider library shares its signing key cache through a pointer.
	verifier         *provider.IDTokenVerifier
	issuer, audience string
}

// NewWorkloadVerifier discovers signing keys from a preconfigured issuer.
func NewWorkloadVerifier(ctx context.Context, issuer, audience string) (WorkloadVerifier, error) {
	discovered, err := discoverWorkloadProvider(ctx, issuer)
	if err != nil {
		return WorkloadVerifier{}, err
	}
	var metadata struct {
		Keys string `json:"jwks_uri"`
	}
	if err := discovered.Claims(&metadata); err != nil || validateWorkloadEndpoint(issuer, metadata.Keys) != nil {
		return WorkloadVerifier{}, errors.New("OIDC discovery returned an invalid signing key endpoint")
	}
	// Preserve the HTTP client's timeout and redirect policy during key rotation.
	verifyContext := clientContext(ctx)
	return WorkloadVerifier{verifier: discovered.VerifierContext(verifyContext, &provider.Config{ClientID: audience}), issuer: issuer, audience: audience}, nil
}

// Match checks the signed subject and exact string claims of an intended workload.
func (verifier WorkloadVerifier) Match(ctx context.Context, assertion, subject string, required map[string]string) error {
	token, err := verifier.verifier.Verify(ctx, assertion)
	if err != nil || token.Issuer != verifier.issuer || len(token.Audience) != 1 || token.Audience[0] != verifier.audience || token.Subject != subject {
		return errors.New("invalid workload assertion")
	}
	var claims map[string]any
	if token.Claims(&claims) != nil {
		return errors.New("invalid workload assertion claims")
	}
	if notBefore, ok := claims["nbf"].(float64); ok && notBefore > float64(time.Now().Unix()) {
		return errors.New("workload assertion is not yet valid")
	}
	for name, expected := range required {
		if claims[name] != expected {
			return errors.New("workload assertion does not match the trust rule")
		}
	}
	return nil
}

// ClientCredentials identifies a confidential client able to obtain a workload token.
type ClientCredentials struct {
	Issuer, ClientID, ClientSecret, Scope, Resource, Audience string
}

// WorkloadAssertion obtains a JWT access token using OAuth client credentials.
func (credentials ClientCredentials) WorkloadAssertion(ctx context.Context) (string, error) {
	discovered, err := discoverWorkloadProvider(ctx, credentials.Issuer)
	if err != nil {
		return "", err
	}
	endpoint := discovered.Endpoint()
	if err := validateWorkloadEndpoint(credentials.Issuer, endpoint.TokenURL); err != nil {
		return "", err
	}
	var metadata struct {
		AuthMethods []string `json:"token_endpoint_auth_methods_supported"`
	}
	if err := discovered.Claims(&metadata); err != nil {
		return "", errors.New("OIDC discovery returned invalid token authentication metadata")
	}
	style := oauth2.AuthStyleInHeader
	for _, method := range metadata.AuthMethods {
		if method == "client_secret_post" {
			style = oauth2.AuthStyleInParams
		}
		if method == "client_secret_basic" {
			style = oauth2.AuthStyleInHeader
			break
		}
	}
	params := url.Values{}
	if credentials.Resource != "" {
		params.Set("resource", credentials.Resource)
	}
	if credentials.Audience != "" {
		params.Set("audience", credentials.Audience)
	}
	config := clientcredentials.Config{ClientID: credentials.ClientID, ClientSecret: credentials.ClientSecret,
		TokenURL: endpoint.TokenURL, AuthStyle: style, Scopes: strings.Fields(credentials.Scope), EndpointParams: params}
	token, err := config.Token(clientContext(ctx))
	if err != nil || token.AccessToken == "" {
		return "", errors.New("OIDC client credentials exchange failed")
	}
	if len(token.AccessToken) > 16384 || strings.Count(token.AccessToken, ".") != 2 {
		return "", errors.New("OIDC client credentials must return a signed JWT access token for Borq")
	}
	return token.AccessToken, nil
}

func discoverWorkloadProvider(ctx context.Context, issuer string) (*provider.Provider, error) {
	if err := ValidateURL(issuer); err != nil {
		return nil, err
	}
	discovered, err := provider.NewProvider(clientContext(ctx), issuer)
	if err != nil {
		return nil, errors.New("OIDC discovery failed; check the issuer URL and its TLS certificate")
	}
	return discovered, nil
}

func validateWorkloadEndpoint(issuer, address string) error {
	endpoint, err := url.Parse(address)
	if err != nil || strings.ContainsAny(address, "#\r\n\t \\") {
		return errors.New("OIDC discovery returned an invalid endpoint")
	}
	endpoint.RawQuery, endpoint.ForceQuery = "", false
	if ValidateURL(endpoint.String()) != nil || strings.HasPrefix(issuer, "https:") && endpoint.Scheme != "https" {
		return errors.New("OIDC discovery returned an invalid endpoint")
	}
	return nil
}
