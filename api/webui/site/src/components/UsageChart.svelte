<script lang="ts">
  import { truth } from "../lib/format";
  import type { usageChart, usageSeries } from "../lib/models";
  export let data: usageChart;
  export let series: usageSeries[] = [];
  export let emptyMessage =
    "No metrics yet. New workloads may take a couple of minutes to receive samples.";
  export let seriesLabel = "Series";
  export let seriesPrefix = "";
  export let summaryLabel = "";
  export let filterLabel = "";
  export let showSummary = true;
  export let intervalMinutes = 0;
  export let minimum = "";

  const palette = [
    "#50bca5",
    "#a69cfa",
    "#e8b45b",
    "#ed8796",
    "#7dc4e4",
    "#f5a97f",
    "#c6a0f6",
    "#9fc56b",
    "#e397d2",
    "#84a5fa",
  ];
  let selected: string[] = [];
  let highlighted = "";
  let filter = "";
  let matching: usageSeries[];
  let active: string[];
  $: lines = series.length
    ? series
    : [{ Name: "", Total: undefined, Chart: data }];
  $: search = filter.trim().toLowerCase();
  $: matching = series.filter((line) =>
    line.Name.toLowerCase().includes(search),
  );
  $: active = selected.filter((name) =>
    matching.some((line) => line.Name === name),
  );
  $: visible = new Set(
    active.length ? active : matching.map((line) => line.Name),
  );
  $: colors = new Map(
    series.map((line, index) => [line.Name, palette[index % palette.length]]),
  );

  function select(name: string, multiple: boolean) {
    if (!multiple) {
      selected = active.length === 1 && active[0] === name ? [] : [name];
      return;
    }
    const current = active.length ? active : matching.map((line) => line.Name);
    selected = current.includes(name)
      ? current.filter((item) => item !== name)
      : [...current, name];
  }
</script>

<section class="card usage-card">
  <header>
    <h3>{data.Title}</h3>
    {#if data.Unit}<span class="field-help"
        >{data.Unit}{intervalMinutes
          ? " / " + intervalMinutes + " min"
          : ""}</span
      >{/if}
  </header>
  <slot name="controls" />
  {#if filterLabel && series.length > 1}
    <input
      class="input chart-series-filter"
      type="search"
      placeholder={filterLabel}
      aria-label={filterLabel}
      bind:value={filter}
      on:input={() => {
        selected = [];
        highlighted = "";
      }}
    />
    {#if matching.length === 0}<p class="field-help">
        No paths match the filter.
      </p>{/if}
  {/if}
  {#key data}
    {#if showSummary && truth(data.Samples)}<div class="usage-reading">
        <strong>{data.Latest}</strong><span
          >{data.Unit}
          <small
            >{summaryLabel && series.length ? summaryLabel + " · " : ""}latest
            recorded</small
          ></span
        >
      </div>{:else if !truth(data.Samples)}<p
        class="field-help chart-no-samples"
      >
        {emptyMessage}
      </p>{/if}
    <div
      class="chart-stage"
      data-usage-chart
      data-unit={data.Unit}
      data-step={data.Step}
    >
      <span class="chart-ceiling">{data.Maximum}</span><svg
        class="usage-chart"
        viewBox="0 0 600 180"
        role="slider"
        aria-valuemin="0"
        aria-valuemax="600"
        aria-valuenow="600"
        tabindex="0"
        aria-label={data.Title +
          " over the selected range" +
          (data.Unit ? ", values in " + data.Unit : "") +
          ". Use left and right arrows to inspect measurements, up and down arrows for events."}
        ><path class="chart-grid" d="M0 10H600 M0 85H600 M0 160H600" />
        {#each lines as line}
          <g
            data-chart-series={line.Name}
            data-series-hidden={series.length > 0 && !visible.has(line.Name)}
            class:chart-series-muted={highlighted !== "" &&
              highlighted !== line.Name}
            style:--series-color={colors.get(line.Name)}
          >
            {#each line.Chart.Segments as segment}<polyline
                class="chart-line"
                points={segment}
              />{/each}
            {#each line.Chart.Samples as sample}<circle
                class="chart-sample"
                cx={sample.X}
                cy={sample.Y}
                r={intervalMinutes || line.Chart.Samples.length === 1
                  ? "2"
                  : "0"}
                data-chart-point
                data-series={line.Name ? seriesPrefix + line.Name : ""}
                data-time={sample.Time}
                data-value={sample.Value}
              />{/each}
          </g>
        {/each}
        {#each data.Events as event}<g
            class="chart-event"
            data-kind={event.Kind}
            data-chart-event
            data-x={event.X}
            data-time={event.Time}
            data-clock={event.Clock}
            data-message={event.Message}
            ><line x1={event.X} x2={event.X} y1="10" y2="160" /><circle
              cx={event.X}
              cy="9"
              r="3"
            /><title>{event.Time} · {event.Message}</title></g
          >{/each}
        <g class="chart-cursor" visibility="hidden"
          ><line y1="10" y2="160" /><circle r="4" /></g
        ></svg
      >
      {#if minimum}<span class="chart-floor">{minimum}</span>{/if}
      <div class="chart-tooltip" role="status" aria-live="polite" hidden></div>
      <div class="chart-times">
        <span>{data.Start}</span><span>{data.End}</span>
      </div>
    </div>
    {#if series.length}
      <div class="chart-series-legend" role="group" aria-label={seriesLabel}>
        {#each matching as line (line.Name)}
          <button
            type="button"
            class="chart-series-button"
            aria-label={seriesPrefix + line.Name}
            aria-pressed={active.length === 0 || active.includes(line.Name)}
            style:--series-color={colors.get(line.Name)}
            on:click={(event) =>
              select(line.Name, event.ctrlKey || event.metaKey)}
            on:pointerenter={() => (highlighted = line.Name)}
            on:pointerleave={() => (highlighted = "")}
            on:focus={() => (highlighted = line.Name)}
            on:blur={() => (highlighted = "")}
          >
            <span class="chart-series-key"></span><strong>{line.Name}</strong
            >{#if line.Total !== undefined}<span
                >≈ {line.Total}
                {line.Total === "1" ? "request" : "requests"}</span
              >{/if}
          </button>
        {/each}
      </div>
    {/if}
    {#if showSummary && truth(data.Samples)}<footer>
        <span>Average <strong>{data.Average} {data.Unit}</strong></span><span
          >Peak <strong>{data.Peak} {data.Unit}</strong></span
        >
      </footer>
    {/if}
    {#if showSummary && truth(data.Samples)}
      {#each lines.filter((line) => !series.length || visible.has(line.Name)) as line (line.Name)}
        <details class="chart-data">
          <summary
            >View {line.Name
              ? seriesPrefix + line.Name + " "
              : ""}measurements</summary
          >
          <div class="chart-data-scroll">
            <table class="table">
              <thead><tr><th>Time</th><th>{data.Unit}</th></tr></thead><tbody>
                {#each line.Chart.Samples as sample}<tr
                    ><td>{sample.Time}</td><td>{sample.Value}</td></tr
                  >{/each}
              </tbody>
            </table>
          </div>
        </details>
      {/each}
    {/if}
    {#if truth(data.Events)}<details class="chart-data">
        <summary>View {data.Events.length} timeline events</summary>
        <ol class="chart-event-list">
          {#each data.Events as event}<li>
              <time>{event.Time}</time>
              {event.Message}
            </li>{/each}
        </ol>
      </details>{/if}
  {/key}
</section>
