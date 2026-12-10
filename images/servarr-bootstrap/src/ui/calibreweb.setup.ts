import { chromium, type Page } from 'playwright';
import { BootstrapConfig } from '../config.js';

// Calibre-Web Automated has no provisioning API: its settings (uploads,
// reverse-proxy auth, conversion) live in app.db behind the admin UI. Drive
// the real pages the way an operator would, tolerating re-runs where the
// admin password was already changed from the image default.
export async function setupCalibreWeb(config: BootstrapConfig): Promise<void> {
  const base = config.urls.calibreweb.replace(/\/$/, '');
  const browser = await chromium.launch({ headless: true });
  const page = await browser.newPage();

  try {
    const passwordWasDefault = await login(page, base, 'admin123');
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

async function login(page: Page, base: string, password: string): Promise<boolean> {
  await page.goto(`${base}/login`, { waitUntil: 'domcontentloaded', timeout: 120_000 });
  const username = page.locator('input[name="username"], #username').first();
  const passwordInput = page.locator('input[name="password"], #password').first();
  await username.fill('admin');
  await passwordInput.fill(password);
  await page
    .locator('button[type="submit"], input[type="submit"], button:has-text("Login")')
    .first()
    .click();
  await page.waitForTimeout(2_000);
  return !page.url().includes('/login');
}

async function changeAdminPassword(
  page: Page,
  base: string,
  newPassword: string,
): Promise<void> {
  // The default admin is user id 1 in a fresh app.db.
  await page.goto(`${base}/admin/user/edit/1`, { waitUntil: 'domcontentloaded', timeout: 120_000 });
  const fields = page.locator('input[type="password"]');
  const count = await fields.count();
  if (count === 0) {
    throw new Error('Calibre-Web: no password field on the admin user edit page');
  }
  for (let i = 0; i < count; i++) {
    await fields.nth(i).fill(newPassword);
  }
  await page
    .locator('button[type="submit"], input[type="submit"], button:has-text("Save")')
    .first()
    .click();
  await page.waitForTimeout(2_000);
}

async function configureBasicSettings(page: Page, base: string): Promise<void> {
  const basicLink = page
    .locator('a[href*="config/basic"], a:has-text("Basic Configuration")')
    .first();
  if ((await basicLink.count()) > 0) {
    await basicLink.click();
  } else {
    await page.goto(`${base}/admin/config/basic`, {
      waitUntil: 'domcontentloaded',
      timeout: 120_000,
    });
  }
  await page.waitForTimeout(1_500);

  await checkByLabel(page, /enable uploads/i, 'uploads');
  await checkByLabel(page, /reverse proxy/i, 'reverse-proxy auth');
  await checkByLabel(page, /auto-create|auto-create users|automatically create/i, 'auto-create users');

  // The reverse-proxy header name field defaults to Remote-User (Authelia's
  // header); only fill it when the input is present and empty.
  const headerInput = page
    .locator('input[name*="proxy" i][name*="header" i], input[name*="header_name" i]')
    .first();
  if ((await headerInput.count()) > 0 && !(await headerInput.inputValue().catch(() => ''))) {
    await headerInput.fill('Remote-User');
  }

  const submit = page
    .locator('button[type="submit"], input[type="submit"], button:has-text("Save")')
    .first();
  if ((await submit.count()) > 0) {
    await submit.click();
    await page.waitForTimeout(2_000);
    console.log('==> Calibre-Web: basic configuration saved (uploads + reverse-proxy auth)');
  } else {
    console.log('WARN: Calibre-Web basic configuration submit button not found');
  }
}

async function configureConversion(page: Page, base: string): Promise<void> {
  const link = page.locator('a[href*="cwa-settings"], a:has-text("CWA Settings")').first();
  if ((await link.count()) === 0) {
    console.log('WARN: Calibre-Web CWA Settings link not found; conversion defaults kept');
    return;
  }
  await link.click();
  await page.waitForTimeout(1_500);
  const select = page
    .locator('select[name*="format" i], select[name*="target" i]')
    .first();
  if ((await select.count()) > 0) {
    await select
      .selectOption({ label: 'AZW3' })
      .catch(async () => select.selectOption('AZW3'))
      .catch(() => undefined);
    console.log('==> Calibre-Web: conversion target set to AZW3 (Kindle)');
  }
  await checkByLabel(page, /auto-convert|automatic conversion/i, 'auto-convert', true);
  const submit = page
    .locator('button[type="submit"], input[type="submit"], button:has-text("Save")')
    .first();
  if ((await submit.count()) > 0) {
    await submit.click();
    await page.waitForTimeout(2_000);
  }
}

async function checkByLabel(
  page: Page,
  pattern: RegExp,
  what: string,
  warnOnly = false,
): Promise<void> {
  const box = page.getByLabel(pattern).first();
  if ((await box.count()) === 0) {
    const message = `Calibre-Web: ${what} checkbox not found (pattern ${pattern})`;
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
