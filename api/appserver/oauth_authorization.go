package appserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stefanmcshane/borq/business/server/apps"
)

func oauthResourcePath(client string) string {
	if client == apps.CliOAuthClient {
		return "/api/v1"
	}
	return "/api/mcp"
}

func cliLoopbackRedirect(address string) bool {
	redirect, err := url.Parse(address)
	if err != nil || redirect.Scheme != "http" || redirect.Hostname() != "127.0.0.1" || redirect.User != nil ||
		redirect.EscapedPath() != "/callback" || strings.ContainsAny(address, "?#") {
		return false
	}
	port, err := strconv.Atoi(redirect.Port())
	return err == nil && port > 0 && port <= 65535
}

func (auth *authentication) oauthAuthorize(writer http.ResponseWriter, request *http.Request) {
	origin, err := auth.oauthOrigin(request.Context(), request)
	query, parseErr := url.ParseQuery(request.URL.RawQuery)
	clientID := query.Get("client_id")
	resource := origin + oauthResourcePath(clientID)
	if err != nil || parseErr != nil || len(request.URL.RawQuery) > 8192 || !oauthSingleValues(query) || query.Get("response_type") != "code" ||
		query.Get("resource") != resource || query.Get("code_challenge_method") != "S256" || len(query.Get("state")) > 1024 {
		oauthProblem(writer, request, http.StatusBadRequest, "authorize", "invalid_request", "Use authorization code flow, the resource for this client, and PKCE S256.")
		return
	}
	challenge, err := base64.RawURLEncoding.DecodeString(query.Get("code_challenge"))
	if err != nil || len(challenge) != sha256.Size || len(query.Get("code_challenge")) != 43 {
		oauthProblem(writer, request, http.StatusBadRequest, "authorize", "invalid_request", "A valid PKCE S256 challenge is required.")
		return
	}
	scope := query.Get("scope")
	if scope == "" {
		scope = auth.oauth.defaultScope
	}
	offlineScope := false
	scopes := []apps.Permission{}
	for _, value := range strings.Fields(scope) {
		if value == "offline_access" && clientID != apps.CliOAuthClient && !offlineScope {
			offlineScope = true
			continue
		}
		permission := apps.Permission(value)
		if !permission.OrganizationScoped() || slices.Contains(scopes, permission) || len(scopes) >= 64 {
			oauthProblem(writer, request, http.StatusBadRequest, "authorize", "invalid_scope", "Request named organization permissions.")
			return
		}
		scopes = append(scopes, permission)
	}
	if len(scopes) == 0 {
		oauthProblem(writer, request, http.StatusBadRequest, "authorize", "invalid_scope", "Request at least one organization permission.")
		return
	}
	redirect := query.Get("redirect_uri")
	var client oauthClientMetadata
	if clientID == apps.CliOAuthClient {
		if !cliLoopbackRedirect(redirect) {
			oauthProblem(writer, request, http.StatusBadRequest, "authorize", "invalid_client", "The Borq CLI requires a loopback callback.")
			return
		}
		client = oauthClientMetadata{ID: apps.CliOAuthClient, Name: "Borq CLI", RedirectURIs: []string{redirect}}
	} else {
		select {
		case auth.oauth.fetches <- struct{}{}:
			defer func() { <-auth.oauth.fetches }()
		default:
			oauthProblem(writer, request, http.StatusServiceUnavailable, "authorize", "temporarily_unavailable", "Too many client metadata requests. Retry shortly.")
			return
		}
		client, err = fetchOAuthClient(request.Context(), auth.oauth.client, clientID)
		if err != nil {
			oauthProblem(writer, request, http.StatusBadRequest, "authorize", "invalid_client", "Could not verify public HTTPS client metadata. Only public clients using PKCE are supported.", "detail", err)
			return
		}
	}
	renewable := slices.Contains(client.GrantTypes, "refresh_token") || (offlineScope && len(client.GrantTypes) == 0)
	if offlineScope && !renewable {
		oauthProblem(writer, request, http.StatusBadRequest, "authorize", "invalid_scope", "This client does not support refresh tokens.")
		return
	}
	if !slices.Contains(client.RedirectURIs, redirect) {
		oauthProblem(writer, request, http.StatusBadRequest, "authorize", "invalid_client", "The redirect URI does not exactly match the client's metadata.")
		return
	}
	value := oidcRandom()
	auth.oauth.mutex.Lock()
	auth.oauth.expire()
	if cookie, err := request.Cookie("borq-oauth"); err == nil {
		delete(auth.oauth.pending, sha256.Sum256([]byte(cookie.Value)))
	}
	if len(auth.oauth.pending) >= 64 {
		var oldest [32]byte
		var expiry time.Time
		// Unsigned requests must not reserve every slot; preserve consent already
		// displayed to an authenticated browser while replacing abandoned starts.
		for key, pending := range auth.oauth.pending {
			if pending.sessionHash == [32]byte{} && (expiry.IsZero() || pending.expires.Before(expiry)) {
				oldest, expiry = key, pending.expires
			}
		}
		if expiry.IsZero() {
			auth.oauth.mutex.Unlock()
			oauthProblem(writer, request, http.StatusTooManyRequests, "authorize", "temporarily_unavailable", "Too many pending consent forms. Retry shortly.")
			return
		}
		delete(auth.oauth.pending, oldest)
	}
	auth.oauth.pending[sha256.Sum256([]byte(value))] = oauthAuthorization{renewable: renewable, offlineScope: offlineScope, client: client, redirect: redirect, resource: resource,
		state: query.Get("state"), challenge: query.Get("code_challenge"), scopes: scopes, expires: time.Now().Add(10 * time.Minute)}
	auth.oauth.mutex.Unlock()
	writeOAuthCookie(writer, request, value, 600)
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(writer, request, "/api/auth/oauth/consent", http.StatusSeeOther)
}

func (auth *authentication) oauthPending(request *http.Request) (oauthAuthorization, string, bool) {
	cookie, err := request.Cookie("borq-oauth")
	if err != nil || len(cookie.Value) != 43 {
		return oauthAuthorization{}, "", false
	}
	auth.oauth.mutex.Lock()
	pending, ok := auth.oauth.pending[sha256.Sum256([]byte(cookie.Value))]
	auth.oauth.mutex.Unlock()
	origin, err := auth.oauthOrigin(request.Context(), request)
	return pending, cookie.Value, ok && time.Now().Before(pending.expires) && err == nil && pending.resource == origin+oauthResourcePath(pending.client.ID)
}

func (auth *authentication) oauthLoginReturn(request *http.Request, fallback string) string {
	if _, _, ok := auth.oauthPending(request); ok {
		return "/api/auth/oauth/consent"
	}
	return fallback
}

func (auth *authentication) oauthPrincipal(request *http.Request, pending oauthAuthorization) (apps.Principal, [32]byte, bool) {
	session, ok := auth.session(request)
	if !ok || session.admin {
		return apps.Principal{}, [32]byte{}, false
	}
	principal := session.principal()
	ctx := apps.WithPrincipal(request.Context(), principal)
	if auth.manager.Authorize(ctx, apps.PermissionTokenCreate, principal.Login.Organization) != nil {
		return apps.Principal{}, [32]byte{}, false
	}
	principal.Permissions = nil
	for _, scope := range pending.scopes {
		if auth.manager.Authorize(ctx, scope, principal.Login.Organization) == nil {
			principal.Permissions = append(principal.Permissions, scope)
		}
	}
	cookie, _ := request.Cookie("borq-session")
	return principal, sha256.Sum256([]byte(cookie.Value)), len(principal.Permissions) > 0
}

func (auth *authentication) oauthConsent(writer http.ResponseWriter, request *http.Request) {
	pending, value, ok := auth.oauthPending(request)
	if !ok {
		oauthProblem(writer, request, http.StatusBadRequest, "consent", "invalid_request", "Authorization expired. Start sign-in again.")
		return
	}
	session, signedIn := auth.session(request)
	if !signedIn || (pending.renewable && !session.admin && session.oauthAttempt != value) {
		http.Redirect(writer, request, "/login", http.StatusSeeOther)
		return
	}
	principal, sessionHash, ok := auth.oauthPrincipal(request, pending)
	if !ok {
		oauthProblem(writer, request, http.StatusForbidden, "consent", "access_denied", "Sign in with an organization account that can create tokens and grant the requested permissions.")
		return
	}
	pending.sessionHash = sessionHash
	auth.oauth.mutex.Lock()
	if _, exists := auth.oauth.pending[sha256.Sum256([]byte(value))]; !exists {
		auth.oauth.mutex.Unlock()
		oauthProblem(writer, request, http.StatusBadRequest, "consent", "invalid_request", "Authorization was already completed.")
		return
	}
	auth.oauth.pending[sha256.Sum256([]byte(value))] = pending
	auth.oauth.mutex.Unlock()
	auth.renderConsent(writer, pending, principal, value, http.StatusOK, "")
}

func (auth *authentication) renderConsent(writer http.ResponseWriter, pending oauthAuthorization, principal apps.Principal, csrf string, status int, message string) {
	client, _ := url.Parse(pending.client.ID)
	if pending.client.ID == apps.CliOAuthClient {
		client, _ = url.Parse(pending.redirect)
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Referrer-Policy", "no-referrer")
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	// form-action also constrains redirects; approval returns to the verified client's origin.
	writer.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'")
	writer.WriteHeader(status)
	type consentScope struct {
		apps.PermissionDetail
		Unavailable string
	}
	var scopes, unavailable []consentScope
	for _, detail := range apps.OrganizationPermissionCatalog() {
		scope := consentScope{PermissionDetail: detail}
		switch {
		case !slices.Contains(pending.scopes, detail.Value):
			scope.Unavailable = "The client did not request this permission."
		case !slices.Contains(principal.Permissions, detail.Value):
			scope.Unavailable = "Your account does not hold this permission."
		default:
			scopes = append(scopes, scope)
			continue
		}
		unavailable = append(unavailable, scope)
	}
	_ = auth.page.ExecuteTemplate(writer, "consent", struct {
		Client, Host, Redirect, Organization, Csrf, Message string
		Renewable                                           bool
		Scopes, Unavailable                                 []consentScope
	}{pending.client.Name, client.Host, pending.redirect, principal.Login.Organization, csrf, message, pending.renewable, scopes, unavailable})
}

func (auth *authentication) oauthApprove(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, 4096)
	pending, value, ok := auth.oauthPending(request)
	err := request.ParseForm()
	selected := request.PostForm["permissions"]
	delete(request.PostForm, "permissions")
	if err != nil || !oauthSingleValues(request.PostForm) || !ok ||
		subtle.ConstantTimeCompare([]byte(request.PostForm.Get("csrf")), []byte(value)) != 1 ||
		(request.PostForm.Get("decision") != "allow" && request.PostForm.Get("decision") != "deny") {
		oauthProblem(writer, request, http.StatusBadRequest, "consent", "invalid_request", "Authorization expired or the consent form is invalid.")
		return
	}
	principal, sessionHash, ok := auth.oauthPrincipal(request, pending)
	if !ok || pending.sessionHash == [32]byte{} || pending.sessionHash != sessionHash {
		oauthProblem(writer, request, http.StatusForbidden, "consent", "access_denied", "Your account or permissions changed. Start sign-in again.")
		return
	}
	allowed := request.PostForm.Get("decision") == "allow"
	if allowed {
		if len(selected) == 0 {
			auth.renderConsent(writer, pending, principal, value, http.StatusBadRequest, "Choose at least one permission or cancel the connection.")
			return
		}
		approved := make([]apps.Permission, 0, len(selected))
		for _, value := range selected {
			permission := apps.Permission(value)
			if !slices.Contains(pending.scopes, permission) || slices.Contains(approved, permission) {
				oauthProblem(writer, request, http.StatusBadRequest, "consent", "invalid_scope", "Choose only permissions requested by this client.")
				return
			}
			if !slices.Contains(principal.Permissions, permission) {
				oauthProblem(writer, request, http.StatusForbidden, "consent", "access_denied", "Your account cannot grant that permission.")
				return
			}
			approved = append(approved, permission)
		}
		principal.Permissions = approved
	}
	var providerRefresh, providerNonce string
	if pending.renewable {
		session, ok := auth.session(request)
		if !ok || session.oauthAttempt != value {
			oauthProblem(writer, request, http.StatusForbidden, "consent", "access_denied", "Sign in again to approve this connection.")
			return
		}
		providerRefresh, providerNonce = session.providerRefresh, session.providerNonce
	}
	code := oidcRandom()
	auth.oauth.mutex.Lock()
	auth.oauth.expire()
	if _, exists := auth.oauth.pending[sha256.Sum256([]byte(value))]; !exists || len(auth.oauth.codes) >= 64 {
		auth.oauth.mutex.Unlock()
		oauthProblem(writer, request, http.StatusBadRequest, "consent", "invalid_request", "Authorization expired or was already completed.")
		return
	}
	delete(auth.oauth.pending, sha256.Sum256([]byte(value)))
	if allowed {
		auth.oauth.codes[sha256.Sum256([]byte(code))] = oauthCode{providerRefresh: providerRefresh, providerNonce: providerNonce, authorization: pending, principal: principal, expires: time.Now().Add(time.Minute)}
	}
	auth.oauth.mutex.Unlock()
	writeOAuthCookie(writer, request, "", -1)
	redirect, _ := url.Parse(pending.redirect)
	query := redirect.Query()
	query.Set("state", pending.state)
	query.Set("iss", strings.TrimSuffix(pending.resource, oauthResourcePath(pending.client.ID)))
	if allowed {
		query.Set("code", code)
	} else {
		query.Set("error", "access_denied")
	}
	redirect.RawQuery = query.Encode()
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(writer, request, redirect.String(), http.StatusSeeOther)
}
