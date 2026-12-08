import { test, expect } from '@playwright/test';
import { installed, hostOf, portalSession, anon } from '../lib/session';

// SparkyFitness is OIDC-only for directory users; the route is also behind
// Authelia. The real browser login and the mealie recipe provider are covered
// by auth.spec.ts and the chart's bootstrap Job.
test.describe('sparkyfitness', () => {
  test.skip(!installed('sparkyfitness'), 'sparkyfitness is not installed');

  const host = hostOf('sparkyfitness');
  const url = (path = '/') => `https://${host}${path}`;

  test('route is challenged by the portal', async ({ request }) => {
    const res = await request.get(url(), { maxRedirects: 0 });
    expect(res.status()).not.toBe(200);
    expect([301, 302, 303, 307, 308, 401, 403]).toContain(res.status());
  });

  test('authenticated request can reach the app and its API', async () => {
    const ctx = await portalSession();
    const page = await ctx.get(url('/'));
    expect(page.status(), 'the app shell').toBeLessThan(500);
    const health = await ctx.get(url('/api/health'));
    expect(health.status(), 'the server health endpoint').toBe(200);
    await ctx.dispose();
  });

  test('the OIDC provider is registered', async () => {
    const ctx = await portalSession();
    const res = await ctx.get(url('/api/auth/settings'));
    expect(res.status()).toBe(200);
    const body = await res.json();
    expect(body?.oidc?.enabled, 'OIDC is enabled').toBeTruthy();
    expect(
      (body?.oidc?.providers ?? []).map((p: { id: string }) => p.id),
      'the authelia provider is registered',
    ).toContain('authelia');
    await ctx.dispose();
  });

  test('the API surface is public but the app still authenticates it', async () => {
    // The native/API-key client cannot carry the portal session, so /api/ is
    // exempt from the forward-auth (catalog publicPaths). The app's own auth is
    // then the boundary: health is public, a data endpoint is not.
    const ctx = await anon();
    const health = await ctx.get(url('/api/health'), { maxRedirects: 0 });
    expect(health.status(), 'health is public').toBe(200);
    const data = await ctx.get(url('/api/dashboard/stats'), { maxRedirects: 0 });
    expect(data.status(), 'a data endpoint requires the app session or a key').toBe(401);
    await ctx.dispose();
  });
});

// SparkyFitness client journeys: the diary/measurement surface behind the SPA.
// The app's API uses the Better Auth session created by the OIDC flow; the probe
// pattern (fetch from inside the app origin) carries that cookie. Each call is
// therefore a genuine app-session call, not a portal-only read.
import { request } from '@playwright/test';
import { oidcLogin, USER, PASS } from '../lib/session';

test.describe.configure({ mode: 'serial' });

test.describe('sparkyfitness client', () => {
  test.skip(!installed('sparkyfitness'), 'sparkyfitness is not installed');
  const host = hostOf('sparkyfitness');
  const base = `https://${host}`;
  let context: any;
  let page: any;

  test.beforeAll(async ({ browser }) => {
    const login = await oidcLogin(browser, host, {
      credentials: { username: USER, password: PASS },
      ready: async (p) =>
        p
          .evaluate(async () => {
            const r = await fetch('/api/auth/get-session', { credentials: 'same-origin' });
            const b = await r.json().catch(() => null);
            return Boolean(b?.user?.email);
          })
          .catch(() => false),
    });
    context = login.context;
    page = login.page;
  });

  test.afterAll(async () => {
    await context?.close().catch(() => undefined);
  });

  async function api(method: string, path: string, body?: any) {
    return page.evaluate(
      async ({ method, path, body }: { method: string; path: string; body?: any }) => {
        const r = await fetch('/api' + path, {
          method,
          credentials: 'same-origin',
          headers: { 'Content-Type': 'application/json' },
          body: body ? JSON.stringify(body) : undefined,
        });
        const text = await r.text();
        let json: any = null;
        try {
          json = JSON.parse(text);
        } catch {
          /* non-JSON response */
        }
        return { status: r.status, text, json };
      },
      { method, path, body },
    );
  }

  test('a food is logged in the diary and read back @check:sparkyfitness_food_diary', async () => {
    test.setTimeout(120_000);
    const today = new Date().toISOString().slice(0, 10);
    const marker = `ci-food-${Date.now()}`;
    const meals = await api('GET', '/meal-types');
    expect(meals.status, 'meal types').toBe(200);
    const mealId = meals.json?.[0]?.id;
    expect(mealId, 'breakfast meal type').toBeTruthy();

    const food = await api('POST', '/foods', {
      name: marker,
      brand: 'ci',
      serving_size: 1,
      serving_unit: 'serving',
      calories: 120,
      protein: 10,
      carbs: 12,
      fat: 4,
    });
    expect([200, 201], `create food -> ${food.status}`).toContain(food.status);
    expect(food.json?.id, 'food id').toBeTruthy();
    const variantId = food.json?.default_variant?.id;
    expect(variantId, 'the food has a default variant').toBeTruthy();

    const entry = await api('POST', '/food-entries', {
      meal_type_id: mealId,
      food_id: food.json.id,
      variant_id: variantId,
      food_name: marker,
      quantity: 1,
      unit: 'serving',
      entry_date: today,
      calories: 120,
      protein: 10,
      carbs: 12,
      fat: 4,
    });
    expect([200, 201], `log food -> ${entry.status}`).toContain(entry.status);
    const entryId = entry.json?.id;
    expect(entryId, 'food entry id').toBeTruthy();

    const byDate = await api('GET', `/food-entries/by-date/${today}`);
    expect(byDate.status, 'read the diary').toBe(200);
    const raw = byDate.json;
    const entries = Array.isArray(raw)
      ? raw
      : Array.isArray(raw?.entries)
        ? raw.entries
        : Array.isArray(raw?.foodEntries)
          ? raw.foodEntries
          : [];
    expect(
      entries.map((e: any) => e.food_name ?? e.foodName ?? e.name),
      'the logged food is in the diary',
    ).toContain(marker);

    await api('DELETE', `/food-entries/${entryId}`);
    await api('DELETE', `/foods/${food.json.id}`);
  });

  test('measurements are recorded and read back @check:sparkyfitness_measurements', async () => {
    test.setTimeout(120_000);
    const today = new Date().toISOString().slice(0, 10);
    const created = await api('POST', '/measurements/check-in', {
      entry_date: today,
      weight: 80.5,
      steps: 5000,
    });
    expect([200, 201], `check-in -> ${created.status}`).toContain(created.status);
    const id = created.json?.id;
    expect(id, 'check-in id').toBeTruthy();

    const read = await api('GET', `/measurements/check-in/${today}`);
    expect(read.status, 'read the check-in').toBe(200);
    expect(Number(read.json?.weight), 'the weight').toBe(80.5);
    expect(Number(read.json?.steps), 'the steps').toBe(5000);

    await api('DELETE', `/measurements/check-in/${id}`);
  });

  test('the dashboard answers with stats @check:sparkyfitness_dashboard', async () => {
    test.setTimeout(120_000);
    const stats = await api('GET', '/dashboard/stats');
    expect(stats.status, `dashboard stats -> ${stats.status}`).toBe(200);
    expect(stats.json, 'dashboard payload').toBeTruthy();
  });

  test('a generated API key works from a cookie-less client @check:sparkyfitness_api_key', async () => {
    test.setTimeout(120_000);
    const created = await api('POST', '/identity/user/generate-api-key', {
      name: `ci-key-${Date.now()}`,
      scope: 'full',
    });
    expect([200, 201], `generate key -> ${created.status}`).toContain(created.status);
    const keyObj = created.json?.apiKey;
    const key = typeof keyObj === 'string' ? keyObj : keyObj?.key;
    expect(key, 'api key').toBeTruthy();
    const keyId = keyObj?.id;

    const anon = await request.newContext({
      ignoreHTTPSErrors: process.env.UMKIM_THIN_STRICT_TLS !== '1',
    });
    const res = await anon.get(`${base}/api/dashboard/stats`, { headers: { 'x-api-key': key }, maxRedirects: 0 });
    expect([200], `cookie-less API key -> ${res.status()} ${res.headers()['location'] ?? ''}`).toContain(res.status());
    await anon.dispose();
    if (keyId) await api('DELETE', `/identity/user/api-key/${keyId}`);
  });
});
