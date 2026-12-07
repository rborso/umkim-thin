#!/usr/bin/env python3
"""Staged, experimental replacement of one fenced libvirt-backed HA server."""
import argparse
import hashlib
import importlib.util
import ipaddress
import json
import os
from pathlib import Path
import re
import shlex
import stat
import subprocess
import sys
import tempfile
import time
import xml.etree.ElementTree as ET

import yaml

from replacement_join import (STAGING_TAINT, UnsafeJoinConfig, build_join_config,
                              verify_survivor_compatibility)

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("cluster_preflight", HERE / "node-replacement-preflight.py")
preflight = importlib.util.module_from_spec(spec)
spec.loader.exec_module(preflight)
AUDITED_VERSION = "v1.37.3+k3s1"
K = ["sudo", "-n", "/usr/local/bin/k3s", "kubectl"]
CTR = ["sudo", "-n", "/usr/local/bin/k3s", "ctr", "-n", "k8s.io"]
ETCD_TLS = "/var/lib/rancher/k3s/server/tls/etcd/"


class Blocked(ValueError):
    pass


def require(condition, message):
    if not condition:
        raise Blocked(message)


def run(cmd, label, *, data=None, timeout=40):
    try:
        return subprocess.run(cmd, input=data, capture_output=True, check=True,
                              timeout=timeout).stdout
    except (OSError, subprocess.SubprocessError) as exc:
        # Commands may involve credentials; do not dump stderr/argv.
        raise Blocked(f"{label} failed; inspect the host before retrying") from exc


def verify_fence(xml, uuid, status, autostart, name=None):
    root = ET.fromstring(xml)
    require(root.findtext("uuid") == uuid, "old VM UUID mismatch")
    require(name is None or root.findtext("name") == name, "old VM name does not match the lost node")
    require(status.strip() == "shut off", "old VM is not powered off")
    info = dict((line.split(":", 1)[0].strip(), line.split(":", 1)[1].strip())
                for line in autostart.splitlines() if ":" in line)
    disabled = {"disable", "disabled"}
    require(info.get("Autostart") in disabled and info.get("Autostart Once", "disable") in disabled,
            "old VM autostart is not disabled")
    require(not root.findall("./devices/hostdev") and
            not root.findall("./devices/vsock") and
            not root.findall("./devices/filesystem") and
            not any(element.tag.endswith("}commandline") for element in root.iter()),
            "old VM has unreviewed host or passthrough devices")
    require(not root.findall("./devices/interface"),
            "old VM must have all NICs removed from its persistent definition")


def verify_backups(directory):
    require(directory.is_dir() and not directory.is_symlink() and
            not (directory.stat().st_mode & 0o077), "backup directory must be private")
    entries = {}
    manifest = directory / "SHA256SUMS"
    require(manifest.is_file() and not manifest.is_symlink() and
            time.time() - manifest.stat().st_mtime < 86400, "need a fresh checksum manifest")
    for line in manifest.read_text().splitlines():
        match = re.fullmatch(r"([0-9a-f]{64}) +[*]?([a-zA-Z0-9][a-zA-Z0-9_.-]*)", line)
        require(match, "invalid backup checksum manifest")
        digest, name = match.groups()
        path = directory / name
        require(name not in entries and path.is_file() and not path.is_symlink() and
                not (path.stat().st_mode & 0o077) and path.stat().st_size > 0,
                f"missing, empty or non-private backup artifact: {name}")
        with path.open("rb") as stream:
            require(hashlib.file_digest(stream, "sha256").hexdigest() == digest,
                    f"checksum mismatch: {name}")
        entries[name] = digest
    require("k3s-server-token" in entries and
            any(name.startswith("etcd-snapshot-") for name in entries) and
            any(name.endswith("-platform.tar.gz") for name in entries),
            "need a platform archive, etcd snapshot and its server token")
    return entries


def member_ids(members):
    return {m["ID"] for m in members["members"] if not m.get("isLearner")}


def validate_removed(baseline, members, statuses):
    expected = set(baseline["survivor_ids"])
    require(members["header"]["cluster_id"] == baseline["cluster_id"] and
            len(members["members"]) == 2 and member_ids(members) == expected,
            "etcd has not converged to the same two surviving voters")
    require(len(statuses) == 2 and
            {entry["Status"]["header"]["member_id"] for entry in statuses} == expected and
            all(entry["Status"]["header"]["cluster_id"] == baseline["cluster_id"]
                and not entry.get("Error") and not entry["Status"].get("errors")
                for entry in statuses), "surviving etcd endpoints are not healthy")
    leaders = {entry["Status"].get("leader") for entry in statuses}
    require(len(leaders) == 1 and leaders <= expected, "survivors disagree on the etcd leader")


def parse():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("phase", choices=("plan", "pre-remove", "remove", "join", "verify"))
    for name in ("old-node", "new-node", "new-ip", "old-vm-uuid", "hypervisor", "user",
                 "key", "known-hosts", "vip", "disk", "etcdctl"):
        parser.add_argument("--" + name, required=True)
    parser.add_argument("--survivor", action="append", required=True, help="repeat for both survivors")
    parser.add_argument("--image", action="append", required=True, help="repeat for required local images")
    parser.add_argument("--disk-bytes", type=int, required=True)
    parser.add_argument("--backup-dir", type=Path, required=True)
    parser.add_argument("--journal", type=Path, required=True)
    parser.add_argument("--lost-provisioning-primary", action="store_true",
                        help="also require an off-node copy of /etc/umkim-thin")
    parser.add_argument("--confirm", help='literal "replace OLD with NEW"; never bypasses checks')
    return parser.parse_args()


class Drill:
    def __init__(self, a):
        self.a = a
        for node in (a.old_node, a.new_node):
            require(re.fullmatch(r"[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?", node), "invalid node name")
        require(a.old_node != a.new_node, "use a fresh node name")
        require(len(a.survivor) == 2, "specify exactly two surviving server IPs")
        ips = [ipaddress.IPv4Address(ip) for ip in (*a.survivor, a.new_ip, a.vip, a.hypervisor)]
        require(len(set(ips)) == len(ips), "server, VIP and hypervisor addresses must be distinct")
        require(re.fullmatch(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}", a.old_vm_uuid),
                "invalid old VM UUID")
        require(re.fullmatch(r"[a-z_][a-z0-9_-]*", a.user), "invalid SSH user")
        require(re.fullmatch(r"/dev/[a-zA-Z0-9]+", a.disk) and a.disk_bytes > 0, "invalid data disk")
        require(a.etcdctl.startswith("/"), "etcdctl must be an absolute path on both survivors")
        require(all(re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9._:/@+-]*", i) for i in a.image),
                "invalid container image reference")
        self.identity = {k: getattr(a, k) for k in ("old_node", "old_vm_uuid", "hypervisor",
                          "new_node", "new_ip", "survivor", "vip", "disk", "disk_bytes", "image")}
        if a.lost_provisioning_primary:
            self.identity["lost_provisioning_primary"] = True

    def ssh(self, ip, cmd):
        return ["ssh", "-i", self.a.key, "-o", "BatchMode=yes", "-o",
                "UserKnownHostsFile=" + str(Path(self.a.known_hosts).resolve()), "-o",
                "StrictHostKeyChecking=yes", "-o", "ConnectTimeout=8",
                f"{self.a.user}@{ip}", shlex.join(cmd)]

    def remote(self, ip, cmd, label, **kwargs):
        return run(self.ssh(ip, cmd), label, **kwargs)

    def kube(self, args, **kwargs):
        return self.remote(self.a.survivor[0], K + args, "Kubernetes " + args[0], **kwargs)

    def jsonk(self, resource, ns=None):
        return json.loads(self.kube(["get", resource] + (["-n", ns] if ns else []) + ["-o", "json"]))

    def etcd(self, *args, include_replacement=False):
        endpoints = self.a.survivor + ([self.a.new_ip] if include_replacement else [])
        urls = ",".join(f"https://{ip}:2379" for ip in endpoints)
        cmd = ["sudo", "-n", self.a.etcdctl, "--endpoints=" + urls, "--dial-timeout=5s",
               "--command-timeout=12s", "--cacert=" + ETCD_TLS + "server-ca.crt",
               "--cert=" + ETCD_TLS + "client.crt", "--key=" + ETCD_TLS + "client.key",
               *args, "-w", "json"]
        return json.loads(self.remote(self.a.survivor[0], cmd, "etcd " + " ".join(args)))

    def etcd_health(self, include_replacement=False):
        response = self.etcd("endpoint", "health", include_replacement=include_replacement)
        expected = set(self.a.survivor + ([self.a.new_ip] if include_replacement else []))
        require(len(response) == len(expected) and
                {entry.get("endpoint") for entry in response if entry.get("health") is True}
                == {f"https://{ip}:2379" for ip in expected},
                "etcd endpoint health check did not succeed on all required endpoints")

    def fence(self):
        a = self.a
        def virsh(*cmd):
            return self.remote(a.hypervisor, ["sudo", "-n", "env", "LC_ALL=C", "virsh",
                                              *cmd, a.old_vm_uuid], "libvirt fence check").decode()
        verify_fence(virsh("dumpxml", "--inactive"), a.old_vm_uuid,
                     virsh("domstate"), virsh("dominfo"), a.old_node)

    def target(self):
        a = self.a
        cmd = ["sudo", "-n", "python3", "-", "--host", a.new_node, "--ip", a.new_ip,
               "--disk", a.disk, "--expected-bytes", str(a.disk_bytes), "--require-fresh"]
        self.remote(a.new_ip, cmd, "fresh replacement host and disk checks",
                    data=(HERE / "replacement_target_preflight.py").read_bytes())

    def configs(self):
        configs = []
        for ip in self.a.survivor:
            version = self.remote(ip, K[:-1] + ["--version"], "survivor k3s version").split()
            require(len(version) >= 3 and version[2].decode() == AUDITED_VERSION,
                    f"only k3s {AUDITED_VERSION} is audited for this drill")
            check = ("test ! -d /etc/rancher/k3s/config.yaml.d || "
                     "test -z \"$(ls -A /etc/rancher/k3s/config.yaml.d)\"")
            self.remote(ip, ["sudo", "-n", "sh", "-ec", check], "survivor configuration drop-ins")
            data = self.remote(ip, ["sudo", "-n", "cat", "/etc/rancher/k3s/config.yaml"],
                               "read survivor configuration")
            configs.append(yaml.safe_load(data))
        verify_survivor_compatibility(configs)
        require(self.a.vip in configs[0].get("tls-san", []), "VIP is not in the survivor TLS SANs")
        self.remote(self.a.survivor[0],
                    ["sudo", "-n", "/usr/local/bin/k3s", "kubectl",
                     "--server=https://" + self.a.vip + ":6443", "get", "--raw", "/readyz"],
                    "VIP API readiness")
        return configs[0]

    def available_images(self):
        available = self.remote(self.a.survivor[0], CTR + ["images", "ls", "-q"],
                                "list survivor images").decode().splitlines()
        required = set(self.a.image)
        for kind in ("deployments", "statefulsets", "daemonsets", "cronjobs", "jobs", "pods"):
            for item in json.loads(self.kube(["get", kind, "-A", "-o", "json"]))["items"]:
                if kind in {"jobs", "pods"} and (item.get("status", {}).get("phase") in {"Succeeded", "Failed"}
                                                 or item.get("status", {}).get("completionTime")):
                    continue
                pod = item["spec"]
                if kind == "cronjobs":
                    pod = pod["jobTemplate"]["spec"]
                if kind != "pods":
                    pod = pod["template"]["spec"]
                for c in pod.get("initContainers", []) + pod.get("containers", []):
                    if c.get("imagePullPolicy") == "Never" or c["image"].startswith("localhost/"):
                        required.add(c["image"])
        require(required <= set(self.a.image), "include all detected local images: " +
                ", ".join(sorted(required - set(self.a.image))))
        require(required <= set(available), "local images missing on image source: " +
                ", ".join(sorted(required - set(available))))

    def backup_evidence(self):
        manifest = verify_backups(self.a.backup_dir)
        if self.a.lost_provisioning_primary:
            require("ha-primary-host-seed.tar.gz" in manifest,
                    "lost primary requires a verified ha-primary-host-seed.tar.gz")
        for ip in self.a.survivor:
            digest = self.remote(ip, ["sudo", "-n", "sha256sum",
                                 "/var/lib/rancher/k3s/server/token"], "verify snapshot token")
            # The token is root-only 0600; the hash is enough to compare with
            # the backed-up value and never exposes the secret.
            require(digest.decode().split()[0] == manifest["k3s-server-token"],
                    "backup token does not match the live cluster")

    def health(self, after_loss=False):
        a = self.a
        nodes = self.jsonk("nodes")
        volumes = self.jsonk("volumes.longhorn.io", "longhorn-system")
        replicas = self.jsonk("replicas.longhorn.io", "longhorn-system")
        errors, warnings = preflight.assess(nodes, volumes, a.old_node, a.new_node, a.new_ip,
                                            "after-loss" if after_loss else "before-loss", replicas)
        old = next((node for node in nodes["items"] if node["metadata"]["name"] == a.old_node), None)
        require(old is not None, "lost Node object is absent")
        if after_loss:
            states = [c.get("status") for c in old["status"].get("conditions", [])
                      if c.get("type") == "Ready"]
            require(states in (["False"], ["Unknown"]), "old node has not reported loss")
        for pv in self.jsonk("pv")["items"]:
            storage = pv["spec"]
            if storage.get("claimRef") and any(k in storage for k in ("local", "hostPath")):
                raise Blocked("cluster has a node-local persistent volume; move or back it up separately")
        survivors = {entry["address"] for node in nodes["items"] if node is not old
                     for entry in node["status"]["addresses"] if entry["type"] == "InternalIP"}
        require(survivors == set(a.survivor), "survivor IPs do not match cluster inventory")
        members = self.etcd("member", "list")
        statuses = self.etcd("endpoint", "status")
        errors.extend(preflight.assess_etcd(nodes, a.old_node, members, statuses,
                                            before_loss=not after_loss))
        self.etcd_health()
        for warning in warnings:
            if "one running" in warning:
                print("WARNING:", warning)
        require(not errors, "; ".join(errors))
        lost = next(m for m in members["members"]
                    if m["name"] == old["metadata"]["annotations"]["etcd.k3s.cattle.io/node-name"])
        return dict(self.identity, cluster_id=members["header"]["cluster_id"],
                    survivor_ids=sorted(member_ids(members) - {lost["ID"]}),
                    old_uid=old["metadata"]["uid"], old_member=lost["ID"])

    def confirmed(self):
        a = self.a
        require(a.confirm == f"replace {a.old_node} with {a.new_node}", "explicit confirmation required")
        self.fence()
        self.backup_evidence()

    def check_journal(self):
        path = self.a.journal
        require(path.is_file() and not path.is_symlink() and stat.S_IMODE(path.stat().st_mode) == 0o600,
                "need the private pre-removal journal; do not guess membership")
        baseline = json.loads(path.read_text())
        require(all(baseline.get(k) == v for k, v in self.identity.items()), "journal target mismatch")
        return baseline

    def removed(self, baseline):
        a = self.a
        validate_removed(baseline, self.etcd("member", "list"), self.etcd("endpoint", "status"))
        self.etcd_health()
        require(not self.kube(["get", "node", a.old_node, "--ignore-not-found", "-o", "name"]).strip(),
                "old Kubernetes Node still exists")
        require(not self.kube(["-n", "kube-system", "get", "secret", a.old_node + ".node-password.k3s",
                               "--ignore-not-found", "-o", "name"]).strip(),
                "old k3s node-password record still exists")

    def remove(self):
        a = self.a
        self.confirmed()
        self.target()
        self.configs()
        self.available_images()
        if a.journal.exists():
            saved = self.check_journal()
            if not self.kube(["get", "node", a.old_node, "--ignore-not-found", "-o", "name"]).strip():
                self.removed(saved)
                print("Removal already converged; join is a separate step.")
                return
        baseline = self.health(after_loss=True)
        if a.journal.exists():
            require(baseline == saved, "live cluster identities changed since the journal was written")
        else:
            fd = os.open(a.journal, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
            with os.fdopen(fd, "w") as stream:
                json.dump(baseline, stream)
                stream.flush()
                os.fsync(stream.fileno())
        self.fence()
        body = json.dumps({"apiVersion": "v1", "kind": "DeleteOptions",
                           "preconditions": {"uid": baseline["old_uid"]}}).encode()
        # k3s's own controller handles embedded-etcd membership on Node delete.
        self.kube(["delete", "--raw", "/api/v1/nodes/" + a.old_node, "-f", "-"], data=body)
        print("Node deletion requested. Run remove again to verify etcd convergence before join.")

    def join(self):
        a = self.a
        self.confirmed()
        baseline = self.check_journal()
        self.removed(baseline)
        cfg = self.configs()
        self.available_images()
        self.target()
        # Prepare only the fresh host. Never restart or reconfigure a survivor.
        with tempfile.TemporaryDirectory(prefix="umkim-replacement-") as directory:
            inventory = Path(directory) / "inventory.json"
            variables = Path(directory) / "replacement.json"
            variables.write_text(json.dumps({
                "replacement_name": a.new_node, "replacement_ip": a.new_ip,
                "longhorn_extra_disk": a.disk, "replacement_bytes": a.disk_bytes,
            }))
            inventory.write_text(json.dumps({"all": {"children": {
                "server": {"hosts": {ip: {} for ip in (*a.survivor, a.new_ip)}},
                "replacement": {"hosts": {a.new_ip: {"ansible_user": a.user,
                    "ansible_ssh_private_key_file": str(Path(a.key).resolve())}},
                    "vars": {"ansible_ssh_common_args": shlex.join([
                                 "-o", "StrictHostKeyChecking=yes", "-o",
                                 "UserKnownHostsFile=" + str(Path(a.known_hosts).resolve())])}},
            }}}))
            require(subprocess.run(["ansible-playbook", "-i", str(inventory),
                                    "--extra-vars", "@" + str(variables),
                                    str(HERE / "ansible/prepare-replacement.yml")],
                                   cwd=HERE / "ansible", timeout=900,
                                   env={**os.environ, "ANSIBLE_HOST_KEY_CHECKING": "True"}).returncode == 0,
                    "host preparation failed; inspect the disk and host before retrying")
        self.fence()
        self.removed(baseline)
        token = self.remote(a.survivor[0], ["sudo", "-n", "cat",
                            "/var/lib/rancher/k3s/server/token"], "read server token").decode().strip()
        join_cfg = build_join_config(cfg, a.new_node, a.new_ip, f"https://{a.vip}:6443", token)
        join_cfg["node-taint"] = [STAGING_TAINT]
        # Stream local images to k3s's preload directory, before allowing scheduling.
        self.remote(a.new_ip, ["sudo", "-n", "install", "-d", "-m", "0700",
                    "/var/lib/rancher/k3s/agent/images"], "create preload directory")
        with subprocess.Popen(self.ssh(a.survivor[0], CTR + ["images", "export", "-", *a.image]),
                              stdout=subprocess.PIPE) as source:
            dest = subprocess.run(self.ssh(a.new_ip, ["sudo", "-n", "sh", "-ec",
                "umask 077; set -C; cat > /var/lib/rancher/k3s/agent/images/replacement.tar"]),
                stdin=source.stdout, timeout=600)
            source.stdout.close()
            require(dest.returncode == 0 and source.wait(timeout=30) == 0,
                    "image transfer failed; do not start k3s")
        code = ("import json,os,sys\n"
                "os.makedirs('/etc/rancher/k3s',mode=0o700,exist_ok=False)\n"
                "fd=os.open('/etc/rancher/k3s/config.yaml',os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)\n"
                "with os.fdopen(fd,'w') as f: json.dump(json.load(sys.stdin),f)\n")
        self.remote(a.new_ip, ["sudo", "-n", "python3", "-c", code], "write join-only configuration",
                    data=json.dumps(join_cfg).encode())
        self.fence()
        self.removed(baseline)
        install = ("set -eu; script=$(mktemp); trap 'rm -f \"$script\"' EXIT; "
                   "curl -fsSL https://get.k3s.io -o \"$script\"; "
                   f"INSTALL_K3S_VERSION='{AUDITED_VERSION}' sh \"$script\" server")
        self.remote(a.new_ip, ["sudo", "-n", "sh", "-ec", install], "start replacement k3s server",
                    timeout=300)
        print("Join started. Run verify after Kubernetes and Longhorn reconcile.")

    def verify(self):
        a = self.a
        self.confirmed()
        baseline = self.check_journal()
        self.configs()
        members = self.etcd("member", "list")
        expected = set(baseline["survivor_ids"])
        require(members["header"]["cluster_id"] == baseline["cluster_id"] and
                len(members["members"]) == 3 and len(member_ids(members)) == 3 and
                expected <= member_ids(members) and baseline["old_member"] not in member_ids(members),
                "expected same cluster, both survivors, and one new etcd voter")
        nodes = self.jsonk("nodes")
        statuses = self.etcd("endpoint", "status", include_replacement=True)
        errors = preflight.assess_etcd(nodes, None, members, statuses)
        require(not errors, "; ".join(errors))
        self.etcd_health(include_replacement=True)
        require(len(nodes["items"]) == 3 and
                all(any(c["type"] == "Ready" and c["status"] == "True"
                        for c in n["status"]["conditions"]) for n in nodes["items"]),
                "not all three nodes are Ready")
        require(any(n["metadata"]["name"] == a.new_node and
                    any(ip["type"] == "InternalIP" and ip["address"] == a.new_ip
                        for ip in n["status"]["addresses"]) for n in nodes["items"]),
                "replacement node identity mismatch")
        self.remote(a.new_ip, K + ["get", "--raw", "/readyz"], "replacement API readiness")
        images = self.remote(a.new_ip, CTR + ["images", "ls", "-q"],
                             "verify replacement images").decode().splitlines()
        require(set(a.image) <= set(images), "not all required local images are loaded")
        # Longhorn's manager/CSI DaemonSets do not tolerate the staging taint.
        # Release it only after API, etcd, node and local-image checks passed.
        tainted = any(t.get("key") == "umkim-thin.io/replacement" for n in nodes["items"]
                      if n["metadata"]["name"] == a.new_node for t in n["spec"].get("taints", []))
        if tainted:
            self.kube(["taint", "node", a.new_node, "umkim-thin.io/replacement-"])
        registered = self.jsonk("nodes.longhorn.io", "longhorn-system")
        lh_node = next((n for n in registered["items"] if n["metadata"]["name"] == a.new_node), None)
        require(lh_node is not None, "Longhorn has not registered the replacement node")
        require(any(c["type"] == "Ready" and c["status"] == "True"
                    for c in lh_node["status"]["conditions"]), "replacement Longhorn node not Ready")
        require(any(d.get("path") == "/var/lib/longhorn" and d.get("allowScheduling")
                    for d in lh_node["spec"].get("disks", {}).values()), "Longhorn data disk not schedulable")
        for namespace, selector in (("kube-system", "kube-vip-ds"), ("kube-system", "calico-node"),
                                    ("longhorn-system", "longhorn-csi-plugin")):
            pods = json.loads(self.kube(["-n", namespace, "get", "pods", "--field-selector",
                                         "spec.nodeName=" + a.new_node, "-o", "json"]))["items"]
            require(any(p["metadata"]["name"].startswith(selector + "-") and
                        any(c["type"] == "Ready" and c["status"] == "True"
                            for c in p["status"].get("conditions", [])) for p in pods),
                    f"{selector} is not Ready on the replacement")
        vols = self.jsonk("volumes.longhorn.io", "longhorn-system")["items"]
        require(all(v["status"].get("robustness") == "healthy" for v in vols),
                "workload scheduling enabled; wait for Longhorn to rebuild then rerun verify")
        # Do not delete Longhorn replica objects. Report retained metadata so
        # an operator can retire it using Longhorn's documented procedure.
        storage = self.jsonk("nodes.longhorn.io", "longhorn-system")["items"]
        if any(node["metadata"]["name"] == a.old_node for node in storage):
            print("ACTION: old Longhorn Node metadata remains; use the documented Longhorn cleanup.")
        print("Three Ready servers and healthy Longhorn volumes. Verify app data and update inventory/proxy.")

    def plan(self):
        self.configs()
        self.available_images()
        self.health()
        self.backup_evidence()
        print("Baseline cluster and backup checksum checks passed. No state was changed.")
        print("Before removal: shut off and persistently fence the old VM, then prepare the fresh replacement.")

    def pre_remove(self):
        self.fence()
        self.backup_evidence()
        self.target()
        self.configs()
        self.available_images()
        self.health(after_loss=True)
        print("Post-loss removal checks passed. No state was changed.")


def main():
    try:
        args = parse()
        getattr(Drill(args), args.phase.replace("-", "_"))()
    except (Blocked, UnsafeJoinConfig) as exc:
        print("BLOCK:", exc, file=sys.stderr)
        return 1
    except (ValueError, KeyError, TypeError, OSError, subprocess.SubprocessError,
            ET.ParseError, yaml.YAMLError):
        print("BLOCK: invalid or unavailable state; no automatic rollback", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
