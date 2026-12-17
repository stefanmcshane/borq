package apps

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/stefanmcshane/borq/foundations/oidc"
	"github.com/stefanmcshane/borq/foundations/sqlite"
)

// Only the client holds the key that opens ProviderToken. The stable family secret
// identifies replays even after rotation without keeping a history of spent tokens.
type oauthRenewal struct {
	AccessDigest  string
	ProviderToken []byte
	Nonce         string
	OfflineScope  bool
	ExpiresAt     time.Time
}

func (token apiTokenRecord) grantExpiry() time.Time {
	if token.Renewal != nil {
		return token.Renewal.ExpiresAt
	}
	return token.ExpiresAt
}

func (token apiTokenRecord) accessDigest() string {
	if token.Renewal != nil {
		return token.Renewal.AccessDigest
	}
	return ""
}

func tokenDigest(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func refreshCipher(secret string) (cipher.AEAD, error) {
	key := sha256.Sum256([]byte(secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (stored *apiTokenRecord) rotateOAuthTokens(family, providerToken string, expires time.Time) (ApiToken, error) {
	secret := rand.Text() + rand.Text()
	aead, err := refreshCipher(secret)
	if err != nil {
		return ApiToken{}, err
	}
	id := tokenDigest(family)
	expires = expires.UTC()
	result := ApiToken{Token: "borq_mcp_" + id + "." + rand.Text() + rand.Text(), RefreshToken: family + "." + secret, ExpiresAt: expires}
	stored.ExpiresAt = expires
	stored.Renewal.AccessDigest = tokenDigest(result.Token)
	stored.Renewal.ProviderToken = aead.Seal(nil, nil, []byte(providerToken), []byte(id))
	stored.Renewal.ExpiresAt = time.Now().UTC().Add(30 * 24 * time.Hour)
	return result, nil
}

// ErrRefreshScope indicates that the client requested scopes different from its current grant.
var ErrRefreshScope = errors.New("invalid refresh scope")

// McpTokenGrant contains the replacement credentials and the scopes approved for the client.
type McpTokenGrant struct {
	ApiToken
	Permissions  []Permission
	OfflineScope bool
}

// RefreshMcpToken rotates a consented grant using a fresh identity from its original provider.
func (manager Manager) RefreshMcpToken(ctx context.Context, refresh, client, resource, scope string) (McpTokenGrant, error) {
	family, secret, ok := strings.Cut(refresh, ".")
	if !ok || !strings.HasPrefix(family, "borq_refresh_") || len(refresh) > 128 || secret == "" || client == "" {
		return McpTokenGrant{}, ErrUnauthenticated
	}
	id := tokenDigest(family)
	if _, busy := manager.runtime.refreshing.LoadOrStore(id, struct{}{}); busy {
		return McpTokenGrant{}, ErrConflict
	}
	defer manager.runtime.refreshing.Delete(id)
	stored, record, err := loadDocument[apiTokenRecord](ctx, manager.database, "api-token", id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return McpTokenGrant{}, err
	}
	if err != nil || stored.Renewal == nil || stored.OAuthResource != resource || stored.OAuthClientID != client || !time.Now().Before(stored.grantExpiry()) {
		return McpTokenGrant{}, ErrUnauthenticated
	}
	aead, err := refreshCipher(secret)
	if err != nil {
		return McpTokenGrant{}, err
	}
	upstream, err := aead.Open(nil, nil, stored.Renewal.ProviderToken, []byte(id))
	if err != nil {
		// Knowledge of the private family secret authenticates replay, even if the rotated key is stale.
		manager.runtime.mutex.Lock()
		defer manager.runtime.mutex.Unlock()
		record, err = manager.database.Get(ctx, "api-token", id)
		if errors.Is(err, sqlite.ErrNotFound) {
			return McpTokenGrant{}, ErrUnauthenticated
		}
		if err == nil {
			err = manager.database.Commit(ctx, []sqlite.Write{{Collection: "api-token", Key: id, ExpectedRevision: record.Revision, Delete: true}})
		}
		if err != nil {
			return McpTokenGrant{}, err
		}
		return McpTokenGrant{}, ErrUnauthenticated
	}
	if !stored.matchesRefreshScope(scope) {
		return McpTokenGrant{}, ErrRefreshScope
	}
	origin, err := url.Parse(resource)
	if err != nil {
		return McpTokenGrant{}, ErrUnauthenticated
	}
	if err := manager.validateOrganizationBinding(ctx, stored.Login); err != nil {
		return McpTokenGrant{}, ErrUnauthenticated
	}
	provider, err := manager.PrepareOrganizationOidcTest(ctx, stored.Login.Organization, origin.Host)
	if err != nil {
		return McpTokenGrant{}, err
	}
	if provider.Generation != stored.Login.Generation {
		return McpTokenGrant{}, ErrUnauthenticated
	}
	verified, err := provider.Client.Refresh(ctx, string(upstream), stored.Renewal.Nonce, stored.Login.Subject)
	if errors.Is(err, oidc.ErrRefreshDenied) {
		return McpTokenGrant{}, ErrUnauthenticated
	}
	if err != nil {
		return McpTokenGrant{}, err
	}

	manager.runtime.mutex.Lock()
	defer manager.runtime.mutex.Unlock()
	// Permission edits and revocation may have committed during the network exchange.
	stored, record, err = loadDocument[apiTokenRecord](ctx, manager.database, "api-token", id)
	if err != nil || stored.Renewal == nil || !time.Now().Before(stored.grantExpiry()) || verified.Identity.Issuer != stored.Login.Issuer {
		return McpTokenGrant{}, ErrUnauthenticated
	}
	stored.Login.ExpiresAt = verified.Identity.ExpiresAt.UTC()
	grants, err := manager.OrganizationLoginPermissions(ctx, stored.Login)
	if err != nil || (!slices.Contains(grants, Permission("*")) && !slices.Contains(grants, PermissionTokenCreate)) {
		return McpTokenGrant{}, ErrUnauthenticated
	}
	for _, permission := range stored.Permissions {
		if !slices.Contains(grants, Permission("*")) && !slices.Contains(grants, permission) {
			return McpTokenGrant{}, ErrUnauthenticated
		}
	}
	expires := time.Now().Add(time.Hour)
	if stored.Login.ExpiresAt.Before(expires) {
		expires = stored.Login.ExpiresAt
	}
	var result ApiToken
	scopeChanged := !stored.matchesRefreshScope(scope)
	if scopeChanged {
		// The provider already rotated its token. Preserve it for a retry using the client's current key.
		stored.Renewal.ProviderToken = aead.Seal(nil, nil, []byte(verified.RefreshToken), []byte(id))
	} else {
		result, err = stored.rotateOAuthTokens(family, verified.RefreshToken, expires)
		if err != nil {
			return McpTokenGrant{}, err
		}
	}
	write, err := stored.write(id, record.Revision)
	if err != nil {
		return McpTokenGrant{}, err
	}
	if err := manager.database.Commit(ctx, []sqlite.Write{write}); err != nil {
		return McpTokenGrant{}, err
	}
	if scopeChanged {
		return McpTokenGrant{}, ErrRefreshScope
	}
	return McpTokenGrant{result, stored.Permissions, stored.Renewal.OfflineScope}, nil
}

func (stored apiTokenRecord) matchesRefreshScope(scope string) bool {
	if scope == "" {
		return true
	}
	requested := strings.Fields(scope)
	expected := make([]string, 0, len(stored.Permissions)+1)
	for _, grant := range stored.Permissions {
		expected = append(expected, string(grant))
	}
	if stored.Renewal.OfflineScope {
		expected = append(expected, "offline_access")
	}
	slices.Sort(requested)
	slices.Sort(expected)
	return slices.Equal(requested, expected)
}
