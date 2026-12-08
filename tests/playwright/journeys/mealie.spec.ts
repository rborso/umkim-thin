import { test, expect } from '@playwright/test';
import { installed, hostOf, portalSession, anon } from '../lib/session';

// Mealie is OIDC-only for directory users; the route is also behind Authelia.
// These checks stay small because the app-level OIDC flow is exercised by the
// shared acceptance gate when Mealie is included in ci_apps.
test.describe('mealie', () => {
  test.skip(!installed('mealie'), 'mealie is not installed');

  const host = hostOf('mealie');
  const url = (path = '/') => `https://${host}${path}`;

  test('route is challenged by the portal', async ({ request }) => {
    const res = await request.get(url(), { maxRedirects: 0 });
    expect(res.status()).not.toBe(200);
    expect([301, 302, 303, 307, 308, 401, 403]).toContain(res.status());
  });

  test('authenticated request can reach the app', async () => {
    const ctx = await portalSession();
    const res = await ctx.get(url('/api/app/about/startup-info'));
    expect(res.status()).toBeLessThan(500);
    await ctx.dispose();
  });

  test('anonymous API request is not a direct app response', async () => {
    const ctx = await anon();
    const res = await ctx.get(url('/api/app/about/startup-info'), { maxRedirects: 0 });
    expect(res.status()).not.toBe(200);
    await ctx.dispose();
  });
});

// Mealie client journeys: the recipe and household surface behind the UI.
// The app admin is the bootstrap account; the portal cookie is still required
// because the route is behind Authelia.
import { appAdmin as mealieAdmin, png } from '../lib/session';

const { user: ADMIN_USER, pass: ADMIN_PASS } = mealieAdmin('mealie');

test.describe('mealie client', () => {
  test.skip(!installed('mealie'), 'mealie is not installed');
  test.skip(!ADMIN_PASS, 'UMKIM_THIN_MEALIE_ADMIN_PASSWORD not set');
  const base = `https://${hostOf('mealie')}`;

  async function api() {
    const ctx = await portalSession();
    const login = await ctx.post(`${base}/api/auth/token`, {
      form: { username: ADMIN_USER, password: ADMIN_PASS, remember_me: 'true' },
    });
    expect([200, 201], `mealie admin login -> ${login.status()}`).toContain(login.status());
    const token = (await login.json()).access_token;
    expect(token, 'mealie access token').toBeTruthy();
    return { ctx, headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' } };
  }

  test('a recipe is created, read, updated and deleted @check:mealie_recipe_crud', async () => {
    test.setTimeout(120_000);
    const { ctx, headers } = await api();
    const marker = `ci-recipe-${Date.now()}`;
    let slug = '';
    try {
      const created = await ctx.post(`${base}/api/recipes`, { headers, data: { name: marker } });
      expect([200, 201], `create recipe -> ${created.status()}`).toContain(created.status());
      const body = await created.json().catch(() => null);
      slug = typeof body === 'string' ? body : body?.slug;
      expect(slug, 'recipe slug').toBeTruthy();

      const read = await ctx.get(`${base}/api/recipes/${slug}`, { headers });
      expect(read.status(), 'read the recipe').toBe(200);
      const recipe = await read.json();
      expect(recipe.name, 'the recipe name').toBe(marker);

      // The API uses PATCH for partial recipe updates on this version; PUT is
      // the full replace form. Try PATCH and fail clearly if the contract moved.
      const patched = await ctx.patch(`${base}/api/recipes/${slug}`, {
        headers,
        data: { description: 'created by the Mealie CI journey', recipeServings: 4 },
      });
      expect([200, 204], `update recipe -> ${patched.status()}`).toContain(patched.status());
      const after = await (await ctx.get(`${base}/api/recipes/${slug}`, { headers })).json();
      expect(after.description, 'the update persisted').toContain('Mealie CI journey');
      expect(after.recipeServings, 'servings persisted').toBe(4);

      const image = await ctx.put(`${base}/api/recipes/${slug}/image`, {
        headers: { Authorization: headers.Authorization },
        multipart: {
          image: { name: 'ci.png', mimeType: 'image/png', buffer: png(64, 64) },
          extension: 'png',
        },
      });
      expect([200, 201, 204], `upload image -> ${image.status()}`).toContain(image.status());
      const imageRead = await ctx.get(`${base}/api/recipes/${slug}/image`, { headers });
      expect(imageRead.status(), 'read the recipe image').toBe(200);
    } finally {
      if (slug) await ctx.delete(`${base}/api/recipes/${slug}`, { headers }).catch(() => undefined);
      await ctx.dispose();
    }
  });

  test('search and organizer tags work @check:mealie_search_tags', async () => {
    test.setTimeout(120_000);
    const { ctx, headers } = await api();
    const marker = `ci-search-${Date.now()}`;
    let slug = '';
    let tagId = '';
    try {
      const created = await ctx.post(`${base}/api/recipes`, { headers, data: { name: marker } });
      const body = await created.json().catch(() => null);
      slug = typeof body === 'string' ? body : body?.slug;
      expect(slug, 'recipe slug').toBeTruthy();

      const search = await ctx.get(`${base}/api/recipes?search=${encodeURIComponent(marker)}`, { headers });
      expect(search.status(), 'recipe search').toBe(200);
      const found = await search.json();
      const items = found.items ?? found ?? [];
      expect(
        items.map((r: any) => r.slug ?? r.name),
        'search finds the recipe',
      ).toEqual(expect.arrayContaining([slug]));

      const tag = await ctx.post(`${base}/api/organizers/tags`, { headers, data: { name: marker } });
      expect([200, 201], `create tag -> ${tag.status()}`).toContain(tag.status());
      const tagBody = await tag.json();
      tagId = tagBody.id ?? tagBody.slug ?? '';
      const tagRef = tagBody.slug ?? tagId;
      expect(tagId, 'tag id').toBeTruthy();

      const patched = await ctx.patch(`${base}/api/recipes/${slug}`, { headers, data: { tags: [tagRef] } });
      expect([200, 204], `assign tag -> ${patched.status()}`).toContain(patched.status());
      const recipe = await (await ctx.get(`${base}/api/recipes/${slug}`, { headers })).json();
      expect((recipe.tags ?? []).map((t: any) => t.slug ?? t.id ?? t.name ?? t), 'the tag is attached').toContain(tagRef);
    } finally {
      if (slug) await ctx.delete(`${base}/api/recipes/${slug}`, { headers }).catch(() => undefined);
      if (tagId) await ctx.delete(`${base}/api/organizers/tags/${tagId}`, { headers }).catch(() => undefined);
      await ctx.dispose();
    }
  });

  test('a recipe can be planned and the plan read back @check:mealie_meal_plan', async () => {
    test.setTimeout(120_000);
    const { ctx, headers } = await api();
    const marker = `ci-plan-${Date.now()}`;
    let slug = '';
    let planId = '';
    try {
      const created = await ctx.post(`${base}/api/recipes`, { headers, data: { name: marker } });
      const body = await created.json().catch(() => null);
      slug = typeof body === 'string' ? body : body?.slug;
      const recipe = await (await ctx.get(`${base}/api/recipes/${slug}`, { headers })).json();
      expect(recipe.id, 'recipe id').toBeTruthy();

      const date = new Date().toISOString().slice(0, 10);
      const plan = await ctx.post(`${base}/api/households/mealplans`, {
        headers,
        data: { date, entryType: 'dinner', recipeId: recipe.id },
      });
      expect([200, 201], `plan recipe -> ${plan.status()}`).toContain(plan.status());
      const planBody = await plan.json().catch(() => null);
      planId = planBody?.id ?? '';

      const list = await ctx.get(`${base}/api/households/mealplans?start_date=${date}&end_date=${date}`, { headers });
      expect(list.status(), 'read the meal plan').toBe(200);
      const plans = (await list.json()).items ?? (await list.json()) ?? [];
      expect(
        plans.some((p: any) => p.recipeId === recipe.id || p.recipe?.id === recipe.id || p.id === planId),
        'the planned recipe is listed',
      ).toBe(true);
    } finally {
      if (planId) await ctx.delete(`${base}/api/households/mealplans/${planId}`, { headers }).catch(() => undefined);
      if (slug) await ctx.delete(`${base}/api/recipes/${slug}`, { headers }).catch(() => undefined);
      await ctx.dispose();
    }
  });
});
