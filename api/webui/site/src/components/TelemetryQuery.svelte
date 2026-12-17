<script lang="ts">
  import { onDestroy } from "svelte";
  import { request, type Envelope } from "../lib/api";

  export let organization: string;
  export let space: string;
  export let kind: "logs" | "metrics";
  export let application = "";

  const container = application
    ? `{container=${JSON.stringify(application)},job="borq-cadvisor"}`
    : "";
  let expression =
    kind === "logs"
      ? `{borq_app=${JSON.stringify(application || "web")}} | json`
      : `sum(rate(container_cpu_usage_seconds_total${container}[5m]))`;
  let instant = false;
  let history = "3600";
  let end = "";
  let step = "";
  let limit = 200;
  let pending = false;
  let error = "";
  let result: Extract<Envelope, { component: "telemetry-query" }> | undefined;
  let controller: AbortController | undefined;
  $: language = kind === "logs" ? "LogQL" : "PromQL";
  $: empty =
    result &&
    Array.isArray(result.data.result) &&
    result.data.result.length === 0;

  onDestroy(() => controller?.abort());

  async function run() {
    controller?.abort();
    controller = new AbortController();
    const active = controller;
    pending = true;
    error = "";
    result = undefined;
    try {
      const finish = end ? new Date(end) : new Date();
      if (!Number.isFinite(finish.getTime()))
        throw new Error("Enter a valid end time.");
      const response = await request("/api/ui/telemetry-query", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        signal: active.signal,
        body: JSON.stringify({
          organization,
          space,
          kind,
          query: {
            query: expression,
            instant,
            end: finish.toISOString(),
            ...(!instant
              ? {
                  start: new Date(
                    finish.getTime() - Number(history) * 1000,
                  ).toISOString(),
                  ...(step ? { stepSeconds: Number(step) } : {}),
                }
              : {}),
            ...(kind === "logs" ? { limit } : {}),
          },
        }),
      });
      if (response.component !== "telemetry-query")
        throw new Error("Unexpected query response.");
      if (active === controller && !active.signal.aborted) result = response;
    } catch (failure) {
      if (!active.signal.aborted)
        error =
          failure instanceof Error
            ? failure.message
            : "The query could not be completed.";
    } finally {
      if (active === controller) pending = false;
    }
  }

  function download() {
    if (!result) return;
    const url = URL.createObjectURL(
      new Blob([JSON.stringify(result.data, null, 2) + "\n"], {
        type: "application/json",
      }),
    );
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = `${space}-${kind}-query.json`;
    anchor.click();
    URL.revokeObjectURL(url);
  }
</script>

<details class="card query-console">
  <summary>Advanced {language} query</summary>
  <p class="field-help">
    Query logs and metrics within {organization} / {space}. All selectors stay
    within this space. Available history depends on retention.
  </p>
  <form on:submit|preventDefault={run}>
    <label for="raw-expression">{language} expression</label>
    <textarea
      id="raw-expression"
      class="textarea"
      rows="5"
      maxlength="16384"
      required
      bind:value={expression}
      spellcheck="false"></textarea>
    <div class="query-controls">
      <label class="checkbox-label"
        ><input
          class="checkbox"
          type="checkbox"
          bind:checked={instant}
        />Instant query</label
      >
      {#if !instant}
        <div class="query-field">
          <label for="raw-history">History</label><select
            id="raw-history"
            class="select"
            bind:value={history}
            ><option value="1800">30 minutes</option><option value="3600"
              >1 hour</option
            ><option value="43200">12 hours</option><option value="259200"
              >3 days</option
            ><option value="604800">7 days</option><option value="2592000"
              >30 days</option
            ></select
          >
        </div>
        <label
          >Step (seconds)<input
            class="input"
            type="number"
            min="1"
            max="86400"
            step="1"
            placeholder="Automatic"
            bind:value={step}
          /></label
        >
      {/if}
      <label
        >End time (local)<input
          class="input"
          type="datetime-local"
          bind:value={end}
        /></label
      >
      {#if kind === "logs"}<label
          >Line limit<input
            class="input"
            type="number"
            min="1"
            max="1000"
            step="1"
            required
            bind:value={limit}
          /></label
        >{/if}
      <button class="btn" type="submit" disabled={pending}
        >{pending ? "Running…" : "Run query"}</button
      >
    </div>
    {#if kind === "logs"}<p class="field-help">
        For a total, enable Instant query and use a lookback in your expression,
        e.g. sum(count_over_time({'{borq_app="web"}'} | json | msg="syllabus.print"
        | __error__="" [168h])). Line limits do not cap numeric totals.
      </p>{/if}
  </form>
  {#if error}<p class="query-error" role="alert">{error}</p>{/if}
  <div aria-live="polite" aria-busy={pending}>
    {#if result}
      <div class="query-controls">
        <strong>Result: {result.data.resultType}</strong><button
          class="btn"
          data-variant="outline"
          type="button"
          on:click={download}>Download JSON</button
        >
      </div>
      {#if empty}<p>
          No matching data. An empty result does not imply zero.
        </p>{/if}
      {#each [...(result.data.warnings ?? []), ...(result.data.infos ?? [])] as notice}<p
          class="field-help"
        >
          {notice}
        </p>{/each}
      <pre class="query-result">{JSON.stringify(
          result.data.result,
          null,
          2,
        )}</pre>
    {/if}
  </div>
</details>

<style>
  .query-console {
    padding: 1.25rem;
    margin-top: 1.5rem;
  }
  summary {
    cursor: pointer;
    font-weight: 600;
  }
  form {
    margin-top: 1rem;
  }
  textarea {
    display: block;
    width: 100%;
    font-family: monospace;
    margin: 0.5rem 0 1rem;
  }
  .query-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: 0.75rem;
    margin-top: 1rem;
  }
  .query-controls label:not(.checkbox-label),
  .query-field {
    display: grid;
    gap: 0.25rem;
  }
  .query-controls input,
  .query-controls select {
    max-width: 100%;
  }
  .query-result {
    max-height: 32rem;
    overflow: auto;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    padding: 1rem;
  }
  .query-error {
    color: var(--color-destructive, #b42318);
    overflow-wrap: anywhere;
  }
  @media (max-width: 600px) {
    .query-controls {
      align-items: stretch;
    }
    .query-controls label:not(.checkbox-label),
    .query-field {
      width: 100%;
      min-width: 0;
    }
  }
</style>
