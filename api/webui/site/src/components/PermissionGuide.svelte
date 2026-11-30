<script lang="ts">
  import { permissionDetails } from "../lib/permissions";
  import UiIcon from "./UiIcon.svelte";
  export let available: string[];
  let dialog: HTMLDialogElement;
</script>

<button
  class="btn"
  data-variant="ghost"
  data-size="icon-sm"
  type="button"
  aria-label="Explain permissions"
  title="What do these permissions allow?"
  onclick={() => dialog.showModal()}><UiIcon data="eye" /></button
>
<dialog
  class="workspace-dialog permission-guide"
  aria-label="Permission overview"
  bind:this={dialog}
>
  <header class="dialog-heading">
    <div>
      <h2>Permission overview</h2>
      <p>
        Roles combine these permissions. Members receive the permissions from
        all their roles within this organization.
      </p>
    </div>
    <button
      class="btn"
      data-variant="ghost"
      data-size="icon-sm"
      type="button"
      aria-label="Close permission overview"
      onclick={() => dialog.close()}><UiIcon data="close" /></button
    >
  </header>
  <dl class="permission-definitions">
    {#each permissionDetails.filter( (permission) => available.includes(permission.value) ) as permission}
      <div>
        <dt>{permission.label} <code>{permission.value}</code></dt>
        <dd>{permission.description}</dd>
      </div>
    {/each}
  </dl>
  <p class="field-help">
    Administrator roles marked * include every organization permission. They do
    not grant management administrator access.
  </p>
</dialog>
