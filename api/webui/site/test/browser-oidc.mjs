import assert from "node:assert/strict";
import { createHash, randomBytes } from "node:crypto";
import { once } from "node:events";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";

// Browser policy permits real signed organization login and provider logout while
// keeping recovery credentials on Borq, even when the provider is unavailable.
export async function verifyOrganizationSignIn({ page, origin, issuer }) {
  const context = await page.context().browser().newContext();
  const loginPage = await context.newPage();
  loginPage.setDefaultTimeout(10000);
  const providerOrigin = new URL(issuer).origin;
  const cliCallback = createServer((_request, response) =>
    response.end("Approved"),
  );
  const signIn = async () => {
    await loginPage.goto(origin + "/login");
    await loginPage.waitForFunction(() =>
      getComputedStyle(document.body).fontFamily.includes("Inter"),
    );
    assert.notEqual(
      await loginPage.evaluate(
        () =>
          getComputedStyle(document.querySelector(".auth-card"))
            .backgroundColor,
      ),
      "rgba(0, 0, 0, 0)",
    );
    await loginPage
      .getByLabel("Organization", { exact: true })
      .selectOption("browser-team");
    await loginPage
      .getByRole("button", { name: "Continue to sign in", exact: true })
      .click();
    await loginPage.waitForURL(
      (url) =>
        url.origin === providerOrigin && url.pathname === "/oidc/authorize",
    );
    await loginPage
      .getByRole("heading", { name: "Identity provider sign-in", exact: true })
      .waitFor();
    await loginPage
      .getByRole("button", {
        name: "Sign in as browser administrator",
        exact: true,
      })
      .click();
    await loginPage.waitForURL(
      (url) =>
        url.origin === origin &&
        url.pathname === "/" &&
        url.searchParams.get("organization") === "browser-team",
    );
    await loginPage.goto(origin + "/account");
    await loginPage
      .getByRole("heading", { name: "Account", exact: true, level: 2 })
      .waitFor();
  };
  try {
    await signIn();
    await loginPage
      .getByRole("complementary", { name: "Workspace navigation" })
      .waitFor();
    assert.equal(new URL(loginPage.url()).searchParams.get("view"), "account");
    const theme = await loginPage.locator("html").getAttribute("data-theme");
    await loginPage
      .getByRole("button", { name: "Switch to light theme", exact: true })
      .click();
    assert.equal(
      await loginPage.locator("html").getAttribute("data-theme"),
      "light",
    );
    await loginPage.reload();
    assert.equal(
      await loginPage.locator("html").getAttribute("data-theme"),
      "light",
    );
    cliCallback.listen(0, "127.0.0.1");
    await once(cliCallback, "listening");
    const callbackAddress = cliCallback.address();
    assert.ok(callbackAddress && typeof callbackAddress !== "string");
    const callback = `http://127.0.0.1:${callbackAddress.port}/callback`;
    const verifier = randomBytes(32).toString("base64url");
    const consent = new URL("/api/auth/oauth/authorize", origin);
    consent.search = new URLSearchParams({
      response_type: "code",
      client_id: "borq-cli",
      resource: origin + "/api/v1",
      redirect_uri: callback,
      code_challenge_method: "S256",
      code_challenge: createHash("sha256").update(verifier).digest("base64url"),
      scope: "organization:read app:read",
    }).toString();
    await loginPage.goto(consent.href);
    await loginPage
      .getByRole("heading", { name: "Connect Borq CLI" })
      .waitFor();
    assert.equal(new URL(loginPage.url()).pathname, "/api/auth/oauth/consent");
    assert.equal(
      await loginPage.locator("html").getAttribute("data-theme"),
      "light",
    );
    const card = loginPage.locator(".auth-card");
    const lightSurface = await card.evaluate(
      (element) => getComputedStyle(element).backgroundColor,
    );
    const appRead = loginPage.getByLabel("View applications", { exact: true });
    assert.equal(await appRead.isChecked(), true);
    await loginPage.getByLabel("View organization", { exact: true }).uncheck();
    await appRead.uncheck();
    await loginPage.getByRole("button", { name: "Allow access" }).click();
    await loginPage.getByRole("alert").waitFor();
    assert.equal(await appRead.isChecked(), false);
    await loginPage
      .getByRole("button", { name: "Switch to dark theme", exact: true })
      .click();
    assert.notEqual(
      await card.evaluate(
        (element) => getComputedStyle(element).backgroundColor,
      ),
      lightSurface,
    );
    await appRead.check();
    await loginPage.getByRole("button", { name: "Allow access" }).click();
    await loginPage.waitForURL(
      (url) =>
        url.origin + url.pathname === callback && url.searchParams.has("code"),
    );
    const exchange = await loginPage.request.post(
      origin + "/api/auth/oauth/token",
      {
        form: {
          grant_type: "authorization_code",
          client_id: "borq-cli",
          resource: origin + "/api/v1",
          redirect_uri: callback,
          code: new URL(loginPage.url()).searchParams.get("code"),
          code_verifier: verifier,
        },
      },
    );
    assert.equal(exchange.status(), 200);
    assert.equal((await exchange.json()).scope, "app:read");
    await loginPage.goto(origin + "/account");
    await loginPage
      .getByText("OAuth client borq-cli", { exact: true })
      .waitFor();
    await loginPage
      .getByRole("button", {
        name: "Edit permissions for Borq CLI",
        exact: true,
      })
      .click();
    const oauthEditor = loginPage.getByRole("form", {
      name: "Edit permissions for Borq CLI",
      exact: true,
    });
    const creator = loginPage.getByRole("region", {
      name: "Create API token",
      exact: true,
    });
    assert.deepEqual(
      await oauthEditor
        .locator('input[name="permissions"]')
        .evaluateAll((items) => items.map((item) => item.value)),
      await creator
        .locator('input[name="permissions"]')
        .evaluateAll((items) => items.map((item) => item.value)),
    );
    assert.equal(
      await oauthEditor.locator('input[name="permissions"]:enabled').count(),
      2,
    );
    assert.equal(
      await oauthEditor.locator('input[value="app:deploy"]').isDisabled(),
      true,
    );
    assert.equal(
      await oauthEditor
        .getByLabel("View applications", { exact: true })
        .isChecked(),
      true,
    );
    assert.equal(
      await oauthEditor
        .getByLabel("View organization", { exact: true })
        .isChecked(),
      false,
    );
    await oauthEditor
      .getByRole("button", { name: "Cancel", exact: true })
      .click();
    await loginPage
      .getByRole("button", { name: "Revoke Borq CLI", exact: true })
      .click();
    await loginPage
      .getByText("No active API tokens.", { exact: true })
      .waitFor();
    assert.equal(theme, "dark");
    await loginPage
      .getByRole("region", { name: "Create API token", exact: true })
      .waitFor();
    await loginPage
      .getByLabel("Token name", { exact: true })
      .fill("Browser CLI");
    const readPermission = loginPage.getByLabel("View applications", {
      exact: true,
    });
    assert.equal(await readPermission.isChecked(), true);
    assert.equal(
      await loginPage
        .getByLabel("Deploy applications", { exact: true })
        .isChecked(),
      false,
    );
    await loginPage
      .getByRole("button", { name: "Create token", exact: true })
      .click();
    const secret = await loginPage
      .getByLabel("API token", { exact: true })
      .inputValue();
    assert.ok(
      secret.startsWith("borq_user_"),
      "New token must be displayed once",
    );
    const authorized = () =>
      loginPage.request.get(origin + "/api/v1/organizations", {
        headers: { Authorization: "Bearer " + secret },
      });
    assert.equal((await authorized()).status(), 200);
    await context.grantPermissions(["clipboard-read", "clipboard-write"], {
      origin,
    });
    await loginPage
      .getByRole("button", { name: "Copy token", exact: true })
      .click();
    assert.ok(
      (await loginPage.evaluate(() => navigator.clipboard.readText())) ===
        secret,
      "Copied token must match the displayed token",
    );
    const download = loginPage.waitForEvent("download");
    await loginPage
      .getByRole("button", { name: "Download token file", exact: true })
      .click();
    const downloaded = await download;
    assert.equal(downloaded.suggestedFilename(), "borq-user.token");
    const downloadPath = await downloaded.path();
    assert.ok(downloadPath);
    assert.ok(
      (await readFile(downloadPath, "utf8")) === secret + "\n",
      "Downloaded token must match the displayed token",
    );
    // Leave the document entirely, then return through browser history.
    await loginPage.goto(origin + "/api/healthz");
    await loginPage.goBack({ waitUntil: "commit" });
    await loginPage
      .getByRole("button", { name: "Revoke Browser CLI", exact: true })
      .waitFor();
    assert.equal(
      await loginPage.getByLabel("API token", { exact: true }).count(),
      0,
    );
    await loginPage.setViewportSize({ width: 390, height: 844 });
    const edit = loginPage.getByRole("button", {
      name: "Edit permissions for Browser CLI",
      exact: true,
    });
    const editor = loginPage.getByRole("form", {
      name: "Edit permissions for Browser CLI",
      exact: true,
    });
    const save = editor.getByRole("button", {
      name: "Save permissions",
      exact: true,
    });
    await edit.click();
    for (const permission of await editor.getByRole("checkbox").all()) {
      await permission.uncheck();
    }
    await save.click();
    await loginPage
      .getByText("No permissions granted.", { exact: true })
      .waitFor();
    assert.equal((await authorized()).status(), 403);
    await edit.click();
    await editor.getByLabel("View organization", { exact: true }).check();
    await save.click();
    await loginPage
      .getByRole("list", { name: "Permissions for Browser CLI" })
      .getByText("View organization", { exact: true })
      .waitFor();
    assert.equal((await authorized()).status(), 200);
    assert.equal(
      await loginPage.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
      true,
    );
    await loginPage
      .getByRole("button", { name: "Revoke Browser CLI", exact: true })
      .click();
    await loginPage
      .getByText("No active API tokens.", { exact: true })
      .waitFor();
    assert.equal((await authorized()).status(), 401);
    await loginPage.setViewportSize({ width: 1280, height: 800 });
    await loginPage.goto(
      origin + "/?view=organization-authentication&organization=browser-team",
    );
    await loginPage
      .getByRole("heading", { name: "OIDC provider", exact: true })
      .waitFor();
    const authenticationResponse = await loginPage.request.get(
      origin +
        "/api/ui/page?view=organization-authentication&organization=browser-team",
    );
    assert.equal(authenticationResponse.status(), 200);
    const authentication = (await authenticationResponse.json()).data;
    assert.equal(authentication.ManagementAdmin, false);
    assert.equal(authentication.PocketIdConfiguration, undefined);
    assert.equal(
      await loginPage.getByLabel("Client secret", { exact: true }).count(),
      0,
    );
    assert.equal(
      await loginPage
        .getByRole("button", { name: "Save and check discovery", exact: true })
        .count(),
      0,
    );
    assert.equal(
      await loginPage
        .getByRole("button", {
          name: "Set up administrator passkey",
          exact: true,
        })
        .count(),
      0,
    );
    await loginPage
      .getByText(
        "Provider configuration requires management administrator access.",
        { exact: true },
      )
      .waitFor();
    await loginPage.goto(origin + "/account");
    const providerLogout = loginPage.waitForRequest((request) => {
      const url = new URL(request.url());
      return (
        url.origin === providerOrigin && url.pathname === "/oidc/end-session"
      );
    });
    await loginPage
      .getByRole("button", { name: "Sign out", exact: true })
      .click({ noWaitAfter: true });
    const logoutRequest = await providerLogout;
    const logoutQuery = new URL(logoutRequest.url()).searchParams;
    assert.equal(logoutQuery.get("client_id"), "browser-team-client");
    assert.equal(
      logoutQuery.get("post_logout_redirect_uri"),
      origin + "/login",
    );
    assert.ok(
      Boolean(logoutQuery.get("id_token_hint")),
      "Provider logout requires the issued ID token hint",
    );
    assert.equal(logoutRequest.headers()["referer"], undefined);
    await loginPage.waitForURL(
      (url) =>
        url.origin === origin &&
        url.pathname === "/login" &&
        url.searchParams.get("provider_logout") === "complete",
    );
    await loginPage.goto(origin + "/account");
    await loginPage.waitForURL(origin + "/login");

    await signIn();
    const blockedLogout = loginPage.waitForEvent("requestfailed", {
      predicate: (request) => {
        const url = new URL(request.url());
        return (
          url.origin === providerOrigin && url.pathname === "/oidc/end-session"
        );
      },
    });
    await loginPage.route(providerOrigin + "/oidc/end-session**", (route) =>
      route.abort("failed"),
    );
    await loginPage
      .getByRole("button", { name: "Sign out", exact: true })
      .click({ noWaitAfter: true });
    await blockedLogout;
    // Chromium may still be committing its provider error document. A second
    // tab shares the same cookie jar and can independently check revocation.
    const recoveryPage = await loginPage.context().newPage();
    recoveryPage.setDefaultTimeout(10000);
    await recoveryPage.goto(origin + "/account");
    await recoveryPage.waitForURL(origin + "/login");
    await loginPage.unroute(providerOrigin + "/oidc/end-session**");

    await recoveryPage.goto(origin + "/login/admin");
    await recoveryPage.evaluate((destination) => {
      window.securityViolations = [];
      document.addEventListener("securitypolicyviolation", (event) => {
        window.securityViolations.push(event.effectiveDirective);
      });
      document.querySelector("form").action = destination;
    }, issuer + "/authorize");
    await recoveryPage
      .getByLabel("Admin token", { exact: true })
      .fill("browser-test-dummy-token");
    await recoveryPage
      .getByRole("button", { name: "Continue as administrator", exact: true })
      .click({ noWaitAfter: true });
    await recoveryPage.waitForFunction(() =>
      window.securityViolations.includes("form-action"),
    );
    assert.equal(recoveryPage.url(), origin + "/login/admin");
  } finally {
    await context.close();
    if (cliCallback.listening)
      await new Promise((resolve) => cliCallback.close(resolve));
  }
}

// Browser coverage owns callback previews and secret-field isolation; Go tests own storage and the OIDC exchange.
export async function verifyOrganizationOidc({
  page,
  origin,
  api,
  createOrganization,
}) {
  await createOrganization("oidc-other");
  const otherProvider = await api("/organizations/oidc-other/oidc");
  assert.equal(
    otherProvider.logoutCallbackUrl,
    otherProvider.borqPublicUrl + "/login",
  );
  const organizations = await api("/organizations");
  const organization = organizations.find(
    (item) => item.name === "browser-team",
  );
  assert.ok(organization?.id);
  await page.getByRole("link", { name: "Authentication", exact: true }).click();
  await page
    .getByRole("heading", { name: "OIDC provider", exact: true })
    .waitFor();
  assert.equal(new URL(page.url()).searchParams.get("space"), null);
  const logoutCallback = page.getByLabel(
    "Logout callback URL to register at your provider",
    { exact: true },
  );
  assert.equal(await logoutCallback.inputValue(), origin + "/login");
  await page.getByLabel("Issuer URL", { exact: true }).fill("");
  const oidcSettings = page.getByRole("form", {
    name: "OIDC provider settings",
    exact: true,
  });
  const administratorEmail = oidcSettings.getByLabel("Administrator email", {
    exact: true,
  });
  assert.equal(
    await administratorEmail.inputValue(),
    "browser-admin@example.test",
  );
  assert.equal(await administratorEmail.getAttribute("required"), "");
  await oidcSettings
    .getByLabel("Borq public URL", { exact: true })
    .fill("https://borq-public.example.test/");
  assert.equal(
    await logoutCallback.inputValue(),
    "https://borq-public.example.test/login",
  );
  assert.equal(await logoutCallback.getAttribute("readonly"), "");
  await oidcSettings
    .getByLabel("Borq public URL", { exact: true })
    .fill(origin);
  const issuer = "https://id.example.test/tenant";
  await page.getByLabel("Issuer URL", { exact: true }).fill(issuer);
  const expected = `${origin}/api/auth/oidc/callback/${createHash("sha256").update(`${organization.id}/${issuer}`).digest("hex").slice(0, 32)}`;
  await page.waitForFunction(
    (expected) =>
      Array.from(document.querySelectorAll("input[readonly]")).some(
        (input) => input.value === expected,
      ),
    expected,
  );
  assert.equal(
    await page
      .getByLabel("Callback URL to register at your provider", { exact: true })
      .inputValue(),
    expected,
  );
  const secret = page.getByLabel("Client secret", { exact: true });
  assert.equal(await secret.getAttribute("type"), "password");
  await secret.fill("unsaved-private-secret");
  assert.equal(
    await page
      .getByRole("button", { name: "Test saved sign-in settings", exact: true })
      .isDisabled(),
    false,
  );
  await page.getByLabel("Switch organization", { exact: true }).click();
  await page
    .getByRole("navigation", { name: "Breadcrumb" })
    .getByRole("link", { name: "oidc-other", exact: true })
    .click();
  await page.getByRole("link", { name: "Authentication", exact: true }).click();
  await page
    .getByRole("heading", { name: "OIDC provider", exact: true })
    .waitFor();
  assert.equal(await secret.inputValue(), "");
  assert.equal(
    await page.getByLabel("Issuer URL", { exact: true }).inputValue(),
    otherProvider.issuerUrl,
  );
  assert.equal(
    await logoutCallback.inputValue(),
    otherProvider.logoutCallbackUrl,
  );
  assert.equal(
    await page
      .getByRole("heading", { name: "Managed Pocket ID", exact: true })
      .count(),
    0,
  );
  await page.goto(origin + "/?view=overview&organization=browser-team");
}
