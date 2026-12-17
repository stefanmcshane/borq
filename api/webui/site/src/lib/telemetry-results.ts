import { z } from "zod";
import { usageChartSchema, type usageSeries } from "./models";

const labelsSchema = z.record(z.string(), z.string());
const pointSchema = z.tuple([z.number(), z.string()]);
const seriesSchema = z.object({
  metric: labelsSchema,
  values: z.array(pointSchema).default([]),
});
const valueSchema = z.object({ metric: labelsSchema, value: pointSchema });
const streamSchema = z.object({
  stream: labelsSchema,
  values: z.array(
    z.tuple([z.string().regex(/^-?\d{1,19}$/), z.string()]).rest(z.unknown()),
  ),
});

const timeFormat = new Intl.DateTimeFormat("en-GB", {
  month: "short",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  timeZone: "UTC",
  timeZoneName: "short",
});

function labelText(labels: Record<string, string>) {
  const { __name__: name, ...dimensions } = labels;
  const entries = Object.entries(dimensions)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value]) => key + "=" + JSON.stringify(value));
  return (name ?? "") + (entries.length ? "{" + entries.join(", ") + "}" : "");
}

export function queryLogRows(results: unknown[]) {
  return results
    .flatMap((result) => {
      const parsed = streamSchema.safeParse(result);
      if (!parsed.success) return [];
      const { stream, values } = parsed.data;
      const labels = labelText(stream);
      const source = [stream.pod, stream.container].filter(Boolean).join(" / ");
      return values.map(([timestamp, message]) => ({
        timestamp: BigInt(timestamp),
        date: new Date(Number(BigInt(timestamp) / BigInt(1_000_000))),
        message,
        labels,
        source: source || labels || "Log stream",
      }));
    })
    .sort((a, b) =>
      a.timestamp < b.timestamp ? -1 : a.timestamp > b.timestamp ? 1 : 0,
    )
    .map((row) => ({ ...row, time: timeFormat.format(row.date) }));
}

export function queryValues(results: unknown[], vector: boolean) {
  if (!vector) {
    const result = pointSchema.safeParse(results);
    if (!result.success) return [];
    const [time, value] = result.data;
    return [{ name: "Result", time: timeFormat.format(time * 1000), value }];
  }
  return results.flatMap((result) => {
    const parsed = valueSchema.safeParse(result);
    if (!parsed.success) return [];
    const {
      metric,
      value: [time, value],
    } = parsed.data;
    return [
      {
        name: labelText(metric) || "Result",
        time: timeFormat.format(time * 1000),
        value,
      },
    ];
  });
}

export type QueryRange = { start: number; end: number; step: number };

function formatValue(value: number) {
  const display = value.toPrecision(5);
  return Number.isFinite(Number(display)) ? String(Number(display)) : display;
}

export function queryChart(results: unknown[], range: QueryRange | undefined) {
  const parsedSeries = results.flatMap((result, index) => {
    const parsed = seriesSchema.safeParse(result);
    if (!parsed.success) return [];
    const { metric, values } = parsed.data;
    const points = values
      .map(([time, raw]) => ({ time: time * 1000, value: Number(raw) }))
      .filter(
        ({ time, value }) =>
          Number.isFinite(value) && Math.abs(time) <= 8.64e15,
      )
      .sort((a, b) => a.time - b.time);
    return points.length
      ? [
          {
            name:
              labelText(metric) ||
              (results.length === 1 ? "Result" : "Series " + (index + 1)),
            points,
          },
        ]
      : [];
  });
  if (!parsedSeries.length) return undefined;

  const shown = parsedSeries.slice(0, 20);
  let min = 0,
    max = 0;
  let first = range?.start ?? Infinity;
  let last = range?.end ?? -Infinity;
  let step = range?.step ?? Infinity;
  for (const { points } of shown) {
    first = Math.min(first, points[0].time);
    last = Math.max(last, points[points.length - 1].time);
    for (let index = 0; index < points.length; index++) {
      const { time, value } = points[index];
      min = Math.min(min, value);
      max = Math.max(max, value);
      if (!range && index > 0) {
        const gap = time - points[index - 1].time;
        if (gap > 0) step = Math.min(step, gap);
      }
    }
  }
  if (min === max) max = 1;
  const width = last - first;
  // Scale each operand before subtraction so large signed query values fit.
  const scale = Math.max(Math.abs(min), Math.abs(max));
  const lower = min / scale;
  const upper = max / scale;
  const chart = usageChartSchema.parse({
    Title: "Query result",
    Start: timeFormat.format(first),
    End: timeFormat.format(last),
    Maximum: formatValue(max),
    Step: width && Number.isFinite(step) ? (step / width) * 600 : 600,
  });
  const lines: usageSeries[] = shown.map(({ name, points }) => {
    const segments: string[] = [];
    const samples = [];
    let segment: string[] = [];
    let previousTime: number | undefined;
    let previousColumn = -1;
    // Keep every point in sparse series. For dense series cap hover targets by
    // chart column and retain the latest sample even when it shares a column.
    for (const [index, { time, value }] of points.entries()) {
      if (previousTime !== undefined && time - previousTime > step * 1.5) {
        segments.push(
          segment.length === 1
            ? segment[0] + " " + segment[0]
            : segment.join(" "),
        );
        segment = [];
      }
      const X = width ? ((time - first) / width) * 600 : 300;
      const Y = 160 - ((value / scale - lower) / (upper - lower)) * 150;
      segment.push(X.toFixed(2) + "," + Y.toFixed(2));
      const column = Math.round(X);
      if (
        points.length <= 601 ||
        column !== previousColumn ||
        index === points.length - 1
      ) {
        samples.push({
          X,
          Y,
          Time: timeFormat.format(time),
          Value: formatValue(value),
        });
        previousColumn = column;
      }
      previousTime = time;
    }
    segments.push(
      segment.length === 1 ? segment[0] + " " + segment[0] : segment.join(" "),
    );
    return {
      Name: name,
      Chart: { ...chart, Segments: segments, Samples: samples },
    };
  });
  return {
    chart: { ...chart, Samples: lines[0].Chart.Samples },
    lines,
    minimum: formatValue(min),
    seriesCount: parsedSeries.length,
  };
}
