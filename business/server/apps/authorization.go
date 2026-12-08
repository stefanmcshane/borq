package apps

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stefanmcshane/borq/foundations/sqlite"
)

type Permission string

const (
	PermissionOrganizationRead      Permission = "organization:read"
	PermissionOrganizationCreate    Permission = "organization:create"
	PermissionOrganizationConfigure Permission = "organization:configure"
	PermissionClusterRead           Permission = "cluster:read"
	PermissionClusterLink           Permission = "cluster:link"
	PermissionClusterConfigure      Permission = "cluster:configure"
	PermissionClusterCredentials    Permission = "cluster:credentials"
	PermissionSpaceRead             Permission = "space:read"
	PermissionSpaceConfigure        Permission = "space:configure"
	PermissionAppRead               Permission = "app:read"
	PermissionAppDeploy             Permission = "app:deploy"
	PermissionAppDelete             Permission = "app:delete"
	PermissionSecretRead            Permission = "secret:read"
	PermissionSecretWrite           Permission = "secret:write"
	PermissionDatabaseRead          Permission = "database:read"
	PermissionDatabaseConfigure     Permission = "database:configure"
	PermissionDatabaseRestore       Permission = "database:restore"
	PermissionDatabaseDelete        Permission = "database:delete"
	PermissionAddonRead             Permission = "addon:read"
	PermissionAddonConfigure        Permission = "addon:configure"
	PermissionAddonDelete           Permission = "addon:delete"
	PermissionManagementRead        Permission = "management:read"
	PermissionManagementConfigure   Permission = "management:configure"
	PermissionTokenCreate           Permission = "token:create"
	PermissionUserManage            Permission = "user:manage"
)

// Principal is supplied only by authenticated transport boundaries, never decoded
// from a request. Admin credentials are installation-wide; user grants are bound
// to an immutable organization and verified provider identity.
type Principal struct {
	Admin       bool
	Login       OrganizationLogin
	Workload    WorkloadGrant
	Permissions []Permission
	tokenKey    string
}

// WorkloadGrant identifies a machine and the one space it may deploy to.
type WorkloadGrant struct {
	Name, Organization, Space, SpaceID string
}

// WorkloadCanAccessPlan checks the space and excludes plans for deleting apps.
func (manager Manager) WorkloadCanAccessPlan(ctx context.Context, grant WorkloadGrant, id string) bool {
	record, _, err := loadDocument[planRecord](ctx, manager.database, "plan", id)
	return err == nil && record.DeleteApp == "" && record.Plan.Space.Organization == grant.Organization && record.Plan.Space.ID == grant.SpaceID
}

type principalContextKey struct{}

func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	return context.WithValue(ctx, principalContextKey{}, principal)
}

func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	principal, ok := ctx.Value(principalContextKey{}).(Principal)
	return principal, ok
}

func ValidPermission(permission Permission) bool {
	switch permission {
	case PermissionOrganizationRead, PermissionOrganizationCreate, PermissionOrganizationConfigure,
		PermissionClusterRead, PermissionClusterLink, PermissionClusterConfigure, PermissionClusterCredentials,
		PermissionSpaceRead, PermissionSpaceConfigure, PermissionAppRead, PermissionAppDeploy, PermissionAppDelete,
		PermissionSecretRead, PermissionSecretWrite, PermissionDatabaseRead, PermissionDatabaseConfigure,
		PermissionDatabaseRestore, PermissionDatabaseDelete, PermissionAddonRead, PermissionAddonConfigure,
		PermissionAddonDelete, PermissionManagementRead, PermissionManagementConfigure, PermissionTokenCreate, PermissionUserManage:
		return true
	default:
		return false
	}
}

func (manager Manager) Authorize(ctx context.Context, permission Permission, organization string) error {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return ErrUnauthenticated
	}
	if !ValidPermission(permission) {
		return ErrForbidden
	}
	if principal.Admin {
		return nil
	}
	if principal.Workload.Name != "" {
		if organization == principal.Workload.Organization && (permission == PermissionAppRead || permission == PermissionAppDeploy) {
			return nil
		}
		return accessDenied(fmt.Sprintf("this request requires %s within the workload's deployment grant", permission))
	}
	// Organization grants, including wildcard legacy grants, cannot confer
	// installation administration or authority to create another organization.
	switch permission {
	case PermissionManagementRead, PermissionManagementConfigure, PermissionOrganizationCreate:
		return accessDenied(fmt.Sprintf("%s requires an installation administrator credential", permission))
	}
	if organization == "" || organization != principal.Login.Organization {
		// A resource's resolved owner can be private. Identify only the caller's organization.
		return accessDenied(fmt.Sprintf("this credential is scoped to organization %q. Use a resource in that organization with %s", principal.Login.Organization, permission))
	}
	if manager.ValidateOrganizationLogin(ctx, principal.Login) != nil {
		return accessDenied(fmt.Sprintf("sign in again with an organization account that has %s", permission))
	}
	grants, err := manager.OrganizationLoginPermissions(ctx, principal.Login)
	if err != nil {
		return accessDenied(fmt.Sprintf("could not verify the account's %s permission", permission))
	}
	if !slices.Contains(grants, permission) && !slices.Contains(grants, Permission("*")) {
		return accessDenied(fmt.Sprintf("your organization account requires %s", permission))
	}
	if principal.tokenKey != "" {
		token, _, err := loadDocument[apiTokenRecord](ctx, manager.database, "api-token", principal.tokenKey)
		if err != nil || !time.Now().Before(token.ExpiresAt) {
			return accessDenied(fmt.Sprintf("use an active credential with %s", permission))
		}
		principal.Permissions = token.Permissions
	}
	if slices.Contains(principal.Permissions, permission) || slices.Contains(principal.Permissions, Permission("*")) {
		return nil
	}
	return accessDenied(fmt.Sprintf("this credential requires %s", permission))
}

// accessDenied holds only caller-facing authorization guidance. Underlying provider
// and store errors must never become part of this message.
type accessDenied string

func (e accessDenied) Error() string { return ErrForbidden.Error() + ": " + string(e) }
func (e accessDenied) Unwrap() error { return ErrForbidden }

// AuthorizationMessage returns a public explanation without exposing wrapped diagnostics.
func AuthorizationMessage(err error) string {
	if errors.Is(err, ErrUnauthenticated) {
		return ErrUnauthenticated.Error()
	}
	var denial accessDenied
	if errors.As(err, &denial) {
		return denial.Error()
	}
	return ErrForbidden.Error()
}

// These errors distinguish absent credentials from an authenticated account
// that lacks a grant without exposing provider or secret-storage diagnostics.
var (
	ErrUnauthenticated = errors.New("authentication required")
	ErrForbidden       = errors.New("permission denied")
)

type apiTokenRecord struct {
	OAuthClientID   string            `json:"oauthClientId,omitempty"`
	PermissionLimit []Permission      `json:"permissionLimit,omitempty"`
	Name            string            `json:"name,omitempty"`
	CreatedAt       time.Time         `json:"createdAt,omitempty"`
	Login           OrganizationLogin `json:"login"`
	Permissions     []Permission      `json:"permissions"`
	ExpiresAt       time.Time         `json:"expiresAt"`
}

type CreateApiTokenInput struct {
	// OAuthClientID identifies the verified client to the owner when editing its access.
	OAuthClientID string `json:"-"`
	// PermissionLimit records the scopes requested by an OAuth client for subsequent account edits.
	PermissionLimit []Permission `json:"-"`
	// Name helps the owner recognize the credential without retaining its secret.
	Name             string       `json:"name,omitempty"`
	Permissions      []Permission `json:"permissions"`
	ExpiresInSeconds int          `json:"expiresInSeconds"`
}

type ApiToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func (manager Manager) CreateApiToken(ctx context.Context, input CreateApiTokenInput) (ApiToken, error) {
	manager.runtime.mutex.Lock()
	defer manager.runtime.mutex.Unlock()
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return ApiToken{}, ErrUnauthenticated
	}
	if principal.Admin {
		return ApiToken{}, errors.New("sign in with an organization account to create a user token")
	}
	input.Name = strings.TrimSpace(input.Name)
	if utf8.RuneCountInString(input.Name) > 100 {
		return ApiToken{}, ErrInvalid
	}
	if err := manager.Authorize(ctx, PermissionTokenCreate, principal.Login.Organization); err != nil {
		return ApiToken{}, err
	}
	if len(input.Permissions) == 0 || len(input.Permissions) > 64 || input.ExpiresInSeconds < 1 || input.ExpiresInSeconds > 86400 {
		return ApiToken{}, ErrInvalid
	}
	for _, permission := range input.Permissions {
		if err := manager.Authorize(ctx, permission, principal.Login.Organization); err != nil {
			return ApiToken{}, err
		}
	}
	expires := time.Now().Add(time.Duration(input.ExpiresInSeconds) * time.Second)
	if expires.After(principal.Login.ExpiresAt) {
		expires = principal.Login.ExpiresAt
	}
	value := "borq_user_" + rand.Text() + rand.Text()
	digest := sha256.Sum256([]byte(value))
	stored := apiTokenRecord{OAuthClientID: input.OAuthClientID, PermissionLimit: slices.Clone(input.PermissionLimit), Name: input.Name, CreatedAt: time.Now(), Login: principal.Login, Permissions: slices.Clone(input.Permissions), ExpiresAt: expires}
	write, err := documentWrite("api-token", hex.EncodeToString(digest[:]), stored, 0)
	if err != nil {
		return ApiToken{}, err
	}
	if err := manager.database.Commit(ctx, []sqlite.Write{write}); err != nil {
		return ApiToken{}, err
	}
	return ApiToken{Token: value, ExpiresAt: expires}, nil
}

func (manager Manager) AuthenticateApiToken(ctx context.Context, token string) (Principal, error) {
	if !strings.HasPrefix(token, "borq_user_") || len(token) > 128 {
		return Principal{}, ErrUnauthenticated
	}
	digest := sha256.Sum256([]byte(token))
	stored, _, err := loadDocument[apiTokenRecord](ctx, manager.database, "api-token", hex.EncodeToString(digest[:]))
	if err != nil || !time.Now().Before(stored.ExpiresAt) || manager.ValidateOrganizationLogin(ctx, stored.Login) != nil {
		return Principal{}, ErrUnauthenticated
	}
	for _, permission := range stored.Permissions {
		if !ValidPermission(permission) {
			return Principal{}, ErrUnauthenticated
		}
	}
	// Delegation cannot extend the lifetime of the credential that authorized it.
	if stored.Login.ExpiresAt.After(stored.ExpiresAt) {
		stored.Login.ExpiresAt = stored.ExpiresAt
	}
	return Principal{Login: stored.Login, Permissions: slices.Clone(stored.Permissions), tokenKey: hex.EncodeToString(digest[:])}, nil
}
