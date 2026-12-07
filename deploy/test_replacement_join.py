import unittest
import json
import os
import pathlib
import stat
import tempfile

from replacement_join import (
    STAGING_TAINT, UnsafeJoinConfig, build_join_config, verify_survivor_compatibility,
    write_join_config_exclusive,
)


class JoinConfigTest(unittest.TestCase):
    def setUp(self):
        self.live = {
            "cluster-init": True,
            "node-name": "old-primary",
            "node-ip": "192.0.2.1",
            "advertise-address": "192.0.2.1",
            "cluster-cidr": "10.244.0.0/16",
            "service-cidr": "10.43.0.0/16",
            "flannel-backend": "none",
            "disable-network-policy": True,
            "tls-san": ["192.0.2.10"],
        }

    def test_primary_config_becomes_join_only(self):
        cfg = build_join_config(self.live, "replacement", "192.0.2.4",
                                "https://192.0.2.10:6443", "test-token")
        self.assertNotIn("cluster-init", cfg)
        self.assertNotIn("cluster-reset", cfg)
        self.assertEqual(cfg["server"], "https://192.0.2.10:6443")
        self.assertEqual(cfg["node-name"], "replacement")
        self.assertEqual(cfg["cluster-cidr"], self.live["cluster-cidr"])
        self.assertIn("192.0.2.4", cfg["tls-san"])

    def test_rejects_unreviewed_settings(self):
        for key in ("cluster-reset", "secrets-encryption", "data-dir"):
            with self.subTest(key=key):
                with self.assertRaises(UnsafeJoinConfig):
                    build_join_config({**self.live, key: True}, "replacement",
                                      "192.0.2.4", "https://192.0.2.10:6443", "token")

    def test_rejects_unsafe_inputs(self):
        for name, ip, url, token in (
            ("bad/name", "192.0.2.4", "https://192.0.2.10:6443", "token"),
            ("new", "::1", "https://192.0.2.10:6443", "token"),
            ("new", "192.0.2.4", "http://192.0.2.10:6443", "token"),
            ("new", "192.0.2.4", "https://192.0.2.10:6443", "token\ninjected"),
        ):
            with self.subTest(name=name, ip=ip, url=url):
                with self.assertRaises(UnsafeJoinConfig):
                    build_join_config(self.live, name, ip, url, token)

    def test_write_is_private_and_never_overwrites(self):
        with tempfile.TemporaryDirectory() as directory:
            target = pathlib.Path(directory) / "config.yaml"
            cfg = build_join_config(self.live, "replacement", "192.0.2.4",
                                    "https://192.0.2.10:6443", "private-token")
            write_join_config_exclusive(target, cfg)
            self.assertEqual(stat.S_IMODE(target.stat().st_mode), 0o600)
            self.assertEqual(json.loads(target.read_text())["token"], "private-token")
            with self.assertRaises(FileExistsError):
                write_join_config_exclusive(target, {"token": "different"})
            self.assertEqual(json.loads(target.read_text())["token"], "private-token")
            link = pathlib.Path(directory) / "link.yaml"
            os.symlink(target, link)
            with self.assertRaises(FileExistsError):
                write_join_config_exclusive(link, {"token": "different"})

    def test_rejects_invalid_sans(self):
        with self.assertRaises(UnsafeJoinConfig):
            build_join_config({**self.live, "tls-san": "not-a-list"}, "replacement",
                              "192.0.2.4", "https://192.0.2.10:6443", "token")

    def test_requires_consistent_survivors(self):
        joining = {**self.live, "server": "https://192.0.2.10:6443", "token": "token"}
        joining.pop("cluster-init")
        verify_survivor_compatibility([self.live, joining])
        for configs in ([self.live], [self.live, {**joining, "cluster-cidr": "10.0.0.0/8"}],
                        [self.live, {**joining, "secrets-encryption": True}]):
            with self.subTest(configs=len(configs)):
                with self.assertRaises(UnsafeJoinConfig):
                    verify_survivor_compatibility(configs)

    def test_previously_replaced_survivor_is_accepted(self):
        joining = {**self.live, "node-taint": [STAGING_TAINT]}
        verify_survivor_compatibility([self.live, joining])
        rendered = build_join_config(joining, "replacement", "192.0.2.4",
                                     "https://192.0.2.10:6443", "token")
        self.assertNotIn("node-taint", rendered)
        with self.assertRaises(UnsafeJoinConfig):
            verify_survivor_compatibility([self.live, {**joining, "node-taint": ["other:NoExecute"]}])


if __name__ == "__main__":
    unittest.main()
