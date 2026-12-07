#!/usr/bin/env python3
"""Read-only, partial preflight for replacing a k3s HA server.

This is not an authorization to replace a node. Fencing, backups, actual
storage integrity, replacement host/disk and compatibility checks are not yet
implemented. No cluster resources are modified.
"""
import argparse
import ipaddress
import json
import re
import subprocess
import sys


def assess(nodes, volumes, old_name, new_name, new_ip, phase="before-loss", replicas=None):
    errors = []
    warnings = []
    try:
        ip = ipaddress.ip_address(new_ip)
        if ip.version != 4:
            raise ValueError("IPv4 required")
        address = str(ip)
    except ValueError:
        errors.append("replacement IP is not a valid IP address")
        address = ""
    items = nodes.get("items", [])
    by_name = {n.get("metadata", {}).get("name"): n for n in items}
    old = by_name.get(old_name)
    if not old:
        errors.append("old node is not present in the Kubernetes inventory")
    elif "node-role.kubernetes.io/etcd" not in old.get("metadata", {}).get("labels", {}):
        errors.append("old node is not an etcd-role server")
    if not new_name or new_name in by_name:
        errors.append("replacement node name is empty or already registered")
    elif len(new_name) > 63 or not re.fullmatch(r"[a-z0-9](?:[-a-z0-9]*[a-z0-9])?", new_name):
        errors.append("replacement node name must be a DNS label")
    for node in items:
        name = node.get("metadata", {}).get("name", "")
        for entry in node.get("status", {}).get("addresses", []):
            if entry.get("type") == "InternalIP" and entry.get("address") == address:
                errors.append(f"replacement IP is already assigned to node {name}")
    survivors = []
    for node in items:
        meta = node.get("metadata", {})
        name = meta.get("name", "")
        labels = meta.get("labels", {})
        if "node-role.kubernetes.io/etcd" not in labels:
            continue
        ready = any(c.get("type") == "Ready" and c.get("status") == "True"
                    for c in node.get("status", {}).get("conditions", []))
        if name != old_name and ready:
            survivors.append(name)
    if len(survivors) < 2:
        errors.append("fewer than two other etcd-role nodes report Ready")
    if old:
        old_ready = any(c.get("type") == "Ready" and c.get("status") == "True"
                        for c in old.get("status", {}).get("conditions", []))
        if old_ready and phase == "after-loss":
            errors.append("old node is still Ready; post-loss checks require the node to be lost")
        elif old_ready:
            warnings.append("old node is still Ready; it must be externally fenced before replacement")
        else:
            warnings.append("NotReady is not fencing; independently prove the old host is isolated")
    for volume in volumes.get("items", []):
        name = volume.get("metadata", {}).get("name", "<unknown>")
        health = volume.get("status", {}).get("robustness", "")
        if health != "healthy" and not (phase == "after-loss" and health == "degraded"):
            errors.append(f"Longhorn volume {name} is {health or 'unknown'}, not healthy")
        # A healthy volume may still lose every usable replica with this node.
        # This is a conservative signal, not a substitute for Longhorn's data
        # integrity checks or proof that a replica can actually be rebuilt.
        if replicas is not None:
            eligible = [r for r in replicas.get("items", [])
                        if r.get("spec", {}).get("volumeName") == name
                        and r.get("spec", {}).get("nodeID") in survivors
                        and not r.get("spec", {}).get("failedAt")
                        and r.get("spec", {}).get("healthyAt")
                        and r.get("status", {}).get("currentState") == "running"]
            if not eligible:
                errors.append(f"Longhorn volume {name} has no running healthy-marked replica on a surviving Ready node")
            elif len(eligible) == 1:
                warnings.append(f"Longhorn volume {name} has only one running healthy-marked surviving replica")
    if not volumes.get("items"):
        warnings.append("no Longhorn volumes found; verify storage separately")
    warnings.append("Ready nodes alone do not prove etcd quorum or member health")
    warnings.append("fencing, backups, actual replica integrity, target host and disk have not been verified")
    return errors, warnings


def assess_etcd(nodes, old_name, members, statuses, *, before_loss=False):
    """Conservatively correlate three voting members by their advertised IP."""
    errors = []
    addresses = {}
    for node in nodes.get("items", []):
        labels = node.get("metadata", {}).get("labels", {})
        if "node-role.kubernetes.io/etcd" not in labels:
            continue
        name = node.get("metadata", {}).get("name", "")
        ips = [a.get("address") for a in node.get("status", {}).get("addresses", [])
               if a.get("type") == "InternalIP"]
        if len(ips) != 1:
            errors.append(f"node {name} has no unique InternalIP")
        else:
            addresses[name] = ips[0]
    member_list = members.get("members", [])
    if len(addresses) != 3 or len(member_list) != 3:
        errors.append("expected exactly three etcd nodes and three members")
    cluster_id = members.get("header", {}).get("cluster_id")
    if not cluster_id:
        errors.append("etcd membership has no cluster ID")
    by_ip = {}
    member_names = {}
    for member in member_list:
        urls = member.get("clientURLs", [])
        if member.get("isLearner") or len(urls) != 1:
            errors.append("etcd has a learner or a member without exactly one client URL")
            continue
        for node, ip in addresses.items():
            if urls[0] == f"https://{ip}:2379":
                if node in by_ip:
                    errors.append(f"multiple etcd members match {node}")
                by_ip[node] = member.get("ID")
                member_names[node] = member.get("name")
    if set(by_ip) != set(addresses) or not all(by_ip.values()):
        errors.append("etcd members cannot be uniquely matched to Kubernetes nodes")
    # k3s's managed-etcd controller uses these exact annotations on node
    # deletion. A mismatch can leave a stale member or remove the wrong peer.
    for node in nodes.get("items", []):
        name = node.get("metadata", {}).get("name", "")
        if name not in addresses:
            continue
        annotations = node.get("metadata", {}).get("annotations", {})
        if (annotations.get("etcd.k3s.cattle.io/node-address") != addresses[name] or
                annotations.get("etcd.k3s.cattle.io/node-name") != member_names.get(name)):
            errors.append(f"k3s etcd removal annotations do not match member identity for {name}")
    by_id = {}
    for entry in statuses:
        status = entry.get("Status", {})
        header = status.get("header", {})
        member_id = header.get("member_id")
        if entry.get("Error") or status.get("errors"):
            errors.append("an etcd endpoint reports an error")
        if header.get("cluster_id") != cluster_id or not member_id or not status.get("leader"):
            errors.append("an etcd status has a missing or mismatched cluster/member/leader ID")
        if member_id in by_id:
            errors.append("duplicate etcd endpoint status")
        by_id[member_id] = status
    survivor_ids = {member_id for node, member_id in by_ip.items() if node != old_name}
    expected_count = 3 if old_name is None else 2
    if len(survivor_ids) != expected_count or not survivor_ids.issubset(by_id):
        errors.append("all required etcd members must respond")
    leaders = {by_id[mid].get("leader") for mid in survivor_ids if mid in by_id}
    # Before the simulated loss the selected node is allowed to be leader.
    # After the loss a fresh election must have produced a surviving leader.
    allowed_leaders = set(by_ip.values()) if before_loss else survivor_ids
    if len(leaders) != 1 or not leaders.issubset(allowed_leaders):
        errors.append("surviving etcd endpoints do not agree on an eligible leader")
    return errors


def etcd_json(binary, endpoints, ca, cert, key, command):
    cmd = [binary, "--endpoints=" + ",".join(endpoints), "--cacert=" + ca,
           "--cert=" + cert, "--key=" + key, "--dial-timeout=5s",
           "--command-timeout=15s"] + command + ["-w", "json"]
    result = subprocess.run(cmd, check=True, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, text=True, timeout=30)
    return json.loads(result.stdout)


def get_json(kubectl, kubeconfig, resource, namespace=None):
    cmd = [kubectl]
    if kubeconfig:
        cmd += ["--kubeconfig", kubeconfig]
    if namespace:
        cmd += ["-n", namespace]
    cmd += ["get", resource, "-o", "json"]
    result = subprocess.run(cmd, check=True, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, text=True, timeout=30)
    return json.loads(result.stdout)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--old-node", required=True)
    parser.add_argument("--new-node", required=True)
    parser.add_argument("--new-ip", required=True)
    parser.add_argument("--phase", choices=("before-loss", "after-loss"), default="before-loss")
    parser.add_argument("--kubectl", default="kubectl")
    parser.add_argument("--kubeconfig")
    parser.add_argument("--etcdctl", help="optional etcdctl path; run with access to client TLS files")
    parser.add_argument("--etcd-ca", default="/var/lib/rancher/k3s/server/tls/etcd/server-ca.crt")
    parser.add_argument("--etcd-cert", default="/var/lib/rancher/k3s/server/tls/etcd/client.crt")
    parser.add_argument("--etcd-key", default="/var/lib/rancher/k3s/server/tls/etcd/client.key")
    args = parser.parse_args(argv)
    try:
        nodes = get_json(args.kubectl, args.kubeconfig, "nodes")
        volumes = get_json(args.kubectl, args.kubeconfig, "volumes.longhorn.io", "longhorn-system")
        replicas = get_json(args.kubectl, args.kubeconfig, "replicas.longhorn.io", "longhorn-system")
        errors, warnings = assess(nodes, volumes, args.old_node, args.new_node, args.new_ip,
                                  args.phase, replicas)
        if args.etcdctl:
            endpoints = []
            for node in nodes.get("items", []):
                if node.get("metadata", {}).get("name") == args.old_node:
                    continue
                if "node-role.kubernetes.io/etcd" not in node.get("metadata", {}).get("labels", {}):
                    continue
                ips = [a.get("address") for a in node.get("status", {}).get("addresses", [])
                       if a.get("type") == "InternalIP"]
                if len(ips) == 1:
                    endpoints.append("https://" + ips[0] + ":2379")
            if len(endpoints) != 2:
                errors.append("cannot determine exactly two surviving etcd endpoints")
            else:
                members = etcd_json(args.etcdctl, endpoints, args.etcd_ca, args.etcd_cert,
                                    args.etcd_key, ["member", "list"])
                statuses = etcd_json(args.etcdctl, endpoints, args.etcd_ca, args.etcd_cert,
                                     args.etcd_key, ["endpoint", "status"])
                errors.extend(assess_etcd(nodes, args.old_node, members, statuses))
        else:
            warnings.append("etcd membership and endpoint health were not queried")
    except (subprocess.SubprocessError, OSError, ValueError, json.JSONDecodeError):
        print("BLOCK: unable to read cluster state; check API access and Longhorn", file=sys.stderr)
        return 2
    for error in errors:
        print("BLOCK:", error)
    for warning in warnings:
        print("UNVERIFIED:", warning)
    print("INCOMPLETE: this read-only check does not authorize or perform replacement.")
    # Never signal replacement readiness while mandatory checks are absent.
    return 1 if errors else 2


if __name__ == "__main__":
    sys.exit(main())
