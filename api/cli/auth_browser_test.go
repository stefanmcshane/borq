package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/foundations/logger"
	"golang.org/x/oauth2"
)

// TestCliBrowserCallback follows the printed browser URL and checks that only
// the callback for this sign-in can exchange its code and save the CLI login.
func TestCliBrowserCallback(t *testing.T) {
	assert := is.New(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	t.Setenv("BORQ_LOGIN_BROWSER", "true")
	t.Setenv("BORQ_LOGIN_SCOPE", "")
	const code = "a-returned-code"
	token := "borq_cli_" + strings.Repeat("w", 64)
	configuration := make(chan url.Values, 1)
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("POST /api/auth/oauth/token", func(writer http.ResponseWriter, request *http.Request) {
		original := <-configuration
		if request.FormValue("client_id") != "borq-cli" || request.FormValue("code") != code ||
			request.FormValue("redirect_uri") != original.Get("redirect_uri") ||
			request.FormValue("resource") != server.URL+"/api/v1" ||
			oauth2.S256ChallengeFromVerifier(request.FormValue("code_verifier")) != original.Get("code_challenge") {
			http.Error(writer, "incorrect CLI exchange", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(writer).Encode(map[string]string{"access_token": token})
	})
	mux.HandleFunc("GET /api/auth/session", func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+token {
			writer.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = writer.Write([]byte(`{"authenticated":true}`))
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	reader, output := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	command := NewRootCommand(ctx, logger.Logger{}, Config{})
	command.SetArgs([]string{"login", "--api-url", server.URL})
	command.SetOut(io.Discard)
	command.SetErr(output)
	go func() {
		defer output.Close()
		done <- command.Execute()
	}()

	lines := bufio.NewScanner(reader)
	assert.True(lines.Scan())
	assert.True(lines.Scan())
	address, err := url.Parse(lines.Text())
	assert.NoErr(err)
	assert.Equal(address.Scheme+"://"+address.Host+address.Path, server.URL+"/api/auth/oauth/authorize")
	assert.Equal(address.Query().Get("scope"), "app:read cluster:read organization:read")
	configuration <- address.Query()
	callback, err := url.Parse(address.Query().Get("redirect_uri"))
	assert.NoErr(err)
	query := url.Values{"iss": {server.URL}, "code": {code}, "state": {"wrong"}}
	callback.RawQuery = query.Encode()
	response, err := server.Client().Get(callback.String())
	assert.NoErr(err)
	assert.Equal(response.StatusCode, http.StatusBadRequest)
	assert.NoErr(response.Body.Close())

	query.Set("state", address.Query().Get("state"))
	callback.RawQuery = query.Encode()
	response, err = server.Client().Get(callback.String())
	assert.NoErr(err)
	assert.Equal(response.StatusCode, http.StatusOK)
	assert.NoErr(response.Body.Close())
	assert.NoErr(<-done)
	saved, err := credentialPath(server.URL)
	assert.NoErr(err)
	value, err := readPrivateToken(saved)
	assert.NoErr(err)
	assert.Equal(value, token)
}
