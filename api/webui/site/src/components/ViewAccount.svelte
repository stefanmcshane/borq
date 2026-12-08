<script lang="ts">
  import { flushSync, onMount } from "svelte";
  import { z } from "zod";
  import RolePermissions from "./RolePermissions.svelte";
  import { permissionDetails, describePermission } from "../lib/permissions";

  const accountSchema = z.object({
    canCreate: z.boolean(),
    permissions: z.array(z.string()),
    tokens: z.array(
      z.object({
        id: z.string(),
        name: z.string(),
        revision: z.number().int().positive(),
        permissions: z.array(z.string()),
        permissionLimit: z.array(z.string()).optional(),
        oauthClientId: z.string().optional(),
        createdAt: z.string(),
        expiresAt: z.string().datetime(),
      }),
    ),
  });
  const tokenSchema = z.object({
    token: z.string(),
    expiresAt: z.string().datetime(),
  });
  let account: z.infer<typeof accountSchema> | undefined;
  let editing: z.infer<typeof accountSchema>["tokens"][number] | undefined;
  let created: z.infer<typeof tokenSchema> | undefined;
  let busy = false;
  let error = "";
  let notice = "";
  let name = "";
  let dismissed = false;
  let creationGeneration = 0;
  $: available = permissionDetails
    .filter(
      (permission) =>
        account?.permissions.includes("*") ||
        account?.permissions.includes(permission.value),
    )
    .map((permission) => permission.value);
  $: defaults = [
    "organization:read",
    "cluster:read",
    "space:read",
    "app:read",
  ].filter((permission) => available.includes(permission));

  class AccountRequestError extends Error {
    readonly status: number;
    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  }
  async function call(path: string, options: RequestInit = {}) {
    const response = await fetch(path, { ...options, cache: "no-store" });
    if (response.status === 401) {
      window.location.assign("/login");
      throw new Error("Your session has expired. Sign in again.");
    }
    if (!response.ok) {
      const problem = z
        .object({ message: z.string() })
        .safeParse(await response.json().catch(() => null));
      throw new AccountRequestError(
        response.status,
        problem.success
          ? problem.data.message
          : "Unable to complete the request. Try again.",
      );
    }
    return response;
  }
  async function savePermissions(event: SubmitEvent) {
    event.preventDefault();
    if (!editing || busy || !(event.currentTarget instanceof HTMLFormElement))
      return;
    const body = new URLSearchParams();
    body.set("revision", String(editing.revision));
    for (const value of new FormData(event.currentTarget).getAll(
      "permissions",
    )) {
      body.append("permissions", String(value));
    }
    busy = true;
    error = "";
    notice = "";
    try {
      try {
        await call(
          `/api/auth/account/tokens/${encodeURIComponent(editing.id)}/permissions`,
          {
            method: "POST",
            body,
          },
        );
        notice = "Permissions saved. They apply to the next request.";
      } catch (cause) {
        if (
          !(cause instanceof AccountRequestError) ||
          ![404, 409].includes(cause.status)
        )
          throw cause;
        error = cause.message;
      }
      editing = undefined;
      await refresh();
    } catch (cause) {
      error =
        cause instanceof Error ? cause.message : "Unable to save permissions.";
    } finally {
      busy = false;
    }
  }
  async function refresh() {
    const response = await call("/api/auth/account");
    const data = accountSchema.parse(await response.json());
    if (!dismissed) account = data;
  }
  onMount(() => {
    // Browser history can preserve this component without unmounting it.
    const clearSecret = () => {
      creationGeneration++;
      flushSync(() => {
        created = undefined;
      });
    };
    window.addEventListener("pagehide", clearSecret);
    void refresh().catch((cause: unknown) => {
      if (!dismissed)
        error =
          cause instanceof Error ? cause.message : "Unable to load tokens.";
    });
    return () => {
      window.removeEventListener("pagehide", clearSecret);
      dismissed = true;
      created = undefined;
    };
  });
  async function create(event: SubmitEvent) {
    event.preventDefault();
    if (!(event.currentTarget instanceof HTMLFormElement) || busy) return;
    const form = new FormData(event.currentTarget);
    if (!form.getAll("permissions").length) {
      error = "Choose at least one permission.";
      return;
    }
    const generation = ++creationGeneration;
    busy = true;
    error = "";
    notice = "";
    created = undefined;
    try {
      const response = await call("/account/tokens", {
        method: "POST",
        body: new URLSearchParams(
          Array.from(form, ([key, value]) => [key, String(value)]),
        ),
      });
      const token = tokenSchema.parse(await response.json());
      if (dismissed || generation !== creationGeneration) return;
      created = token;
      name = "";
      await refresh();
    } catch (cause) {
      if (!dismissed)
        error =
          cause instanceof Error ? cause.message : "Unable to create token.";
    } finally {
      busy = false;
    }
  }
  async function revoke(id: string) {
    busy = true;
    error = "";
    notice = "";
    try {
      await call(`/api/auth/account/tokens/${encodeURIComponent(id)}/revoke`, {
        method: "POST",
      });
      created = undefined;
      notice = "Token revoked. It can no longer be used.";
      await refresh();
    } catch (cause) {
      error =
        cause instanceof Error ? cause.message : "Unable to revoke token.";
    } finally {
      busy = false;
    }
  }
  async function copy() {
    if (!created) return;
    try {
      await navigator.clipboard.writeText(created.token);
      notice = "Token copied.";
    } catch {
      error =
        "Select the token and copy it manually, or download the token file.";
    }
  }
  function download() {
    if (!created) return;
    const address = URL.createObjectURL(
      new Blob([created.token + "\n"], { type: "text/plain" }),
    );
    const link = document.createElement("a");
    link.href = address;
    link.download = "borq-user.token";
    link.click();
    setTimeout(() => URL.revokeObjectURL(address), 1000);
  }
  function date(value: string) {
    return new Date(value).toLocaleString();
  }
</script>

<div class="section-heading">
  <div>
    <h2>Account</h2>
    <p>Manage your API tokens for the CLI and MCP.</p>
  </div>
</div>
{#if error}<p class="alert request-error" role="alert">{error}</p>{/if}
{#if notice}<p class="alert notice-success" role="status">{notice}</p>{/if}
{#if !account && !error}<p role="status">Loading tokens…</p>{/if}
{#if created}
  <section
    class="card management-panel token-created"
    aria-label="New API token"
  >
    <header>
      <h3>Your token is ready</h3>
      <p>
        Copy or download it now. You won't be able to see it again after leaving
        this page.
      </p>
    </header>
    <label class="form-grid"
      >API token<textarea
        class="textarea mono"
        readonly
        rows="3"
        value={created.token}></textarea></label
    >
    <p class="field-help">
      Expires {date(created.expiresAt)}. Keep this token private.
    </p>
    <div class="form-actions">
      <button class="btn" type="button" onclick={copy}>Copy token</button
      ><button
        class="btn"
        data-variant="outline"
        type="button"
        onclick={download}>Download token file</button
      ><button
        class="btn"
        data-variant="ghost"
        type="button"
        onclick={() => (created = undefined)}>Done</button
      >
    </div>
    <p class="field-help">
      Use the downloaded file with <code
        >borq login --api-url {window.location.origin} --token-file /path/to/borq-user.token</code
      >.
    </p>
  </section>
{/if}
{#if account}
  {#if account.canCreate}
    <section class="card management-panel" aria-label="Create API token">
      <header>
        <h3>Create an API token</h3>
        <p>
          Choose only the access this token needs. Tokens expire within one
          hour, or sooner if your sign-in expires.
        </p>
      </header>
      <form class="form-grid" onsubmit={create}>
        <label
          >Token name<input
            class="input"
            name="name"
            bind:value={name}
            required
            maxlength="100"
            placeholder="e.g. Laptop CLI"
          /></label
        >
        <RolePermissions {available} selected={defaults} friendly />
        <div class="form-actions">
          <button class="btn" type="submit" disabled={busy}
            >{busy ? "Working…" : "Create token"}</button
          >
        </div>
      </form>
    </section>
  {:else}<p class="field-help">
      User tokens require an organization account with the token:create
      permission. Ask your organization administrator for access.
    </p>{/if}
  <section class="card management-panel" aria-label="Your API tokens">
    <header>
      <h3>Your API tokens</h3>
      <p>
        Permission changes apply on the token's next request. Revoking a token
        stops its access immediately.
      </p>
    </header>
    {#if !account.tokens.length}<p class="field-help">
        No active API tokens.
      </p>{/if}
    {#each account.tokens as token (token.id)}
      <div class="account-token">
        <div>
          <h4>{token.name}</h4>
          {#if token.oauthClientId}
            <p class="field-help oauth-client-id">
              OAuth client <code>{token.oauthClientId}</code>
            </p>
          {/if}
          <p class="field-help">Expires {date(token.expiresAt)}</p>
          {#if token.permissions.length}
            <ul
              class="token-permissions"
              aria-label={`Permissions for ${token.name}`}
            >
              {#each token.permissions as permission}<li class="badge">
                  {describePermission(permission)}
                </li>{/each}
            </ul>
          {:else}
            <p class="field-help">No permissions granted.</p>
          {/if}
        </div>
        <div class="form-actions">
          {#if account.canCreate && editing?.id !== token.id}
            <button
              class="btn"
              data-variant="outline"
              type="button"
              disabled={busy}
              aria-label={`Edit permissions for ${token.name}`}
              onclick={() => {
                editing = token;
                error = "";
                notice = "";
              }}>Edit permissions</button
            >
          {/if}
          <button
            class="btn"
            data-variant="destructive"
            type="button"
            disabled={busy}
            aria-label={`Revoke ${token.name}`}
            onclick={() => revoke(token.id)}>Revoke</button
          >
        </div>
      </div>
      {#if editing?.id === token.id && account.canCreate}
        <form
          class="form-grid"
          aria-label={`Edit permissions for ${token.name}`}
          onsubmit={savePermissions}
        >
          <RolePermissions
            available={available.filter(
              (value) =>
                !token.permissionLimit || token.permissionLimit.includes(value),
            )}
            selected={editing.permissions}
            friendly
          />
          <p class="field-help">Clear all permissions to pause access.</p>
          {#if token.permissionLimit}
            <p class="field-help">
              To grant other permissions, reconnect the client and have it
              request them.
            </p>
          {/if}
          <div class="form-actions">
            <button class="btn" type="submit" disabled={busy}
              >Save permissions</button
            >
            <button
              class="btn"
              data-variant="outline"
              type="button"
              disabled={busy}
              onclick={() => (editing = undefined)}>Cancel</button
            >
          </div>
        </form>
      {/if}
    {/each}
  </section>
{/if}

<style>
  .oauth-client-id {
    overflow-wrap: anywhere;
  }
</style>
