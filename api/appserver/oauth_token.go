package appserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/stefanmcshane/borq/business/server/apps"
)

func (auth *authentication) oauthToken(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, 8192)
	if request.ParseForm() != nil || !oauthSingleValues(request.PostForm) ||
		len(request.Header.Values("Authorization")) != 0 || request.PostForm.Has("client_secret") || request.PostForm.Has("client_assertion") || request.PostForm.Has("client_assertion_type") {
		oauthProblem(writer, request, http.StatusBadRequest, "token", "invalid_request", "Use authorization code flow with a public client and PKCE.")
		return
	}
	values := request.PostForm
	switch values.Get("grant_type") {
	case "refresh_token":
		auth.oauthRefresh(writer, request)
		return
	case "authorization_code":
	default:
		oauthProblem(writer, request, http.StatusBadRequest, "token", "unsupported_grant_type", "Use authorization_code or refresh_token.")
		return
	}
	digest := sha256.Sum256([]byte(values.Get("code")))
	auth.oauth.mutex.Lock()
	code, ok := auth.oauth.codes[digest]
	// Every exchange attempt consumes the code, including incorrect PKCE proofs.
	delete(auth.oauth.codes, digest)
	auth.oauth.mutex.Unlock()
	origin, err := auth.oauthOrigin(request.Context(), request)
	verifier := values.Get("code_verifier")
	challenge := sha256.Sum256([]byte(verifier))
	if !ok || !time.Now().Before(code.expires) || err != nil || code.authorization.resource != origin+oauthResourcePath(code.authorization.client.ID) ||
		values.Get("resource") != code.authorization.resource || values.Get("client_id") != code.authorization.client.ID ||
		values.Get("redirect_uri") != code.authorization.redirect || len(verifier) < 43 || len(verifier) > 128 ||
		strings.Trim(verifier, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~") != "" ||
		subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(challenge[:])), []byte(code.authorization.challenge)) != 1 ||
		auth.manager.ValidateOrganizationLogin(request.Context(), code.principal.Login) != nil {
		oauthProblem(writer, request, http.StatusBadRequest, "token", "invalid_grant", "Authorization code is invalid, expired, or does not match this client, redirect, resource, and PKCE proof.")
		return
	}
	delegator := code.principal
	delegator.Permissions = append(slices.Clone(delegator.Permissions), apps.PermissionTokenCreate)
	ctx := apps.WithPrincipal(request.Context(), delegator)
	if auth.manager.Authorize(ctx, apps.PermissionTokenCreate, code.principal.Login.Organization) != nil {
		oauthProblem(writer, request, http.StatusBadRequest, "token", "invalid_grant", "Token creation permission changed. Start sign-in again.")
		return
	}
	for _, scope := range code.principal.Permissions {
		if auth.manager.Authorize(ctx, scope, code.principal.Login.Organization) != nil {
			oauthProblem(writer, request, http.StatusBadRequest, "token", "invalid_grant", "Organization permissions changed. Start sign-in again.")
			return
		}
	}
	clientName := []rune(strings.TrimSpace(code.authorization.client.Name))
	token, err := auth.manager.CreateApiToken(ctx, apps.CreateApiTokenInput{
		ProviderRefresh: code.providerRefresh, ProviderNonce: code.providerNonce, OfflineScope: code.authorization.offlineScope,
		Name: string(clientName[:min(len(clientName), 100)]), Permissions: code.principal.Permissions,
		OAuthResource: code.authorization.resource, OAuthClientID: code.authorization.client.ID, PermissionLimit: code.authorization.scopes, ExpiresInSeconds: 3600,
	})
	if errors.Is(err, apps.ErrOAuthTokenCapacity) {
		oauthProblem(writer, request, http.StatusServiceUnavailable, "token", "temporarily_unavailable", "Too many active OAuth tokens. Retry after existing tokens expire.")
		return
	}
	if err != nil {
		oauthProblem(writer, request, http.StatusBadRequest, "token", "invalid_grant", "Organization access changed. Start sign-in again.")
		return
	}
	event := "mcp_oauth_token_issued"
	if code.authorization.client.ID == apps.CliOAuthClient {
		event = "cli_oauth_token_issued"
	}
	slog.InfoContext(request.Context(), event, "method", request.Method, "path", request.URL.Path, "status", http.StatusOK)
	writeOAuthToken(writer, token, code.principal.Permissions, code.authorization.offlineScope && token.RefreshToken != "")
}

func (auth *authentication) oauthRefresh(writer http.ResponseWriter, request *http.Request) {
	values := request.PostForm
	origin, err := auth.oauthOrigin(request.Context(), request)
	resource := origin + "/api/mcp"
	if err != nil || (values.Has("resource") && values.Get("resource") != resource) {
		oauthProblem(writer, request, http.StatusBadRequest, "refresh", "invalid_grant", "Refresh token does not match this resource.")
		return
	}
	grant, err := auth.manager.RefreshMcpToken(request.Context(), values.Get("refresh_token"), values.Get("client_id"), resource, values.Get("scope"))
	switch {
	case errors.Is(err, apps.ErrUnauthenticated):
		oauthProblem(writer, request, http.StatusBadRequest, "refresh", "invalid_grant", "The connection has expired or been revoked. Sign in again.")
		return
	case errors.Is(err, apps.ErrRefreshScope):
		oauthProblem(writer, request, http.StatusBadRequest, "refresh", "invalid_scope", "Omit scope or request the current approved scopes.")
		return
	case err != nil:
		oauthProblem(writer, request, http.StatusServiceUnavailable, "refresh", "temporarily_unavailable", "Could not renew access. Retry shortly.")
		return
	}
	writeOAuthToken(writer, grant.ApiToken, grant.Permissions, grant.OfflineScope)
}

func writeOAuthToken(writer http.ResponseWriter, token apps.ApiToken, permissions []apps.Permission, offline bool) {
	scopeNames := make([]string, 0, len(permissions)+1)
	for _, permission := range permissions {
		scopeNames = append(scopeNames, string(permission))
	}
	if offline {
		scopeNames = append(scopeNames, "offline_access")
	}
	oauthJSON(writer, struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token,omitempty"`
		TokenType    string `json:"token_type"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
	}{token.Token, token.RefreshToken, "Bearer", int(time.Until(token.ExpiresAt).Seconds()), strings.Join(scopeNames, " ")})
}

func (auth *authentication) oauthAuthenticate(request *http.Request, token string) (apps.Principal, bool) {
	path := request.URL.Path
	var resourcePath string
	switch {
	case path == "/api/mcp" && strings.HasPrefix(token, "borq_mcp_"):
		resourcePath = "/api/mcp"
	case strings.HasPrefix(token, "borq_cli_") && (strings.HasPrefix(path, "/api/v1/") || path == "/api/auth/session" ||
		(path == "/api/auth/tokens" && request.Method == http.MethodPost)):
		resourcePath = "/api/v1"
	default:
		return apps.Principal{}, false
	}
	if len(token) > 128 {
		return apps.Principal{}, false
	}
	origin, err := auth.oauthOrigin(request.Context(), request)
	if err != nil {
		return apps.Principal{}, false
	}
	principal, err := auth.manager.AuthenticateOAuthToken(request.Context(), token, origin+resourcePath)
	return principal, err == nil
}
