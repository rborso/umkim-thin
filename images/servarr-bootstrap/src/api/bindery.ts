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

interface MetadataProfileRow {
  id: number;
  name?: string;
  minPopularity?: number;
  minPages?: number;
  minEditionCount?: number;
  skipMissingDate?: boolean;
  skipMissingIsbn?: boolean;
  skipPartBooks?: boolean;
  allowedLanguages?: string;
  unknownLanguageBehavior?: string;
}

interface QualityItemRow {
  quality: string;
  allowed: boolean;
}

interface QualityProfileRow {
  id: number;
  name?: string;
  items?: QualityItemRow[];
  cutoff?: string;
  upgradeAllowed?: boolean;
  preferredNarrators?: string[];
  editionPreference?: string;
}

// ISO 639-1 -> 639-2 codes, the stored form Bindery's language filter uses.
// Mirrors the console language set in arr-profiles.ts, so any language the
// operator can pick for the stack can be wired here too.
const LANGUAGE_CODES_3: Record<string, string> = {
  ar: 'ara', cs: 'ces', da: 'dan', de: 'deu', el: 'ell', en: 'eng', es: 'spa',
  fi: 'fin', fr: 'fra', he: 'heb', hu: 'hun', it: 'ita', ja: 'jpn', ko: 'kor',
  nl: 'nld', no: 'nor', pl: 'pol', pt: 'por', ro: 'ron', ru: 'rus', sk: 'slk',
  sv: 'swe', tr: 'tur', uk: 'ukr', zh: 'zho',
};

// Ebook format preference, best first. PDF (OCR scans parse as pdf too) stays
// allowed but last: automatic search ranks it below every other format, so
// it is grabbed only when no better-ranked release is on offer.
const EBOOK_FORMAT_ORDER = ['epub', 'azw3', 'mobi', 'azw', 'pdf'];
const AUDIO_FORMATS = new Set(['flac', 'm4b', 'm4a', 'mp3', 'ogg']);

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

  await ensureBinderyProfiles(base, headers, config);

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

// Language filter + ebook format ranking, the Bindery counterpart of the
// Seerr/Arr profile wiring (original language, preferred-language quality
// profile). Everything derives from the stack's configured media language,
// so the filter follows whatever the operator selected at install time:
//
//   - the default metadata profile allows only that language (catalogue
//     sync skips other-language books, search filters their releases out,
//     and the import check refuses their files);
//   - search.preferredLanguage ranks that language's releases first;
//   - the E-Book quality profile prefers EPUB and ranks PDF last (still
//     allowed), and becomes the default for newly added authors.
async function ensureBinderyProfiles(
  base: string,
  headers: Record<string, string>,
  config: BootstrapConfig,
): Promise<void> {
  const lang2 = config.defaultMediaLanguage.toLowerCase().split('-')[0];
  const lang3 = LANGUAGE_CODES_3[lang2] ?? (lang2.length === 3 ? lang2 : '');

  if (lang3) {
    const profiles = await httpJson<MetadataProfileRow[]>('GET', `${base}/api/v1/metadataprofile`, {
      headers,
    });
    const profile = [...profiles].sort((a, b) => a.id - b.id)[0];
    if (profile && profile.allowedLanguages !== lang3) {
      await httpJson('PUT', `${base}/api/v1/metadataprofile/${profile.id}`, {
        headers,
        body: {
          name: profile.name,
          minPopularity: profile.minPopularity,
          minPages: profile.minPages,
          minEditionCount: profile.minEditionCount,
          skipMissingDate: profile.skipMissingDate,
          skipMissingIsbn: profile.skipMissingIsbn,
          skipPartBooks: profile.skipPartBooks,
          allowedLanguages: lang3,
          unknownLanguageBehavior: profile.unknownLanguageBehavior,
        },
      });
      console.log(
        `==> Bindery: metadata profile "${profile.name ?? profile.id}" allows only ${lang3} (${lang2})`,
      );
    } else if (profile) {
      console.log(`==> Bindery: metadata profile already allows only ${lang3} (${lang2})`);
    }
    await httpJson('PUT', `${base}/api/v1/setting/search.preferredLanguage`, {
      headers,
      body: { value: lang3 },
    });
  } else {
    console.log(
      `WARN: Bindery: media language "${config.defaultMediaLanguage}" has no known ISO code; ` +
        'language filter left unchanged',
    );
  }

  const ebookItems = EBOOK_FORMAT_ORDER.map((quality) => ({ quality, allowed: true }));
  const raw = await httpJson<QualityProfileRow[] | { items?: QualityProfileRow[] }>(
    'GET',
    `${base}/api/v1/qualityprofile`,
    { headers },
  );
  const profiles = Array.isArray(raw) ? raw : (raw.items ?? []);
  let ebook = profiles.find((p) => p.name === 'E-Book');
  if (!ebook) {
    ebook = await httpJson<QualityProfileRow>('POST', `${base}/api/v1/qualityprofile`, {
      headers,
      body: { name: 'E-Book', items: ebookItems, cutoff: 'epub', upgradeAllowed: false },
    });
    console.log('==> Bindery: created E-Book quality profile (EPUB first, PDF last)');
  } else {
    const audioItems = (ebook.items ?? []).filter((item) => AUDIO_FORMATS.has(item.quality));
    const items = [...ebookItems, ...audioItems];
    if (JSON.stringify(items) !== JSON.stringify(ebook.items ?? [])) {
      await httpJson('PUT', `${base}/api/v1/qualityprofile/${ebook.id}`, {
        headers,
        body: {
          name: ebook.name,
          items,
          cutoff: ebook.cutoff || 'epub',
          upgradeAllowed: ebook.upgradeAllowed ?? false,
          preferredNarrators: ebook.preferredNarrators ?? [],
          editionPreference: ebook.editionPreference ?? '',
        },
      });
      console.log('==> Bindery: E-Book quality profile prefers EPUB, PDF only as last resort');
    } else {
      console.log('==> Bindery: E-Book quality profile already EPUB-first, PDF-last');
    }
  }

  await httpJson('PUT', `${base}/api/v1/setting/author.default_quality_profile_id`, {
    headers,
    body: { value: String(ebook.id) },
  });
  try {
    const assigned = await httpJson<{ updated?: number }>(
      'POST',
      `${base}/api/v1/authors/without-quality-profile`,
      { headers, body: { qualityProfileId: ebook.id } },
    );
    if (assigned.updated) {
      console.log(`==> Bindery: gave ${assigned.updated} author(s) without a profile the E-Book profile`);
    }
  } catch (error) {
    console.log(
      `WARN: Bindery: assigning the E-Book profile to profile-less authors failed (${error instanceof Error ? error.message : error})`,
    );
  }
}
