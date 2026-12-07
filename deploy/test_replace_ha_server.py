import hashlib
import importlib.util
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock

spec = importlib.util.spec_from_file_location(
    "replace_server", Path(__file__).with_name("replace-ha-server.py"))
replacement = importlib.util.module_from_spec(spec)
spec.loader.exec_module(replacement)
Blocked = replacement.Blocked


class ReplacementGuardsTest(unittest.TestCase):
    def test_libvirt_fence_requires_offline_exact_vm_with_no_nics(self):
        xml = "<domain><name>old</name><uuid>abc</uuid><devices>{}</devices></domain>"
        replacement.verify_fence(xml.format(""), "abc", "shut off",
                                 "Name: old\nAutostart: disable\nAutostart Once: disable\n", "old")
        for values in (
            (xml.format("<interface><link state='down'/></interface>"), "abc", "shut off", "Autostart: disable"),
            (xml.format(""), "wrong", "shut off", "Autostart: disable"),
            (xml.format(""), "abc", "running", "Autostart: disable"),
            (xml.format(""), "abc", "shut off", "Autostart: enable"),
            (xml.format(""), "abc", "shut off", "Autostart: disable\nAutostart Once: enable"),
            (xml.format("<hostdev/>"), "abc", "shut off", "Autostart: disable"),
        ):
            with self.subTest(values=values), self.assertRaises(Blocked):
                replacement.verify_fence(*values, name="old")

    def test_remove_and_join_do_not_progress_when_fence_fails(self):
        drill = object.__new__(replacement.Drill)
        drill.a = Mock(old_node="old", new_node="new", confirm="replace old with new")
        drill.fence = Mock(side_effect=Blocked("unfenced"))
        drill.target = Mock()
        drill.kube = Mock()
        for action in (drill.remove, drill.join):
            with self.assertRaises(Blocked):
                action()
        drill.target.assert_not_called()
        drill.kube.assert_not_called()

    def test_requires_exact_two_survivors_and_leader(self):
        baseline = {"cluster_id": 4, "survivor_ids": [1, 2]}
        members = {"header": {"cluster_id": 4}, "members": [{"ID": 1}, {"ID": 2}]}
        statuses = [{"Status": {"header": {"cluster_id": 4, "member_id": i},
                                 "leader": 1}} for i in (1, 2)]
        replacement.validate_removed(baseline, members, statuses)
        with self.assertRaises(Blocked):
            replacement.validate_removed(baseline, members, statuses[:1])
        members["members"].append({"ID": 3})
        with self.assertRaises(Blocked):
            replacement.validate_removed(baseline, members, statuses)

    def test_private_backups_are_checksum_verified(self):
        with tempfile.TemporaryDirectory() as temporary:
            target = Path(temporary)
            names = ["k3s-server-token", "etcd-snapshot-test", "test-platform.tar.gz"]
            lines = []
            for name in names:
                path = target / name
                path.write_bytes(b"fixture")
                path.chmod(0o600)
                lines.append(hashlib.sha256(b"fixture").hexdigest() + "  " + name)
            (target / "SHA256SUMS").write_text("\n".join(lines))
            self.assertEqual(set(replacement.verify_backups(target)), set(names))
            (target / names[0]).write_bytes(b"corrupted")
            with self.assertRaises(Blocked):
                replacement.verify_backups(target)


if __name__ == "__main__":
    unittest.main()
