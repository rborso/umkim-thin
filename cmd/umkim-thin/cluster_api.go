package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/rborso/umkim-thin/internal/app"
)

type clusterNode struct {
	Name       string    `json:"name"`
	Ready      bool      `json:"ready"`
	Roles      []string  `json:"roles,omitempty"`
	Version    string    `json:"version,omitempty"`
	InternalIP string    `json:"internalIP,omitempty"`
	Created    time.Time `json:"created,omitempty"`
}

type longhornVolume struct {
	Name       string `json:"name"`
	State      string `json:"state,omitempty"`
	Robustness string `json:"robustness,omitempty"`
}

type clusterStatus struct {
	At       time.Time        `json:"at"`
	HA       bool             `json:"ha"`
	Nodes    []clusterNode    `json:"nodes"`
	Longhorn []longhornVolume `json:"longhorn"`
	Error    string           `json:"error,omitempty"`
}

func registerClusterAPI(mux *http.ServeMux, cfg app.Config) {
	mux.HandleFunc("GET /api/cluster", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, collectCluster(cfg))
	})
}

func collectCluster(cfg app.Config) clusterStatus {
	out := clusterStatus{At: time.Now(), HA: cfg.HA}
	out.Nodes, out.Error = collectNodes(cfg)
	if out.Nodes == nil {
		out.Nodes = []clusterNode{}
	}
	out.Longhorn = collectLonghorn(cfg)
	if out.Longhorn == nil {
		out.Longhorn = []longhornVolume{}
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
				NodeInfo struct {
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
			Name:    n.Metadata.Name,
			Version: n.Status.NodeInfo.KubeletVersion,
			Created: n.Metadata.CreationTimestamp,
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
			Robustness: v.Status.Robustness})
	}
	return vols
}

// clusterRoleText is the display fallback when a node has no role labels.
func clusterRoleText(node clusterNode) string {
	if len(node.Roles) == 0 {
		return "worker"
	}
	return strings.Join(node.Roles, ",")
}
