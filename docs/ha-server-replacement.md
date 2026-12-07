# Experimental HA server replacement drill

This is a staged operator workflow for a three-server Rocky Linux cluster
running the project’s Calico and Longhorn defaults on libvirt. The executable
currently accepts only k3s `v1.37.3+k3s1`: its
[managed etcd member controller](https://github.com/k3s-io/k3s/blob/77c474604bef328a4fd421fd5161c9ab3acedf32/pkg/etcd/member_controller.go)
removes the matching etcd member when its Kubernetes Node is deleted. Do not
repeat that removal with `etcdctl`. Non-primary and provisioning-primary
replacement were exercised in the lab on 2026-12-07: the lost node was fenced,
fresh servers joined, and all Longhorn volumes returned to healthy. The
replaced VMs could power on without rejoining while their NICs were absent.
Lost-primary replacement requires restoring the primary seed and correcting
host-specific values on a survivor. Interrupted join after disk preparation
and production failure domains are not validated. Do not use this as a
production procedure.

## Preparation

- Use a separate controller with Python 3, PyYAML, SSH and Ansible with the
  site's normal collections. Use a private known-hosts file containing verified
  keys for the libvirt host, both survivors and, once it exists, the replacement.
  Supply a trusted `etcdctl` on the first survivor. The program uses existing
  k3s etcd client certificates on that host; do not copy them to the controller.
- Copy an etcd snapshot, the server token that was in use when it was taken,
  and verified platform/data archives (including recovery and app data where
  relevant) to a **separate backup location**. Keep the directory mode `0700`,
  files `0600`, and include a fresh `SHA256SUMS` with the snapshot, platform
  archive and volume copies. The snapshot basename must start
  `etcd-snapshot-`, and the separately stored token must be named
  `k3s-server-token`. Verify archive content/coverage and readiness to restore
  independently; the tool checks hashes and current token compatibility but
  cannot prove application consistency or that a restore will work.
- Record the old VM UUID and disk identities. The old VM must have the same
  name as its Kubernetes Node. Reserve a **different hostname, IPv4 address
  and fresh disks** for the replacement. Do not clone the old OS, data disks,
  MAC address, or k3s credentials. Review any node-pinned workloads, site-local
  external dependencies, and local images, including optional recovery images.
- If replacing the provisioning primary, choose two surviving servers as
  usual and pass `--lost-provisioning-primary`. Add a verified copy of
  `/etc/umkim-thin`, named `ha-primary-host-seed.tar.gz`, to the checksums
  alongside the other backup artifacts. Restore that seed to the newly
  designated primary, correct host-specific values (for example the bootstrap
  node and any lost address), and review it against the live console before
  any future regular Ansible run. Do not run initial provisioning with a blank
  primary seed. Before any future regular Ansible run, designate a surviving
  primary, recover the original site's host seed and installer settings from
  protected backups, and verify they match the live cluster. Do not run
  initial provisioning with a blank primary seed. The dedicated join does
  not run the primary role or promote the replacement into that role.

## Stages

Run `python3 deploy/replace-ha-server.py --help` for the common arguments.
Keep them the same throughout the drill, including `--journal`, a new private
file path outside Git. Store lab-specific command wrappers under `local/`.
The phase is the first positional argument.

1. **`plan` (read-only, before the loss):** verifies the baseline etcd
   membership, both surviving endpoints, VIP, compatibility, available local
   images, volume health, replica placement and backup checksums. A warning
   means a volume may briefly have only one remaining live copy. No changes
   to any node or cluster resource happen in this stage.
2. **Simulate the loss:** power off the selected VM without draining or
   removing membership first. Keep its disks intact. Disable libvirt
   autostart and remove **all NICs from the persistent VM definition**. Merely
   setting `link state=down` or disconnecting the live interface is not
   accepted. Record the original NIC configuration privately, but do not
   reattach it. Confirm the old disks are exclusive to the old VM. Do not
   undefine the old VM; the tool needs its UUID and XML to verify fencing.
   Wait for Kubernetes to report the node unavailable and storage to settle.
   Prepare the fresh VM with the chosen hostname, address, SSH/sudo and blank
   dedicated data disk. Add its verified SSH key to the known-hosts file.
3. **`pre-remove` (read-only):** checks fencing, backups, the new host and
   disk, etcd quorum, and post-loss storage health before asking for approval.
   **`remove --confirm "replace OLD with NEW"`:** reruns fencing, backup,
   host/disk, quorum and storage checks. Saves the original cluster/member IDs
   to the journal. Sends a UID-preconditioned Kubernetes Node deletion and
   lets k3s remove the etcd member. Run `remove` again if needed to check
   convergence. If it blocks, investigate; don't force-delete or run a separate
   member removal. The join independently checks the Node and node-password
   record are gone, and that exactly the original two surviving voters remain.
4. **`join --confirm "replace OLD with NEW"`:** prepares and formats only
   the verified blank dedicated disk, stages the required local images, then
   starts matching-version k3s with a join-only config using the VIP. It never
   initializes a cluster or restarts k3s on a survivor. If host preparation or
   transfer is interrupted, the workflow may refuse reuse of the target as no
   longer fresh. Preserve the journal and inspect the new host and member list;
   never reformat, rerun with a new journal, or reset etcd to get past a refusal.
5. **`verify --confirm "replace OLD with NEW"`:** verifies cluster identity,
   three healthy etcd voters, Ready nodes and local images, then removes the
   replacement's staging taint. Rerun after Longhorn and the system
   DaemonSets reconcile. Check actual app data, identity, proxy routing and
   recovery. Handle any retained Longhorn Node metadata using Longhorn's
   documented cleanup only after confirming no live volume relies on it; the
   tool never deletes replicas or force-detaches volumes. Update the inventory
   and any proxy backend list; do not rerun general provisioning until the
   old address and lost-primary seed have been dealt with.
6. **Optional old VM re-power test:** only after verification, and only with
   the NICs still absent and autostart disabled. Check it has no interfaces on
   the cluster network, the original Node and member remain absent, the new
   cluster stays healthy, and power it back off. Never reconnect an old
   control-plane disk to the cluster network; it retains credentials and stale
   state. This is a fencing test, not a credential revocation guarantee.

Do not use this workflow for lost quorum, lost Longhorn data, reused addresses,
or an unfenced server. A single physical hypervisor is still one failure domain.
