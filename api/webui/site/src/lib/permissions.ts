import permissionDetails from "./permission-details.json";

export { permissionDetails };

export function describePermission(value: string) {
  return (
    permissionDetails.find((permission) => permission.value === value)?.label ??
    value
  );
}
