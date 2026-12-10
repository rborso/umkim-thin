import { test, expect, type APIRequestContext, type Browser } from '@playwright/test';
import { portalSession, PORTAL_USER, PORTAL_PASS, ZONE } from '../lib/session';

// Books (optional Servarr components: Bindery + Calibre-Web Automated).
//
// Skipped unless the target was installed with books enabled
// (UMKIM_THIN_BOOKS=1, set by whoever enabled them). The assertions are the
// tenant ones: a freshly invited directory user, with no local account in
// either app beforehand, signs in through the portal and can (a) open the
// library and (b) file a book request in Bindery. Auto-provisioning via the
// portal Remote-User header is the whole point — if it regresses, the tenant
// lands on a login form instead of the app.

const enabled = process.env.UMKIM_THIN_BOOKS === '1';
const user = PORTAL_USER;
const pass = PORTAL_PASS;
const RUN = (process.env.UMKIM_THIN_CI_RUN || 'local').replace(/[^A-Za-z0-9-]/g, '');
const binderyHost = ZONE ? `bindery.${ZONE}` : '';
const booksHost = ZONE ? `books.${ZONE}` : '';

async function tenantPage(browser: Browser) {
  const ctx = await portalSession({ username: user, password: pass });
  const state = await ctx.storageState();
  const context = await browser.newContext({
    storageState: state,
    ignoreHTTPSErrors: process.env.UMKIM_THIN_STRICT_TLS !== '1',
  });
  return { ctx, page: await context.newPage() };
}

test.describe('books library (optional servarr components)', () => {
  test.skip(!enabled, 'books components not enabled on this target (UMKIM_THIN_BOOKS!=1)');
  test.skip(!user || !pass, 'portal user not set');
  test.skip(!ZONE, 'UMKIM_THIN_ZONE not set');

  test('tenant signs in to the books library @check:books_tenant_login', async ({ browser }) => {
    const { page } = await tenantPage(browser);
    const response = await page.goto(`https://${booksHost}/`, { waitUntil: 'domcontentloaded' });
    expect(response?.status(), 'books library loads past the portal').toBe(200);
    expect(page.url()).not.toContain(`https://${booksHost}/login`);
    await expect(page.locator('body')).toContainText(/library|calibre|books/i);
  });

  test('tenant files a book request in Bindery @check:books_request_flow', async ({ browser }) => {
    const { ctx, page } = await tenantPage(browser);
    const base = `https://${binderyHost}`;

    const response = await page.goto(`${base}/`, { waitUntil: 'domcontentloaded' });
    expect(response?.status(), 'bindery loads past the portal').toBe(200);
    await expect(page.locator('body')).toContainText(/bindery|library|add to library/i);

    const title = `CI Books Journey ${RUN}-${Date.now()}`;
    const created = await postBook(ctx, base, title);
    // 409 on a same-run retry means the earlier attempt already filed it.
    expect([200, 201, 409], `manual book create -> ${created.status}`).toContain(created.status);

    const wanted = await ctx.get(`${base}/api/v1/book?status=wanted`, {
      headers: { 'X-Requested-With': 'bindery-ui' },
    });
    expect(wanted.status(), 'wanted list').toBe(200);
    const payload = (await wanted.json()) as unknown;
    const books = extractBooks(payload);
    expect(
      books.some((b) => b.title === title),
      'the requested book is in the wanted list',
    ).toBe(true);
  });
});

async function postBook(
  request: APIRequestContext,
  base: string,
  title: string,
): Promise<{ status: number }> {
  const body = {
    title,
    authorName: `CI Author ${RUN}`,
    mediaType: 'ebook',
    searchOnAdd: false,
  };
  const first = await request.post(`${base}/api/v1/author/book/manual`, {
    data: body,
    headers: { 'X-Requested-With': 'bindery-ui', 'Content-Type': 'application/json' },
  });
  if (first.status() !== 403) {
    return { status: first.status() };
  }
  // Browser-session mutations need the CSRF double-submit token.
  const tokenResponse = await request.get(`${base}/api/v1/auth/csrf`);
  const token = extractCsrfToken(await tokenResponse.json().catch(() => undefined));
  if (!token) {
    return { status: first.status() };
  }
  const retry = await request.post(`${base}/api/v1/author/book/manual`, {
    data: body,
    headers: {
      'X-Requested-With': 'bindery-ui',
      'Content-Type': 'application/json',
      'X-CSRF-Token': token,
    },
  });
  return { status: retry.status() };
}

// Bindery lists may be a bare array or a paginated {items:[...]} envelope.
function extractBooks(payload: unknown): Array<{ title?: string }> {
  if (Array.isArray(payload)) {
    return payload as Array<{ title?: string }>;
  }
  if (payload && typeof payload === 'object') {
    const items = (payload as Record<string, unknown>).items;
    if (Array.isArray(items)) {
      return items as Array<{ title?: string }>;
    }
  }
  return [];
}

function extractCsrfToken(value: unknown): string | undefined {
  if (typeof value === 'string' && value) return value;
  if (value && typeof value === 'object') {
    const record = value as Record<string, unknown>;
    for (const key of ['token', 'csrfToken', 'csrf_token']) {
      const v = record[key];
      if (typeof v === 'string' && v) return v;
    }
  }
  return undefined;
}
