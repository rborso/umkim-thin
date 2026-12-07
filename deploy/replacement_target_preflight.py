#!/usr/bin/env python3
"""Read-only checks on a prospective replacement host and dedicated data disk."""
import argparse
import json
import os
from pathlib import Path
import re
import socket
import stat
import subprocess
import sys


def assess(device, signatures, expected_path, expected_bytes):
    errors = []
    if device.get("path") != expected_path:
        errors.append("reported disk path does not match the requested path")
    if device.get("type") != "disk":
        errors.append("target is not a whole disk")
    if device.get("size") != expected_bytes:
        errors.append("disk size does not match the explicitly expected size")
    if device.get("children"):
        errors.append("disk has partitions or dependent devices")
    if device.get("fstype"):
        errors.append("disk has a detected filesystem")
    if any(device.get("mountpoints") or []):
        errors.append("disk is mounted")
    if signatures:
        errors.append("disk has detected filesystem or partition-table signatures")
    return errors


def probe(disk):
    output = subprocess.run(
        ["lsblk", "--json", "--bytes", "--output",
         "PATH,TYPE,SIZE,FSTYPE,MOUNTPOINTS", disk],
        check=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=15)
    disks = json.loads(output.stdout).get("blockdevices", [])
    if len(disks) != 1:
        raise ValueError("lsblk did not return exactly one target")
    output = subprocess.run(
        ["wipefs", "--no-act", "--json", disk], check=True,
        stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=15)
    result = json.loads(output.stdout)
    if "signatures" not in result or not isinstance(result["signatures"], list):
        raise ValueError("wipefs did not return a signature list")
    return disks[0], result["signatures"]


def no_k3s_state(path, owner=0):
    """k3s-selinux may precreate this exact empty directory tree."""
    allowed = {"agent", "data", "agent/containerd",
               "agent/containerd/io.containerd.snapshotter.v1.overlayfs",
               "agent/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots"}
    root = Path(path)
    if not os.path.lexists(root):
        return True
    if root.is_symlink() or not root.is_dir() or root.stat().st_uid != owner:
        return False
    pending = list(root.iterdir())
    while pending:
        item = pending.pop()
        if (item.relative_to(root).as_posix() not in allowed or item.is_symlink()
                or not item.is_dir() or item.stat().st_uid != owner or os.path.ismount(item)):
            return False
        pending.extend(item.iterdir())
    return not os.path.ismount(root)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--disk", required=True, help="absolute dedicated disk path")
    parser.add_argument("--expected-bytes", type=int, required=True,
                        help="operator-confirmed exact disk size")
    parser.add_argument("--host")
    parser.add_argument("--ip")
    parser.add_argument("--require-fresh", action="store_true")
    args = parser.parse_args(argv)
    if os.geteuid() != 0:
        print("BLOCK: run as root to inspect disk signatures", file=sys.stderr)
        return 2
    try:
        if (not re.fullmatch(r"/dev/[a-zA-Z0-9]+", args.disk) or args.expected_bytes <= 0
                or not stat.S_ISBLK(os.lstat(args.disk).st_mode)):
            raise ValueError("expected an absolute block-device path")
        device, signatures = probe(args.disk)
        errors = assess(device, signatures, args.disk, args.expected_bytes)
        if args.require_fresh:
            if not args.host or not args.ip or socket.gethostname() != args.host:
                errors.append("replacement hostname does not match")
            addrs = json.loads(subprocess.check_output(
                ["ip", "-j", "-4", "address", "show", "scope", "global"], timeout=10))
            if args.ip not in {a.get("local") for iface in addrs for a in iface.get("addr_info", [])}:
                errors.append("replacement IPv4 address is not configured")
            release = open("/etc/os-release", encoding="utf-8").read()
            if (not re.search(r'^ID="?rocky"?$', release, re.M)
                    or not re.search(r'^VERSION_ID="?(9|10)(?:\.[0-9]+)*"?$', release, re.M)
                    or os.uname().machine != "x86_64"):
                errors.append("replacement must run Rocky Linux 9/10 on x86_64")
            paths = ("/etc/rancher/k3s", "/etc/rancher/node", "/usr/local/bin/k3s",
                     "/etc/systemd/system/k3s.service", "/etc/systemd/system/k3s-agent.service")
            if any(os.path.lexists(path) for path in paths) or not no_k3s_state("/var/lib/rancher/k3s"):
                errors.append("replacement has existing k3s installation or state")
            if subprocess.run(["mountpoint", "-q", "/var/lib/longhorn"]).returncode == 0:
                errors.append("Longhorn data path is already mounted")
    except (OSError, ValueError, subprocess.SubprocessError, json.JSONDecodeError):
        print("BLOCK: could not safely inspect the selected disk", file=sys.stderr)
        return 2
    for error in errors:
        print("BLOCK:", error)
    if not errors:
        print("Disk checks passed; this does not authorize formatting or membership changes.")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
