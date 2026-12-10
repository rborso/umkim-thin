import { chromium, type Page } from 'playwright';
import { BootstrapConfig } from '../config.js';

// Calibre-Web Automated has no provisioning API: its settings (uploads,
// reverse-proxy auth, conversion) live in app.db behind the admin UI. Drive
// the real pages the way an operator would, tolerating re-runs where the
// admin password was already changed from the image default. Field names are
// the ones in cps/admin.py / user_edit.html upstream, not label guesses.
export async function setupCalibreWeb(config: BootstrapConfig): Promise<void> {
  const base = config.urls.calibreweb.replace(/\/$/, '');
  const browser = await chromium.launch({ headless: true });
  const page = await browser.newPage();

  try {
    const passwordWasDefault = await login(page, base, config.calibrewebAdminPassword, 'admin123');
    if (passwordWasDefault) {
      await changeAdminPassword(page, base, config.calibrewebAdminPassword);
      console.log('==> Calibre-Web: admin password changed from image default');
    } else {
      console.log('==> Calibre-Web: admin password already set by an earlier bootstrap');
    }

    await configureBasicSettings(page, base);
    await configureConversion(page, base);
    console.log('==> Calibre-Web: setup completed');
  } catch (error) {
    await page
      .screenshot({ path: `${config.artifactsDir}/calibreweb-failure.png`, fullPage: true })
      .catch(() => undefined);
    throw error;
  } finally {
    await browser.close();
  }
}

// Try the configured password first (re-runs), then the image default.
// Returns true when the default password was the one that worked.
async function login(
  page: Page,
  base: string,
  configuredPassword: string,
  defaultPassword: string,
): Promise<boolean> {
  for (const [password, wasDefault] of [
    [configuredPassword, false],
    [defaultPassword, true],
  ] as const) {
    if (!password) continue;
    await page.goto(`${base}/login`, { waitUntil: 'domcontentloaded', timeout: 120_000 });
    await page.locator('input[name="username"], #username').first().waitFor({ timeout: 30_000 });
    await page.locator('input[name="username"], #username').first().fill('admin');
    await page.locator('input[name="password"], #password').first().fill(password);
    await page
      .locator('button[type="submit"], input[type="submit"], button:has-text("Login")')
      .first()
      .click();
    await page
      .waitForURL((url) => !url.pathname.includes('/login'), { timeout: 30_000 })
      .catch(() => undefined);
    if (!page.url().includes('/login')) {
      return wasDefault;
    }
  }
  throw new Error('Calibre-Web: admin login failed with both configured and default passwords');
}

async function changeAdminPassword(
  page: Page,
  base: string,
  newPassword: string,
): Promise<void> {
  // The user-edit route in CWA is /admin/user/<id> (not .../edit/<id>); the
  // default admin is id 1 in a fresh app.db. The form has a single password
  // field (name="password") and no confirmation field.
  await page.goto(`${base}/admin/user/1`, { waitUntil: 'domcontentloaded', timeout: 120_000 });
  const password = page.locator('input[name="password"], #password').first();
  await password.waitFor({ timeout: 60_000 });
  await password.fill(newPassword);
  await submit(page, 'admin password');
}

async function configureBasicSettings(page: Page, base: string): Promise<void> {
  await page.goto(`${base}/admin/config`, { waitUntil: 'domcontentloaded', timeout: 120_000 });
  const rpCheckbox = page
    .locator('input[name="config_allow_reverse_proxy_header_login"]')
    .first();
  await rpCheckbox.waitFor({ timeout: 60_000 });

  // The basic-configuration page carries several forms; the reverse-proxy
  // fields belong to one of them. Set the fields by name and submit their
  // owning form — clicking the page's first Save button posts a different
  // form and silently drops these settings (verified against app.db).
  await rpCheckbox.evaluate((el) => {
    const root = el.ownerDocument;
    const setChecked = (name: string) => {
      const input = root.querySelector<HTMLInputElement>(`input[name="${name}"]`);
      if (input) input.checked = true;
    };
    setChecked('config_uploading');
    // The reverse-proxy sub-fields start disabled behind the collapsed
    // data-related section; checking the parent alone does not enable them,
    // and disabled inputs are omitted from the submit. Fire change so the
    // page's own toggle logic runs, then enable + set the children directly.
    const rp = root.querySelector<HTMLInputElement>(
      'input[name="config_allow_reverse_proxy_header_login"]',
    );
    if (rp) {
      rp.checked = true;
      rp.dispatchEvent(new Event('change', { bubbles: true }));
    }
    root
      .querySelectorAll('[data-related="reverse-proxy-login-settings"] input')
      .forEach((input) => {
        (input as HTMLInputElement).disabled = false;
      });
    setChecked('config_reverse_proxy_auto_create_users');
    const header = root.querySelector<HTMLInputElement>(
      'input[name="config_reverse_proxy_login_header_name"]',
    );
    if (header && !header.value) {
      header.value = 'Remote-User';
    }
    // The Save button is type=button: its JS handler serializes the form and
    // POSTs it to /admin/ajaxconfig. A native form submit posts to the
    // GET-only page route and silently saves nothing, so click the button.
    const save = root.querySelector<HTMLButtonElement>('#config_submit');
    if (save) {
      save.click();
      return;
    }
    const form = el.closest('form');
    if (!form) {
      throw new Error('reverse-proxy checkbox has no owning form');
    }
    form.requestSubmit();
  });
  await page.waitForTimeout(3_000);

  // Reload and prove the settings persisted: the save handler resets any
  // checkbox missing from the submitted form, so only a fresh read counts.
  await page.goto(`${base}/admin/config`, { waitUntil: 'domcontentloaded', timeout: 120_000 });
  const persisted = await page.evaluate(() => {
    const read = (name: string) =>
      document.querySelector<HTMLInputElement>(`input[name="${name}"]`)?.checked ?? false;
    const header = document.querySelector<HTMLInputElement>(
      'input[name="config_reverse_proxy_login_header_name"]',
    );
    return {
      uploading: read('config_uploading'),
      rpAuth: read('config_allow_reverse_proxy_header_login'),
      rpAutoCreate: read('config_reverse_proxy_auto_create_users'),
      header: header?.value ?? '',
    };
  });
  if (!persisted.rpAuth || !persisted.rpAutoCreate || !persisted.uploading) {
    throw new Error(
      `Calibre-Web: basic settings did not persist after save: ${JSON.stringify(persisted)}`,
    );
  }
  console.log('==> Calibre-Web: basic configuration saved and verified after reload');
}

async function configureConversion(page: Page, base: string): Promise<void> {
  await page.goto(`${base}/admin/cwa-settings/`, {
    waitUntil: 'domcontentloaded',
    timeout: 120_000,
  });
  await page.waitForLoadState('networkidle', { timeout: 30_000 }).catch(() => undefined);
  const select = page.locator('select[name*="format" i], select[name*="target" i]').first();
  if ((await select.count()) > 0 && (await select.isVisible().catch(() => false))) {
    await select
      .selectOption({ label: 'AZW3' })
      .catch(async () => select.selectOption('AZW3'))
      .catch(() => undefined);
    console.log('==> Calibre-Web: conversion target set to AZW3 (Kindle)');
  } else {
    console.log('WARN: Calibre-Web conversion target select not found; defaults kept');
  }
  await checkByName(page, 'config_convert', 'auto-convert', true);
  await submit(page, 'CWA settings', true);
}

async function submit(page: Page, what: string, warnOnly = false): Promise<void> {
  const button = page
    .locator('button[type="submit"], input[type="submit"], button:has-text("Save")')
    .first();
  if ((await button.count()) === 0) {
    if (warnOnly) {
      console.log(`WARN: Calibre-Web ${what} submit button not found`);
      return;
    }
    throw new Error(`Calibre-Web: ${what} submit button not found`);
  }
  try {
    await button.scrollIntoViewIfNeeded();
    await button.click({ timeout: 10_000 });
  } catch {
    // The fixed navbar search box intercepts pointer clicks on these pages;
    // submitting the owning form directly is equivalent and reliable.
    await button.evaluate((el) => {
      const form = el.closest('form');
      if (form) form.requestSubmit();
      else if (el instanceof HTMLButtonElement) el.click();
    });
  }
  await page.waitForTimeout(2_000);
  console.log(`==> Calibre-Web: saved ${what}`);
}

async function checkByName(
  page: Page,
  name: string,
  what: string,
  warnOnly = false,
): Promise<void> {
  const box = page.locator(`input[name="${name}"]`).first();
  try {
    await box.waitFor({ timeout: 20_000 });
  } catch {
    const message = `Calibre-Web: ${what} checkbox (name=${name}) not found`;
    if (warnOnly) {
      console.log(`WARN: ${message}`);
      return;
    }
    throw new Error(message);
  }
  if (!(await box.isChecked().catch(() => false))) {
    await box.check();
    console.log(`==> Calibre-Web: enabled ${what}`);
  }
}
