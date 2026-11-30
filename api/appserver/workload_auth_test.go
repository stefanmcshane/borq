package appserver

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/business/server/apps"
	"github.com/stefanmcshane/borq/foundations/sqlite"
)

// TestWorkloadOidcDeploymentBoundary verifies a signed workload exchange and
// checks the real HTTP authorization routes against persisted spaces and plans.
func TestWorkloadOidcDeploymentBoundary(t *testing.T) {
	assert := is.New(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	assert.NoErr(err)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	assert.NoErr(err)
	mux := http.NewServeMux()
	issuer := httptest.NewServer(mux)
	t.Cleanup(issuer.Close)
	mux.HandleFunc("GET /.well-known/openid-configuration", func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"issuer": issuer.URL, "jwks_uri": issuer.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /keys", func(writer http.ResponseWriter, request *http.Request) {
		_ = json.NewEncoder(writer).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, Algorithm: "RS256"}}})
	})

	directory := t.TempDir()
	rules, err := json.Marshal([]workloadRule{{Name: "release", Organization: "team", Space: "prod", Issuer: issuer.URL,
		Audience: "https://borq.example.test", Subject: "deploy-client", Claims: map[string]string{"client_id": "deploy-client"}}})
	assert.NoErr(err)
	rulesPath := filepath.Join(directory, "workloads.json")
	assert.NoErr(os.WriteFile(rulesPath, rules, 0600))
	db, err := sqlite.New(t.Context(), filepath.Join(directory, "borq.sqlite"))
	assert.NoErr(err)
	assert.NoErr(db.Commit(t.Context(), []sqlite.Write{
		{Collection: "space", Key: "team/prod", Value: json.RawMessage(`{"space":{"id":"prod-id","organization":"team","name":"prod","certificateIssuer":"borq"}}`)},
		{Collection: "space", Key: "team/stage", Value: json.RawMessage(`{"space":{"id":"stage-id","organization":"team","name":"stage","certificateIssuer":"borq"}}`)},
		{Collection: "plan", Key: "prod-plan", Value: json.RawMessage(`{"plan":{"id":"prod-plan","space":{"id":"prod-id","organization":"team"}}}`)},
		{Collection: "plan", Key: "stage-plan", Value: json.RawMessage(`{"plan":{"id":"stage-plan","space":{"id":"stage-id","organization":"team"}}}`)},
		{Collection: "plan", Key: "delete-plan", Value: json.RawMessage(`{"deleteApp":"web","plan":{"id":"delete-plan","space":{"id":"prod-id","organization":"team"}}}`)},
		{Collection: "operation", Key: "prod-plan", Value: json.RawMessage(`{"id":"prod-plan","spaceId":"prod-id","status":"succeeded"}`)},
		{Collection: "operation", Key: "stage-plan", Value: json.RawMessage(`{"id":"stage-plan","spaceId":"stage-id","status":"succeeded"}`)},
	}))
	assert.NoErr(db.Close())

	server, err := New(t.Context(), NewInput{Port: 7833, DataDir: directory, WorkloadTrustFile: rulesPath})
	assert.NoErr(err)
	t.Cleanup(func() { assert.NoErr(server.Close()) })
	base := "https://borq.example.test"
	exchange := func(t *testing.T, override, value string) *httptest.ResponseRecorder {
		t.Helper()
		assert := is.New(t)
		claims := map[string]any{"iss": issuer.URL, "aud": base, "sub": "deploy-client", "client_id": "deploy-client",
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix()}
		if override == "exp" {
			claims["exp"] = time.Now().Add(-time.Hour).Unix()
		} else if override != "" {
			claims[override] = value
		}
		payload, err := json.Marshal(claims)
		assert.NoErr(err)
		signed, err := signer.Sign(payload)
		assert.NoErr(err)
		assertion, err := signed.CompactSerialize()
		assert.NoErr(err)
		body, err := json.Marshal(map[string]string{"workload": "release", "assertion": assertion})
		assert.NoErr(err)
		return authenticationCall(server.http.Handler, http.MethodPost, base+"/api/auth/workload/token", string(body), "")
	}
	for _, claim := range []string{"iss", "aud", "sub", "client_id", "exp"} {
		t.Run(claim, func(t *testing.T) {
			is.New(t).Equal(exchange(t, claim, "wrong").Code, http.StatusUnauthorized)
		})
	}
	response := exchange(t, "", "")
	assert.Equal(response.Code, http.StatusOK)
	assert.Equal(response.Header().Get("Cache-Control"), "no-store")
	var token apps.ApiToken
	assert.NoErr(json.Unmarshal(response.Body.Bytes(), &token))
	assert.True(time.Until(token.ExpiresAt) > 20*time.Minute)

	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/api/auth/session", http.StatusOK},
		{http.MethodGet, "/api/v1/organizations/team/spaces/prod/apps", http.StatusOK},
		{http.MethodGet, "/api/v1/organizations/team/spaces/stage/apps", http.StatusForbidden},
		{http.MethodPost, "/api/v1/organizations/team/spaces/prod/plans", http.StatusBadRequest},
		{http.MethodPost, "/api/v1/organizations/team/spaces/stage/plans", http.StatusForbidden},
		{http.MethodGet, "/api/v1/plans/prod-plan", http.StatusOK},
		{http.MethodPost, "/api/v1/plans/prod-plan/apply", http.StatusAccepted},
		{http.MethodPost, "/api/v1/plans/stage-plan/apply", http.StatusForbidden},
		{http.MethodPost, "/api/v1/plans/delete-plan/apply", http.StatusForbidden},
		{http.MethodGet, "/api/v1/operations/prod-plan", http.StatusOK},
		{http.MethodGet, "/api/v1/operations/stage-plan", http.StatusForbidden},
		{http.MethodDelete, "/api/v1/organizations/team/spaces/prod/apps/web", http.StatusForbidden},
		{http.MethodGet, "/api/v1/organizations", http.StatusForbidden},
		{http.MethodGet, "/api/mcp", http.StatusUnauthorized},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			response := authenticationCall(server.http.Handler, test.method, base+test.path, "", token.Token)
			is.New(t).Equal(response.Code, test.want)
		})
	}
}
