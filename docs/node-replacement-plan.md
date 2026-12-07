# Plan: replace a permanently lost HA server

Status: an experimental staged implementation passed non-primary and
provisioning-primary [libvirt lab drills](ha-server-replacement.md). Recovery
from an interrupted join still needs validation. This plan is not a recovery
runbook.

## Goal and scope

Replace one permanently lost server in a healthy, three-server k3s embedded
etcd cluster, restoring three control-plane members and the configured Longhorn
replica count without rebuilding the cluster or losing platform and app data.
The supported starting point is the existing Rocky Linux 9/10 Ansible HA
installation. Include loss of the original Ansible `primary`; it is a
provisioning role, not a reason to initialize a new cluster.

Worker/agent nodes, multiple simultaneous lost servers, loss of etcd quorum,
unrecoverable Longhorn volumes, and changing cluster topology are separate
projects. When quorum or data is lost, stop and refer the operator to a
separately validated disaster-recovery procedure. This feature must not
silently convert node replacement into cluster restore.

## Safety contract

1. **Fence the old machine.** Require the operator to confirm that the old
   server cannot return, and explain how to enforce that outside Kubernetes
   (power, network and storage). A `NotReady` node is not proof of death.
   Never automatically force-delete an unreachable node, detach its volumes,
   or reuse its identity based on a timeout. If fencing is uncertain, stop.
2. **Prove quorum before changing membership.** Require a responsive API and
   healthy surviving embedded-etcd members; inspect actual member identities
   and quorum, not just Kubernetes `Ready`. Never run `cluster-init` or
   `cluster-reset` on a surviving cluster as part of replacement. Validate the
   exact membership-removal behavior against the pinned k3s version: deleting a
   Kubernetes Node and removing an etcd member must not be blindly combined.
3. **Protect data.** Inventory every affected volume and its replicas, state,
   attachments and remaining redundancy. Stop on faulted/unknown volumes or a
   volume without a viable replica; never automatically salvage, force-attach,
   delete replicas or format a disk with existing data. Explain that two
   replicas on a three-node cluster may temporarily leave only one good copy.
4. **Back up and protect secrets.** Require a recent verified, accessible etcd
   snapshot and platform/data backups appropriate to the workloads, including
   recovery state where enabled. Check their existence and integrity where
   feasible; do not claim a backup is restorable without a restore drill. Keep
   the k3s server token, kubeconfig, snapshots and identity secrets out of logs,
   arguments, the repository and reports.
5. **Explicit destructive boundary.** Start read-only. Display the old node,
   live cluster identity and members, target host, disk identities, candidate
   storage effects and the exact next actions. Require an explicit confirmation
   naming both old and replacement nodes before membership removal or disk
   formatting; a generic `--yes` must not bypass fencing or failed checks.
6. **Fail closed and resumable.** Record non-secret phase and observed identity,
   revalidate live state before each mutation, and make retries safe after
   interruptions. Never assume a partially completed phase succeeded. Provide
   manual escalation guidance instead of automatic force or rollback.

## Proposed operator workflow

1. **Preflight / plan.** From a separate controller, identify the lost server
   and a surviving server, collect the actual k3s version and configuration,
   etcd member/endpoint health, API/VIP and kube-vip state, Kubernetes nodes,
   storage/replica health and image requirements. Record and validate the
   intended replacement name, addresses, SSH access and OS; reject duplicate
   addresses or identity, incompatible k3s configuration, and nonblank disks
   unless a separate safe reuse procedure exists. Support replacing the
   inventory primary by explicitly selecting a surviving primary.
2. **Fence and protect.** Obtain the fencing and backup confirmations above.
   Check for workloads pinned to the lost node, local-only storage, NFS or
   host-backed state, unique images and any other data not protected by
   Longhorn. Block or report actionable manual recovery where appropriate.
3. **Remove the old member using the validated k3s procedure.** Perform only
   the version-specific steps proven in the lab. Confirm the etcd member is
   gone once, quorum remains healthy, and the Kubernetes Node and related
   stale Longhorn metadata are handled in the correct order. Do not increase
   etcd membership before understanding the resulting quorum requirements.
4. **Prepare the replacement.** Reuse the host preparation, firewall, Calico
   and Longhorn prerequisites, but run a dedicated **join-existing-server**
   path. Discover the token from a healthy survivor over a protected channel;
   never assume the original primary is available. Match the live cluster's
   k3s release, critical flags, CIDRs, VIP/SANs and encryption configuration.
   Validate the replacement data disk and format it only after the explicit
   confirmation. Do not run the general initial-install path blindly.
5. **Join and rebuild.** Join through the working API/VIP, verify unique
   node and etcd identities and healthy membership, and wait for Calico,
   kube-vip, CSI and Longhorn node readiness. Restore the desired replica
   count using Longhorn's normal scheduling/rebuild behavior; monitor capacity
   and report progress, failures and remaining risk.
6. **Restore workload eligibility.** Import the locally built console image on
   the new node; also handle optional local images such as the experimental
   recovery image. Verify scheduling, PVC attachments, public proxy routing,
   identity login, console and representative application data paths. Do not
   regenerate passwords, OIDC keys, SMTP credentials or recovery state.
7. **Finish and persist.** Update inventory and provisioning state safely,
   including a new primary when necessary. Verify a subsequent ordinary
   provisioning run does not reintroduce the old node, initialize a cluster,
   overwrite existing identity state or undo ingress settings. Produce a
   redacted report with remaining manual actions and actual—not assumed—health.

## Implementation work

- Add a read-only preflight/planner and a distinct, guarded execution command;
  use the project's existing Ansible/deploy conventions. Design the CLI and
  input format before committing to a public interface.
- Separate initial-server and joining-server roles. The current k3s role takes
  its token from the configured primary and may restart k3s when generated
  configuration changes; neither behavior is sufficient for a lost primary.
- Investigate etcd membership removal for the pinned k3s release and Longhorn
  node/replica cleanup using their supported APIs. Specify and test ordering,
  failure recovery and safe retry semantics before automating either.
- Add explicit disk identity and blankness checks. The current Longhorn host
  role accepts a device path and can format a device without a detected
  filesystem; node replacement must have stronger safeguards.
- Make local-image distribution an explicit, repeatable contract for every
  eligible node. Handle optional workloads rather than assuming a registry.
- Document operator steps, fencing, backups, primary replacement, limitations,
  recovery from interrupted phases and redacted diagnostics. Keep lab
  addresses and credentials under `local/`.

## Acceptance and tests

**Tier 1:** unit and integration tests for topology/identity validation,
quorum and health decisions, confirmation boundaries, command generation,
secret redaction, disk safeguards, idempotency and every interrupted phase;
Ansible syntax/render checks. Include refusal tests for an unfenced node,
lost quorum, bad backups, unhealthy or single-copy volumes, duplicate node
identity, nonblank disk and incompatible k3s configuration.

**Lab drill:** only on explicitly designated disposable VMs, with verified
backups and an operator-approved reset strategy. Populate identity, app and
recovery data, prove two healthy Longhorn replicas, fence and permanently
remove one server, provision a fresh replacement, and exercise the real
workflow. Repeat with the original provisioning primary lost, and with an
interruption at each destructive boundary. Verify API/etcd membership, three
Ready servers, VIP and ingress, storage rebuild and actual data reads/writes,
identity and app login, recovery state where enabled, and images on the new
node. Repeat preflight and provisioning to prove safe idempotency. Validate
independently that the old server cannot rejoin.

The current lab's VMs share one physical host, so this drill tests server/VM
loss, **not** physical-host or storage failure-domain resilience. Do not
claim support until the drill and the documented manual fallback pass.
