package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// workloadRef is a Deployment/StatefulSet scaled to zero around a volume
// restore, with the replica count to put back.
type workloadRef struct {
	Kind      string
	Name      string
	Namespace string
	Replicas  int
}

// RestoreVolumes extracts every recorded volume copy back into its PVC. It is
// the data half of a restore: the console state is restored by Restore, this
// puts the bytes back. Workloads that mount a volume are scaled to zero first
// and restored afterwards; a workload that cannot be stopped (a DaemonSet, a
// running Job, a bare pod) blocks that volume instead of writing under a live
// app.
func (m *Manager) RestoreVolumes(ctx context.Context, name string) ([]VolumeRestore, error) {
	return m.RestoreVolumesSelected(ctx, name, nil)
}

// RestoreVolumesSelected restores only the listed namespace/pvc volumes when
// only is non-empty. It is what the CLI's --volume flag uses to retry a subset
// without re-copying every volume in the archive.
func (m *Manager) RestoreVolumesSelected(ctx context.Context, name string, only []string) ([]VolumeRestore, error) {
	if !nameRE.MatchString(name) {
		return nil, fmt.Errorf("invalid backup name %q", name)
	}
	_, mf, err := m.verifyArchive(name, false)
	if err != nil {
		return nil, fmt.Errorf("refusing to restore %s: %w", name, err)
	}
	want := make(map[string]bool, len(only))
	for _, v := range only {
		want[v] = true
	}

	type candidate struct {
		namespace, pvc string
		data           *DataRecord
		snapshot       *SnapshotRecord
	}
	byKey := map[string]*candidate{}
	for i := range mf.Data {
		d := &mf.Data[i]
		key := d.Namespace + "/" + d.PVC
		c := byKey[key]
		if c == nil {
			c = &candidate{namespace: d.Namespace, pvc: d.PVC}
			byKey[key] = c
		}
		c.data = d
	}
	for i := range mf.Snapshots {
		snap := &mf.Snapshots[i]
		key := snap.Namespace + "/" + snap.PVC
		c := byKey[key]
		if c == nil {
			c = &candidate{namespace: snap.Namespace, pvc: snap.PVC}
			byKey[key] = c
		}
		// Prefer the newest ready snapshot if the manifest ever carries more
		// than one for a volume (a retried backup).
		if snap.Snapshot != "" && snap.Error == "" && snap.Ready {
			c.snapshot = snap
		} else if c.snapshot == nil {
			c.snapshot = snap
		}
	}

	keys := make([]string, 0, len(byKey))
	for key := range byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	out := make([]VolumeRestore, 0, len(keys))
	for _, key := range keys {
		c := byKey[key]
		if len(want) > 0 && !want[key] {
			continue
		}
		if c.data != nil && c.data.File != "" && c.data.Error == "" {
			rec := m.restoreCopy(ctx, *c.data)
			out = append(out, rec)
			continue
		}
		if c.snapshot != nil && c.snapshot.Snapshot != "" && c.snapshot.Error == "" && c.snapshot.Ready {
			out = append(out, m.restoreSnapshot(ctx, *c.snapshot))
			continue
		}
		reason := "no file copy or ready snapshot was recorded"
		if c.data != nil && c.data.Error != "" {
			reason = c.data.Error
		} else if c.snapshot != nil && c.snapshot.Error != "" {
			reason = c.snapshot.Error
		} else if c.snapshot != nil && c.snapshot.Snapshot != "" && !c.snapshot.Ready {
			reason = "the snapshot was not ready when the backup finished"
		}
		rec := VolumeRestore{Namespace: c.namespace, PVC: c.pvc, Error: reason}
		if c.data != nil {
			rec.File = c.data.File
		}
		if c.snapshot != nil {
			rec.Snapshot = c.snapshot.Snapshot
		}
		out = append(out, rec)
	}
	return out, nil
}

// restoreCopy streams one sidecar copy into its PVC through a read-write
// helper pod. tar runs as root so the archived owners are restored.
func (m *Manager) restoreCopy(ctx context.Context, d DataRecord) VolumeRestore {
	refs, blocked := m.stopForPVC(ctx, d.Namespace, d.PVC)
	if blocked != "" {
		return VolumeRestore{Namespace: d.Namespace, PVC: d.PVC, File: d.File, Method: "copy", Error: blocked}
	}
	defer m.startWorkloads(ctx, refs)
	rec := m.restoreVolume(ctx, d)
	rec.Method = "copy"
	return rec
}

// restoreSnapshot restores a ready VolumeSnapshot by creating a temporary PVC
// from it, copying the data into the app's existing PVC, then deleting the
// temporary claim. Deleting the app PVC instead would delete Longhorn's source
// volume (reclaim=Delete) and invalidate the snapshot it came from.
func (m *Manager) restoreSnapshot(ctx context.Context, s SnapshotRecord) VolumeRestore {
	rec := VolumeRestore{Namespace: s.Namespace, PVC: s.PVC, Snapshot: s.Snapshot, Method: "snapshot"}
	if m.cfg.HelperImage == "" {
		rec.Error = "no helper image configured (set UMKIM_THIN_CONSOLE_IMAGE)"
		return rec
	}
	refs, blocked := m.stopForPVC(ctx, s.Namespace, s.PVC)
	if blocked != "" {
		rec.Error = blocked
		return rec
	}
	defer m.startWorkloads(ctx, refs)

	out, err := m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
		"-n", s.Namespace, "get", "pvc", s.PVC, "-o", "json")
	if err != nil {
		rec.Error = "the PVC is missing; reinstall the app before restoring its data: " + shortErr(err)
		return rec
	}
	var pvc struct {
		Spec struct {
			StorageClassName *string  `json:"storageClassName"`
			AccessModes      []string `json:"accessModes"`
			VolumeMode       *string  `json:"volumeMode"`
			Resources        struct {
				Requests map[string]string `json:"requests"`
			} `json:"resources"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(out), &pvc); err != nil {
		rec.Error = "reading the PVC spec: " + shortErr(err)
		return rec
	}
	size := pvc.Spec.Resources.Requests["storage"]
	if size == "" {
		size = "1Gi"
	}
	if s.SizeBytes > quantityBytes(size) {
		size = strconv.FormatInt(s.SizeBytes, 10)
	}
	modes := pvc.Spec.AccessModes
	if len(modes) == 0 {
		modes = []string{"ReadWriteOnce"}
	}
	temp := snapshotTempPVC(s.PVC)
	pod := helperPodName(s.Namespace, s.PVC+"-snap")

	// Temporary claim from the snapshot. The helper pod mounts it, which also
	// acts as the first consumer for WaitForFirstConsumer classes.
	var b strings.Builder
	fmt.Fprintf(&b, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata:\n  name: %s\n  namespace: %s\n", yamlString(temp), yamlString(s.Namespace))
	b.WriteString("spec:\n  accessModes:\n")
	for _, mode := range modes {
		fmt.Fprintf(&b, "  - %s\n", yamlString(mode))
	}
	if pvc.Spec.StorageClassName != nil {
		fmt.Fprintf(&b, "  storageClassName: %s\n", yamlString(*pvc.Spec.StorageClassName))
	}
	if pvc.Spec.VolumeMode != nil {
		fmt.Fprintf(&b, "  volumeMode: %s\n", yamlString(*pvc.Spec.VolumeMode))
	}
	fmt.Fprintf(&b, "  resources:\n    requests:\n      storage: %s\n", yamlString(size))
	fmt.Fprintf(&b, "  dataSource:\n    apiGroup: snapshot.storage.k8s.io\n    kind: VolumeSnapshot\n    name: %s\n", yamlString(s.Snapshot))

	m.deleteHelperPod(s.Namespace, pod)
	_, _ = m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
		"-n", s.Namespace, "delete", "pvc", temp, "--wait=true", "--ignore-not-found", "--timeout=120s")
	if _, err := m.cfg.Run(m.cfg.Kubectl, b.String(), "--kubeconfig", m.cfg.Kubeconfig, "apply", "-f", "-"); err != nil {
		rec.Error = "creating the temporary PVC from the snapshot: " + shortErr(err)
		return rec
	}
	defer func() {
		m.deleteHelperPod(s.Namespace, pod)
		_, _ = m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
			"-n", s.Namespace, "delete", "pvc", temp, "--wait=true", "--ignore-not-found", "--timeout=120s")
	}()

	doc := snapshotRestorePodYAML(pod, s.Namespace, s.PVC, temp, m.cfg.HelperImage)
	if _, err := m.cfg.Run(m.cfg.Kubectl, doc, "--kubeconfig", m.cfg.Kubeconfig, "apply", "-f", "-"); err != nil {
		rec.Error = "creating the snapshot restore helper: " + shortErr(err)
		return rec
	}
	if _, err := m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
		"-n", s.Namespace, "wait", "--for=jsonpath={.status.phase}=Succeeded", "pod/"+pod, "--timeout=3600s"); err != nil {
		rec.Error = "copying the snapshot into the PVC: " + shortErr(err)
		return rec
	}
	rec.Restored = true
	return rec
}

// snapshotTempPVC is a bounded, unique temporary claim name.
func snapshotTempPVC(pvc string) string {
	name := fmt.Sprintf("%s-snap-%d", pvc, time.Now().Unix())
	if len(name) > 63 {
		// Leave a short stable suffix while keeping the app PVC recognisable.
		name = name[:54] + name[len(name)-9:]
	}
	return name
}

// snapshotRestorePodYAML copies the temporary snapshot claim into the app's
// claim. Both claims are mounted in one disposable root pod; the app workloads
// are stopped before it starts.
func snapshotRestorePodYAML(name, namespace, pvc, tempPVC, image string) string {
	return fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata:
  name: %s
  namespace: %s
  labels:
    app.kubernetes.io/managed-by: umkim-thin
    umkim-thin/backup: "true"
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  terminationGracePeriodSeconds: 0
  securityContext:
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: copy
      image: %q
      imagePullPolicy: IfNotPresent
      command: ["/bin/sh", "-c", "tar -C /snapshot -cf - . | tar -C /data -xf -"]
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        runAsUser: 0
        runAsGroup: 0
      volumeMounts:
        - name: snapshot
          mountPath: /snapshot
          readOnly: true
        - name: data
          mountPath: /data
  volumes:
    - name: snapshot
      persistentVolumeClaim:
        claimName: %s
        readOnly: true
    - name: data
      persistentVolumeClaim:
        claimName: %s
`, name, namespace, image, tempPVC, pvc)
}

// yamlString renders a scalar safely for the small PVC manifest above.
func yamlString(s string) string {
	if s == "" {
		return `""`
	}
	if strings.IndexFunc(s, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || r == '/' || r == ':' ||
			r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
	}) == -1 {
		return s
	}
	b, _ := json.Marshal(s)
	return string(b)
}

// transientRestoreError reports a stream/transport failure worth retrying.
func transientRestoreError(s string) bool {
	for _, p := range []string{"i/o timeout", "connection reset", "unexpected EOF", "stream error", "EOF"} {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// restoreVolume streams one sidecar copy into its PVC through a read-write
// helper pod. tar runs as root so the archived owners are restored.
func (m *Manager) restoreVolume(ctx context.Context, d DataRecord) VolumeRestore {
	rec := VolumeRestore{Namespace: d.Namespace, PVC: d.PVC, File: d.File}
	if m.cfg.HelperImage == "" {
		rec.Error = "no helper image configured (set UMKIM_THIN_CONSOLE_IMAGE)"
		return rec
	}
	dir, err := m.targetDir()
	if err != nil {
		rec.Error = err.Error()
		return rec
	}
	nfs := ""
	if m.cfg.BackupNFS != "" && strings.HasPrefix(dir, "/backups/") {
		nfs = m.cfg.BackupNFS
	}
	src := filepath.Join(dir, filepath.Base(d.File))
	var f *os.File
	if nfs == "" {
		f, err = os.Open(src)
		if err != nil {
			rec.Error = "opening the copy: " + shortErr(err)
			return rec
		}
		defer f.Close()
	}
	pod := helperPodName(d.Namespace, d.PVC)
	m.deleteHelperPod(d.Namespace, pod)
	doc := helperPodYAML(pod, d.Namespace, d.PVC, m.cfg.HelperImage, false, "", nfs)
	if _, err := m.cfg.Run(m.cfg.Kubectl, doc, "--kubeconfig", m.cfg.Kubeconfig, "apply", "-f", "-"); err != nil {
		rec.Error = "creating the restore helper: " + shortErr(err)
		return rec
	}
	defer m.deleteHelperPod(d.Namespace, pod)
	if _, err := m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
		"-n", d.Namespace, "wait", "--for=condition=Ready", "--timeout=180s", "pod/"+pod); err != nil {
		rec.Error = "the restore helper did not start: " + shortErr(err)
		return rec
	}
	if nfs != "" {
		_, err = m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig, "--request-timeout=1h",
			"-n", d.Namespace, "exec", pod, "-c", "copy", "--",
			"tar", "xzf", "/backups/"+filepath.Base(d.File), "-C", "/data")
	} else {
		err = m.cfg.RunStreamIn(ctx, m.cfg.Kubectl, f,
			"--kubeconfig", m.cfg.Kubeconfig, "--request-timeout=3600s", "-n", d.Namespace, "exec", "-i", pod, "-c", "copy",
			"--", "tar", "xzf", "-", "-C", "/data")
	}
	if err != nil {
		rec.Error = "extracting the copy: " + shortErr(err)
		return rec
	}
	rec.Restored = true
	return rec
}

// stopForPVC scales the workloads that mount a PVC to zero and returns them so
// they can be restarted. A workload that cannot be scaled blocks the restore.
func (m *Manager) stopForPVC(ctx context.Context, ns, pvc string) ([]workloadRef, string) {
	out, err := m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
		"-n", ns, "get", "pods", "-o", "json")
	if err != nil {
		return nil, "listing the pods that use the volume: " + shortErr(err)
	}
	var pods struct {
		Items []struct {
			Metadata struct {
				Name            string `json:"name"`
				OwnerReferences []struct {
					Kind string `json:"kind"`
					Name string `json:"name"`
				} `json:"ownerReferences"`
			} `json:"metadata"`
			Spec struct {
				Volumes []struct {
					PersistentVolumeClaim *struct {
						ClaimName string `json:"claimName"`
					} `json:"persistentVolumeClaim"`
				} `json:"volumes"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(out), &pods); err != nil {
		return nil, "reading the pod list: " + shortErr(err)
	}
	var refs []workloadRef
	seen := map[string]bool{}
	var podNames []string
	for _, p := range pods.Items {
		// A finished Job's pod still references the claim but cannot write.
		// Refusing to restore because of it would block every reinstall's
		// bootstrap Job until an operator deleted it by hand.
		if p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" {
			continue
		}
		uses := false
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == pvc {
				uses = true
				break
			}
		}
		if !uses {
			continue
		}
		if len(p.Metadata.OwnerReferences) == 0 {
			return nil, "a bare pod (" + p.Metadata.Name + ") mounts the volume; delete it first"
		}
		owner := p.Metadata.OwnerReferences[0]
		kind, name := strings.ToLower(owner.Kind), owner.Name
		if kind == "replicaset" {
			top, err := m.topOwner(ns, name)
			if err != nil {
				return nil, "finding the owner of " + p.Metadata.Name + ": " + shortErr(err)
			}
			kind, name = top.Kind, top.Name
		}
		switch kind {
		case "deployment", "statefulset":
		case "daemonset":
			return nil, "a DaemonSet mounts the volume; stop it manually first"
		default:
			return nil, fmt.Sprintf("a %s mounts the volume; stop it manually first", kind)
		}
		key := kind + "/" + name
		if !seen[key] {
			seen[key] = true
			replicas := 1
			if out, err := m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
				"-n", ns, "get", kind, name, "-o", "jsonpath={.spec.replicas}"); err == nil {
				fmt.Sscanf(strings.TrimSpace(out), "%d", &replicas)
			}
			refs = append(refs, workloadRef{Kind: kind, Name: name, Namespace: ns, Replicas: replicas})
		}
		podNames = append(podNames, p.Metadata.Name)
	}
	for _, ref := range refs {
		if _, err := m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
			"-n", ns, "scale", ref.Kind+"/"+ref.Name, "--replicas=0"); err != nil {
			m.startWorkloads(ctx, refs)
			return nil, "stopping " + ref.Kind + "/" + ref.Name + ": " + shortErr(err)
		}
	}
	for _, pod := range podNames {
		if _, err := m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
			"-n", ns, "wait", "--for=delete", "pod/"+pod, "--timeout=90s"); err != nil {
			m.startWorkloads(ctx, refs)
			return nil, "the pod " + pod + " did not stop: " + shortErr(err)
		}
	}
	return refs, ""
}

// topOwner resolves a ReplicaSet to its Deployment.
func (m *Manager) topOwner(ns, rs string) (workloadRef, error) {
	out, err := m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
		"-n", ns, "get", "replicaset", rs, "-o", "json")
	if err != nil {
		return workloadRef{}, err
	}
	var obj struct {
		Metadata struct {
			OwnerReferences []struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"ownerReferences"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &obj); err != nil {
		return workloadRef{}, err
	}
	if len(obj.Metadata.OwnerReferences) == 0 {
		return workloadRef{}, fmt.Errorf("the ReplicaSet has no owner")
	}
	o := obj.Metadata.OwnerReferences[0]
	return workloadRef{Kind: strings.ToLower(o.Kind), Name: o.Name, Namespace: ns}, nil
}

// startWorkloads puts the scaled-down workloads back to their replica count.
func (m *Manager) startWorkloads(_ context.Context, refs []workloadRef) {
	for _, ref := range refs {
		_, _ = m.cfg.Run(m.cfg.Kubectl, "", "--kubeconfig", m.cfg.Kubeconfig,
			"-n", ref.Namespace, "scale", ref.Kind+"/"+ref.Name,
			fmt.Sprintf("--replicas=%d", ref.Replicas))
	}
}

// ApplyPlatform applies a platform archive's object export with server-side
// apply (the Helm release Secrets are too large for client-side apply). It
// returns the applied object lines; a partial apply is an error with the
// output attached.
func (m *Manager) ApplyPlatform(ctx context.Context, name string) ([]string, error) {
	if !nameRE.MatchString(name) {
		return nil, fmt.Errorf("invalid backup name %q", name)
	}
	_, mf, err := m.verifyArchive(name, false)
	if err != nil {
		return nil, fmt.Errorf("refusing to restore %s: %w", name, err)
	}
	if mf.Kind != KindPlatform {
		return nil, fmt.Errorf("%s is a %s backup, not a platform backup", name, orData(mf.Kind))
	}
	dir, err := m.targetDir()
	if err != nil {
		return nil, err
	}
	objects, err := readArchiveEntry(filepath.Join(dir, name), "platform/k8s-objects.yaml")
	if err != nil {
		return nil, err
	}
	if objects, err = dropSelfObjects(objects, m.cfg.SelfNamespace); err != nil {
		return nil, err
	}
	out, err := m.cfg.Run(m.cfg.Kubectl, string(objects), "--kubeconfig", m.cfg.Kubeconfig,
		"apply", "--server-side", "--force-conflicts", "-f", "-")
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if err != nil {
		return lines, fmt.Errorf("applying the object export: %w", err)
	}
	return lines, nil
}

// dropSelfObjects removes the console's own Deployment and RBAC from the export:
// the installer already created them, and applying an archived spec would roll
// the pod running the restore or downgrade its permissions.
func dropSelfObjects(raw []byte, ns string) ([]byte, error) {
	if ns == "" {
		return raw, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var out bytes.Buffer
	changed := false
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			return raw, nil
		}
		items, _ := doc["items"].([]any)
		kept := make([]any, 0, len(items))
		for _, it := range items {
			obj, ok := it.(map[string]any)
			if !ok {
				kept = append(kept, it)
				continue
			}
			kind, _ := obj["kind"].(string)
			meta, _ := obj["metadata"].(map[string]any)
			name, _ := meta["name"].(string)
			if kind == "Deployment" && meta != nil && meta["namespace"] == ns {
				changed = true
				continue
			}
			if (kind == "ClusterRole" || kind == "ClusterRoleBinding") && strings.HasPrefix(name, "umkim-thin") {
				changed = true
				continue
			}
			kept = append(kept, it)
		}
		doc["items"] = kept
		b, err := yaml.Marshal(doc)
		if err != nil {
			return raw, nil
		}
		if out.Len() > 0 {
			out.WriteString("\n---\n")
		}
		out.Write(b)
	}
	if !changed {
		return raw, nil
	}
	return out.Bytes(), nil
}

func orData(kind string) string {
	if kind == "" {
		return KindData
	}
	return kind
}

// readArchiveEntry reads one file from an archive without unpacking it.
func readArchiveEntry(file, want string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("%s is missing from the archive", want)
		}
		if err != nil {
			return nil, err
		}
		if hdr.Name != want {
			continue
		}
		return io.ReadAll(io.LimitReader(tr, 64<<20))
	}
}
