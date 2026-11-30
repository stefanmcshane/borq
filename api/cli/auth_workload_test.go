package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matryer/is"
)

// TestCliWorkloadLogin exercises flag and environment configuration and the
// OAuth client credentials request without storing the upstream credential.
func TestCliWorkloadLogin(t *testing.T) {
	assert := is.New(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	const credential = "private-client-secret"
	const assertion = "external.jwt.token"
	token := "borq_workload_" + strings.Repeat("w", 64)
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewEncoder(writer).Encode(map[string]any{"issuer": server.URL, "token_endpoint": server.URL + "/token"})
	})
	mux.HandleFunc("POST /token", func(writer http.ResponseWriter, request *http.Request) {
		client, secret, ok := request.BasicAuth()
		if !ok || client != "deploy-client" || secret != credential || request.FormValue("grant_type") != "client_credentials" ||
			request.FormValue("scope") != "deploy" || request.FormValue("resource") != server.URL {
			http.Error(writer, "bad client credentials", http.StatusUnauthorized)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(map[string]string{"access_token": assertion, "token_type": "Bearer"})
	})
	mux.HandleFunc("POST /api/auth/workload/token", func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]string
		if json.NewDecoder(request.Body).Decode(&body) != nil || body["workload"] != "release" || body["assertion"] != assertion {
			http.Error(writer, "bad assertion", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]string{"token": token})
	})
	mux.HandleFunc("GET /api/auth/session", func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+token {
			http.Error(writer, "bad deployment token", http.StatusUnauthorized)
			return
		}
		_, _ = writer.Write([]byte(`{"authenticated":true}`))
	})

	t.Setenv("BORQ_API_URL", "https://unused.invalid")
	t.Setenv("BORQ_WORKLOAD", "release")
	t.Setenv("BORQ_OIDC_ISSUER", server.URL)
	t.Setenv("BORQ_OIDC_CLIENT_ID", "deploy-client")
	t.Setenv("BORQ_OIDC_CLIENT_SECRET", credential)
	t.Setenv("BORQ_OIDC_RESOURCE", server.URL)
	output, diagnostics, err := runConfiguredApplicationCommand("login", "--api-url", server.URL, "--oidc-scope", "deploy")
	assert.NoErr(err)
	assert.True(!strings.Contains(output+diagnostics, credential) && !strings.Contains(output+diagnostics, assertion))

	for _, variable := range []string{"BORQ_OIDC_ISSUER", "BORQ_OIDC_CLIENT_ID", "BORQ_OIDC_CLIENT_SECRET", "BORQ_OIDC_RESOURCE"} {
		t.Setenv(variable, "")
	}
	t.Setenv("BORQ_API_URL", server.URL)
	assertionFile := filepath.Join(t.TempDir(), "oidc.jwt")
	assert.NoErr(os.WriteFile(assertionFile, []byte(assertion), 0600))
	_, _, err = runConfiguredApplicationCommand("login", "--oidc-token-file", assertionFile)
	assert.NoErr(err)
	path, err := credentialPath(server.URL)
	assert.NoErr(err)
	data, err := os.ReadFile(path)
	assert.NoErr(err)
	assert.Equal(strings.TrimSpace(string(data)), token)
	info, err := os.Stat(path)
	assert.NoErr(err)
	assert.Equal(info.Mode().Perm(), os.FileMode(0600))
}
