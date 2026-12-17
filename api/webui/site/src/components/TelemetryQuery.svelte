<script lang="ts">
  import { onDestroy, tick } from "svelte";
  import UsageChart from "./UsageChart.svelte";
  import {
    queryChart,
    queryLogRows,
    queryValues,
    type QueryRange,
  } from "../lib/telemetry-results";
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
  let step: number | undefined;
  let limit = 200;
  let pending = false;
  let error = "";
  let result: Extract<Envelope, { component: "telemetry-query" }> | undefined;
  let controller: AbortController | undefined;
  let resultRange: QueryRange | undefined;
  let showJson = false;
  $: language = kind === "logs" ? "LogQL" : "PromQL";
  $: chart =
    result?.data.resultType === "matrix"
      ? queryChart(result.data.result, resultRange)
      : undefined;
  $: logs =
    result?.data.resultType === "streams"
      ? queryLogRows(result.data.result)
      : [];
  $: values =
    result && ["vector", "scalar", "string"].includes(result.data.resultType)
      ? queryValues(result.data.result, result.data.resultType === "vector")
      : [];

  onDestroy(() => controller?.abort());

  async function run() {
    controller?.abort();
    controller = new AbortController();
    const active = controller;
    pending = true;
    error = "";
    result = undefined;
    showJson = false;
    try {
      const finish = end ? new Date(end) : new Date();
      if (!Number.isFinite(finish.getTime()))
        throw new Error("Enter a valid end time.");
      const start = new Date(finish.getTime() - Number(history) * 1000);
      const range = instant
        ? undefined
        : {
            start: start.getTime(),
            end: finish.getTime(),
            step:
              (step ?? Math.max(30, Math.ceil(Number(history) / 11000))) * 1000,
          };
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
                  start: start.toISOString(),
                  ...(step ? { stepSeconds: step } : {}),
                }
              : {}),
            ...(kind === "logs" ? { limit } : {}),
          },
        }),
      });
      if (response.component !== "telemetry-query")
        throw new Error("Unexpected query response.");
      if (active === controller && !active.signal.aborted) {
        resultRange = range;
        result = response;
        await tick();
        if (!active.signal.aborted)
          document.dispatchEvent(new CustomEvent("borq:render"));
      }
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
  <p class="field-help query-scope">Queries run within this space.</p>
  <form on:submit|preventDefault={run}>
    <label for="raw-expression">{language} expression</label>
    <textarea
      id="raw-expression"
      class="textarea"
      rows="3"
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
  </form>
  {#if error}<p class="query-error" role="alert">{error}</p>{/if}
  <div class="query-results" aria-busy={pending}>
    {#if result}
      <div class="query-results-toolbar">
        <span class="field-help" role="status">
          {#if chart}{chart.seriesCount} series{#if chart.seriesCount > chart.lines.length}
              · showing the first {chart.lines.length}{/if}
          {:else if logs.length}{logs.length}
            {logs.length === 1 ? "line" : "lines"} · oldest first
          {:else if values.length}{values.length}
            {values.length === 1 ? "value" : "values"}
          {:else if result.data.result.length}No numeric chart or rows for this
            result.
          {:else}No matching data.
          {/if}
        </span>
        <div class="query-result-actions">
          <button
            class="btn"
            data-variant="ghost"
            type="button"
            aria-pressed={showJson}
            on:click={() => (showJson = !showJson)}
            >{showJson ? "Hide JSON" : "View JSON"}</button
          >
          <button
            class="btn"
            data-variant="outline"
            type="button"
            on:click={download}>Download JSON</button
          >
        </div>
      </div>
      {#each [...(result.data.warnings ?? []), ...(result.data.infos ?? [])] as notice}
        <p class="field-help">{notice}</p>
      {/each}
      {#if chart}
        <UsageChart
          data={chart.chart}
          series={chart.lines}
          minimum={chart.minimum}
          showSummary={false}
        />
      {:else if logs.length}
        <div
          class="log-output query-logs"
          tabindex="0"
          role="textbox"
          aria-readonly="true"
          aria-multiline="true"
          aria-label="Query log lines"
        >
          {#each logs as line}
            <div class="log-line">
              <time
                datetime={line.date.toISOString()}
                title={line.date.toISOString()}>{line.time}</time
              >
              <span class="log-source" title={line.labels}>{line.source}</span>
              <span class="log-message">{line.message}</span>
            </div>
          {/each}
        </div>
      {:else if values.length}
        <div class="query-values">
          <table class="table" aria-label="Query values">
            <thead><tr><th>Series</th><th>Value</th><th>Time</th></tr></thead>
            <tbody
              >{#each values as value}<tr
                  ><td>{value.name}</td><td>{value.value}</td><td
                    >{value.time}</td
                  ></tr
                >{/each}</tbody
            >
          </table>
        </div>
      {/if}
      {#if showJson}<pre class="query-result">{JSON.stringify(
            result.data.result,
            null,
            2,
          )}</pre>{/if}
    {/if}
  </div>
</details>

<style>
  .query-console {
    padding: 1.25rem;
    margin-top: 1.5rem;
    min-width: 0;
  }
  summary {
    cursor: pointer;
    font-size: 0.875rem;
    font-weight: 600;
  }
  .query-scope {
    margin: 0.75rem 0;
  }
  label {
    color: var(--muted-foreground);
    font-size: 0.75rem;
  }
  textarea {
    display: block;
    width: 100%;
    font: 0.8rem/1.55 var(--font-mono);
    margin-top: 0.35rem;
  }
  .query-controls,
  .query-result-actions,
  .query-results-toolbar {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: 0.65rem;
  }
  .query-controls {
    margin-top: 0.9rem;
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
  .query-controls input[type="number"] {
    width: 7rem;
  }
  .checkbox-label {
    display: flex;
    align-items: center;
    gap: 0.4rem;
    margin-bottom: 0.65rem;
  }
  .query-results-toolbar {
    justify-content: space-between;
    align-items: center;
    margin: 1rem 0 0.65rem;
    padding-top: 0.85rem;
    border-top: 1px solid var(--border);
  }
  .query-results :global(.usage-card) {
    border: 1px solid var(--border);
  }
  .query-logs,
  .query-values,
  .query-result {
    overflow: auto;
    border: 1px solid var(--border);
    border-radius: var(--radius);
    max-height: 24rem;
  }
  .query-logs {
    min-height: 0;
    height: auto;
  }
  .query-logs :global(.log-line) {
    grid-template-columns: minmax(8.25rem, auto) minmax(0, 9rem) minmax(0, 1fr);
  }
  .query-values :global(th),
  .query-values :global(td) {
    font-size: 0.75rem;
    overflow-wrap: anywhere;
  }
  .query-values :global(td:nth-child(2)) {
    font-family: var(--font-mono);
  }
  .query-result {
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    padding: 0.75rem;
    font: 0.75rem/1.5 var(--font-mono);
  }
  .query-error {
    color: var(--color-destructive, #b42318);
    overflow-wrap: anywhere;
  }
  @media (max-width: 600px) {
    .query-logs :global(.log-line) {
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
    }
  }
</style>
