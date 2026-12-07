# Experimental HA password recovery

This is an **opt-in, single-active lab deployment**, not active/active
recovery and not yet a supported automated HA installation. The regular HA
provisioner does not install or update it. Read
[the recovery security model](password-recovery.md#security-model) first.

The recovery chart runs one pod, with a front end and a socket-only writer,
using a `Recreate` deployment and a Longhorn RWO volume. Longhorn's block
volume provides shared persistent state as the pod moves between nodes; do not
use NFS for the lock-based state. Ensure the storage class has the desired
replica count and sufficient independent failure domains. Never force-delete a
pod on a partitioned node or force-attach its volume: two live writers could
violate single-use token and password-reset guarantees.

On the lab cluster, a graceful shutdown of the node hosting the pod caused
normal rescheduling to another node. An outstanding email-verification
challenge survived, and the recovery page was reachable while the original
node was down. A prior HA test verified a real email and reset a test account.
This does **not** establish safety under sudden power loss, partitions,
split-brain, forced detach, multiple failures or restoration from backup.

## Prerequisites

- A healthy three-node HA cluster with healthy Longhorn volumes and a
  `longhorn-rwo` StorageClass. Protect backups of both the directory and the
  recovery volume: losing the latter forces users to re-verify.
- A production HTTPS portal. For external TLS termination, configure
  forwarded-header trust and ingress routing as described in
  [the external-proxy guide](install.md#external-reverse-proxy).
- A working `umkim-thin-smtp` Secret in the `identity` namespace using the
  `smtp.json` format in [account-mail.md](account-mail.md). The console Secret
  lives separately in `umkim-thin`; the installer does not copy credentials
  between namespaces. Create the identity Secret using an appropriately secured
  file and `kubectl create secret --from-file=smtp.json=...`; never put its
  contents in a values file, command arguments, or Git.
- The recovery image built from this checkout's
  `images/recovery-writer/Dockerfile` and imported into the k3s containerd of
  **every node on which the pod or bootstrap Job can run**. Use the same image
  reference on every node and `imagePullPolicy: Never`. Re-import after
  replacing a node. Build/import through your trusted controller and SSH; no
  prebuilt internal image is assumed.

For example, from a trusted build host with Podman and passwordless SSH to all
three nodes, replace the example names with your own:

```bash
set -o pipefail
image=localhost/umkim-thin/recovery:ha-lab
podman build -f images/recovery-writer/Dockerfile -t "$image" .
for node in linux@node1.example.com linux@node2.example.com linux@node3.example.com; do
  podman save --format docker-archive "$image" |
    ssh "$node" 'sudo /usr/local/bin/k3s ctr images import -'
done
```

Verify the image exists on all nodes before installing the chart. The
bootstrap Job also uses this image; importing it only to the initial pod's
node is insufficient.

## Deploy

On an authorized Helm controller with access to this checkout and kubeconfig,
create a private values file with your **own** domain and image tag. This file
contains no passwords:

```yaml
enabled: true
image:
  ref: localhost/umkim-thin/recovery:ha-lab
  pullPolicy: Never
namespace: identity
identityNamespace: identity
baseURL: https://auth.example.com/recover
portalHost: auth.example.com
path: /recover
recoveryGroup: recovery-users
state:
  storageClass: longhorn-rwo
  size: 1Gi
smtpSecretName: umkim-thin-smtp
traefik:
  portalEntrypoint: web
  portalTLS: false
```

The last two settings are **only** for external TLS termination. For Traefik
TLS, omit the `traefik` block and use the chart defaults.

```bash
helm upgrade --install recovery charts/recovery -n identity \
  -f /secure/path/ha-recovery-values.yaml --wait --timeout 7m
kubectl -n identity rollout status deployment/recovery
kubectl -n identity get pvc recovery-state
```

The chart bootstrap creates separate read-only and password-manager service
accounts and an operator-managed `recovery-users` group. Add only eligible
ordinary users to that group. Admin and service identities are denied by
policy; the writer's directory credential nevertheless has broader
non-admin password-reset authority if compromised.

Test enrollment, email delivery, verification and reset with a disposable user
before relying on the service. Then perform a separately approved node-loss
drill with backups, fencing and a restoration plan. Test real data and
verification state after the move; a Ready pod alone is not enough. Keep a
manual directory-admin reset procedure. A recovery test must never expose or
log the email links, credentials, or SMTP Secret.

The HA provisioner's console configuration does not automatically configure
the People view's recovery-status URL for this separately deployed chart.
Operators must not interpret a missing status in that view as proof an address
is unverified. Automatic lifecycle, status integration, failure fencing and
partition testing remain future work.
