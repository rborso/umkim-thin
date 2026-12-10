// Package app installs catalog entries onto the cluster.
//
// An install is: resolve the pinned chart (from a local mirror when the private
// registry is unreachable, otherwise the catalog's OCI ref), render the entry's
// values with the site's templating context, wire directory authentication to
// this cluster's LLDAP, run helm, and publish the route(s) as Ingresses on
// Traefik carrying the Authelia middleware.
package app

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rborso/umkim-thin/internal/catalog"
	"github.com/rborso/umkim-thin/internal/route"
	"github.com/rborso/umkim-thin/internal/update"
	"github.com/rborso/umkim-thin/internal/wg"
	"gopkg.in/yaml.v3"
)

// Config is everything the installer needs, normally from the environment so
// the same binary works for the API (systemd) and the CLI.
type Config struct {
	Kubeconfig       string
	ChartMirror      string
	RemoteDir        string
	Zone             string
	Tenant           string
	PortalHost       string
	OIDCIssuer       string
	ConfigClass      string
	MediaClass       string
	MediaAccessMode  string
	ServiceCIDR      string
	PodCIDR          string
	DNSServiceIP     string
	Middleware       string
	IdentityNS       string
	IdentityChart    string
	IdentityValues   string
	IdentityApps     string
	IdentityCerts    string
	IdentitySettings string
	AppsState        string
	OIDCHmacFile     string
	OIDCKeyFile      string
	TraefikNS        string
	TraefikSvc       string
	BindSecret       string
	BaseDN           string
	LLDAPHost        string
	LLDAPPort        int
	Helm             string
	Kubectl          string
	StateDir         string

	// Trusted access. The feature is off by default; routes only get the
	// management/VPN bypass paths when it is enabled and the catalog route opts
	// in. The CIDRs are source ranges for Traefik's ClientIP matcher, not
	// client-supplied headers.
	TrustedAccessEnabled          bool
	TrustedManagementEnabled      bool
	TrustedManagementCIDRs        []string
	TrustedManagementExcludeCIDRs []string
	VPNSubnet                     string
	VPNServerIP                   string
	WGTraefikPort                 int
	TraefikNodeIP                 string
	WGNamespace                   string
	WGVPNDNSConfigMap             string

	// ExternalProxy is true when a reverse proxy in front of the cluster
	// terminates TLS (a wildcard certificate lives there, not here). Traefik
	// then publishes plain HTTP on its "web" entrypoint and requests no ACME
	// certificates; the public URLs are still https://<host>.
	ExternalProxy bool
	// ExternalProxyAddr is the address of the TLS-terminating proxy in front
	// of Traefik. OIDC apps call the portal's public name during discovery;
	// pointing that host alias at the proxy means they see the real
	// certificate, not Traefik's self-signed default (external-proxy mode
	// leaves Traefik serving plain HTTP/default TLS).
	ExternalProxyAddr string
	// ExternalProxyTrustedIPs is the configured source list; the first entry
	// is used when ExternalProxyAddr is not set (older installs).
	ExternalProxyTrustedIPs string

	// Console and on-demand bootstrap. The console image is the source of the
	// pinned bootstrap build context, so the builder never accepts one from a
	// caller; the image is imported into the pinned node's containerd and the
	// Job runs there from the local store (no registry).
	ConsoleImage     string
	BootstrapImage   string
	BootstrapContext string
	BuilderImage     string
	BuildNamespace   string
	BootstrapNode    string
	GitSHA           string

	// Version is the running platform release, from the image
	// (/opt/umkim-thin/version) or UMKIM_THIN_VERSION. An untagged local build
	// reports "dev", and the update check stays off.
	Version string
	// HomeHost is the public host of the household home page. The chart
	// derives it from consoleHost; the console only uses it for its shortcut.
	HomeHost string
	// DirectoryURL is the public LLDAP web UI, where a directory user changes
	// their own password. The home page links to it.
	DirectoryURL string

	// Backups. The console writes one archive per run (state, seed, app
	// inventory) and asks the storage for a VolumeSnapshot per app PVC.
	// Interval 0 disables the schedule; Keep 0 keeps every archive.
	BackupDir         string
	BackupSeedDir     string
	BackupNFS         string
	BackupKeep        int
	BackupInterval    time.Duration
	BackupSnapshots   bool
	BackupCompression string
	// HA is true on a multi-node install. Together with BackupRootShared it
	// makes the console refuse a node-local backup root for a new target.
	HA               bool
	BackupRootShared bool
}

// ConfigFile is read before the environment, so CLI use on the node does not
// have to re-export anything.
const ConfigFile = "/etc/umkim-thin/config.env"

// ConfigFromEnv builds the config: the config file first, then the environment.
func ConfigFromEnv() Config {
	loadConfigFile(ConfigFile)
	zone := env("UMKIM_THIN_ZONE", "")
	stateDir := env("UMKIM_THIN_STATE_DIR", "/etc/umkim-thin")
	remoteDir := env("UMKIM_THIN_REMOTE_DIR", "/opt/umkim-thin")
	portalHost := env("UMKIM_THIN_PORTAL_HOST", "")
	if portalHost == "" && zone != "" {
		portalHost = "auth." + zone
	}
	trustedEnabled, _ := strconv.ParseBool(env("UMKIM_THIN_TRUSTED_ACCESS_ENABLED", "true"))
	// The management/LAN path needs explicit CIDRs; leave it off unless they
	// are configured, otherwise every app install fails the CIDR check.
	trustedMgmtEnabled, _ := strconv.ParseBool(env("UMKIM_THIN_TRUSTED_MANAGEMENT_ENABLED", "false"))
	return Config{
		Kubeconfig:       env("UMKIM_THIN_KUBECONFIG", "/etc/rancher/k3s/k3s.yaml"),
		ChartMirror:      env("UMKIM_THIN_CHART_MIRROR", remoteDir+"/chart-mirror"),
		RemoteDir:        remoteDir,
		Zone:             zone,
		Tenant:           env("UMKIM_THIN_TENANT", "default-tenant"),
		PortalHost:       portalHost,
		OIDCIssuer:       env("UMKIM_THIN_OIDC_ISSUER", "https://"+portalHost),
		ConfigClass:      env("UMKIM_THIN_STORAGE_CONFIG_CLASS", "local-path"),
		MediaClass:       env("UMKIM_THIN_STORAGE_MEDIA_CLASS", "umkim-thin-nfs"),
		MediaAccessMode:  env("UMKIM_THIN_STORAGE_MEDIA_ACCESS_MODE", "ReadWriteMany"),
		ServiceCIDR:      env("UMKIM_THIN_SERVICE_CIDR", "10.43.0.0/16"),
		PodCIDR:          env("UMKIM_THIN_POD_CIDR", "10.42.0.0/16"),
		DNSServiceIP:     env("UMKIM_THIN_DNS_IP", "10.43.0.10"),
		Middleware:       env("UMKIM_THIN_MIDDLEWARE", "identity-authelia@file"),
		IdentityNS:       env("UMKIM_THIN_IDENTITY_NAMESPACE", "identity"),
		IdentityChart:    env("UMKIM_THIN_IDENTITY_CHART", remoteDir+"/charts/identity"),
		IdentityValues:   env("UMKIM_THIN_IDENTITY_VALUES", stateDir+"/identity-values.yml"),
		IdentityApps:     env("UMKIM_THIN_IDENTITY_APPS", stateDir+"/identity-apps.yml"),
		IdentityCerts:    env("UMKIM_THIN_IDENTITY_CERTS", stateDir+"/identity-certs.yml"),
		IdentitySettings: env("UMKIM_THIN_IDENTITY_SETTINGS", stateDir+"/identity-settings.yml"),
		AppsState:        env("UMKIM_THIN_APPS_STATE", stateDir+"/apps-state.json"),
		OIDCHmacFile:     env("UMKIM_THIN_OIDC_HMAC", stateDir+"/authelia-oidc-hmac"),
		OIDCKeyFile:      env("UMKIM_THIN_OIDC_KEY", stateDir+"/authelia-oidc-key.pem"),
		TraefikNS:        env("UMKIM_THIN_TRAEFIK_NAMESPACE", "kube-system"),
		TraefikSvc:       env("UMKIM_THIN_TRAEFIK_SERVICE", "traefik"),
		BindSecret:       env("UMKIM_THIN_BIND_SECRET", "lldap-service-accounts"),
		BaseDN:           env("UMKIM_THIN_BASE_DN", ""),
		LLDAPHost:        env("UMKIM_THIN_LLDAP_HOST", "lldap.identity.svc.cluster.local"),
		LLDAPPort:        atoi(env("UMKIM_THIN_LLDAP_PORT", "3890")),
		Helm:             env("UMKIM_THIN_HELM", "/usr/local/bin/helm"),
		Kubectl:          env("UMKIM_THIN_KUBECTL", "/usr/local/bin/kubectl"),
		StateDir:         stateDir,

		TrustedAccessEnabled:          trustedEnabled,
		TrustedManagementEnabled:      trustedMgmtEnabled,
		TrustedManagementCIDRs:        splitList(env("UMKIM_THIN_TRUSTED_MANAGEMENT_CIDRS", "")),
		TrustedManagementExcludeCIDRs: splitList(env("UMKIM_THIN_TRUSTED_MANAGEMENT_EXCLUDE_CIDRS", "")),
		VPNSubnet:                     env("UMKIM_THIN_VPN_SUBNET", env("UMKIM_THIN_WG_SUBNET", "192.168.168.0/24")),
		VPNServerIP:                   env("UMKIM_THIN_WG_SERVER_IP", "192.168.168.1"),
		WGTraefikPort:                 atoi(env("UMKIM_THIN_WG_TRAEFIK_PORT", "30444")),
		TraefikNodeIP:                 env("UMKIM_THIN_TRAEFIK_NODE_IP", ""),
		WGNamespace:                   env("UMKIM_THIN_WG_NAMESPACE", "wireguard"),
		WGVPNDNSConfigMap:             env("UMKIM_THIN_WG_VPN_DNS_CONFIGMAP", "wireguard-vpn-dns"),
		ExternalProxy:                 boolEnv("UMKIM_THIN_EXTERNAL_PROXY", false),
		ExternalProxyAddr:             env("UMKIM_THIN_EXTERNAL_PROXY_ADDR", ""),
		ExternalProxyTrustedIPs:       env("UMKIM_THIN_EXTERNAL_PROXY_TRUSTED_IPS", ""),

		ConsoleImage:     env("UMKIM_THIN_CONSOLE_IMAGE", "localhost/umkim-thin:dev"),
		BootstrapImage:   env("UMKIM_THIN_BOOTSTRAP_IMAGE", "localhost/umkim-thin/servarr-bootstrap"),
		BootstrapContext: env("UMKIM_THIN_BOOTSTRAP_CONTEXT", "/opt/umkim-thin/bootstrap"),
		BuilderImage:     env("UMKIM_THIN_BUILDER_IMAGE", "gcr.io/kaniko-project/executor:v1.24.0-debug@sha256:2562c4fe551399514277ffff7dcca9a3b1628c4ea38cb017d7286dc6ea52f4cd"),
		BuildNamespace:   env("UMKIM_THIN_BUILD_NAMESPACE", "umkim-thin-build"),
		BootstrapNode:    env("UMKIM_THIN_BOOTSTRAP_NODE", ""),
		GitSHA:           firstNonEmpty(env("UMKIM_THIN_GIT_SHA", ""), readFileTrim("/opt/umkim-thin/git-sha")),
		Version:          firstNonEmpty(env("UMKIM_THIN_VERSION", ""), readFileTrim("/opt/umkim-thin/version")),
		HomeHost:         firstNonEmpty(env("UMKIM_THIN_HOME_HOST", ""), defaultHomeHost(zone)),
		DirectoryURL:     firstNonEmpty(env("UMKIM_THIN_LLDAP_URL", ""), defaultDirectoryURL(zone)),

		BackupDir:     env("UMKIM_THIN_BACKUP_DIR", stateDir+"/backups"),
		BackupSeedDir: env("UMKIM_THIN_SEED_DIR", "/etc/umkim-thin"),
		BackupNFS:     env("UMKIM_THIN_BACKUP_TARGET_NFS", ""),
		BackupKeep:    atoi(env("UMKIM_THIN_BACKUP_KEEP", "7")),
		// Automatic backups are opt-in. Manual backups and the Backups screen
		// work without this; set 24h (or another duration) to enable a schedule.
		BackupInterval:    duration(env("UMKIM_THIN_BACKUP_INTERVAL", "off")),
		BackupSnapshots:   boolEnv("UMKIM_THIN_BACKUP_SNAPSHOTS", true),
		BackupCompression: env("UMKIM_THIN_BACKUP_COMPRESSION", "default"),
		HA:                boolEnv("UMKIM_THIN_HA", false),
		BackupRootShared:  boolEnv("UMKIM_THIN_BACKUP_ROOT_SHARED", false),
	}
}

// defaultHomeHost mirrors the chart's derivation for the common case
// (console.<zone> -> home.<zone>). A custom consoleHost is passed in explicitly
// as UMKIM_THIN_HOME_HOST by the chart.
func defaultHomeHost(zone string) string {
	if zone == "" {
		return ""
	}
	return "home." + zone
}

// defaultDirectoryURL is the LLDAP web UI the installer publishes
// (lldap.webUIHost = lldap.<zone>). Empty without a zone, so a bare CLI run
// does not invent a URL.
func defaultDirectoryURL(zone string) string {
	if zone == "" {
		return ""
	}
	return "https://lldap." + zone
}

// HomeURL is the public address of the household home page, or "" when the
// host is unknown. The console hides its shortcut in that case.
func (c Config) HomeURL() string {
	if c.HomeHost == "" {
		return ""
	}
	return "https://" + c.HomeHost
}

// Installer performs installs against the cluster.
type Installer struct {
	cfg Config
	// stateMu serialises the read-modify-write of the app inventory and the
	// identity contributions. The console serves concurrent requests and the
	// job store starts one goroutine per install, so two installs could
	// otherwise drop each other's contribution or interleave a partial write.
	stateMu sync.Mutex
}

// New returns an installer for the given configuration.
func New(cfg Config) *Installer { return &Installer{cfg: cfg} }

// Result reports what an install did, for the CLI and the API.
type Result struct {
	Name       string   `json:"name"`
	Namespace  string   `json:"namespace"`
	Chart      string   `json:"chart"`
	AppVersion string   `json:"appVersion,omitempty"`
	HelmStatus string   `json:"helmStatus,omitempty"`
	Routes     []string `json:"routes"`
	// License and Links are filled by the console/API from the catalog entry.
	// Helm list itself does not know them.
	License *catalog.License `json:"license,omitempty"`
	Links   *catalog.Links   `json:"links,omitempty"`
}

// Options are per-install overrides; the zero value uses the site defaults.
type Options struct {
	Hosts       map[string]string // route key (or "" for a single route) -> host
	ConfigClass string            // RWO class for config/databases
	MediaClass  string            // RWX class for shared media
	// MediaAccessMode overrides the site's media access mode for this install.
	// The console sets it from the selected class (RWX when the class supports
	// it, RWO otherwise); empty keeps UMKIM_THIN_STORAGE_MEDIA_ACCESS_MODE.
	MediaAccessMode string
	Progress        func(string) // optional progress sink (async installs)

	// Namespace overrides the catalog's default namespace for a new install.
	// An existing app keeps the namespace it was installed with; moving a live
	// release is rejected rather than silently creating a second copy.
	Namespace string

	// PVCs overrides individual PersistentVolumeClaims by metadata.name. The
	// chart is rendered normally and a Helm post-renderer applies the chosen
	// class and size before Kubernetes sees the manifests.
	PVCs map[string]PVCOverride

	// Resources overrides CPU/memory requests and limits for a rendered
	// workload container. The key is the ContainerPlan.Key returned by the
	// install plan.
	Resources map[string]ContainerResources

	// Per-route exposure/certificate choices. Empty maps use the catalog
	// defaults. The key is the route key ("" for a single-route app).
	Exposure    map[string]string
	AllowLocal  map[string]bool
	Certificate map[string]string
	CertSecret  map[string]string

	// RestoreValues replaces the catalog-rendered values with the exact Helm
	// values recorded in a backup. It is how a missing app is reinstalled with
	// the credentials and storage choices it had when its data was archived.
	RestoreValues map[string]any

	// ChartVersion selects a published chart version; empty uses the catalog
	// stable default. Upgrade requires an explicit version and backup
	// confirmation unless SkipBackup is set.
	ChartVersion  string
	Upgrade       bool
	ConfirmBackup bool
	SkipBackup    bool

	// MediaLanguage and QualityCutoff are the media stack's defaults. They are
	// ignored for other apps and default to the catalog values when empty.
	MediaLanguage string
	QualityCutoff string
	// QBittorrentLimits are the media stack's qBittorrent connection limits.
	// Nil means "use the catalog/chart default"; an upgrade that omits them
	// keeps the values already stored on the release.
	QBittorrentLimits *ServarrQBittorrentLimits
	// ExtraLanguages creates optional language variants of the target quality
	// after the default stack has been installed.
	ExtraLanguages []string
	// Language is an app-level default for apps that support one. It is
	// currently used by Nextcloud and Gitea; Immich language is a per-user/
	// browser setting.
	Language string
	// OCRLanguage is Paperless's Tesseract OCR language.
	OCRLanguage string
	// AISettings is the AI stack's model/context/GPU choice. Nil means "use the
	// catalog's values". Only the ai app accepts it.
	AISettings *AISettings
	// GPUVRAMBytes is how much memory the target's card reports, used to warn
	// before a context or model choice cannot fit. 0 means unknown (no warning).
	GPUVRAMBytes int64
}

func (o Options) step(format string, a ...any) {
	if o.Progress != nil {
		o.Progress(fmt.Sprintf(format, a...))
	}
}

// siteContext is the templating context for one install: the effective hosts
// (which become {{ .host }} and the route hosts) and storage classes.
type siteContext struct {
	zone            string
	configClass     string
	mediaClass      string
	mediaAccessMode string
	// trustedProxies is the comma-separated source list header-trusting apps
	// (Bindery proxy auth) accept identity headers from; see trustedProxies().
	trustedProxies  string
	publicHosts     map[string]string // route key -> public hostname
	hosts           map[string]string // route key -> effective primary host
	vpnHosts        map[string]string // route key -> host for the VPN path
	primary         string
	exposure        map[string]string
	allowLocal      map[string]bool
	certificate     map[string]string
	certSecret      map[string]string
	trustedMgmt     map[string]bool
	trustedVPN      map[string]bool
	trustedSameHost map[string]bool
}

func (in *Installer) context(e catalog.Entry, opts Options) (siteContext, error) {
	mediaAccessMode := firstNonEmpty(opts.MediaAccessMode, in.cfg.MediaAccessMode)
	if mediaAccessMode == "" {
		mediaAccessMode = "ReadWriteMany"
	}
	switch mediaAccessMode {
	case "ReadWriteOnce", "ReadWriteMany":
	default:
		return siteContext{}, fmt.Errorf("media access mode must be ReadWriteOnce or ReadWriteMany")
	}
	// An upgrade keeps the choices the app was installed with unless the
	// operator explicitly overrides them.
	if opts.Upgrade {
		c := in.loadContributions()
		if prev, ok := c[e.Name]; ok {
			for key, rs := range prev.Routes {
				if opts.Exposure == nil {
					opts.Exposure = map[string]string{}
				}
				if _, set := opts.Exposure[key]; !set {
					opts.Exposure[key] = rs.Exposure
				}
				if opts.AllowLocal == nil {
					opts.AllowLocal = map[string]bool{}
				}
				if _, set := opts.AllowLocal[key]; !set {
					opts.AllowLocal[key] = rs.AllowLocal
				}
				if opts.Certificate == nil {
					opts.Certificate = map[string]string{}
				}
				if _, set := opts.Certificate[key]; !set {
					opts.Certificate[key] = rs.Certificate
				}
			}
		}
	}
	c := siteContext{
		zone:            in.cfg.Zone,
		configClass:     firstNonEmpty(opts.ConfigClass, in.cfg.ConfigClass),
		mediaClass:      firstNonEmpty(opts.MediaClass, in.cfg.MediaClass),
		mediaAccessMode: mediaAccessMode,
		publicHosts:     map[string]string{},
		hosts:           map[string]string{},
		vpnHosts:        map[string]string{},
		exposure:        map[string]string{},
		allowLocal:      map[string]bool{},
		certificate:     map[string]string{},
		certSecret:      map[string]string{},
		trustedMgmt:     map[string]bool{},
		trustedVPN:      map[string]bool{},
		trustedSameHost: map[string]bool{},
		trustedProxies:  in.trustedProxies(),
	}
	if in.cfg.TrustedAccessEnabled {
		if err := validateManagementCIDRs(in.cfg.TrustedManagementCIDRs); err != nil {
			return siteContext{}, err
		}
		if err := validateManagementCIDRs(in.cfg.TrustedManagementExcludeCIDRs); err != nil {
			return siteContext{}, fmt.Errorf("trusted management exclude: %w", err)
		}
		if in.cfg.VPNSubnet != "" {
			if prefix, err := netip.ParsePrefix(in.cfg.VPNSubnet); err != nil || prefix.Bits() == 0 {
				return siteContext{}, fmt.Errorf("invalid VPN subnet %q", in.cfg.VPNSubnet)
			}
		}
	}
	for _, r := range e.EffectiveRoutes() {
		exp := opts.Exposure[r.Key]
		if exp == "" {
			exp = r.DefaultExposure()
		}
		if !contains(r.AllowedExposures(), exp) {
			return siteContext{}, fmt.Errorf("%s: exposure %q is not allowed for route %q (allowed: %s)", e.Name, exp, r.Key, strings.Join(r.AllowedExposures(), ", "))
		}
		allowLocal := r.AllowsLocal()
		if v, ok := opts.AllowLocal[r.Key]; ok {
			allowLocal = v
		}
		if allowLocal && exp != "vpn" {
			return siteContext{}, fmt.Errorf("%s: allowLocal is only valid with exposure vpn", e.Name)
		}
		cert := opts.Certificate[r.Key]
		if cert == "" {
			cert = r.DefaultCertificate()
		}
		if !certificateAllowed(r, cert) {
			return siteContext{}, fmt.Errorf("%s: certificate %q is not allowed for route %q", e.Name, cert, r.Key)
		}
		if strings.HasPrefix(cert, "secret:") && strings.TrimPrefix(cert, "secret:") == "" {
			return siteContext{}, fmt.Errorf("%s: certificate secret needs a name", e.Name)
		}

		trustedMgmt := in.cfg.TrustedAccessEnabled && in.cfg.TrustedManagementEnabled && r.TrustedManagement()
		trustedVPN := in.cfg.TrustedAccessEnabled && r.TrustedVPN()
		if (trustedMgmt || trustedVPN) && (r.AppAuth == nil || r.AppAuth.Kind == "") {
			return siteContext{}, fmt.Errorf("%s: trusted access needs route appAuth.kind", e.Name)
		}
		if trustedMgmt || trustedVPN {
			switch r.AppAuth.Kind {
			case "ldap", "oidc", "local", "token":
			default:
				return siteContext{}, fmt.Errorf("%s: unknown or unsafe route appAuth.kind %q", e.Name, r.AppAuth.Kind)
			}
		}
		if (trustedMgmt || trustedVPN) && exp == "public" {
			return siteContext{}, fmt.Errorf("%s: trusted access requires authelia or vpn exposure, not public", e.Name)
		}
		if trustedMgmt && len(in.cfg.TrustedManagementCIDRs) == 0 {
			return siteContext{}, fmt.Errorf("%s: trusted management access is enabled but no UMKIM_THIN_TRUSTED_MANAGEMENT_CIDRS are configured", e.Name)
		}
		sameHost := r.TrustedSameHost()

		publicHost := strings.ReplaceAll(r.Host, "{{ .zone }}", c.zone)
		vpnHostName := publicHost
		if r.VPNHost != "" {
			vpnHostName = strings.ReplaceAll(r.VPNHost, "{{ .zone }}", c.zone)
		} else {
			vpnHostName = vpnHost(publicHost, c.zone)
		}

		// The primary route is the public route, except for a legacy VPN-only
		// exposure where it is the .vpn.<zone> host. Trusted VPN routes default
		// to the same host as the public route.
		primary := publicHost
		if exp == "vpn" && !(trustedVPN && sameHost) {
			primary = vpnHostName
		}

		// An explicit per-key override wins. The install form's hostname (the
		// "" key) is the app's primary hostname: it applies to the first site
		// route only, so an entry's extra routes (e.g. Collabora) keep the
		// hostnames their catalog declares.
		override := ""
		if v, ok := opts.Hosts[r.Key]; ok && v != "" {
			override = v
		} else if v, ok := opts.Hosts[""]; ok && v != "" && c.primary == "" && r.Mode == "site" {
			override = v
		}
		if override != "" {
			primary = override
		}

		if trustedVPN && sameHost {
			publicHost = primary
			vpnHostName = primary
		} else if exp == "vpn" {
			// Keep the legacy behavior: a hostname override names the VPN host.
			vpnHostName = primary
			if override != "" {
				publicHost = primary
			}
		} else if override != "" {
			publicHost = primary
			if r.VPNHost != "" {
				vpnHostName = strings.ReplaceAll(r.VPNHost, "{{ .zone }}", c.zone)
			} else {
				vpnHostName = vpnHost(publicHost, c.zone)
			}
		}

		c.publicHosts[r.Key] = publicHost
		c.hosts[r.Key] = primary
		c.vpnHosts[r.Key] = vpnHostName
		c.exposure[r.Key] = exp
		c.allowLocal[r.Key] = allowLocal
		c.certificate[r.Key] = cert
		c.trustedMgmt[r.Key] = trustedMgmt
		c.trustedVPN[r.Key] = trustedVPN
		c.trustedSameHost[r.Key] = sameHost
		if strings.HasPrefix(cert, "secret:") {
			c.certSecret[r.Key] = strings.TrimPrefix(cert, "secret:")
		}
		if c.primary == "" && r.Mode == "site" && primary != "" {
			c.primary = primary
		}
	}
	return c, nil
}

func splitList(raw string) []string {
	var out []string
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func firstNonZero(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

func validateManagementCIDRs(cidrs []string) error {
	for _, raw := range cidrs {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil {
			return fmt.Errorf("invalid trusted management CIDR %q: %w", raw, err)
		}
		if prefix.Bits() == 0 {
			return fmt.Errorf("trusted management CIDR %q is too broad (refusing /0)", raw)
		}
	}
	return nil
}

// vpnHost derives a VPN-only name from the public name, e.g.
// app.example.com -> app.vpn.example.com. The public and VPN DNS zones can
// then be resolved differently without a second catalog host field.
func vpnHost(host, zone string) string {
	suffix := "." + zone
	if zone != "" && strings.HasSuffix(host, suffix) {
		return strings.TrimSuffix(host, suffix) + ".vpn." + zone
	}
	return host
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func certificateAllowed(r catalog.Route, v string) bool {
	for _, a := range r.AllowedCertificates() {
		if a == v || (a == "secret" && strings.HasPrefix(v, "secret:")) || (a == "secret:*" && strings.HasPrefix(v, "secret:")) {
			return true
		}
	}
	return false
}

// trustedProxies is the source list proxy-auth apps accept identity headers
// from: the pod CIDR, plus the node IP on single-node installs. There
// servicelb hairpins Traefik's connections back through the node address, so
// the peer Bindery sees is the node IP, not a pod IP inside the pod CIDR, and
// every proxied login is rejected as coming from an untrusted source.
func (in *Installer) trustedProxies() string {
	if in.cfg.HA {
		return in.cfg.PodCIDR
	}
	return trustedProxyList(in.cfg.PodCIDR, in.nodeInternalIP())
}

// nodeInternalIP returns the first node's InternalIP, or "" when the cluster
// cannot be queried (fresh install before the API is up, tests).
func (in *Installer) nodeInternalIP() string {
	out, err := in.run(in.cfg.Kubectl, "get", "nodes",
		"-o", `jsonpath={.items[0].status.addresses[?(@.type=="InternalIP")].address}`)
	if err != nil {
		return ""
	}
	ip := strings.TrimSpace(out)
	if _, err := netip.ParseAddr(ip); err != nil {
		return ""
	}
	return ip
}

// trustedProxyList appends the node IP as a host route unless the pod CIDR
// already covers it.
func trustedProxyList(podCIDR, nodeIP string) string {
	addr, err := netip.ParseAddr(nodeIP)
	if err != nil {
		return podCIDR
	}
	if prefix, err := netip.ParsePrefix(podCIDR); err == nil && prefix.Contains(addr) {
		return podCIDR
	}
	bits := 128
	if addr.Is4() {
		bits = 32
	}
	return podCIDR + "," + nodeIP + "/" + strconv.Itoa(bits)
}

func (in *Installer) repl(e catalog.Entry, c siteContext) map[string]string {
	trusted := c.trustedProxies
	if trusted == "" {
		trusted = in.cfg.PodCIDR
	}
	return map[string]string{
		"{{ .zone }}":                    c.zone,
		"{{ .host }}":                    c.primary,
		"{{ .vpnSubnet }}":               firstNonEmpty(in.cfg.VPNSubnet, "192.168.168.0/24"),
		"{{ .traefikPort }}":             strconv.Itoa(firstNonZero(in.cfg.WGTraefikPort, 30444)),
		"{{ .traefikNodeIP }}":           in.cfg.TraefikNodeIP,
		"{{ .release }}":                 e.Name,
		"{{ .namespace }}":               e.Namespace,
		"{{ .storage.configClass }}":     c.configClass,
		"{{ .storage.mediaClass }}":      c.mediaClass,
		"{{ .storage.mediaAccessMode }}": c.mediaAccessMode,
		"{{ .cluster.serviceCIDR }}":     in.cfg.ServiceCIDR,
		"{{ .cluster.podCIDR }}":         in.cfg.PodCIDR,
		"{{ .cluster.trustedProxies }}":  trusted,
		"{{ .cluster.dnsServiceIP }}":    in.cfg.DNSServiceIP,
	}
}

// applyRoutes publishes the primary, management and same-host VPN routes for
// one entry and removes stale bypass objects. It is shared by Install and
// ReconcileRoutes so a route-only reconcile cannot drift from a full install.
func (in *Installer) applyRoutes(e catalog.Entry, ctx siteContext, opts Options) ([]string, error) {
	externalTLS := !in.cfg.ExternalProxy
	rc := route.Context{
		Zone:                   ctx.zone,
		Release:                e.Name,
		Tenant:                 in.cfg.Tenant,
		Middleware:             in.cfg.Middleware,
		ManagementCIDRs:        in.cfg.TrustedManagementCIDRs,
		ManagementExcludeCIDRs: in.cfg.TrustedManagementExcludeCIDRs,
		VPNSubnet:              firstNonEmpty(in.cfg.VPNSubnet, "192.168.168.0/24"),
		TLS:                    &externalTLS,
	}
	var hosts []string
	for _, r := range e.EffectiveRoutes() {
		r.Host = ctx.hosts[r.Key] // effective host, tokens already resolved
		rc.Exposure = ctx.exposure[r.Key]
		rc.AllowLocal = ctx.allowLocal[r.Key]
		rc.Certificate = ctx.certificate[r.Key]
		rc.CertSecret = ctx.certSecret[r.Key]
		y, err := route.Render(e, r, rc)
		if err != nil {
			return nil, err
		}
		if y == "" {
			continue
		}
		opts.step("publishing https://%s", ctx.hosts[r.Key])
		if err := in.apply(y); err != nil {
			return nil, err
		}
		hosts = append(hosts, ctx.hosts[r.Key])

		if ctx.trustedMgmt[r.Key] {
			mgmtRoute := r
			mgmtRoute.Host = ctx.publicHosts[r.Key]
			mgmt, err := route.RenderTrustedManagement(e, mgmtRoute, rc)
			if err != nil {
				return nil, err
			}
			if mgmt != "" {
				opts.step("trusting the management network for https://%s", mgmtRoute.Host)
				if err := in.apply(mgmt); err != nil {
					return nil, err
				}
			}
		}

		if ctx.trustedVPN[r.Key] && ctx.exposure[r.Key] != "vpn" {
			vpnRoute := r
			vpnRoute.Host = ctx.vpnHosts[r.Key]
			vpnCtx := rc
			vpnCtx.Exposure = "vpn"
			vpnCtx.NameSuffix = "trusted-vpn"
			vpn, err := route.Render(e, vpnRoute, vpnCtx)
			if err != nil {
				return nil, err
			}
			if vpn != "" {
				opts.step("trusting the VPN for https://%s", vpnRoute.Host)
				if err := in.apply(vpn); err != nil {
					return nil, err
				}
			}
			// Remove the experimental websecure IngressRoute form.
			vpnName := route.ObjectNameWithSuffix(e, r, "trusted-vpn")
			_, _ = in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", e.Namespace,
				"delete", "ingressroute", vpnName, "--ignore-not-found")
		}

		// Remove a stale bypass left by an earlier enablement. This is what makes
		// turning UMKIM_THIN_TRUSTED_ACCESS_ENABLED off effective on the next
		// install, rather than leaving a live no-Authelia route behind.
		if !ctx.trustedMgmt[r.Key] {
			mgmt := route.ObjectNameWithSuffix(e, r, "trusted-management")
			_, _ = in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", e.Namespace,
				"delete", "ingressroute", mgmt, "--ignore-not-found")
		}
		if !ctx.trustedVPN[r.Key] || ctx.exposure[r.Key] == "vpn" {
			vpnName := route.ObjectNameWithSuffix(e, r, "trusted-vpn")
			_, _ = in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", e.Namespace,
				"delete", "ingressroute", vpnName, "--ignore-not-found")
			_, _ = in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", e.Namespace,
				"delete", "ingress", vpnName, "--ignore-not-found")
		}
	}
	return hosts, nil
}

// ReconcileRoutes republishes an installed app's routes without running Helm.
// It is for changing the exposure/trusted-network policy or repairing route
// objects without risking PVC or chart-value churn.
func (in *Installer) ReconcileRoutes(e catalog.Entry, opts Options) (Result, error) {
	if err := e.Validate(); err != nil {
		return Result{}, err
	}
	e.Namespace = in.installedNamespace(e.Name, e.Namespace)
	ctxOpts := opts
	ctxOpts.Upgrade = true // reuse the exposure/certificate choices on file
	ctx, err := in.context(e, ctxOpts)
	if err != nil {
		return Result{}, err
	}
	hosts, err := in.applyRoutes(e, ctx, opts)
	if err != nil {
		return Result{}, err
	}
	if err := in.saveRoutes(e, ctx); err != nil {
		return Result{}, err
	}
	if err := in.syncVPNDNS(); err != nil {
		return Result{}, err
	}
	return Result{Name: e.Name, Namespace: e.Namespace, Routes: hosts}, nil
}

// Install installs or upgrades one catalog entry with the given overrides.
func (in *Installer) Install(e catalog.Entry, opts Options) (Result, error) {
	if err := e.Validate(); err != nil {
		return Result{}, err
	}
	if err := in.resolveNamespace(&e, &opts); err != nil {
		return Result{}, err
	}
	if err := validatePVCOverrides(opts.PVCs); err != nil {
		return Result{}, err
	}
	if opts.ChartVersion != "" {
		found := false
		for _, v := range e.Chart.Versions {
			if v.Version == opts.ChartVersion {
				found = true
				break
			}
		}
		if len(e.Chart.Versions) == 0 && opts.ChartVersion != e.Chart.Version {
			return Result{}, fmt.Errorf("%s: chart version %s is not available", e.Name, opts.ChartVersion)
		}
		if len(e.Chart.Versions) > 0 && !found {
			return Result{}, fmt.Errorf("%s: chart version %s is not available", e.Name, opts.ChartVersion)
		}
		// The catalog may list a version this install has no package for. Fail with
		// that reason here; otherwise Helm is handed the chart ref (a GitHub tree
		// URL) and reports "does not appear to be a gzipped archive".
		if !in.mirrorHas(e, opts.ChartVersion) {
			return Result{}, fmt.Errorf(
				"%s: chart version %s is catalogued but not packaged in the chart mirror; "+
					"install it from a release whose mirror carries it", e.Name, opts.ChartVersion)
		}
		e.Chart.Version = opts.ChartVersion
	}
	if err := in.checkMinimumVersion(e); err != nil {
		return Result{}, err
	}
	if opts.Upgrade && opts.ChartVersion == "" {
		return Result{}, fmt.Errorf("%s: an upgrade needs an explicit --to chart version", e.Name)
	}
	if opts.Upgrade && !opts.ConfirmBackup && !opts.SkipBackup {
		return Result{}, fmt.Errorf("%s: confirm the pre-upgrade backup (or pass --skip-backup) before upgrading", e.Name)
	}
	if opts.Upgrade {
		st, err := in.Status(e.Name, &e)
		if err != nil {
			return Result{}, err
		}
		if st.Chart == "" {
			return Result{}, fmt.Errorf("%s is not installed; use app install", e.Name)
		}
		if st.Chart == e.Chart.Version {
			return Result{}, fmt.Errorf("%s is already on chart %s", e.Name, e.Chart.Version)
		}
	}
	// Run the same preflight the console exposes before Helm can create a
	// pending release. Warnings are reported but do not block; hard failures
	// (invalid quantities, impossible storage/resource requests) stop here.
	validation, err := in.Validate(e, opts)
	if err != nil {
		return Result{}, err
	}
	for _, w := range validation.Warnings {
		opts.step("preflight warning [%s]: %s", w.Scope, w.Message)
	}
	if !validation.OK {
		return Result{}, fmt.Errorf("preflight validation failed:\n%s", validation.ErrorString())
	}

	ns := e.Namespace
	ctx, err := in.context(e, opts)
	if err != nil {
		return Result{}, err
	}
	for _, r := range e.EffectiveRoutes() {
		if name := ctx.certSecret[r.Key]; name != "" {
			if _, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig,
				"-n", ns, "get", "secret", name, "-o", "name"); err != nil {
				return Result{}, fmt.Errorf("certificate secret %s/%s is missing", ns, name)
			}
		}
	}

	opts.step("creating namespace %s", ns)
	if err := in.apply(fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n", ns)); err != nil {
		return Result{}, err
	}

	// ConfigMaps are namespaced, and apps that call back into the cluster over
	// HTTPS (an OIDC issuer, for example) need the CA that signs the routes.
	// The traefik role publishes it once in kube-system; copy it here so a
	// catalog entry can mount "umkim-thin-ca" from its own namespace.
	if err := in.ensureCAConfigMap(ns, opts); err != nil {
		return Result{}, err
	}

	// The media stack's bootstrap Secret holds the app passwords the chart's
	// initContainers consume (qBittorrent in particular): create it before the
	// workload starts, or the WebUI keeps its built-in default. The chart API
	// keys are copied in after the install, when that Secret exists.
	if e.Name == ServarrApp {
		opts.step("preparing the media stack credentials")
		if err := in.EnsureServarrSecret(); err != nil {
			return Result{}, err
		}
	}

	// The WireGuard gateway needs its keypair and peer Secret before it starts.
	if proto, _ := e.Exposure["protocol"].(string); proto == "udp" {
		opts.step("preparing the WireGuard gateway")
		if err := wg.New(wg.ConfigFromEnv()).EnsureServer(); err != nil {
			return Result{}, fmt.Errorf("preparing the WireGuard gateway: %w", err)
		}
	}

	if e.Auth.LDAP {
		opts.step("wiring directory authentication")
		if err := in.applyBindSecret(e); err != nil {
			return Result{}, err
		}
	}

	values := in.renderValues(e, ctx)
	if opts.RestoreValues != nil {
		// Restore keeps the archived credentials, storage choices and app
		// settings. Site-side values (OIDC client, host aliases) are overwritten
		// below with the current platform's values.
		values = deepCopyValue(opts.RestoreValues).(map[string]any)
	}
	if opts.Language != "" {
		switch e.Name {
		case "nextcloud":
			code, err := normalizeAppLanguage(opts.Language)
			if err != nil {
				return Result{}, err
			}
			bootstrap, ok := values["bootstrap"].(map[string]any)
			if !ok {
				bootstrap = map[string]any{}
				values["bootstrap"] = bootstrap
			}
			bootstrap["language"] = code
			opts.Language = code
		case "gitea":
			langs, names, err := giteaLanguageLists(opts.Language)
			if err != nil {
				return Result{}, err
			}
			gitea, ok := values["gitea"].(map[string]any)
			if !ok {
				gitea = map[string]any{}
				values["gitea"] = gitea
			}
			i18n, ok := gitea["i18n"].(map[string]any)
			if !ok {
				i18n = map[string]any{}
				gitea["i18n"] = i18n
			}
			i18n["languages"] = langs
			i18n["names"] = names
		default:
			return Result{}, fmt.Errorf("%s does not support an install-time language", e.Name)
		}
	}
	if opts.OCRLanguage != "" {
		if e.Name != "paperless" {
			return Result{}, fmt.Errorf("%s does not support an OCR language", e.Name)
		}
		code, err := normalizeOCRLanguage(opts.OCRLanguage)
		if err != nil {
			return Result{}, err
		}
		values["ocrLanguage"] = code
		values["ocrLanguages"] = code
		opts.OCRLanguage = code
	}
	// The AI stack's model, context and GPU choice. Applied as a complete backend
	// entry (see ai_settings.go): a partial one would drop the models list, which
	// is how a stack once came up answering for nothing.
	if opts.AISettings != nil {
		merged, err := in.mergeAISettings(e, ctx, values, opts)
		if err != nil {
			return Result{}, err
		}
		values = merged
	}
	// Preserve a bound PVC's immutable fields on any upgrade *or reinstall*. A
	// plain `app install` against an existing release is a reinstall (the
	// documented path after an uninstall that kept the data), and Helm would
	// otherwise try to change storageClassName/accessMode on the kept claim and
	// fail. Runs whether or not the caller set Upgrade.
	if err := in.preserveImmutableStorage(e.Name, e.Namespace, values); err != nil {
		return Result{}, err
	}
	if e.Name == ServarrApp {
		// Upgrades keep the operator's current media defaults unless the caller
		// explicitly overrides them. A fresh install starts from the catalog.
		if opts.Upgrade {
			current, err := in.ServarrSettings()
			if err != nil {
				return Result{}, err
			}
			if opts.MediaLanguage == "" {
				opts.MediaLanguage = current.MediaLanguage
			}
			if opts.QualityCutoff == "" {
				opts.QualityCutoff = current.QualityCutoff
			}
			if opts.QBittorrentLimits == nil {
				opts.QBittorrentLimits = current.QBittorrentLimits
			}
		} else if bootstrap, ok := values["bootstrap"].(map[string]any); ok {
			if opts.MediaLanguage == "" {
				if v, ok := bootstrap["mediaLanguage"].(string); ok {
					opts.MediaLanguage = v
				}
			}
			if opts.QualityCutoff == "" {
				if v, ok := bootstrap["qualityCutoff"].(string); ok {
					opts.QualityCutoff = v
				}
			}
			if opts.QBittorrentLimits == nil {
				if raw, ok := bootstrap["qbittorrentLimits"].(map[string]any); ok {
					limits := DefaultServarrQBittorrentLimits()
					if v, ok := numberValue(raw["maxActiveTorrents"]); ok {
						limits.MaxActiveTorrents = v
					}
					if v, ok := numberValue(raw["maxActiveDownloads"]); ok {
						limits.MaxActiveDownloads = v
					}
					if v, ok := numberValue(raw["maxActiveUploads"]); ok {
						limits.MaxActiveUploads = v
					}
					if v, ok := raw["dontCountSlowTorrents"].(bool); ok {
						limits.DontCountSlowTorrents = v
					}
					opts.QBittorrentLimits = &limits
				}
			}
		}
		settings, err := NormalizeServarrSettings(ServarrSettings{
			MediaLanguage:     opts.MediaLanguage,
			QualityCutoff:     opts.QualityCutoff,
			QBittorrentLimits: opts.QBittorrentLimits,
		})
		if err != nil {
			return Result{}, err
		}
		opts.MediaLanguage = settings.MediaLanguage
		opts.QualityCutoff = settings.QualityCutoff
		opts.QBittorrentLimits = settings.QBittorrentLimits
		set(values, "bootstrap.mediaLanguage", settings.MediaLanguage)
		set(values, "bootstrap.qualityCutoff", settings.QualityCutoff)
		if l := settings.QBittorrentLimits; l != nil {
			set(values, "bootstrap.qbittorrentLimits", map[string]any{
				"maxActiveTorrents":     l.MaxActiveTorrents,
				"maxActiveDownloads":    l.MaxActiveDownloads,
				"maxActiveUploads":      l.MaxActiveUploads,
				"dontCountSlowTorrents": l.DontCountSlowTorrents,
			})
		}
		if opts.Upgrade {
			// Books are opt-in Helm values, not catalog defaults: keep the
			// live toggles, or a console upgrade silently disables them.
			in.preserveServarrBooks(values, opts.step)
		}
	}
	if e.Auth.LDAP {
		set(values, "auth.ldap", map[string]any{
			"enabled": true,
			"host":    in.cfg.LLDAPHost,
			"port":    in.cfg.LLDAPPort,
			"bindDn":  "uid=svc-bind,ou=people," + in.cfg.BaseDN,
			// Charts name the search base differently: Gitea uses
			// userSearchBase, Nextcloud baseDn, Jellyfin accepts either. Set all
			// of them from the site's directory or a new install silently falls
			// back to the chart's example base (the bind still succeeds, so it
			// looks like a wrong password).
			"userSearchBase":    "ou=people," + in.cfg.BaseDN,
			"baseDn":            "ou=people," + in.cfg.BaseDN,
			"groupBaseDn":       "ou=groups," + in.cfg.BaseDN,
			"existingSecret":    e.Name + "-lldap-bind",
			"existingSecretKey": "LLDAP_LDAP_USER_PASS",
		})
	}

	// OIDC clients and public-path bypass rules live in the identity release;
	// sync them before installing the app so its SSO settings are valid.
	if e.Auth.Kind == "oidc" || len(in.publicPathsFor(e, ctx)) > 0 {
		opts.step("updating the identity release (SSO / public paths)")
	}
	if _, err := in.prepare(e, values, ctx); err != nil {
		return Result{}, err
	}
	// Let the app reach its own public URL (and the portal for OIDC) inside the
	// cluster; we do not use the charts' own Ingress, so we set this ourselves.
	in.applyHostAliases(e, values, ctx)

	raw, err := yaml.Marshal(values)
	if err != nil {
		return Result{}, err
	}
	valuesDir := filepath.Join(in.cfg.StateDir, "apps")
	if err := os.MkdirAll(valuesDir, 0o755); err != nil {
		return Result{}, err
	}
	valuesFile := filepath.Join(valuesDir, e.Name+"-values.yaml")
	// Keep the last successful values in place until Helm succeeds. A failed
	// upgrade used to overwrite this file before Helm rolled back, which made
	// the next attempt unable to recover immutable PVC storage classes.
	tmpValues, err := os.CreateTemp(valuesDir, "."+e.Name+"-values-*.yaml")
	if err != nil {
		return Result{}, err
	}
	tmpValuesName := tmpValues.Name()
	defer os.Remove(tmpValuesName)
	if _, err := tmpValues.Write(raw); err != nil {
		tmpValues.Close()
		return Result{}, err
	}
	if err := tmpValues.Chmod(0o600); err != nil {
		tmpValues.Close()
		return Result{}, err
	}
	if err := tmpValues.Close(); err != nil {
		return Result{}, err
	}

	chart := in.chartRef(e)
	action := "installing"
	if opts.Upgrade {
		action = "upgrading"
	}
	postRenderer, cleanupPostRenderer, err := in.storagePostRenderer(opts.PVCs, opts.Resources)
	if err != nil {
		return Result{}, err
	}
	defer cleanupPostRenderer()
	opts.step("%s chart %s (%s)", action, e.Chart.Version, filepath.Base(chart))
	args := []string{"upgrade", "--install", e.Name, chart,
		"--namespace", ns, "--create-namespace",
		"--kubeconfig", in.cfg.Kubeconfig,
		"--values", tmpValuesName,
		"--atomic", "--cleanup-on-fail",
		"--wait", "--timeout", "15m"}
	if postRenderer != "" {
		args = append(args, "--post-renderer", postRenderer)
	}
	if strings.HasPrefix(chart, "oci://") {
		args = append(args, "--version", e.Chart.Version)
	}
	if out, err := in.runStream(in.cfg.Helm, args, opts.Progress); err != nil {
		return Result{}, fmt.Errorf("helm: %w\n%s", err, out)
	}
	if err := os.Rename(tmpValuesName, valuesFile); err != nil {
		return Result{}, fmt.Errorf("keeping the rendered values for %s: %w", e.Name, err)
	}
	if err := in.saveInstalledNamespace(e.Name, e.Namespace); err != nil {
		return Result{}, err
	}

	hosts, err := in.applyRoutes(e, ctx, opts)
	if err != nil {
		return Result{}, err
	}

	if e.Name == ServarrApp {
		// Now the chart-owned API keys exist; the bootstrap Job reads them from
		// the same Secret.
		if err := in.EnsureServarrSecret(); err != nil {
			return Result{}, err
		}
	}
	if err := in.saveRoutes(e, ctx); err != nil {
		return Result{}, err
	}
	if err := in.syncVPNDNS(); err != nil {
		return Result{}, err
	}

	appVersion := ""
	for _, v := range e.Chart.Versions {
		if v.Version == e.Chart.Version {
			appVersion = v.AppVersion
		}
	}
	return Result{Name: e.Name, Namespace: ns, Chart: e.Chart.Version, AppVersion: appVersion, Routes: hosts}, nil
}

// StorageClass is what the console needs to pick a class: the name, whether
// the cluster marks it default, and the access modes we can vouch for.
//
// Kubernetes does not declare access modes on a StorageClass (they are a PVC
// property), so this is a best-effort answer. An explicit platform mapping wins,
// then the conventions for classes this platform creates (an NFS class is RWX
// even if a particular PVC asked for RWO), then modes observed on bound
// PersistentVolumes for unknown classes. An empty list means "unknown", and the
// console warns rather than inventing a guarantee.
type StorageClass struct {
	Name           string   `json:"name"`
	Default        bool     `json:"default"`
	Provisioner    string   `json:"provisioner,omitempty"`
	AllowExpansion bool     `json:"allowExpansion"`
	AccessModes    []string `json:"accessModes,omitempty"`
	AccessSource   string   `json:"accessSource,omitempty"` // observed | configured | known | unknown
}

// StorageClasses lists the cluster's StorageClasses with default/access-mode
// hints for the console's pickers.
func (in *Installer) StorageClasses() ([]StorageClass, error) {
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig,
		"get", "storageclass", "-o", "json")
	if err != nil {
		return nil, err
	}
	classes, err := parseStorageClasses(out)
	if err != nil {
		return nil, err
	}
	modes := in.observedAccessModes()
	configured := accessModeMap(os.Getenv("UMKIM_THIN_STORAGE_ACCESS_MODES"))
	for i := range classes {
		sc := &classes[i]
		sc.AccessModes, sc.AccessSource = accessModesFor(*sc, modes, configured)
	}
	return classes, nil
}

func normalizeAppLanguage(raw string) (string, error) {
	code := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.IndexAny(code, "-_"); i > 0 {
		code = code[:i]
	}
	if code == "" {
		return "", fmt.Errorf("language is empty")
	}
	for _, option := range servarrLanguageOptions {
		if option.Value == code {
			return code, nil
		}
	}
	return "", fmt.Errorf("unsupported language %q", raw)
}

func accessModesFor(sc StorageClass, observed, configured map[string][]string) ([]string, string) {
	if m := configured[sc.Name]; len(m) > 0 {
		return shortAccessModes(m), "configured"
	}
	if m := knownAccessModes(sc.Name, sc.Provisioner); len(m) > 0 {
		return m, "known"
	}
	if m := observed[sc.Name]; len(m) > 0 {
		return shortAccessModes(m), "observed"
	}
	return nil, "unknown"
}

func shortAccessModes(modes []string) []string {
	out := make([]string, 0, len(modes))
	for _, mode := range modes {
		switch mode {
		case "ReadWriteMany":
			mode = "RWX"
		case "ReadWriteOnce":
			mode = "RWO"
		case "ReadOnlyMany":
			mode = "ROX"
		case "ReadWriteOncePod":
			mode = "RWOP"
		}
		out = append(out, mode)
	}
	return out
}

func parseStorageClasses(out string) ([]StorageClass, error) {
	var list struct {
		Items []struct {
			Metadata struct {
				Name        string            `json:"name"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Provisioner          string `json:"provisioner"`
			AllowVolumeExpansion *bool  `json:"allowVolumeExpansion"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return nil, fmt.Errorf("parsing storageclasses: %w", err)
	}
	classes := make([]StorageClass, 0, len(list.Items))
	for _, c := range list.Items {
		sc := StorageClass{Name: c.Metadata.Name, Provisioner: c.Provisioner}
		sc.AllowExpansion = c.AllowVolumeExpansion != nil && *c.AllowVolumeExpansion
		sc.Default = c.Metadata.Annotations["storageclass.kubernetes.io/is-default-class"] == "true" ||
			c.Metadata.Annotations["storageclass.beta.kubernetes.io/is-default-class"] == "true"
		classes = append(classes, sc)
	}
	sort.Slice(classes, func(i, j int) bool { return classes[i].Name < classes[j].Name })
	return classes, nil
}

// observedAccessModes aggregates the access modes of bound PVs per class. It is
// the only authoritative source (the PV records what the provisioner actually
// handed out); an empty cluster simply yields nothing.
func (in *Installer) observedAccessModes() map[string][]string {
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "get", "pv", "-o", "json")
	if err != nil {
		return nil
	}
	return parsePVAccessModes(out)
}

func parsePVAccessModes(out string) map[string][]string {
	var list struct {
		Items []struct {
			Spec struct {
				StorageClassName string   `json:"storageClassName"`
				AccessModes      []string `json:"accessModes"`
			} `json:"spec"`
		} `json:"items"`
	}
	if json.Unmarshal([]byte(out), &list) != nil {
		return nil
	}
	seen := map[string]map[string]bool{}
	for _, pv := range list.Items {
		if pv.Spec.StorageClassName == "" {
			continue
		}
		if seen[pv.Spec.StorageClassName] == nil {
			seen[pv.Spec.StorageClassName] = map[string]bool{}
		}
		for _, m := range pv.Spec.AccessModes {
			seen[pv.Spec.StorageClassName][m] = true
		}
	}
	modes := map[string][]string{}
	for class, set := range seen {
		for m := range set {
			modes[class] = append(modes[class], m)
		}
		sort.Strings(modes[class])
	}
	return modes
}

func accessModeMap(raw string) map[string][]string {
	out := map[string][]string{}
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, modes, ok := strings.Cut(item, "=")
		if !ok {
			continue
		}
		var list []string
		for _, m := range strings.Split(modes, "+") {
			if m = strings.TrimSpace(m); m != "" {
				list = append(list, m)
			}
		}
		sort.Strings(list)
		out[strings.TrimSpace(name)] = list
	}
	return out
}

// knownAccessModes encodes the platform's own class conventions. Names win over
// provisioners because Longhorn serves both RWO and RWX from the same driver.
func knownAccessModes(name, provisioner string) []string {
	switch {
	case strings.Contains(name, "rwx"):
		return []string{"RWX"}
	case name == "nfs" || name == "nfs-client" || strings.Contains(provisioner, "nfs"):
		return []string{"RWX"}
	case name == "local-path" || strings.Contains(provisioner, "local-path"):
		return []string{"RWO"}
	case strings.Contains(provisioner, "longhorn"):
		return []string{"RWO"}
	}
	return nil
}

// chartVersion strips Helm's "<release>-" prefix from a list entry.
func chartVersion(release, chart string) string {
	if strings.HasPrefix(chart, release+"-") {
		return strings.TrimPrefix(chart, release+"-")
	}
	return chart
}

// List reports the releases installed from the catalog.
func (in *Installer) List() ([]Result, error) {
	out, err := in.run(in.cfg.Helm, "list", "--all-namespaces", "--output", "json")
	if err != nil {
		return nil, err
	}
	var releases []struct {
		Name       string `json:"name"`
		Namespace  string `json:"namespace"`
		Chart      string `json:"chart"`
		AppVersion string `json:"app_version"`
		Status     string `json:"status"`
	}
	if err := json.Unmarshal([]byte(out), &releases); err != nil {
		return nil, fmt.Errorf("parsing helm list: %w", err)
	}
	// Fetch every Ingress once. The old per-release call turned a list of ten
	// apps into eleven kubectl processes; the home page consumes this list on
	// every cache refresh.
	routes := in.routesByNamespace()
	var results []Result
	for _, r := range releases {
		results = append(results, Result{
			Name:       r.Name,
			Namespace:  r.Namespace,
			Chart:      chartVersion(r.Name, r.Chart),
			AppVersion: r.AppVersion,
			HelmStatus: r.Status,
			Routes:     routes[r.Namespace],
		})
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Name < results[j].Name })
	return results, nil
}

// routesByNamespace returns every Ingress host, grouped by namespace. It is one
// kubectl call regardless of the number of installed apps.
func (in *Installer) routesByNamespace() map[string][]string {
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig,
		"get", "ingress", "--all-namespaces", "-o", "json")
	if err != nil {
		return nil
	}
	var doc struct {
		Items []struct {
			Metadata struct {
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Spec struct {
				Rules []struct {
					Host string `json:"host"`
				} `json:"rules"`
			} `json:"spec"`
		} `json:"items"`
	}
	if json.Unmarshal([]byte(out), &doc) != nil {
		return nil
	}
	routes := map[string][]string{}
	seen := map[string]map[string]bool{}
	for _, item := range doc.Items {
		for _, rule := range item.Spec.Rules {
			if rule.Host == "" {
				continue
			}
			if seen[item.Metadata.Namespace] == nil {
				seen[item.Metadata.Namespace] = map[string]bool{}
			}
			if seen[item.Metadata.Namespace][rule.Host] {
				continue
			}
			seen[item.Metadata.Namespace][rule.Host] = true
			routes[item.Metadata.Namespace] = append(routes[item.Metadata.Namespace], rule.Host)
		}
	}
	return routes
}

// routes returns the hosts published by the Ingresses in a namespace. The
// installer owns those Ingresses, so this is the app's public surface.
func (in *Installer) routes(ns string) []string {
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", ns,
		"get", "ingress", "-o", "jsonpath={range .items[*]}{.spec.rules[*].host}{\"\\n\"}{end}")
	if err != nil {
		return nil
	}
	var hosts []string
	seen := map[string]bool{}
	for _, host := range strings.Fields(out) {
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		hosts = append(hosts, host)
	}
	return hosts
}

// RouteHosts maps each catalog route key to the host its primary Ingress
// publishes. The household home page uses it to give a multi-route app (for
// example Servarr) one card per route, rather than guessing from the
// namespace-wide host list.
func (in *Installer) RouteHosts(e catalog.Entry, namespace string) map[string]string {
	if namespace == "" {
		namespace = e.Namespace
	}
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", namespace,
		"get", "ingress", "-o", "json")
	if err != nil {
		return nil
	}
	var doc struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Rules []struct {
					Host string `json:"host"`
				} `json:"rules"`
			} `json:"spec"`
		} `json:"items"`
	}
	if json.Unmarshal([]byte(out), &doc) != nil {
		return nil
	}
	byName := make(map[string]string, len(doc.Items))
	for _, item := range doc.Items {
		if len(item.Spec.Rules) > 0 && item.Spec.Rules[0].Host != "" {
			byName[item.Metadata.Name] = item.Spec.Rules[0].Host
		}
	}
	hosts := make(map[string]string, len(e.EffectiveRoutes()))
	for _, r := range e.EffectiveRoutes() {
		if host := byName[route.ObjectName(e, r)]; host != "" {
			hosts[r.Key] = host
		}
	}
	return hosts
}

// Uninstall removes an installed app. With purge it also deletes the namespace
// (and therefore the PVCs and the bind Secret); without it, data is kept so the
// app can be reinstalled.
func (in *Installer) Uninstall(name string, e *catalog.Entry, purge bool) error {
	ns := name
	if e != nil {
		e.Namespace = in.installedNamespace(name, e.Namespace)
		ns = e.Namespace
	}
	var firstErr error
	if out, err := in.run(in.cfg.Helm, "uninstall", name, "--namespace", ns, "--kubeconfig", in.cfg.Kubeconfig); err != nil {
		firstErr = fmt.Errorf("helm uninstall: %w\n%s", err, out)
	}
	if e != nil {
		for _, r := range e.EffectiveRoutes() {
			obj := route.ObjectName(*e, r)
			for _, name := range []string{obj, route.ObjectNameWithSuffix(*e, r, "trusted-vpn")} {
				_, _ = in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", ns, "delete", "ingress", name, "--ignore-not-found")
				_, _ = in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", ns, "delete", "ingressroute", name, "--ignore-not-found")
			}
			mgmt := route.ObjectNameWithSuffix(*e, r, "trusted-management")
			_, _ = in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", ns, "delete", "ingressroute", mgmt, "--ignore-not-found")
		}
	}
	if err := in.dropContribution(name); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := in.syncVPNDNS(); err != nil && firstErr == nil {
		firstErr = err
	}
	if purge {
		_, _ = in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "delete", "namespace", ns,
			"--ignore-not-found", "--wait=true", "--timeout=300s")
	}
	return firstErr
}

// KeptData reports the PVCs that stay behind after an uninstall without purge.
// The app charts annotate every PVC (and the generated credential Secret) with
// helm.sh/resource-policy: keep, so `helm uninstall` leaves them in place while
// the storage class would otherwise reclaim the bytes. Listing them lets the
// console tell the user what is still on disk and how to remove it.
func (in *Installer) KeptData(name string, e *catalog.Entry) []string {
	ns := name
	if e != nil {
		ns = in.installedNamespace(name, e.Namespace)
	}
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", ns,
		"get", "pvc", "-o", "jsonpath={range .items[*]}{.metadata.name}{\"\\n\"}{end}")
	if err != nil {
		return nil
	}
	var kept []string
	for _, line := range strings.Split(out, "\n") {
		if p := strings.TrimSpace(line); p != "" {
			kept = append(kept, p)
		}
	}
	return kept
}

// Component is one workload of an installed app.
type Component struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Ready  string `json:"ready"`
	Status string `json:"status"`
}

// Status is the health of an installed app.
type Status struct {
	Name       string           `json:"name"`
	Namespace  string           `json:"namespace"`
	Chart      string           `json:"chart"`
	AppVersion string           `json:"appVersion,omitempty"`
	HelmStatus string           `json:"helmStatus"`
	Ready      bool             `json:"ready"`
	Routes     []string         `json:"routes"`
	Components []Component      `json:"components"`
	License    *catalog.License `json:"license,omitempty"`
	Links      *catalog.Links   `json:"links,omitempty"`
}

// VersionInfo is the installed and available chart versions for one app.
type VersionInfo struct {
	Name         string                 `json:"name"`
	Installed    string                 `json:"installed,omitempty"`
	InstalledApp string                 `json:"installedAppVersion,omitempty"`
	Stable       string                 `json:"stable"`
	DefaultApp   string                 `json:"defaultAppVersion,omitempty"`
	Versions     []catalog.ChartVersion `json:"versions"`
}

// Versions reports the installed chart and the catalog's available versions.
//
// A version is only advertised when the mirror carries its exact package: the
// catalog lists the history for rollback, but only packaged versions can be
// installed, and offering the rest makes Helm fetch the chart ref (a GitHub tree
// URL) and fail with an opaque "does not appear to be a gzipped archive".
func (in *Installer) Versions(e catalog.Entry) (VersionInfo, error) {
	st, err := in.Status(e.Name, &e)
	if err != nil {
		return VersionInfo{}, err
	}
	vi := VersionInfo{Name: e.Name, Installed: st.Chart, InstalledApp: st.AppVersion}
	// Only advertise the stable pointer when its package exists: the API must not
	// report a default an install would fail on.
	if in.mirrorHas(e, e.Chart.Version) {
		vi.Stable = e.Chart.Version
	}

	// The catalog is the history; only a packaged version can be installed.
	stableApp := ""
	for _, v := range e.Chart.Versions {
		if v.Version == e.Chart.Version {
			stableApp = v.AppVersion
		}
		if in.mirrorHas(e, v.Version) {
			vi.Versions = append(vi.Versions, v)
		}
	}
	if len(e.Chart.Versions) == 0 {
		vi.Versions = []catalog.ChartVersion{{Version: e.Chart.Version, Channel: "stable"}}
	}
	// Keep the catalog's stable pointer first when its package exists: the list is
	// the offered set, and the default must be the version an install uses.
	if in.mirrorHas(e, e.Chart.Version) {
		if len(vi.Versions) == 0 || vi.Versions[0].Version != e.Chart.Version {
			vi.Versions = append([]catalog.ChartVersion{{
				Version: e.Chart.Version, Channel: "stable", AppVersion: stableApp,
			}}, vi.Versions...)
		}
	}
	for _, v := range vi.Versions {
		if v.Version == e.Chart.Version {
			vi.DefaultApp = v.AppVersion
		}
	}
	return vi, nil
}

// Status reports an app's Helm state, workloads and published routes.
func (in *Installer) Status(name string, e *catalog.Entry) (Status, error) {
	ns := name
	if e != nil {
		e.Namespace = in.installedNamespace(name, e.Namespace)
		ns = e.Namespace
	}
	st := Status{Name: name, Namespace: ns, Routes: []string{}, Components: []Component{}}
	if e != nil {
		st.License = e.License
		st.Links = e.Links
	}

	if out, err := in.run(in.cfg.Helm, "status", name, "--namespace", ns, "--kubeconfig", in.cfg.Kubeconfig, "-o", "json"); err == nil {
		var hs struct {
			Info struct {
				Status string `json:"status"`
			} `json:"info"`
			Chart struct {
				Metadata struct {
					Version    string `json:"version"`
					AppVersion string `json:"appVersion"`
				} `json:"metadata"`
			} `json:"chart"`
		}
		if json.Unmarshal([]byte(out), &hs) == nil {
			st.HelmStatus = hs.Info.Status
			st.Chart = hs.Chart.Metadata.Version
			st.AppVersion = hs.Chart.Metadata.AppVersion
		}
	}

	// `helm status -o json` does not carry the chart metadata in Helm 3.16;
	// fall back to `helm list`, which reports chart and app_version.
	if st.Chart == "" {
		if list, err := in.List(); err == nil {
			for _, r := range list {
				if r.Name == name {
					st.Chart, st.AppVersion = r.Chart, r.AppVersion
					break
				}
			}
		}
	}

	st.Components = append(st.Components, in.workloads(ns, "deploy", "Deployment")...)
	st.Components = append(st.Components, in.workloads(ns, "statefulset", "StatefulSet")...)
	st.Components = append(st.Components, in.workloads(ns, "daemonset", "DaemonSet")...)
	st.Components = append(st.Components, in.workloads(ns, "job", "Job")...)

	st.Routes = append(st.Routes, in.routes(ns)...)
	st.Ready = st.HelmStatus == "deployed"
	for _, c := range st.Components {
		if c.Status != "ready" && c.Status != "complete" {
			st.Ready = false
		}
	}
	return st, nil
}

func (in *Installer) workloads(ns, resource, kind string) []Component {
	path := "{range .items[*]}{.metadata.name}={.status.readyReplicas}/{.spec.replicas}{\"\\n\"}{end}"
	if resource == "job" {
		path = "{range .items[*]}{.metadata.name}={.status.succeeded}/{.spec.completions}{\"\\n\"}{end}"
	}
	if resource == "daemonset" {
		path = "{range .items[*]}{.metadata.name}={.status.numberReady}/{.status.desiredNumberScheduled}{\"\\n\"}{end}"
	}
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig, "-n", ns, "get", resource, "-o", "jsonpath="+path)
	if err != nil {
		return nil
	}
	var comps []Component
	for _, line := range strings.Fields(out) {
		name, ready, _ := strings.Cut(line, "=")
		status := "progressing"
		if a, b, ok := frac(ready); ok && a == b {
			status = "ready"
			if resource == "job" {
				status = "complete"
			}
		}
		comps = append(comps, Component{Kind: kind, Name: name, Ready: ready, Status: status})
	}
	return comps
}

// Ready reports whether the cluster API is reachable (the /readyz probe).
func (in *Installer) Ready() error {
	if _, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig,
		"get", "--raw", "/readyz", "--request-timeout=5s"); err != nil {
		return fmt.Errorf("kubernetes API not ready: %w", err)
	}
	return nil
}

func frac(s string) (int, int, bool) {
	a, b, ok := strings.Cut(s, "/")
	if !ok {
		return 0, 0, false
	}
	return atoi(a), atoi(b), true
}

// runStream runs a command, forwarding each output line to log when set.
func (in *Installer) runStream(name string, args []string, log func(string)) (string, error) {
	// Helm install/upgrade runs with --timeout 15m; leave margin so Helm's own
	// timeout wins and its rollback still happens.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+in.cfg.Kubeconfig)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var buf strings.Builder
	sc := bufio.NewScanner(pipe)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		buf.WriteString(line + "\n")
		if log != nil {
			log(line)
		}
	}
	if err := cmd.Wait(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return buf.String(), fmt.Errorf("%s: timed out after 20m", filepath.Base(name))
		}
		return buf.String(), fmt.Errorf("%s: %w", filepath.Base(name), err)
	}
	return buf.String(), nil
}

// renderValues applies the site templating context to the entry's values.
//
// It must not touch the entry's own maps: Store.Entries/Entry hand out shallow
// mergeAISettings applies the console's AI choices to already-rendered values.
//
// It is a named step rather than inline code because it is the ONE place where a
// unit test can be sure the placeholder rendering happens: doing the merge inline
// in Install let a real reinstall fail with 'spec.storageClassName: Invalid value:
// "{{ .storage.configClass }}"' while every test passed, because the tests called
// the merge themselves and rendered by hand.
func (in *Installer) mergeAISettings(e catalog.Entry, ctx siteContext, values map[string]any, opts Options) (map[string]any, error) {
	if e.Name != AIApp {
		return nil, fmt.Errorf("%s does not take AI settings", e.Name)
	}
	merged, err := AIValuesForBackend(*opts.AISettings, values)
	if err != nil {
		return nil, err
	}
	if warn := AIModelFitsVRAM(*opts.AISettings, opts.GPUVRAMBytes); warn != "" {
		opts.step("memory warning: %s", warn)
	}
	// The settings carry storage-class placeholders so a reinstall keeps the
	// site's class rather than the chart default. The catalog's values were
	// rendered earlier, before this merge, so these have to be rendered too —
	// otherwise Helm receives the literal template string and rejects it.
	rendered, ok := renderAny(merged, in.repl(e, ctx)).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("internal: AI values did not render to a map")
	}
	return rendered, nil
}

// renderValues applies the templating placeholders to a catalog entry's values.
//
// It deep-copies, so the nested maps are shared with the live catalog snapshot. Callers
// then add generated secrets (sso.clientSecret, postgres passwords) with set(),
// which would write them back into the snapshot and serve them from
// GET /api/catalog. Deep-copy first so an install can only mutate its own tree.
func (in *Installer) renderValues(e catalog.Entry, ctx siteContext) map[string]any {
	repl := in.repl(e, ctx)
	out := map[string]any{}
	for k, v := range e.Values {
		out[k] = renderAny(deepCopyValue(v), repl)
	}
	return out
}

// deepCopyValue copies maps, slices and scalars so a caller can mutate the
// result without affecting the source (which may be the catalog snapshot).
func deepCopyValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(t))
		for k, vv := range t {
			m[k] = deepCopyValue(vv)
		}
		return m
	case []any:
		s := make([]any, len(t))
		for i, vv := range t {
			s[i] = deepCopyValue(vv)
		}
		return s
	default:
		return v
	}
}

// preserveImmutableStorage keeps the previous install's storageClass and
// accessMode values on an upgrade. A PVC's storageClassName and a bound PVC's
// access modes are immutable, so replacing them with the current site default
// makes Helm fail at apply time even when nothing about the app's data needs to
// change. Prefer the live Helm release values: a failed upgrade can overwrite
// the local values file before Helm rolls back.
func (in *Installer) preserveImmutableStorage(name, namespace string, values map[string]any) error {
	if in.cfg.Helm != "" {
		args := []string{"get", "values", name, "--namespace", namespace,
			"--kubeconfig", in.cfg.Kubeconfig, "-o", "yaml"}
		// A failed upgrade leaves the latest revision holding the values that
		// failed to apply; read the last revision that actually deployed.
		if rev, ok := in.lastDeployedRevision(name, namespace); ok {
			args = append(args, "--revision", strconv.Itoa(rev))
		}
		if raw, err := in.run(in.cfg.Helm, args...); err == nil {
			var old map[string]any
			if yaml.Unmarshal([]byte(raw), &old) == nil && len(old) > 0 {
				copyImmutableStorage(old, values)
				return nil
			}
		}
	}

	path := filepath.Join(in.cfg.StateDir, "apps", name+"-values.yaml")
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading previous values for %s: %w", name, err)
	}
	var old map[string]any
	if err := yaml.Unmarshal(raw, &old); err != nil {
		return fmt.Errorf("parsing previous values for %s: %w", name, err)
	}
	copyImmutableStorage(old, values)
	return nil
}

// lastDeployedRevision returns the newest revision Helm reports as deployed.
// A failed upgrade or an interrupted rollback can leave later revisions behind
// (failed, pending-rollback); their values are not the ones the workload is
// running with.
func (in *Installer) lastDeployedRevision(name, namespace string) (int, bool) {
	raw, err := in.run(in.cfg.Helm, "history", name, "--namespace", namespace,
		"--kubeconfig", in.cfg.Kubeconfig, "-o", "json")
	if err != nil {
		return 0, false
	}
	var revisions []struct {
		Revision int    `json:"revision"`
		Status   string `json:"status"`
	}
	if err := json.Unmarshal([]byte(raw), &revisions); err != nil {
		return 0, false
	}
	best := 0
	for _, r := range revisions {
		if r.Status == "deployed" && r.Revision > best {
			best = r.Revision
		}
	}
	return best, best > 0
}

func copyImmutableStorage(old, current any) {
	oldMap, ok := old.(map[string]any)
	if !ok {
		return
	}
	currentMap, ok := current.(map[string]any)
	if !ok {
		return
	}
	for key, oldValue := range oldMap {
		switch key {
		case "storageClass", "accessMode":
			if value, ok := oldValue.(string); ok && value != "" {
				currentMap[key] = value
			}
			continue
		}
		if newValue, ok := currentMap[key]; ok {
			copyImmutableStorage(oldValue, newValue)
		}
	}
}

// checkMinimumVersion enforces the catalog's platform compatibility gate. A
// dev/unknown build is allowed (it cannot prove a release), but a release
// older than the chart's minimum is refused before Helm touches the cluster.
func (in *Installer) checkMinimumVersion(e catalog.Entry) error {
	minimum := e.Chart.MinimumUmkimThinVersion
	for _, v := range e.Chart.Versions {
		if v.Version == e.Chart.Version && v.MinimumUmkimThinVersion != "" {
			minimum = v.MinimumUmkimThinVersion
			break
		}
	}
	if minimum == "" || !update.IsVersion(in.cfg.Version) {
		return nil
	}
	if update.Compare(in.cfg.Version, minimum) < 0 {
		return fmt.Errorf("%s: chart %s requires umkim-thin %s or newer (running %s)",
			e.Name, e.Chart.Version, minimum, in.cfg.Version)
	}
	return nil
}

// chartName is the chart's directory name: the last segment of the ref, which is
// also what the mirror tarball is named after.
func chartName(e catalog.Entry) string {
	if ref := strings.TrimSuffix(e.Chart.Ref, "/"); ref != "" {
		if i := strings.LastIndex(ref, "/"); i >= 0 && i+1 < len(ref) {
			return ref[i+1:]
		}
	}
	return e.Name
}

// chartRef resolves the chart from the local mirror. The catalog's ref records
// provenance (the chart's GitHub source, or an optional OCI reference); the
// exact-version package in chart-mirror is the delivery path. The mirror file
// is named after the chart, which is the last segment of the ref (e.g.
// .../wireguard-gateway). A standalone/custom setup that has no mirror gets the
// ref back unchanged.
func (in *Installer) chartRef(e catalog.Entry) string {
	if in.cfg.ChartMirror != "" {
		p := filepath.Join(in.cfg.ChartMirror, fmt.Sprintf("%s-%s.tgz", chartName(e), e.Chart.Version))
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return e.Chart.Ref
}

// mirrorHas reports whether the mirror carries an exact chart package. With no
// mirror configured everything is assumed resolvable (the ref is the source).
func (in *Installer) mirrorHas(e catalog.Entry, version string) bool {
	if in.cfg.ChartMirror == "" {
		return true
	}
	_, err := os.Stat(filepath.Join(in.cfg.ChartMirror,
		fmt.Sprintf("%s-%s.tgz", chartName(e), version)))
	return err == nil
}

func (in *Installer) applyBindSecret(e catalog.Entry) error {
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig,
		"-n", in.cfg.IdentityNS, "get", "secret", in.cfg.BindSecret,
		"-o", "jsonpath={.data.password}")
	if err != nil {
		return fmt.Errorf("reading bind account: %w\n%s", err, out)
	}
	pw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil || len(pw) == 0 {
		return fmt.Errorf("bind account secret %s/%s has no password", in.cfg.IdentityNS, in.cfg.BindSecret)
	}
	return in.apply(fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata:
  name: %s-lldap-bind
  namespace: %s
type: Opaque
stringData:
  LLDAP_LDAP_USER_PASS: %q
`, e.Name, e.Namespace, string(pw)))
}

func (in *Installer) apply(doc string) error {
	cmd := exec.Command(in.cfg.Kubectl, "apply", "-f", "-")
	cmd.Env = append(os.Environ(), "KUBECONFIG="+in.cfg.Kubeconfig)
	cmd.Stdin = strings.NewReader(doc)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("kubectl apply: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ensureCAConfigMap copies the cluster CA (published by the traefik role in
// kube-system) into an app's namespace, when it exists. Apps that fetch the
// OIDC issuer over HTTPS mount it and point NODE_EXTRA_CA_CERTS at it; without
// it their TLS client rejects the lab CA. Absent (a cluster whose routes use a
// public certificate) is not an error.
func (in *Installer) ensureCAConfigMap(ns string, opts Options) error {
	ca, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig,
		"-n", "kube-system", "get", "configmap", "umkim-thin-ca",
		"-o", `go-template={{index .data "ca.crt"}}`)
	if err != nil || strings.TrimSpace(ca) == "" {
		return nil // no CA published: nothing to trust
	}
	opts.step("publishing the cluster CA in %s", ns)
	return in.apply(fmt.Sprintf(`apiVersion: v1
kind: ConfigMap
metadata:
  name: umkim-thin-ca
  namespace: %s
data:
  ca.crt: %q
`, ns, ca))
}

// runDefaultTimeout bounds a single kubectl/helm invocation. A hung call (a
// dead API, a stuck exec stream) would otherwise block the request or the job
// goroutine forever.
const runDefaultTimeout = 10 * time.Minute

// runStreamDefaultTimeout covers the long operations: helm install/upgrade
// (--timeout 15m) and volume restores.
func (in *Installer) run(name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runDefaultTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "KUBECONFIG="+in.cfg.Kubeconfig)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return string(out), fmt.Errorf("%s %s: timed out after %s", filepath.Base(name), strings.Join(args, " "), runDefaultTimeout)
		}
		return string(out), fmt.Errorf("%s %s: %v: %s", filepath.Base(name), strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// renderAny replaces templating tokens in strings, maps and lists.
func renderAny(v any, repl map[string]string) any {
	switch t := v.(type) {
	case string:
		for k, val := range repl {
			t = strings.ReplaceAll(t, k, val)
		}
		return t
	case map[string]any:
		for k, vv := range t {
			t[k] = renderAny(vv, repl)
		}
		return t
	case []any:
		for i := range t {
			t[i] = renderAny(t[i], repl)
		}
		return t
	default:
		return v
	}
}

// set assigns value at a path, creating intermediate maps.
func set(root map[string]any, path string, value any) {
	setPath(root, strings.Split(path, "."), value)
}

func setPath(m map[string]any, path []string, value any) {
	if len(path) == 1 {
		m[path[0]] = value
		return
	}
	next, ok := m[path[0]].(map[string]any)
	if !ok {
		next = map[string]any{}
		m[path[0]] = next
	}
	setPath(next, path[1:], value)
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// duration parses a Go duration; "0", "off", "false" and "" disable the
// schedule. An unparsable value also disables it: a typo (or an unquoted YAML
// `off`, which arrives as "False") must not silently turn backups on.
func duration(s string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "none", "disabled", "false", "no", "0":
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0
	}
	return d
}

func boolEnv(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// loadConfigFile parses simple KEY=VALUE lines; existing environment wins.
func loadConfigFile(path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if _, set := os.LookupEnv(k); !set {
			_ = os.Setenv(k, v)
		}
	}
}
