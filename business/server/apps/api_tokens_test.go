package apps

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/matryer/is"
	"github.com/stefanmcshane/borq/foundations/sqlite"
)

// TestAccountApiTokens owns durable metadata, identity isolation and revocation,
// including a previously authenticated principal after its credential is removed.
func TestAccountApiTokens(t *testing.T) {
	assert := is.New(t)
	manager, configuration, generation, identity := organizationLoginFixture(t)
	defer func() { _ = manager.Close() }()
	login, err := manager.AuthorizeOrganizationLogin(t.Context(), "team", generation, identity)
	assert.NoErr(err)
	owner := WithPrincipal(t.Context(), Principal{Login: login, Permissions: []Permission{"*"}})
	token, err := manager.CreateApiToken(owner, CreateApiTokenInput{Name: " Laptop CLI ", Permissions: []Permission{PermissionAppRead}, ExpiresInSeconds: 3600})
	assert.NoErr(err)
	principal, err := manager.AuthenticateApiToken(t.Context(), token.Token)
	assert.NoErr(err)
	tokens, err := manager.ListApiTokens(owner)
	assert.NoErr(err)
	assert.Equal(len(tokens), 1)
	id := tokens[0].ID
	assert.Equal(tokens[0].Name, "Laptop CLI")
	assert.Equal(tokens[0].Permissions, []Permission{PermissionAppRead})
	assert.True(!tokens[0].CreatedAt.IsZero())
	encoded, err := json.Marshal(tokens)
	assert.NoErr(err)
	assert.True(!strings.Contains(string(encoded), token.Token))
	// A second real enrolled account has no access to this owner's credential.
	identity.Subject, identity.Email = "another-account", "another@example.test"
	otherLogin, err := manager.AuthorizeOrganizationLogin(t.Context(), "team", generation, identity)
	assert.NoErr(err)
	other := WithPrincipal(t.Context(), Principal{Login: otherLogin})
	otherTokens, err := manager.ListApiTokens(other)
	assert.NoErr(err)
	assert.Equal(len(otherTokens), 0)
	assert.True(errors.Is(manager.RevokeApiToken(other, id), ErrNotFound))
	_, err = manager.AuthenticateApiToken(t.Context(), token.Token)
	assert.NoErr(err)
	// Seed independently scoped old records to ensure every immutable identity
	// component fences ownership even when the provider subject is reused.
	for _, field := range []string{"organization", "issuer", "subject"} {
		foreign := login
		switch field {
		case "organization":
			foreign.OrganizationID = "another-organization"
		case "issuer":
			foreign.Issuer = "https://another-provider.test"
		case "subject":
			foreign.Subject = "another-subject"
		}
		write, err := documentWrite("api-token", field, apiTokenRecord{Login: foreign, ExpiresAt: time.Now().Add(time.Hour)}, 0)
		assert.NoErr(err)
		assert.NoErr(manager.database.Commit(t.Context(), []sqlite.Write{write}))
		assert.True(errors.Is(manager.RevokeApiToken(owner, field), ErrNotFound))
	}
	// Existing unnamed records remain manageable; expired records are hidden.
	for _, key := range []string{"legacy", "expired"} {
		expires := time.Now().Add(time.Hour)
		if key == "expired" {
			expires = time.Now().Add(-time.Minute)
		}
		write, err := documentWrite("api-token", key, apiTokenRecord{Login: login, ExpiresAt: expires}, 0)
		assert.NoErr(err)
		assert.NoErr(manager.database.Commit(t.Context(), []sqlite.Write{write}))
	}
	assert.NoErr(manager.Close())
	manager, err = NewManager(t.Context(), configuration)
	assert.NoErr(err)
	tokens, err = manager.ListApiTokens(owner)
	assert.NoErr(err)
	assert.Equal(len(tokens), 2)
	assert.Equal(tokens[0].Name, "Laptop CLI")
	assert.Equal(tokens[1].Name, "User token")
	// Losing creation grants does not prevent the owner from revoking a token.
	owner = WithPrincipal(t.Context(), Principal{Login: login})
	assert.NoErr(manager.RevokeApiToken(owner, id))
	_, err = manager.AuthenticateApiToken(t.Context(), token.Token)
	assert.True(errors.Is(err, ErrUnauthenticated))
	assert.True(errors.Is(manager.Authorize(WithPrincipal(t.Context(), principal), PermissionAppRead, "team"), ErrForbidden))
	assert.NoErr(manager.Close())
	manager, err = NewManager(t.Context(), configuration)
	assert.NoErr(err)
	_, err = manager.AuthenticateApiToken(t.Context(), token.Token)
	assert.True(errors.Is(err, ErrUnauthenticated))
	for _, ctx := range []Principal{{Admin: true}, principal, {Login: login, Workload: WorkloadGrant{Name: "machine"}}} {
		_, err := manager.ListApiTokens(WithPrincipal(t.Context(), ctx))
		assert.True(errors.Is(err, ErrForbidden))
		assert.True(errors.Is(manager.RevokeApiToken(WithPrincipal(t.Context(), ctx), "legacy"), ErrForbidden))
	}
	_, err = manager.ListApiTokens(t.Context())
	assert.True(errors.Is(err, ErrUnauthenticated))
}
