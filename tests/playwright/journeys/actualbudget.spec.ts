import { test, expect } from '@playwright/test';
import { installed, hostOf } from '../lib/session';
import {
  actualLogin,
  clientFor,
  createBudget,
  deleteBudget,
  remoteFile,
  type ActualLogin,
} from '../lib/actual';

// Actual Budget journeys: the browser OIDC login and the data model/sync surface
// behind the UI.
//
// A single browser login (test.beforeAll) yields the sync token and the portal
// cookie. Each test then initializes the official client in a fresh data
// directory and talks to the real sync server. Actual rate-limits repeated
// login attempts, so one login per suite is deliberate: splitting this across
// spec files made the second file fail with "Too many requests".
//
// Covers P0-03 (budget lifecycle), P0-04 (multi-device sync), P1-01 (accounts
// and balances), P1-02 (categories and budget amounts), P1-04 (schedules), and
// P2-04 (export/import). The UI budget path remains a separate planned add.

test.describe.configure({ mode: 'serial' });

test.describe('actualbudget data model', () => {
  test.skip(!installed('actualbudget'), 'actualbudget is not installed');
  const base = `https://${hostOf('actualbudget')}`;
  let login: ActualLogin;

  test.beforeAll(async ({ browser }) => {
    login = await actualLogin(browser, base);
    // The browser login is the source of the sync token; assert it once so every
    // test failure after this is about the data model, not the login.
    expect(login.token, 'the OIDC login produced a sync token').toBeTruthy();
    expect(login.cookieHeader, 'the portal session cookie').toContain('authelia_session=');
  });

  test.afterAll(async () => {
    await login?.context?.close().catch(() => undefined);
  });

  test('budgets can be created, listed and deleted @check:actualbudget_budget_lifecycle', async () => {
    test.setTimeout(120_000);
    await clientFor(base, login, async ({ actual, api }) => {
      const stamp = Date.now();
      const aName = `ci-a-${stamp}`;
      const bName = `ci-b-${stamp}`;
      const a = await createBudget(actual, api, aName);
      const b = await createBudget(actual, api, bName);
      const names = (await actual.getBudgets()).map((x: any) => x.name);
      expect(names, 'both budgets are listed').toEqual(expect.arrayContaining([aName, bName]));
      await deleteBudget(api, a);
      const after = (await actual.getBudgets()).map((x: any) => x.name);
      expect(after, 'the deleted budget is gone').not.toContain(aName);
      expect(after, 'the other budget remains').toContain(bName);
      await deleteBudget(api, b);
    });
  });

  test('accounts and transactions survive upload, re-download and balance @check:actualbudget_account_sync', async () => {
    test.setTimeout(180_000);
    let accountName = '';
    let budgetName = '';
    let groupId = '';
    await clientFor(base, login, async ({ actual, api }) => {
      const stamp = Date.now();
      budgetName = `ci-acc-${stamp}`;
      accountName = `CI Checking ${stamp}`;
      const budget = await createBudget(actual, api, budgetName);
      const accountId = await actual.createAccount({ name: accountName, type: 'checking' } as any, 100);
      await actual.addTransactions(accountId, [
        { date: '2026-02-10', amount: -2500, payee_name: 'CI Grocer', notes: `ci-${stamp}` } as any,
        { date: '2026-02-11', amount: 1000, payee_name: 'CI Refund', notes: `ci-${stamp}` } as any,
      ]);
      expect(await actual.getAccountBalance(accountId), 'balance after two entries').toBe(-1400);
      await api.send('upload-budget');
      await actual.sync().catch(() => undefined);
      const remote = await remoteFile(api, budget);
      expect(remote, 'the upload produced a remote file').toBeTruthy();
      groupId = remote.groupId ?? budget.groupId;
      expect(groupId, 'remote group id').toBeTruthy();
    });

    await clientFor(base, login, async ({ actual, api }) => {
      let last: unknown;
      for (let attempt = 0; attempt < 6; attempt++) {
        try {
          await actual.downloadBudget(groupId);
          last = undefined;
          break;
        } catch (err) {
          last = err;
          await new Promise((r) => setTimeout(r, 2000));
        }
      }
      if (last) throw last;
      const accounts = await actual.getAccounts();
      const downloaded = accounts.find((a: any) => a.name === accountName);
      expect(downloaded, 'the account came back from the server').toBeTruthy();
      const transactions = await actual.getTransactions(downloaded.id, '2026-02-01', '2026-02-28');
      expect(transactions.length, 'both transactions came back').toBe(2);
      expect(await actual.getAccountBalance(downloaded.id), 'balance survived the round trip').toBe(-1400);
      const files = (await api.send('get-remote-files')) ?? [];
      const file = files.find((f: any) => f.groupId === groupId || f.name === budgetName);
      await api.send('delete-budget', { id: file?.fileId, cloudFileId: file?.fileId }).catch(() => undefined);
    });
  });

  test('categories and month budgets persist @check:actualbudget_category_budget', async () => {
    test.setTimeout(120_000);
    await clientFor(base, login, async ({ actual, api }) => {
      const stamp = Date.now();
      const budget = await createBudget(actual, api, `ci-cat-${stamp}`);
      const groupId = await actual.createCategoryGroup({ name: `CI Group ${stamp}` } as any);
      const categoryId = await actual.createCategory({
        name: `CI Category ${stamp}`,
        group_id: groupId,
      } as any);
      const months = await actual.getBudgetMonths();
      const month = months.length ? months[months.length - 1] : new Date().toISOString().slice(0, 7);
      await actual.setBudgetAmount(month, categoryId, 4200);
      const monthData = await actual.getBudgetMonth(month);
      expect(monthData.month, 'the requested month').toBe(month);
      const group = monthData.categoryGroups.find((g: any) => g.id === groupId || g.name === `CI Group ${stamp}`);
      expect(group, 'the category group is in the month').toBeTruthy();
      const cat = (group.categories ?? []).find((c: any) => c.id === categoryId);
      expect(cat, 'the category is in the month').toBeTruthy();
      expect(Number((cat as any).budgeted ?? 0), 'the budgeted amount').toBe(4200);
      expect(Math.abs(monthData.totalBudgeted), 'the month total includes it').toBeGreaterThanOrEqual(4200);
      await deleteBudget(api, budget);
    });
  });

  test('schedules and payees round trip @check:actualbudget_schedule', async () => {
    test.setTimeout(120_000);
    await clientFor(base, login, async ({ actual, api }) => {
      const stamp = Date.now();
      const budget = await createBudget(actual, api, `ci-sch-${stamp}`);
      const accountId = await actual.createAccount({ name: `CI Sched Acct ${stamp}`, type: 'checking' } as any, 0);
      const payeeId = await actual.createPayee({ name: `CI Sched Payee ${stamp}` } as any);
      const scheduleId = await actual.createSchedule({
        name: `CI Schedule ${stamp}`,
        date: '2026-03-15',
        amount: -1500,
        amountOp: 'is',
        account: accountId,
        payee: payeeId,
        posts_transaction: false,
      } as any);
      const schedules = await actual.getSchedules();
      const created = schedules.find((s: any) => s.id === scheduleId);
      expect(created, 'the schedule is listed').toBeTruthy();
      expect(created.name, 'the schedule name').toBe(`CI Schedule ${stamp}`);
      expect(created.next_date, 'the schedule has a next date').toBeTruthy();
      await actual.deleteSchedule(scheduleId);
      await actual.deletePayee(payeeId);
      expect((await actual.getSchedules()).some((s: any) => s.id === scheduleId), 'the schedule is gone').toBe(false);
      await deleteBudget(api, budget);
    });
  });

  test('the web UI lists a budget created through the server @check:actualbudget_ui_list', async () => {
    test.setTimeout(120_000);
    const stamp = Date.now();
    const name = `ci-ui-${stamp}`;
    await clientFor(base, login, async ({ actual, api }) => {
      await createBudget(actual, api, name);
    });
    await login.page.goto(base, { waitUntil: 'domcontentloaded' });
    await expect(login.page.locator('body'), 'the budget list renders the server budget').toContainText(name, {
      timeout: 30_000,
    });
    await clientFor(base, login, async ({ api }) => {
      const files = (await api.send('get-remote-files')) ?? [];
      const file = files.find((f: any) => f.name === name);
      if (file) await api.send('delete-budget', { id: file.fileId, cloudFileId: file.fileId }).catch(() => undefined);
    });
  });

  test('exported budgets can be imported into a fresh client @check:actualbudget_export_import', async () => {
    test.setTimeout(180_000);
    let exported: Uint8Array | undefined;
    let accountName = '';
    await clientFor(base, login, async ({ actual, api }) => {
      const stamp = Date.now();
      accountName = `CI Export ${stamp}`;
      const budget = await createBudget(actual, api, `ci-exp-${stamp}`);
      await actual.createAccount({ name: accountName, type: 'checking' } as any, 250);
      exported = await actual.exportBudget();
      expect(exported?.length, 'the export has bytes').toBeGreaterThan(1000);
      await deleteBudget(api, budget);
    });

    await clientFor(base, login, async ({ actual }) => {
      await actual.importBudget(exported, { filename: 'ci-budget.zip' });
      const accounts = await actual.getAccounts();
      expect(accounts.map((a: any) => a.name), 'the imported budget has the account').toContain(accountName);
    });
  });
});
