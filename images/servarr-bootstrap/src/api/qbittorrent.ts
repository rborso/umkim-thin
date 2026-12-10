import { BootstrapConfig } from '../config.js';
import { http, httpJson } from '../lib/http.js';
import { hostnameFromServiceUrl } from '../lib/service-url.js';

export async function configureQBittorrent(config: BootstrapConfig): Promise<void> {
  const base = config.urls.qBittorrent.replace(/\/$/, '');
  await login(base, config.qbtUsername, config.qbtPassword);

  const prefs = await httpJson<Record<string, unknown>>(
    'GET',
    `${base}/api/v2/app/preferences`,
    { headers: authHeaders() },
  );

  const savePath = String(prefs.save_path ?? '');
  const limits = config.qbtLimits;
  const updatedPrefs = {
    ...prefs,
    save_path: '/media/downloads',
    temp_path_enabled: false,
    bypass_local_auth: true,
    bypass_auth_subnet_whitelist_enabled: true,
    bypass_auth_subnet_whitelist: '172.16.0.0/12',
    // Connection limits. Queueing has to be on for these to mean anything;
    // with it off every torrent is active and the limits are ignored.
    queueing_enabled: true,
    max_active_torrents: limits.maxActiveTorrents,
    max_active_downloads: limits.maxActiveDownloads,
    max_active_uploads: limits.maxActiveUploads,
    dont_count_slow_torrents: limits.dontCountSlowTorrents,
  };

  // Compare every value this function owns, not just the save path: a stack
  // installed before the limits existed has the old 5/6/3 defaults written to
  // its config, and "already configured" would then leave it wedged.
  // Number() because qBittorrent has returned these as both numbers and
  // strings; a strict !== would then re-apply the settings on every run.
  const differs = (actual: unknown, wanted: unknown): boolean => {
    if (typeof wanted === 'number') {
      return Number(actual) !== wanted;
    }
    if (typeof wanted === 'boolean') {
      // qBittorrent serializes booleans as JSON true/false, but an older
      // build can hand back "true"/"false"; compare on the boolean meaning so
      // a matching value does not trigger a write on every bootstrap run.
      const text = typeof actual === 'string' ? actual.trim().toLowerCase() : actual;
      return (text === 'true' ? true : text === 'false' ? false : text) !== wanted;
    }
    return actual !== wanted;
  };
  const stale =
    savePath !== '/media/downloads' ||
    !prefs.bypass_local_auth ||
    differs(prefs.max_active_torrents, limits.maxActiveTorrents) ||
    differs(prefs.max_active_downloads, limits.maxActiveDownloads) ||
    differs(prefs.max_active_uploads, limits.maxActiveUploads) ||
    differs(prefs.dont_count_slow_torrents, limits.dontCountSlowTorrents) ||
    differs(prefs.queueing_enabled, true);

  if (stale) {
    const response = await http('POST', `${base}/api/v2/app/setPreferences`, {
      headers: authHeaders(),
      form: {
        json: JSON.stringify(updatedPrefs),
      },
    });
    if (!response.ok) {
      const body = await response.text();
      throw new Error(`qBittorrent setPreferences failed: HTTP ${response.status} ${body}`);
    }
    console.log(
      '==> qBittorrent: updated preferences (save path / auth bypass / limits ' +
        `${limits.maxActiveTorrents} total, ${limits.maxActiveDownloads} down, ` +
        `${limits.maxActiveUploads} up)`,
    );
  } else {
    console.log('==> qBittorrent: preferences already configured');
  }

  const categories = await httpJson<Record<string, unknown>>(
    'GET',
    `${base}/api/v2/torrents/categories`,
    { headers: authHeaders() },
  );
  const categoryNames = new Set(Object.keys(categories));
  const wantedCategories = ['prowlarr', 'tv', 'movies', ...(config.components.bindery ? ['books'] : [])];
  for (const category of wantedCategories) {
    if (!categoryNames.has(category)) {
      await http('POST', `${base}/api/v2/torrents/createCategory`, {
        headers: authHeaders(),
        form: { category, savePath: '/media/downloads' },
      });
      console.log(`==> qBittorrent: created category ${category}`);
    }
  }
}

let cookie = '';

async function login(base: string, username: string, password: string): Promise<void> {
  const response = await http('POST', `${base}/api/v2/auth/login`, {
    form: { username, password },
  });
  const text = await response.text();
  if (!response.ok || text === 'Fails.') {
    throw new Error(`qBittorrent login failed: HTTP ${response.status} ${text}`);
  }
  if (response.status !== 200 && response.status !== 204) {
    throw new Error(`qBittorrent login failed: HTTP ${response.status} ${text}`);
  }
  const setCookie = response.headers.getSetCookie?.() ?? [];
  if (setCookie.length > 0) {
    cookie = setCookie.map((entry) => entry.split(';')[0]).join('; ');
  } else {
    const legacy = response.headers.get('set-cookie');
    if (legacy) {
      cookie = legacy.split(';')[0] ?? '';
    }
  }
  console.log('==> qBittorrent: authenticated');
}

function authHeaders(): Record<string, string> {
  return cookie ? { Cookie: cookie } : {};
}

export function qBittorrentHostForArr(config: BootstrapConfig): string {
  return hostnameFromServiceUrl(config.urls.qBittorrent);
}
