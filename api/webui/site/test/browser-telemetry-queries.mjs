import assert from "node:assert/strict";

// Store integration tests own evaluation; API tests own authorization. This fixture
// owns form controls, result/error rendering, downloads and responsive layout.
export async function verifyTelemetryQueries({ page }) {
  const route = "**/api/ui/telemetry-query";
  const submitted = [];
  await page.route(route, async (requestRoute) => {
    const body = requestRoute.request().postDataJSON();
    submitted.push(body);
    if (body.query.query === "invalid(") {
      await requestRoute.fulfill({
        status: 400,
        json: { message: "Invalid LogQL expression." },
      });
      return;
    }
    const end = Date.parse(body.query.end) / 1000;
    const data = body.query.query.startsWith("count_over_time(")
      ? {
          resultType: "matrix",
          result: [
            {
              metric: { pod: "web-1" },
              values: [
                [end - 300, "3"],
                [end, "7"],
              ],
            },
          ],
        }
      : body.query.instant
        ? {
            resultType: "vector",
            result: [{ metric: {}, value: [1790812800, "42"] }],
          }
        : {
            resultType: "streams",
            result: [
              {
                stream: { pod: "web-1" },
                values: [
                  [
                    "1790812800123456789",
                    "<script>window.queryExecuted=true</script>",
                  ],
                ],
              },
            ],
          };
    await requestRoute.fulfill({
      json: { component: "telemetry-query", data },
    });
  });
  try {
    const console = page.locator(".query-console");
    await console.getByText("Advanced LogQL query", { exact: true }).click();
    await console
      .getByLabel("LogQL expression", { exact: true })
      .fill(
        'sum(count_over_time({borq_app="web"} | json | msg="syllabus.print" | __error__="" [168h]))',
      );
    await console
      .getByRole("checkbox", { name: "Instant query", exact: true })
      .check();
    await console
      .getByRole("button", { name: "Run query", exact: true })
      .click();
    await console
      .getByRole("table", { name: "Query values" })
      .getByRole("cell", { name: "42", exact: true })
      .waitFor();
    assert.equal(submitted[0].organization, "browser-team");
    assert.equal(submitted[0].space, "dev");
    assert.equal(submitted[0].kind, "logs");
    assert.equal(submitted[0].query.instant, true);
    assert.equal("start" in submitted[0].query, false);
    const download = page.waitForEvent("download");
    await console
      .getByRole("button", { name: "Download JSON", exact: true })
      .click();
    assert.equal((await download).suggestedFilename(), "dev-logs-query.json");
    await console
      .getByRole("checkbox", { name: "Instant query", exact: true })
      .uncheck();
    await console.getByLabel("History", { exact: true }).selectOption("604800");
    await console.getByLabel("Step (seconds)", { exact: true }).fill("300");
    await console
      .getByLabel("LogQL expression", { exact: true })
      .fill('{borq_app="web"} | json');
    await console
      .getByRole("button", { name: "Run query", exact: true })
      .click();
    const queryLogs = console.getByRole("textbox", { name: "Query log lines" });
    await queryLogs.locator(".log-line").waitFor();
    assert.equal(
      new Date(submitted[1].query.end) - new Date(submitted[1].query.start),
      168 * 3600000,
    );
    assert.equal(submitted[1].query.stepSeconds, 300);
    assert.match(await queryLogs.innerText(), /<script>/);
    assert.equal(await console.locator(".query-result").count(), 0);
    await console.getByRole("button", { name: "View JSON" }).click();
    assert.match(
      await console.locator(".query-result").innerText(),
      /1790812800123456789/,
    );
    await console.getByRole("button", { name: "Hide JSON" }).click();
    assert.equal(
      await page.evaluate(() => window.queryExecuted === true),
      false,
    );
    await page.setViewportSize({ width: 390, height: 844 });
    assert.ok(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    );
    await page.setViewportSize({ width: 1280, height: 900 });
    await console
      .getByLabel("LogQL expression", { exact: true })
      .fill('count_over_time({borq_app="web"}[5m])');
    await console
      .getByRole("button", { name: "Run query", exact: true })
      .click();
    const graph = console.getByRole("slider", { name: /Query result/ });
    await graph.focus();
    await graph.press("End");
    assert.match(
      await console.locator(".chart-tooltip").innerText(),
      /pod="web-1".*7/,
    );
    await console
      .getByLabel("LogQL expression", { exact: true })
      .fill("invalid(");
    await console
      .getByRole("button", { name: "Run query", exact: true })
      .click();
    await console
      .getByRole("alert")
      .filter({ hasText: "Invalid LogQL expression." })
      .waitFor();
    assert.equal(await console.locator(".query-result").count(), 0);
    await page
      .getByRole("navigation", { name: "Space sections" })
      .getByRole("link", { name: "Metrics", exact: true })
      .click();
    await console.getByText("Advanced PromQL query", { exact: true }).click();
    await page
      .getByRole("heading", { name: "Resource usage", exact: true })
      .waitFor();
    await console
      .getByLabel("PromQL expression", { exact: true })
      .fill("vector(42)");
    await console
      .getByRole("checkbox", { name: "Instant query", exact: true })
      .check();
    await console
      .getByRole("button", { name: "Run query", exact: true })
      .click();
    await console.getByRole("table", { name: "Query values" }).waitFor();
    assert.equal(submitted.at(-1).kind, "metrics");
    await page
      .getByRole("navigation", { name: "Space sections" })
      .getByRole("link", { name: "Logs", exact: true })
      .click();
    await page
      .getByRole("heading", { name: "Space logs", exact: true })
      .waitFor();
  } finally {
    await page.unroute(route);
  }
}
