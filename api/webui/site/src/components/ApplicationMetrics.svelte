<script lang="ts">
  import UsageChart from "./UsageChart.svelte";
  import { requestButton } from "../lib/actions";
  import { truth } from "../lib/format";
  import type { applicationPanelData } from "../lib/models";
  export let data: applicationPanelData;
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
          data={data.Network.Requests}
          series={data.Network.Paths}
          seriesLabel="URL paths"
          filterLabel="Filter URL paths"
          summaryLabel="top paths"
          intervalMinutes={data.Network.IntervalMinutes}
          emptyMessage="No URL path samples to plot in this range."
        />
        <UsageChart
          data={data.Network.Status}
          series={data.Network.Statuses}
          seriesLabel="Response codes"
          seriesPrefix="HTTP "
          summaryLabel="all codes"
          intervalMinutes={data.Network.IntervalMinutes}
          emptyMessage="No response-code samples to plot in this range."
        />
      {/if}
    </div>
    {#if data.Network.Enabled}
      {#if data.Network.Notice}<p class="field-help" role="status">
          {data.Network.Notice}
        </p>{/if}
      <p class="field-help chart-footnote">
        Each traffic point estimates requests over the preceding {data.Network
          .IntervalMinutes} minutes. Legend totals cover the selected time range
        across the app’s current public routes. The path chart shows the 20
        busiest paths without query strings.
        Click a path or code to isolate it. Use Ctrl/Cmd-click to select
        multiple. Latency includes application processing.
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
