package appserver

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/matryer/is"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stefanmcshane/borq/business/server/apps"
)

// TestMcpOAuthTokenEdits exercises the account form and an already-connected
// MCP client so credential caching cannot hide an outdated grant.
func TestMcpOAuthTokenEdits(t *testing.T) {
	assert := is.New(t)
	fixture := newOAuthFixture(t)
	address, verifier := fixture.authorization("organization:read space:read")
	csrf := fixture.consent(t, address)
	redirect := fixture.approve(t, csrf, "allow", "space:read")
	status, grant := fixture.exchange(t, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {fixture.clientID},
		"resource": {fixture.server.URL + "/api/mcp"}, "redirect_uri": {"https://client.example/callback"},
		"code": {redirect.Query().Get("code")}, "code_verifier": {verifier},
	})
	assert.Equal(status, http.StatusOK)
	assert.Equal(grant["scope"], "space:read")
	client := mcp.NewClient(&mcp.Implementation{Name: "token-edit-test", Version: "1"}, nil)
	httpClient := &http.Client{Transport: mcpAdminTestTransport{base: fixture.server.Client().Transport, token: grant["access_token"].(string)}}
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: fixture.server.URL + "/api/mcp", HTTPClient: httpClient}, nil)
	assert.NoErr(err)
	defer session.Close()
	listStatus := func() int {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "ListOrganizations"})
		assert.NoErr(err)
		return int(result.StructuredContent.(map[string]any)["status"].(float64))
	}
	edit := func(permissions ...string) int {
		t.Helper()
		response, err := fixture.browser.Get(fixture.server.URL + "/api/auth/account")
		assert.NoErr(err)
		defer response.Body.Close()
		var account struct{ Tokens []apps.ApiTokenSummary }
		assert.NoErr(json.NewDecoder(response.Body).Decode(&account))
		assert.Equal(len(account.Tokens), 1)
		token := account.Tokens[0]
		assert.Equal(token.Name, "Example MCP client")
		assert.Equal(token.OAuthClientID, fixture.clientID)
		assert.Equal(token.PermissionLimit, []apps.Permission{apps.PermissionOrganizationRead, apps.PermissionSpaceRead})
		response, err = fixture.browser.PostForm(fixture.server.URL+"/api/auth/account/tokens/"+token.ID+"/permissions", url.Values{"permissions": permissions, "revision": {strconv.FormatInt(token.Revision, 10)}})
		assert.NoErr(err)
		defer response.Body.Close()
		return response.StatusCode
	}
	assert.Equal(listStatus(), http.StatusForbidden)
	assert.Equal(edit("space:read", "organization:read"), http.StatusNoContent)
	assert.Equal(listStatus(), http.StatusOK)
	assert.Equal(edit(), http.StatusNoContent)
	assert.Equal(listStatus(), http.StatusForbidden)
	assert.Equal(edit("app:read"), http.StatusForbidden)
	assert.Equal(listStatus(), http.StatusForbidden)
	assert.Equal(edit("organization:read"), http.StatusNoContent)
	assert.Equal(listStatus(), http.StatusOK)
}
