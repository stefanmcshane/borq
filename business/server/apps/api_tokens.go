package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/stefanmcshane/borq/foundations/sqlite"
)

// ApiTokenSummary describes a credential without exposing its bearer secret.
type ApiTokenSummary struct {
	// OAuthClientID distinguishes OAuth clients that use the same display name.
	OAuthClientID string `json:"oauthClientId,omitempty"`
	// Revision prevents an outdated form from restoring access removed by another edit.
	Revision int64 `json:"revision"`
	// PermissionLimit bounds edits to the original OAuth client request.
	PermissionLimit []Permission `json:"permissionLimit,omitempty"`
	// ID identifies the stored credential for revocation.
	ID string `json:"id"`
	// Name is the owner's label, or a fallback for older credentials.
	Name string `json:"name"`
	// Permissions contains only the credential's delegated grants.
	Permissions []Permission `json:"permissions"`
	// CreatedAt is zero for credentials created before names were supported.
	CreatedAt time.Time `json:"createdAt"`
	// ExpiresAt bounds the credential's lifetime.
	ExpiresAt time.Time `json:"expiresAt"`
}

func (manager Manager) apiTokenOwner(ctx context.Context) (OrganizationLogin, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return OrganizationLogin{}, ErrUnauthenticated
	}
	// Token management belongs to the verified account, not a delegated credential.
	if principal.Admin || principal.tokenKey != "" || principal.Workload.Name != "" || manager.ValidateOrganizationLogin(ctx, principal.Login) != nil {
		return OrganizationLogin{}, accessDenied("sign in to Borq with your organization account to manage its tokens")
	}
	return principal.Login, nil
}

func ownsApiToken(owner, stored OrganizationLogin) bool {
	return owner.OrganizationID == stored.OrganizationID && owner.Issuer == stored.Issuer && owner.Subject == stored.Subject
}

// ListApiTokens lists the signed-in account's unexpired credentials, including
// credentials it can still revoke after losing the token:create grant.
func (manager Manager) ListApiTokens(ctx context.Context) ([]ApiTokenSummary, error) {
	owner, err := manager.apiTokenOwner(ctx)
	if err != nil {
		return nil, err
	}
	records, err := manager.database.List(ctx, "api-token")
	if err != nil {
		return nil, err
	}
	tokens := []ApiTokenSummary{}
	for _, record := range records {
		var stored apiTokenRecord
		if err := json.Unmarshal(record.Value, &stored); err != nil {
			return nil, err
		}
		if !ownsApiToken(owner, stored.Login) || !time.Now().Before(stored.grantExpiry()) {
			continue
		}
		name := stored.Name
		if name == "" {
			name = "User token"
		}
		tokens = append(tokens, ApiTokenSummary{OAuthClientID: stored.OAuthClientID, Revision: record.Revision, PermissionLimit: stored.PermissionLimit, ID: record.Key, Name: name, Permissions: stored.Permissions, CreatedAt: stored.CreatedAt, ExpiresAt: stored.grantExpiry()})
	}
	slices.SortFunc(tokens, func(left, right ApiTokenSummary) int {
		if order := right.CreatedAt.Compare(left.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(left.ID, right.ID)
	})
	return tokens, nil
}

// RevokeApiToken permanently removes one credential owned by the current account.
func (manager Manager) RevokeApiToken(ctx context.Context, id string) error {
	manager.runtime.mutex.Lock()
	defer manager.runtime.mutex.Unlock()
	owner, err := manager.apiTokenOwner(ctx)
	if err != nil {
		return err
	}
	token, record, err := loadDocument[apiTokenRecord](ctx, manager.database, "api-token", id)
	if err != nil {
		return err
	}
	if !ownsApiToken(owner, token.Login) {
		return ErrNotFound
	}
	return translateStoreError(manager.database.Commit(ctx, []sqlite.Write{{Collection: "api-token", Key: id, ExpectedRevision: record.Revision, Delete: true}}))
}

// UpdateApiTokenPermissions replaces an active token's grants while retaining its credential and expiry.
func (manager Manager) UpdateApiTokenPermissions(ctx context.Context, id string, revision int64, permissions []Permission) error {
	manager.runtime.mutex.Lock()
	defer manager.runtime.mutex.Unlock()
	owner, err := manager.apiTokenOwner(ctx)
	if err != nil {
		return err
	}
	stored, record, err := loadDocument[apiTokenRecord](ctx, manager.database, "api-token", id)
	if err != nil {
		return err
	}
	if !ownsApiToken(owner, stored.Login) || !time.Now().Before(stored.grantExpiry()) {
		return ErrNotFound
	}
	if err := manager.Authorize(ctx, PermissionTokenCreate, owner.Organization); err != nil {
		return err
	}
	if revision != record.Revision {
		return ErrConflict
	}
	if len(permissions) > 64 {
		return ErrInvalid
	}
	for i, permission := range permissions {
		if !ValidPermission(permission) || slices.Contains(permissions[:i], permission) {
			return ErrInvalid
		}
		if stored.PermissionLimit != nil && !slices.Contains(stored.PermissionLimit, permission) {
			return accessDenied(fmt.Sprintf("the OAuth client must request %s when reconnecting before you can grant it", permission))
		}
		if err := manager.Authorize(ctx, permission, owner.Organization); err != nil {
			return err
		}
	}
	stored.Permissions = append([]Permission{}, permissions...)
	write, err := documentWrite("api-token", id, stored, revision)
	if err != nil {
		return err
	}
	return translateStoreError(manager.database.Commit(ctx, []sqlite.Write{write}))
}

// CliOAuthClient identifies Borq's built-in loopback OAuth client.
const CliOAuthClient = "borq-cli"

// ErrOAuthTokenCapacity reports exhaustion of the active OAuth token limit.
var ErrOAuthTokenCapacity = errors.New("too many active OAuth tokens")

// The manager holds its write lock through the capacity check and issuance commit.
func (manager Manager) oauthTokenSlot(ctx context.Context) ([]sqlite.Write, error) {
	records, err := manager.database.List(ctx, "api-token")
	if err != nil {
		return nil, err
	}
	now := time.Now()
	active := 0
	var expired []sqlite.Write
	for _, record := range records {
		var token apiTokenRecord
		if err := json.Unmarshal(record.Value, &token); err != nil {
			return nil, err
		}
		if token.OAuthResource == "" {
			continue
		}
		if now.Before(token.grantExpiry()) {
			active++
		} else {
			expired = append(expired, sqlite.Write{Collection: "api-token", Key: record.Key, ExpectedRevision: record.Revision, Delete: true})
		}
	}
	if active >= 1024 {
		return nil, ErrOAuthTokenCapacity
	}
	return expired, nil
}
