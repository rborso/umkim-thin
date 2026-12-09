package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rborso/umkim-thin/internal/app"
	"github.com/rborso/umkim-thin/internal/storage"
)

// nodeUsage is the instantaneous resource sample the console reads from
// metrics-server. Percentages are against the node's allocatable capacity, not
// its physical size, which is what the scheduler actually reserves.
type nodeUsage struct {
	CPUMillis  int64   `json:"cpuMillis"`
	CPUPercent float64 `json:"cpuPercent"`
	MemBytes   uint64  `json:"memoryBytes"`
	MemPercent float64 `json:"memoryPercent"`
}

type clusterNode struct {
	Name                 string     `json:"name"`
	Ready                bool       `json:"ready"`
	Roles                []string   `json:"roles,omitempty"`
	Version              string     `json:"version,omitempty"`
	InternalIP           string     `json:"internalIP,omitempty"`
	Created              time.Time  `json:"created,omitempty"`
	CPUAllocatableMillis int64      `json:"-"`
	MemAllocatableBytes  uint64     `json:"-"`
	Usage                *nodeUsage `json:"usage,omitempty"`
}

type podUsage struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	CPUMillis int64  `json:"cpuMillis"`
	MemBytes  uint64 `json:"memoryBytes"`
}

type longhornVolume struct {
	Name       string `json:"name"`
	State      string `json:"state,omitempty"`
	Robustness string `json:"robustness,omitempty"`
	Attention  bool   `json:"attention,omitempty"`
}

type diskUsage struct {
	Name       string `json:"name"`
	Mountpoint string `json:"mountpoint,omitempty"`
	Size       uint64 `json:"size"`
	Used       uint64 `json:"used"`
	Avail      uint64 `json:"avail"`
}

type clusterStatus struct {
	At            time.Time        `json:"at"`
	HA            bool             `json:"ha"`
	Nodes         []clusterNode    `json:"nodes"`
	Longhorn      []longhornVolume `json:"longhorn"`
	Disks         []diskUsage      `json:"disks"`
	StorageSource string           `json:"storageSource,omitempty"`
	TopPods       []podUsage       `json:"topPods"`
	MetricsError  string           `json:"metricsError,omitempty"`
	StorageError  string           `json:"storageError,omitempty"`
	Error         string           `json:"error,omitempty"`
}

func registerClusterAPI(mux *http.ServeMux, cfg app.Config, diskAPI *storageAPI) {
	mux.HandleFunc("GET /api/cluster", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, collectCluster(cfg, diskAPI))
	})
}

func collectCluster(cfg app.Config, diskAPI *storageAPI) clusterStatus {
	out := clusterStatus{At: time.Now(), HA: cfg.HA}
	out.Nodes, out.Error = collectNodes(cfg)
	if out.Nodes == nil {
		out.Nodes = []clusterNode{}
	}
	if len(out.Nodes) > 0 {
		usage, err := nodeUsageMap(cfg)
		if err != nil {
			out.MetricsError = err.Error()
		} else {
			attachNodeUsage(out.Nodes, usage)
		}
	}
	if pods, err := collectTopPods(cfg, 5); err == nil {
		out.TopPods = pods
	}
	if out.TopPods == nil {
		out.TopPods = []podUsage{}
	}
	out.Longhorn = collectLonghorn(cfg)
	if out.Longhorn == nil {
		out.Longhorn = []longhornVolume{}
	}
	out.Disks, out.StorageSource, out.StorageError = collectDiskUsage(cfg, diskAPI)
	if out.Disks == nil {
		out.Disks = []diskUsage{}
	}
	return out
}

func collectNodes(cfg app.Config) ([]clusterNode, string) {
	raw, err := kubectlText(cfg, 15*time.Second, "get", "nodes", "-o", "json")
	if err != nil {
		return nil, "cannot list nodes"
	}
	var body struct {
		Items []struct {
			Metadata struct {
				Name              string            `json:"name"`
				Labels            map[string]string `json:"labels"`
				CreationTimestamp time.Time         `json:"creationTimestamp"`
			} `json:"metadata"`
			Status struct {
				Allocatable map[string]string `json:"allocatable"`
				NodeInfo    struct {
					KubeletVersion string `json:"kubeletVersion"`
				} `json:"nodeInfo"`
				Addresses []struct {
					Type    string `json:"type"`
					Address string `json:"address"`
				} `json:"addresses"`
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return nil, "cannot parse nodes"
	}
	nodes := make([]clusterNode, 0, len(body.Items))
	for _, n := range body.Items {
		node := clusterNode{
			Name:                 n.Metadata.Name,
			Version:              n.Status.NodeInfo.KubeletVersion,
			Created:              n.Metadata.CreationTimestamp,
			CPUAllocatableMillis: parseCPUMillis(n.Status.Allocatable["cpu"]),
			MemAllocatableBytes:  parseBytes(n.Status.Allocatable["memory"]),
		}
		for _, role := range []string{"control-plane", "master", "worker", "etcd"} {
			if _, ok := n.Metadata.Labels["node-role.kubernetes.io/"+role]; ok {
				node.Roles = append(node.Roles, role)
			}
		}
		for _, a := range n.Status.Addresses {
			if a.Type == "InternalIP" {
				node.InternalIP = a.Address
				break
			}
		}
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" {
				node.Ready = c.Status == "True"
				break
			}
		}
		nodes = append(nodes, node)
	}
	return nodes, ""
}

// nodeUsageMap shells out to `kubectl top node`, which reads metrics-server.
// The console grants itself read-only metrics.k8s.io access for this.
func nodeUsageMap(cfg app.Config) (map[string]nodeUsage, error) {
	out, err := kubectlText(cfg, 15*time.Second, "top", "node", "--no-headers")
	if err != nil {
		return nil, fmt.Errorf("metrics-server not available")
	}
	usage, err := parseTopNodes(out)
	if err != nil {
		return nil, err
	}
	return usage, nil
}

func parseTopNodes(out string) (map[string]nodeUsage, error) {
	m := make(map[string]nodeUsage)
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		// NAME CPU(cores) CPU% MEMORY(bytes) MEMORY%
		if len(f) < 4 || strings.HasPrefix(f[1], "CPU") {
			continue
		}
		m[f[0]] = nodeUsage{CPUMillis: parseCPUMillis(f[1]), MemBytes: parseBytes(f[3])}
	}
	if len(m) == 0 {
		return nil, fmt.Errorf("no node metrics returned")
	}
	return m, nil
}

func collectTopPods(cfg app.Config, limit int) ([]podUsage, error) {
	if limit < 1 {
		return nil, nil
	}
	out, err := kubectlText(cfg, 20*time.Second, "top", "pod", "-A", "--no-headers", "--sort-by=memory")
	if err != nil {
		return nil, err
	}
	return parseTopPods(out, limit), nil
}

func parseTopPods(out string, limit int) []podUsage {
	var pods []podUsage
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		// NAMESPACE NAME CPU(cores) MEMORY(bytes)
		if len(f) < 4 || strings.HasPrefix(f[0], "NAMESPACE") || f[1] == "<unknown>" {
			continue
		}
		pods = append(pods, podUsage{
			Namespace: f[0], Name: f[1],
			CPUMillis: parseCPUMillis(f[2]), MemBytes: parseBytes(f[3]),
		})
		if len(pods) >= limit {
			break
		}
	}
	return pods
}

func attachNodeUsage(nodes []clusterNode, usage map[string]nodeUsage) {
	for i := range nodes {
		u, ok := usage[nodes[i].Name]
		if !ok {
			continue
		}
		if nodes[i].CPUAllocatableMillis > 0 {
			u.CPUPercent = math.Round(float64(u.CPUMillis)/float64(nodes[i].CPUAllocatableMillis)*1000) / 10
		}
		if nodes[i].MemAllocatableBytes > 0 {
			u.MemPercent = math.Round(float64(u.MemBytes)/float64(nodes[i].MemAllocatableBytes)*1000) / 10
		}
		nodes[i].Usage = &u
	}
}

func collectLonghorn(cfg app.Config) []longhornVolume {
	raw, err := kubectlText(cfg, 15*time.Second, "-n", "longhorn-system", "get", "volumes.longhorn.io", "-o", "json")
	if err != nil {
		return nil
	}
	var body struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				State      string `json:"state"`
				Robustness string `json:"robustness"`
			} `json:"status"`
		} `json:"items"`
	}
	if json.Unmarshal([]byte(raw), &body) != nil {
		return nil
	}
	vols := make([]longhornVolume, 0, len(body.Items))
	for _, v := range body.Items {
		vols = append(vols, longhornVolume{Name: v.Metadata.Name, State: v.Status.State,
			Robustness: v.Status.Robustness,
			Attention:  longhornAttention(v.Status.State, v.Status.Robustness)})
	}
	return vols
}

// longhornAttention reports whether a volume needs a human look. Longhorn
// reports robustness "unknown" for a volume that is simply detached (not
// mounted by a pod), which is normal; only an attached volume with a
// non-healthy robustness is a problem.
func longhornAttention(state, robustness string) bool {
	if robustness == "" || robustness == "healthy" {
		return false
	}
	if robustness == "unknown" && (state == "detached" || state == "") {
		return false
	}
	return true
}

// collectDiskUsage prefers the single-node host agent (real filesystems, NFS
// exports included) and falls back to Longhorn's per-node disk status on HA.
func collectDiskUsage(cfg app.Config, diskAPI *storageAPI) ([]diskUsage, string, string) {
	if diskAPI != nil && diskAPI.available() {
		var us []storage.Usage
		if err := diskAPI.get("/usage", &us); err == nil {
			disks := make([]diskUsage, 0, len(us))
			for _, u := range us {
				if u.Size == 0 {
					continue
				}
				disks = append(disks, diskUsage{
					Name: u.Source, Mountpoint: u.Mountpoint,
					Size: u.Size, Used: u.Used, Avail: u.Avail,
				})
			}
			return sortDisks(disks), "host", ""
		} else if disks, lerr := collectLonghornDisks(cfg); lerr == nil && len(disks) > 0 {
			return sortDisks(disks), "longhorn", ""
		} else {
			return nil, "", "storage agent: " + err.Error()
		}
	}
	disks, err := collectLonghornDisks(cfg)
	if err != nil {
		return nil, "", "no host storage agent and Longhorn disks are unreadable"
	}
	if len(disks) == 0 {
		return nil, "", "no storage usage source (single node needs the storage agent; HA needs Longhorn)"
	}
	return sortDisks(disks), "longhorn", ""
}

func collectLonghornDisks(cfg app.Config) ([]diskUsage, error) {
	raw, err := kubectlText(cfg, 15*time.Second, "-n", "longhorn-system", "get", "nodes.longhorn.io", "-o", "json")
	if err != nil {
		return nil, err
	}
	return parseLonghornDisks(raw)
}

func parseLonghornDisks(raw string) ([]diskUsage, error) {
	var body struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				DiskStatus map[string]struct {
					StorageMaximum   uint64 `json:"storageMaximum"`
					StorageAvailable uint64 `json:"storageAvailable"`
				} `json:"diskStatus"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return nil, err
	}
	var disks []diskUsage
	for _, n := range body.Items {
		for id, d := range n.Status.DiskStatus {
			if d.StorageMaximum == 0 {
				continue
			}
			used := uint64(0)
			if d.StorageMaximum > d.StorageAvailable {
				used = d.StorageMaximum - d.StorageAvailable
			}
			disks = append(disks, diskUsage{
				Name: n.Metadata.Name + ":" + id,
				Size: d.StorageMaximum, Used: used, Avail: d.StorageAvailable,
			})
		}
	}
	return disks, nil
}

func sortDisks(disks []diskUsage) []diskUsage {
	sort.Slice(disks, func(i, j int) bool {
		if disks[i].Size != disks[j].Size {
			return disks[i].Size > disks[j].Size
		}
		return disks[i].Name < disks[j].Name
	})
	return disks
}

// parseCPUMillis accepts a Kubernetes CPU quantity (cores, m, u, n) and a
// kubectl-top value, which uses the same suffixes.
func parseCPUMillis(s string) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	unit := 1000.0 // bare quantity is whole cores
	switch s[len(s)-1] {
	case 'n':
		unit, s = 1e-6, s[:len(s)-1]
	case 'u':
		unit, s = 1e-3, s[:len(s)-1]
	case 'm':
		unit, s = 1.0, s[:len(s)-1]
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return int64(math.Round(v * unit))
}

var byteUnits = []struct {
	suffix string
	mult   float64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50},
	{"K", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15},
}

// parseBytes accepts Kubernetes memory quantities and kubectl-top output.
func parseBytes(s string) uint64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	mult := 1.0
	for _, u := range byteUnits {
		if strings.HasSuffix(s, u.suffix) {
			mult, s = u.mult, strings.TrimSuffix(s, u.suffix)
			break
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return uint64(math.Round(v * mult))
}

func formatBytes(v uint64) string {
	const unit = 1024
	if v < unit {
		return fmt.Sprintf("%d B", v)
	}
	div, exp := uint64(unit), 0
	for n := v / unit; n >= unit && exp < 5; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(v)/float64(div), "KMGTPE"[exp])
}

// clusterRoleText is the display fallback when a node has no role labels.
func clusterRoleText(node clusterNode) string {
	if len(node.Roles) == 0 {
		return "worker"
	}
	return strings.Join(node.Roles, ",")
}
