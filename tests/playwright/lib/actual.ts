import { Browser, BrowserContext, Page } from '@playwright/test';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { AUTH_HOST, PASS, USER } from './session';

// Shared Actual Budget harness.
//
// The app is local-first: a browser OIDC login produces a server token that
// lives in IndexedDB, and the official `@actual-app/api` client uses that token
// plus the portal cookie (the server is behind Authelia) to sync. Every helper
// here is built around those two facts.

export type ActualLogin = {
  token: string;
  cookieHeader: string;
  context: BrowserContext;
  page: Page;
};

async function readToken(page: Page): Promise<string> {
  return page
    .evaluate(async () => {
      const databases = await (indexedDB as any).databases?.();
      if (databases && !databases.some((d: any) => d.name === 'actual')) return '';
      const db = await new Promise<IDBDatabase>((resolve, reject) => {
        const request = indexedDB.open('actual');
        request.onsuccess = () => resolve(request.result);
        request.onerror = () => reject(request.error);
      });
      return new Promise<string>((resolve) => {
        const tx = db.transaction(['asyncStorage'], 'readonly');
        const request = tx.objectStore('asyncStorage').get('user-token');
        request.onsuccess = () => resolve(String(request.result ?? ''));
        request.onerror = () => resolve('');
      });
    })
    .catch(() => '');
}

async function portalLogin(page: Page, user: string, pass: string): Promise<void> {
  if (!page.url().includes(AUTH_HOST)) return;
  const u = page.locator('#username-textfield, input[autocomplete="username"]').first();
  await u.waitFor({ state: 'visible', timeout: 20_000 }).catch(() => undefined);
  if (!(await u.count())) return;
  await u.fill(user);
  const p = page.locator('#password-textfield, input[autocomplete="current-password"]').first();
  await p.fill(pass);
  await p.press('Enter');
  await page.waitForLoadState('domcontentloaded').catch(() => undefined);
  await page.waitForTimeout(1500);
}

// actualLogin drives the real sign-in: portal, then Actual's OpenID button (or
// its first-run server-password page when OIDC enforcement is off), then waits
// for the server token to be written. It throws with the current URL/body when
// no token appears, so a failure is actionable rather than a blind timeout.
export async function actualLogin(
  browser: Browser,
  base: string,
  credentials: { user: string; pass: string } = { user: USER, pass: PASS },
): Promise<ActualLogin> {
  const context = await browser.newContext({
    ignoreHTTPSErrors: process.env.UMKIM_THIN_STRICT_TLS !== '1',
  });
  const page = await context.newPage();
  let loggedIn = false;
  try {
    await page.goto(base, { waitUntil: 'domcontentloaded' });
    await page.waitForTimeout(1000);
    await portalLogin(page, credentials.user, credentials.pass);

    // First run without OIDC enforcement: set a server password so the login
    // page can render. The password is test-only and not needed once OIDC is on.
    if (await page.getByRole('heading', { name: /Welcome to Actual/i }).count()) {
      const pw = page.locator('input[type=password]');
      const value = `Ci-${Math.random().toString(36).slice(2, 18)}`;
      await pw.nth(0).fill(value);
      await pw.nth(1).fill(value);
      await page.getByRole('button', { name: /^OK$/ }).click();
      await page.waitForTimeout(2000);
    }

    for (let attempt = 0; attempt < 8; attempt++) {
      // Actual's login page either offers "Start using OpenID" directly or hides
      // it behind "Select the login method". Click whichever is enabled.
      const select = page.getByRole('button', { name: /Select the login method/i }).first();
      if (await select.count()) await select.click().catch(() => undefined);
      const openid = page.getByRole('button', { name: /Start using OpenID|OpenID|Authelia/i }).first();
      if (await openid.count()) {
        if (await openid.isEnabled().catch(() => false)) {
          await openid.click().catch(() => undefined);
          await page.waitForTimeout(1500);
        }
      }
      await portalLogin(page, credentials.user, credentials.pass);
      const token = await readToken(page);
      if (token) {
        const cookies = await context.cookies(base);
        loggedIn = true;
        return {
          token,
          cookieHeader: cookies.map((c) => `${c.name}=${c.value}`).join('; '),
          context,
          page,
        };
      }
      await page.waitForTimeout(1500);
    }

    // The token is written asynchronously after the OIDC callback; poll before
    // giving up, then fail with the page state.
    const deadline = Date.now() + 60_000;
    while (Date.now() < deadline) {
      const token = await readToken(page);
      if (token) {
        const cookies = await context.cookies(base);
        loggedIn = true;
        return {
          token,
          cookieHeader: cookies.map((c) => `${c.name}=${c.value}`).join('; '),
          context,
          page,
        };
      }
      await page.waitForTimeout(1000);
    }
    const body = await page.locator('body').innerText().catch(() => '');
    throw new Error(
      `Actual login produced no sync token (url=${page.url()}): ${body.replace(/\s+/g, ' ').slice(0, 300)}`,
    );
  } finally {
    // Keep the context for the UI check; close it only when login failed.
    if (!loggedIn) await context.close();
  }
}

function fetchWithCookie(cookieHeader: string): typeof fetch {
  const original = globalThis.fetch;
  return ((input: any, init: any = {}) => {
    const headers = new Headers(init.headers ?? {});
    if (!headers.has('cookie')) headers.set('cookie', cookieHeader);
    return original(input, { ...init, headers });
  }) as typeof fetch;
}

// clientFor initializes the official client for one data directory and
// guarantees shutdown + temp-dir cleanup. The API module is a singleton, so
// callers that need two "devices" do so sequentially.
export async function clientFor<T>(
  base: string,
  login: ActualLogin,
  fn: (ctx: { actual: any; api: any; dataDir: string }) => Promise<T>,
): Promise<T> {
  const originalFetch = globalThis.fetch;
  globalThis.fetch = fetchWithCookie(login.cookieHeader);
  const dataDir = mkdtempSync(join(tmpdir(), 'umkim-actual-'));
  let actual: any;
  try {
    // Import after the fetch shim: the package captures the platform fetch.
    actual = await import('@actual-app/api');
    const api = await actual.init({ dataDir, serverURL: base, sessionToken: login.token });
    return await fn({ actual, api, dataDir });
  } finally {
    await actual?.shutdown?.().catch(() => undefined);
    globalThis.fetch = originalFetch;
    rmSync(dataDir, { recursive: true, force: true });
  }
}

export async function createBudget(
  actual: any,
  api: any,
  budgetName: string,
): Promise<any> {
  await api.send('create-budget', { budgetName });
  let budget: any;
  for (let i = 0; i < 10 && !budget; i++) {
    budget = (await actual.getBudgets()).find((b: any) => b.name === budgetName);
    if (!budget) await new Promise((r) => setTimeout(r, 500));
  }
  if (!budget) throw new Error(`create-budget did not list ${budgetName}`);
  await api.send('upload-budget');
  await actual.sync().catch(() => undefined);
  return budget;
}

export async function deleteBudget(api: any, budget: any): Promise<void> {
  await api
    .send('delete-budget', { id: budget.id, cloudFileId: budget.cloudFileId })
    .catch(() => undefined);
}

export async function remoteFile(api: any, budget: any): Promise<any> {
  const files = (await api.send('get-remote-files')) ?? [];
  return files.find(
    (f: any) =>
      f.fileId === budget.cloudFileId ||
      f.cloudFileId === budget.cloudFileId ||
      f.name === budget.name,
  );
}
