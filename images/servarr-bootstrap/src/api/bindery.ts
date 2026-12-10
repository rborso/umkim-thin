import { BootstrapConfig } from '../config.js';
import { httpJson } from '../lib/http.js';

interface BinderyStatus {
  setupRequired?: boolean;
}

interface NamedRow {
  id?: number;
  name?: string;
  url?: string;
  type?: string;
}

// Bindery's CWA mirror target: Bindery copies every imported ebook into this
// folder (on the shared media volume); Calibre-Web Automated watches the same
// directory as its ingest folder and converts + files it into the library.
const CWA_INGEST_PATH = '/media/books-ingest';

export async function configureBindery(
  config: BootstrapConfig,
  prowlarrApiKey: string | undefined,
): Promise<void> {
  const base = config.urls.bindery.replace(/\/$/, '');

  if (!config.apiKeys.bindery) {
    throw new Error(
      'Bindery: BINDERY_API_KEY is empty — the chart seeds it from the api-keys Secret; ' +
        'without it the bootstrap cannot authenticate',
    );
  }
  const headers = { 'X-Api-Key': config.apiKeys.bindery };

  // First-run admin. The instance API key (seeded by the chart) already acts as
  // administrator, but creating the account keeps the web UI usable before
  // proxy auth is switched on below.
  const status = await httpJson<BinderyStatus>('GET', `${base}/api/v1/auth/status`, {});
  if (status.setupRequired) {
    await httpJson('POST', `${base}/api/v1/auth/setup`, {
      headers: { 'Content-Type': 'application/json' },
      body: { username: config.servarrUsername, password: config.servarrPassword },
    });
    console.log('==> Bindery: first-run admin created');
  }

  // Portal proxy auth: Traefik's forward-auth stamps Remote-User and Bindery
  // auto-provisions an account per directory user. BINDERY_TRUSTED_PROXY (set
  // by the chart from the catalog) restricts that to requests via Traefik.
  await httpJson('PUT', `${base}/api/v1/auth/mode`, {
    headers,
    body: { mode: 'proxy' },
  });
  console.log('==> Bindery: auth mode set to proxy (Remote-User)');

  if (prowlarrApiKey) {
    await ensureProwlarrServer(base, headers, config, prowlarrApiKey);
  }

  await ensureQBittorrentClient(base, headers, config);

  await httpJson('PUT', `${base}/api/v1/setting/cwa.ingest_path`, {
    headers,
    body: { value: CWA_INGEST_PATH },
  });
  console.log(`==> Bindery: CWA ingest mirror set to ${CWA_INGEST_PATH}`);
}

async function ensureProwlarrServer(
  base: string,
  headers: Record<string, string>,
  config: BootstrapConfig,
  prowlarrApiKey: string,
): Promise<void> {
  const servers = await httpJson<NamedRow[]>('GET', `${base}/api/v1/prowlarr`, { headers });
  let server = servers.find((s) => (s.url ?? '').includes('prowlarr'));
  if (!server) {
    server = await httpJson<NamedRow>('POST', `${base}/api/v1/prowlarr`, {
      headers,
      body: {
        name: 'Prowlarr',
        url: config.urls.prowlarr.replace(/\/$/, ''),
        apiKey: prowlarrApiKey,
      },
    });
    console.log('==> Bindery: registered Prowlarr server');
  }
  if (server?.id) {
    try {
      await httpJson('POST', `${base}/api/v1/prowlarr/${server.id}/sync`, { headers });
      console.log('==> Bindery: synced indexers from Prowlarr');
    } catch (error) {
      // Indexers are added in Prowlarr by the operator; an empty Prowlarr (or
      // one still starting) must not fail the whole bootstrap.
      console.log(
        `WARN: Bindery Prowlarr sync failed (${error instanceof Error ? error.message : error}); ` +
          'indexers can be synced later from Bindery Settings',
      );
    }
  }
}

async function ensureQBittorrentClient(
  base: string,
  headers: Record<string, string>,
  config: BootstrapConfig,
): Promise<void> {
  const clients = await httpJson<NamedRow[]>('GET', `${base}/api/v1/downloadclient`, { headers });
  if (clients.some((c) => c.type === 'qbittorrent')) {
    console.log('==> Bindery: qBittorrent download client already exists');
    return;
  }
  await httpJson('POST', `${base}/api/v1/downloadclient`, {
    headers,
    body: {
      name: 'qBittorrent (books)',
      type: 'qbittorrent',
      host: 'qbittorrent',
      port: 8080,
      useSsl: false,
      username: config.qbtUsername,
      password: config.qbtPassword,
      category: 'books',
      enabled: true,
    },
  });
  console.log('==> Bindery: added qBittorrent download client (category books)');
}
