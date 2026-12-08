package app

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rborso/umkim-thin/internal/catalog"
)

// Volume is one application PVC as the console shows it. It carries no Secret
// or file content: only the claim's requested/actual size and resize state.
type Volume struct {
	Name           string   `json:"name"`
	Namespace      string   `json:"namespace"`
	StorageClass   string   `json:"storageClass,omitempty"`
	AccessModes    []string `json:"accessModes,omitempty"`
	Requested      string   `json:"requested,omitempty"`
	Capacity       string   `json:"capacity,omitempty"`
	Phase          string   `json:"phase,omitempty"`
	VolumeName     string   `json:"volumeName,omitempty"`
	AllowExpansion bool     `json:"allowExpansion"`
	ResizePending  bool     `json:"resizePending"`
	ResizeError    string   `json:"resizeError,omitempty"`
}

// NamespaceFor resolves the namespace an installed release actually uses.
func (in *Installer) NamespaceFor(name string, e *catalog.Entry) string {
	fallback := ""
	if e != nil {
		fallback = e.Namespace
	}
	return in.installedNamespace(name, fallback)
}

// Volumes lists the PVCs in one namespace with their resize state.
func (in *Installer) Volumes(namespace string) ([]Volume, error) {
	namespace = strings.TrimSpace(namespace)
	if namespace == "" {
		return nil, fmt.Errorf("namespace is empty")
	}
	out, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig,
		"-n", namespace, "get", "pvc", "-o", "json")
	if err != nil {
		return nil, err
	}
	volumes, err := parseVolumes(out)
	if err != nil {
		return nil, err
	}
	for i := range volumes {
		volumes[i].Namespace = namespace
	}
	classes, err := in.StorageClasses()
	if err != nil {
		// A PVC list is still useful without the class metadata; report the
		// expansion flag as false and let the expand path re-check.
		return volumes, nil
	}
	expandable := map[string]bool{}
	for _, c := range classes {
		expandable[c.Name] = c.AllowExpansion
	}
	for i := range volumes {
		volumes[i].AllowExpansion = expandable[volumes[i].StorageClass]
	}
	return volumes, nil
}

func parseVolumes(raw string) ([]Volume, error) {
	var body struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				StorageClassName string   `json:"storageClassName"`
				AccessModes      []string `json:"accessModes"`
				VolumeName       string   `json:"volumeName"`
				Resources        struct {
					Requests map[string]string `json:"requests"`
				} `json:"resources"`
			} `json:"spec"`
			Status struct {
				Phase      string            `json:"phase"`
				Capacity   map[string]string `json:"capacity"`
				Conditions []struct {
					Type    string `json:"type"`
					Status  string `json:"status"`
					Reason  string `json:"reason"`
					Message string `json:"message"`
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		return nil, fmt.Errorf("parsing persistentvolumeclaims: %w", err)
	}
	out := make([]Volume, 0, len(body.Items))
	for _, it := range body.Items {
		v := Volume{
			Name:         it.Metadata.Name,
			StorageClass: it.Spec.StorageClassName,
			AccessModes:  it.Spec.AccessModes,
			Requested:    it.Spec.Resources.Requests["storage"],
			Capacity:     it.Status.Capacity["storage"],
			Phase:        it.Status.Phase,
			VolumeName:   it.Spec.VolumeName,
		}
		if v.AccessModes == nil {
			v.AccessModes = []string{}
		}
		for _, c := range it.Status.Conditions {
			if c.Status != "True" {
				continue
			}
			switch c.Type {
			case "Resizing", "FileSystemResizePending":
				v.ResizePending = true
				if v.ResizeError == "" {
					v.ResizeError = strings.TrimSpace(c.Message)
				}
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// ExpandVolume grows one PVC. It refuses a shrink, a class without
// allowVolumeExpansion (local-path cannot resize), and a claim that is not part
// of the app's own namespace.
func (in *Installer) ExpandVolume(namespace, name, size string) (Volume, error) {
	name = strings.TrimSpace(name)
	size = strings.TrimSpace(size)
	if !pvcNameRE.MatchString(name) {
		return Volume{}, fmt.Errorf("invalid claim name")
	}
	if !sizeRE.MatchString(size) {
		return Volume{}, fmt.Errorf("invalid size %q; use a Kubernetes quantity such as 8Gi", size)
	}
	requested, err := parseMemoryQuantity(size)
	if err != nil || requested <= 0 {
		return Volume{}, fmt.Errorf("invalid size %q", size)
	}

	volumes, err := in.Volumes(namespace)
	if err != nil {
		return Volume{}, err
	}
	var current *Volume
	for i := range volumes {
		if volumes[i].Name == name {
			current = &volumes[i]
			break
		}
	}
	if current == nil {
		return Volume{}, fmt.Errorf("no claim named %q in namespace %s", name, namespace)
	}
	if !current.AllowExpansion {
		return Volume{}, fmt.Errorf("StorageClass %q does not allow volume expansion; this claim cannot be resized from the console", current.StorageClass)
	}
	if cur, err := parseMemoryQuantity(current.Requested); err == nil && requested <= cur {
		return Volume{}, fmt.Errorf("the new size must be larger than the current request (%s)", current.Requested)
	}

	patch := fmt.Sprintf(`{"spec":{"resources":{"requests":{"storage":%q}}}}`, size)
	if _, err := in.run(in.cfg.Kubectl, "--kubeconfig", in.cfg.Kubeconfig,
		"-n", namespace, "patch", "pvc", name, "--type=merge", "-p", patch); err != nil {
		return Volume{}, err
	}
	// Return the claim after the API accepted the patch; the filesystem resize
	// can still be pending on the node, which the UI shows.
	after, err := in.Volumes(namespace)
	if err != nil {
		return current.withSize(size), nil
	}
	for _, v := range after {
		if v.Name == name {
			return v, nil
		}
	}
	return current.withSize(size), nil
}

func (v Volume) withSize(size string) Volume {
	v.Requested = size
	v.ResizePending = true
	return v
}
