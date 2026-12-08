<script lang="ts">
  import PermissionGuide from "./PermissionGuide.svelte";
  import { permissionDetails } from "../lib/permissions";
  export let available: string[];
  export let requested: string[] | undefined = undefined;
  export let selected: string[];
  export let editingRole = false;
</script>

<fieldset class="form-grid two-columns">
  <legend
    ><span class="permission-heading">Permissions <PermissionGuide /></span
    ></legend
  >
  {#each permissionDetails as permission}
    {@const held =
      available.includes("*") || available.includes(permission.value)}
    {@const alreadyAssigned =
      selected.includes("*") || selected.includes(permission.value)}
    {@const requestedByClient =
      !requested || requested.includes(permission.value)}
    {@const disabled =
      (!held && !(editingRole && alreadyAssigned)) || !requestedByClient}
    <label class="checkbox-label">
      <input
        class="checkbox"
        type="checkbox"
        name="permissions"
        value={permission.value}
        checked={!disabled && alreadyAssigned}
        {disabled}
      />
      <span
        >{permission.label}
        {#if !requestedByClient}<small class="field-help"
            >Client did not request this permission</small
          >
        {:else if !held}<small class="field-help"
            >Your account lacks this permission</small
          >{/if}
      </span>
    </label>
  {/each}
</fieldset>
