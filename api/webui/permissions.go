package webui

import (
	_ "embed"
	"encoding/json"
)

// PermissionDetail is the permission copy shared by account management and consent.
type PermissionDetail struct {
	Value       string `json:"value"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

//go:embed site/src/lib/permission-details.json
var permissionCatalog []byte

// PermissionDetails loads the same permission catalog used by the bundled workspace.
func PermissionDetails() (map[string]PermissionDetail, error) {
	var entries []PermissionDetail
	if err := json.Unmarshal(permissionCatalog, &entries); err != nil {
		return nil, err
	}
	details := make(map[string]PermissionDetail, len(entries))
	for _, entry := range entries {
		details[entry.Value] = entry
	}
	return details, nil
}
