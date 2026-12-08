package apps

import "slices"

// PermissionDetail describes a grant as presented during role assignment or consent.
type PermissionDetail struct {
	// Value identifies the permission in a role, token, or OAuth scope.
	Value Permission `json:"value"`
	// Label describes the grant in role and consent forms.
	Label string `json:"label"`
	// Description explains what approving the grant permits.
	Description string `json:"description"`
	// Default marks grants suggested for read-only access.
	Default bool `json:"default,omitempty"`
}

// OrganizationPermissionCatalog returns assignable grants in display order.
func OrganizationPermissionCatalog() []PermissionDetail {
	return slices.Clone(organizationPermissionCatalog)
}

// OrganizationScoped reports whether this grant can be assigned to roles and delegated to tokens.
func (permission Permission) OrganizationScoped() bool {
	return slices.ContainsFunc(organizationPermissionCatalog, func(detail PermissionDetail) bool {
		return permission == detail.Value
	})
}
