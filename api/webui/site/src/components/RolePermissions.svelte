<script lang="ts">
  import PermissionGuide from "./PermissionGuide.svelte";
  import { describePermission } from "../lib/permissions";
  export let friendly = false;
  export let available: string[];
  export let selected: string[];
</script>

<fieldset class="form-grid two-columns">
  <legend
    ><span class="permission-heading"
      >Permissions <PermissionGuide {available} /></span
    ></legend
  >
  {#each available as permission}
    <label class="checkbox-label">
      <input
        class="checkbox"
        type="checkbox"
        name="permissions"
        value={permission}
        checked={selected.includes(permission)}
      />
      <span class:mono={!friendly}
        >{friendly ? describePermission(permission) : permission}</span
      >
    </label>
  {/each}
</fieldset>
