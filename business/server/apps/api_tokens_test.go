package apps

import (
	"encoding/json"
	"errors"
	"strconv"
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
	offset := time.FixedZone("test", 5*3600+1800)
	login.ExpiresAt = time.Now().Add(30 * time.Minute).In(offset)
	owner := WithPrincipal(t.Context(), Principal{Login: login, Permissions: []Permission{"*"}})
	token, err := manager.CreateApiToken(owner, CreateApiTokenInput{Name: " Laptop CLI ", Permissions: []Permission{PermissionAppRead}, ExpiresInSeconds: 3600})
	assert.NoErr(err)
	assert.True(token.ExpiresAt.Equal(login.ExpiresAt))
	assert.Equal(token.ExpiresAt.Location(), time.UTC)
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
	revision := tokens[0].Revision
	assert.True(errors.Is(manager.UpdateApiTokenPermissions(other, id, revision, nil), ErrNotFound))
	delegatedEdit := manager.UpdateApiTokenPermissions(WithPrincipal(t.Context(), principal), id, revision, nil)
	assert.True(errors.Is(delegatedEdit, ErrForbidden))
	assert.True(strings.Contains(AuthorizationMessage(delegatedEdit), "sign in to Borq with your organization account"))
	assert.True(errors.Is(manager.UpdateApiTokenPermissions(WithPrincipal(t.Context(), Principal{Login: login, Permissions: []Permission{PermissionTokenCreate}}), id, revision, []Permission{PermissionAppDeploy}), ErrForbidden))
	assert.NoErr(manager.UpdateApiTokenPermissions(owner, id, revision, []Permission{PermissionAppDeploy}))
	assert.True(errors.Is(manager.UpdateApiTokenPermissions(owner, id, revision, []Permission{PermissionAppRead}), ErrConflict))
	unchangedBearer, err := manager.AuthenticateApiToken(t.Context(), token.Token)
	assert.NoErr(err)
	assert.Equal(unchangedBearer.Permissions, []Permission{PermissionAppDeploy})
	assert.True(errors.Is(manager.Authorize(WithPrincipal(t.Context(), principal), PermissionAppRead, "team"), ErrForbidden))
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
		expires := time.Now().Add(time.Hour).In(offset)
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
	assert.Equal(tokens[0].Permissions, []Permission{PermissionAppDeploy})
	assert.Equal(tokens[0].ExpiresAt, token.ExpiresAt.UTC())
	assert.Equal(tokens[1].ExpiresAt.Location(), time.UTC)
	assert.True(errors.Is(manager.UpdateApiTokenPermissions(owner, "expired", 1, nil), ErrNotFound))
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

func TestOAuthTokenDelegation(t *testing.T) {
	assert := is.New(t)
	manager, _, generation, identity := organizationLoginFixture(t)
	defer manager.Close()
	login, err := manager.AuthorizeOrganizationLogin(t.Context(), "team", generation, identity)
	assert.NoErr(err)
	owner := WithPrincipal(t.Context(), Principal{Login: login, Permissions: []Permission{"*"}})
	const resource = "https://borq.example/api/mcp"
	parent, err := manager.CreateApiToken(owner, CreateApiTokenInput{
		OAuthResource: resource, OAuthClientID: "https://client.example/id", ExpiresInSeconds: 900,
		Permissions: []Permission{PermissionTokenCreate, PermissionAppRead}, PermissionLimit: []Permission{PermissionTokenCreate, PermissionAppRead},
	})
	assert.NoErr(err)
	caller, err := manager.AuthenticateOAuthToken(t.Context(), parent.Token, resource)
	assert.NoErr(err)
	child, err := manager.CreateApiToken(WithPrincipal(t.Context(), caller), CreateApiTokenInput{Permissions: []Permission{PermissionAppRead}, ExpiresInSeconds: 3600})
	assert.NoErr(err)
	assert.True(!child.ExpiresAt.After(parent.ExpiresAt))
	_, err = manager.AuthenticateApiToken(t.Context(), child.Token)
	assert.True(errors.Is(err, ErrUnauthenticated))
	_, err = manager.AuthenticateOAuthToken(t.Context(), child.Token, resource+"/elsewhere")
	assert.True(errors.Is(err, ErrUnauthenticated))
	granted, err := manager.AuthenticateOAuthToken(t.Context(), child.Token, resource)
	assert.NoErr(err)
	assert.Equal(granted.Permissions, []Permission{PermissionAppRead})
	tokens, err := manager.ListApiTokens(owner)
	assert.NoErr(err)
	assert.Equal(len(tokens), 2)
	for _, token := range tokens {
		assert.Equal(token.OAuthClientID, "https://client.example/id")
		if token.ID == granted.tokenKey {
			assert.Equal(token.PermissionLimit, []Permission{PermissionAppRead})
		}
	}
	stored, record, err := loadDocument[apiTokenRecord](t.Context(), manager.database, "api-token", granted.tokenKey)
	assert.NoErr(err)
	stored.ExpiresAt = time.Now().Add(-time.Minute)
	expired, err := documentWrite("api-token", record.Key, stored, record.Revision)
	assert.NoErr(err)
	assert.NoErr(manager.database.Commit(t.Context(), []sqlite.Write{expired}))
	_, err = manager.AuthenticateOAuthToken(t.Context(), child.Token, resource)
	assert.True(errors.Is(err, ErrUnauthenticated))
}

// TestOAuthTokenCapacity fills the durable limit and releases one slot by expiry.
func TestOAuthTokenCapacity(t *testing.T) {
	assert := is.New(t)
	manager, _, generation, identity := organizationLoginFixture(t)
	defer manager.Close()
	login, err := manager.AuthorizeOrganizationLogin(t.Context(), "team", generation, identity)
	assert.NoErr(err)
	owner := WithPrincipal(t.Context(), Principal{Login: login, Permissions: []Permission{"*"}})
	const resource = "https://borq.example/api/mcp"
	input := CreateApiTokenInput{OAuthResource: resource, OAuthClientID: "client", Permissions: []Permission{PermissionAppRead}, ExpiresInSeconds: 60}
	stored := apiTokenRecord{OAuthResource: resource, Login: login, ExpiresAt: login.ExpiresAt}
	var writes []sqlite.Write
	for i := range 1024 {
		write, err := documentWrite("api-token", strconv.Itoa(i), stored, 0)
		assert.NoErr(err)
		writes = append(writes, write)
	}
	assert.NoErr(manager.database.Commit(t.Context(), writes))
	_, err = manager.CreateApiToken(owner, input)
	assert.True(errors.Is(err, ErrOAuthTokenCapacity))
	stored.ExpiresAt = time.Now().Add(-time.Minute)
	expired, err := documentWrite("api-token", "0", stored, 1)
	assert.NoErr(err)
	assert.NoErr(manager.database.Commit(t.Context(), []sqlite.Write{expired}))
	_, err = manager.CreateApiToken(owner, input)
	assert.NoErr(err)
	_, err = manager.database.Get(t.Context(), "api-token", "0")
	assert.True(errors.Is(err, sqlite.ErrNotFound))
	_, err = manager.CreateApiToken(owner, input)
	assert.True(errors.Is(err, ErrOAuthTokenCapacity))
}
