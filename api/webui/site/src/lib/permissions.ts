export const permissionDetails = [
  {
    value: "organization:read",
    label: "View organization",
    description: "View the organization and its general information.",
  },
  {
    value: "organization:configure",
    label: "Configure organization",
    description:
      "Change organization settings and view authentication metadata. Identity provider setup requires a management administrator.",
  },
  {
    value: "cluster:read",
    label: "View clusters",
    description: "View linked clusters and their status.",
  },
  {
    value: "cluster:link",
    label: "Link clusters",
    description: "Register a cluster using credentials you supply.",
  },
  {
    value: "cluster:configure",
    label: "Configure clusters",
    description: "Change organization cluster links and configuration.",
  },
  {
    value: "cluster:credentials",
    label: "Download cluster credentials",
    description: "Export credentials that provide access to a linked cluster.",
  },
  {
    value: "space:read",
    label: "View spaces",
    description: "View spaces and their deployment configuration.",
  },
  {
    value: "space:configure",
    label: "Configure spaces",
    description: "Create and change spaces and their settings.",
  },
  {
    value: "app:read",
    label: "View applications",
    description: "View applications, deployment status, logs, and metrics.",
  },
  {
    value: "app:deploy",
    label: "Deploy applications",
    description: "Create, update, and deploy applications in the organization.",
  },
  {
    value: "app:delete",
    label: "Delete applications",
    description: "Remove applications and their managed resources.",
  },
  {
    value: "secret:read",
    label: "Read secrets",
    description:
      "Read secret values and environment variables. This can expose sensitive credentials.",
  },
  {
    value: "secret:write",
    label: "Manage secrets",
    description:
      "Create, change, and remove secrets and environment variables.",
  },
  {
    value: "database:read",
    label: "View databases",
    description: "View managed database status, configuration, and backups.",
  },
  {
    value: "database:configure",
    label: "Configure databases",
    description:
      "Create and change managed databases and their backup settings.",
  },
  {
    value: "database:restore",
    label: "Restore databases",
    description:
      "Restore a backup into a new database without replacing the source database.",
  },
  {
    value: "database:delete",
    label: "Delete databases",
    description: "Remove managed databases and their resources.",
  },
  {
    value: "addon:read",
    label: "View addons",
    description: "View custom addons and hosted identity services.",
  },
  {
    value: "addon:configure",
    label: "Configure addons",
    description:
      "Install and change custom addons and hosted identity services.",
  },
  {
    value: "addon:delete",
    label: "Delete addons",
    description: "Remove custom addons and hosted identity services.",
  },
  {
    value: "token:create",
    label: "Create API tokens",
    description:
      "Create user tokens with permissions and expiry limited to the account or token creating them.",
  },
  {
    value: "user:manage",
    label: "Manage members and roles",
    description:
      "Assign member roles, disable access, and create or change organization roles.",
  },
];

export function describePermission(value: string) {
  return (
    permissionDetails.find((permission) => permission.value === value)?.label ??
    value
  );
}
