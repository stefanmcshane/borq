<script lang="ts">
  import { tick } from "svelte";
  import UsageChart from "./UsageChart.svelte";
  import { requestButton } from "../lib/actions";
  import { truth, variant } from "../lib/format";
  import type { applicationPanelData } from "../lib/models";
  export let data: applicationPanelData;
  let selectedPath = "";
  $: pathChart =
    data.Network.Paths.find((path) => path.Path === selectedPath) ??
    data.Network.Paths[0];
</script>

<div
  id="application-metrics"
  class="usage-panel"
  data-selected-range={data.Range}
>
  {#if truth(data.Problem)}<div class="monitoring-empty">
      <strong>Metrics unavailable</strong>
      <p>{data.Problem}</p>
      <button
        class="btn"
        data-variant="outline"
        type="button"
        use:requestButton={{
          url: data.Location,
          method: "GET",
          target: "#application-metrics",
        }}>Try again</button
      >
    </div>{:else}
    <div class="usage-charts">
      <UsageChart data={data.Cpu} /><UsageChart data={data.Memory} />
      {#if data.Network.Enabled}
        <UsageChart
          data={data.Network.Latency}
          emptyMessage="No Traefik requests recorded in this range."
        />
        <UsageChart
          data={pathChart?.Chart ?? data.Network.Requests}
          emptyMessage="No URL path samples collected in this range."
        >
          <svelte:fragment slot="controls">
            {#if data.Network.Paths.length > 0}
              <label class="form-grid">
                <span>URL path</span>
                <select
                  class="select"
                  aria-label="Request URL path"
                  value={pathChart?.Path}
                  on:change={async (event) => {
                    selectedPath = event.currentTarget.value;
                    await tick();
                    document.dispatchEvent(new CustomEvent("borq:render"));
                  }}
                >
                  {#each data.Network.Paths as path}
                    <option value={path.Path}>{path.Path}</option>
                  {/each}
                </select>
              </label>
            {/if}
          </svelte:fragment>
        </UsageChart>
        <UsageChart
          data={data.Network.Status}
          series={data.Network.Statuses}
          emptyMessage="No response codes recorded in this range."
        />
      {/if}
    </div>
    {#if data.Network.Enabled}
      {#if data.Network.Notice}<p class="field-help" role="status">
          {data.Network.Notice}
        </p>{/if}
      <p class="field-help chart-footnote">
        Network latency is the mean request duration measured by Traefik,
        including application processing. Requests per path shows up to 20
        busiest individual URL paths, excluding query strings. Response codes
        sum all app routes; legend counts estimate requests in the selected
        range. Click a code to isolate it; Ctrl/Cmd-click to select multiple.
        Hover or focus a code to highlight it. Traffic rates use the same
        averaging window as CPU. Traffic covers the current public routes. No
        traffic leaves gaps in latency.
      </p>
    {/if}
    {#if data.Endpoint !== "/api/ui/space"}<p class="field-help chart-legend">
        <span class="event-key" data-kind="deployment"></span> Deployment
        <span class="event-key" data-kind="restart"></span>
        Restart / warning <span class="event-key" data-kind="lifecycle"></span> Pod
        lifecycle · Hover or focus a graph to inspect values and events.
      </p>
    {/if}
    {#if truth(data.EventsNotice)}<p class="field-help" role="status">
        {data.EventsNotice}
      </p>{/if}
    <p class="field-help chart-footnote">
      {#if data.Range === "30m"}Last 30 minutes · 30-second intervals · CPU
        averaged over 2 minutes{:else if data.Range === "1h"}Last hour ·
        30-second intervals · CPU averaged over 2 minutes{:else if data.Range === "12h"}Last
        12 hours · 5-minute averages{:else}Last 3 days · 30-minute averages{/if}.
      1,000 mCPU = 1 CPU core. Gaps mean no samples were collected.{#if data.Endpoint !== "/api/ui/space"}
        Pod events begin when lifecycle collection is enabled.{/if}
    </p>
  {/if}
</div>
