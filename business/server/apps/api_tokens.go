package apps

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/stefanmcshane/borq/foundations/sqlite"
)

// ApiTokenSummary describes a credential without exposing its bearer secret.
type ApiTokenSummary struct {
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
		return OrganizationLogin{}, ErrForbidden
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
		if !ownsApiToken(owner, stored.Login) || !time.Now().Before(stored.ExpiresAt) {
			continue
		}
		name := stored.Name
		if name == "" {
			name = "User token"
		}
		tokens = append(tokens, ApiTokenSummary{ID: record.Key, Name: name, Permissions: stored.Permissions, CreatedAt: stored.CreatedAt, ExpiresAt: stored.ExpiresAt})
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
