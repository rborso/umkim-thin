import os
from pathlib import Path
import tempfile
import unittest

from replacement_target_preflight import assess, no_k3s_state


class TargetDiskTest(unittest.TestCase):
    def setUp(self):
        self.disk = {"path": "/dev/vdb", "type": "disk", "size": 1000,
                     "fstype": None, "mountpoints": [None]}

    def test_blank_disk(self):
        self.assertEqual(assess(self.disk, [], "/dev/vdb", 1000), [])

    def test_blocks_in_use_and_signatures(self):
        disk = {**self.disk, "children": [{"path": "/dev/vdb1"}],
                "mountpoints": ["/data"], "fstype": "ext4"}
        self.assertEqual(len(assess(disk, [{"type": "gpt"}], "/dev/vdb", 1000)), 4)

    def test_blocks_wrong_identity(self):
        errors = assess(self.disk, [], "/dev/vdc", 2000)
        self.assertEqual(len(errors), 2)

    def test_blocks_partition(self):
        self.assertTrue(assess({**self.disk, "type": "part"}, [], "/dev/vdb", 1000))

    def test_only_empty_selinux_package_directories_are_allowed(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            (root / "agent/containerd/io.containerd.snapshotter.v1.overlayfs/snapshots").mkdir(parents=True)
            (root / "data").mkdir()
            self.assertTrue(no_k3s_state(root, owner=os.getuid()))
            (root / "data" / "state").touch()
            self.assertFalse(no_k3s_state(root, owner=os.getuid()))
            (root / "data" / "state").unlink()
            (root / "server").mkdir()
            self.assertFalse(no_k3s_state(root, owner=os.getuid()))


if __name__ == "__main__":
    unittest.main()
