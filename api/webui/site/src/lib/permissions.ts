import catalog from "../../../../../business/server/apps/permissions.json";

export const permissionDetails = catalog.organization;

export function describePermission(value: string) {
  return (
    permissionDetails.find((permission) => permission.value === value)?.label ??
    value
  );
}
