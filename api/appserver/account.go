package appserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/stefanmcshane/borq/business/server/apps"
)

func (auth *authentication) account(writer http.ResponseWriter, request *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	principal, _ := apps.PrincipalFromContext(request.Context())
	selection := url.Values{"view": {"account"}}
	if principal.Login.Organization != "" {
		selection.Set("organization", principal.Login.Organization)
	}
	http.Redirect(writer, request, "/?"+selection.Encode(), http.StatusSeeOther)
}

func (auth *authentication) accountData(writer http.ResponseWriter, request *http.Request) {
	principal, _ := apps.PrincipalFromContext(request.Context())
	tokens := []apps.ApiTokenSummary{}
	if !principal.Admin {
		var err error
		tokens, err = auth.manager.ListApiTokens(request.Context())
		if err != nil {
			authProblem(writer, http.StatusForbidden, "Sign in with your organization account to manage user tokens.")
			return
		}
	}
	canCreate := !principal.Admin && (slices.Contains(principal.Permissions, apps.Permission("*")) || slices.Contains(principal.Permissions, apps.PermissionTokenCreate))
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(struct {
		CanCreate   bool                   `json:"canCreate"`
		Permissions []apps.Permission      `json:"permissions"`
		Tokens      []apps.ApiTokenSummary `json:"tokens"`
	}{canCreate, append([]apps.Permission{}, principal.Permissions...), tokens})
}

func (auth *authentication) createAccountToken(writer http.ResponseWriter, request *http.Request) {
	request.Body = http.MaxBytesReader(writer, request.Body, 8192)
	if request.ParseForm() != nil {
		authProblem(writer, http.StatusBadRequest, "Invalid token form.")
		return
	}
	input := apps.CreateApiTokenInput{Name: request.PostForm.Get("name"), ExpiresInSeconds: 3600}
	for _, value := range request.PostForm["permissions"] {
		input.Permissions = append(input.Permissions, apps.Permission(value))
	}
	token, err := auth.manager.CreateApiToken(request.Context(), input)
	if err != nil {
		status, message := http.StatusForbidden, "Request only permissions you hold using an organization account with token:create access."
		if errors.Is(err, apps.ErrInvalid) {
			status, message = http.StatusBadRequest, "Enter a name of at most 100 characters and select at least one permission."
		}
		authProblem(writer, status, message)
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "application/json")
	writer.Header().Set("Referrer-Policy", "no-referrer")
	_ = json.NewEncoder(writer).Encode(token)
}

func (auth *authentication) revokeAccountToken(writer http.ResponseWriter, request *http.Request) {
	if err := auth.manager.RevokeApiToken(request.Context(), request.PathValue("token")); err != nil {
		status := http.StatusForbidden
		if errors.Is(err, apps.ErrNotFound) {
			status = http.StatusNotFound
		}
		authProblem(writer, status, "Unable to revoke this token. Refresh the list and try again.")
		return
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.WriteHeader(http.StatusNoContent)
}
