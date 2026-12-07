import importlib.util
import pathlib
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location(
    "replacement", pathlib.Path(__file__).with_name("node-replacement-preflight.py")
)
replacement = importlib.util.module_from_spec(spec)
spec.loader.exec_module(replacement)


def node(name, ip, ready=True):
    return {
        "metadata": {"name": name, "labels": {"node-role.kubernetes.io/etcd": "true"}},
        "status": {
            "addresses": [{"type": "InternalIP", "address": ip}],
            "conditions": [{"type": "Ready", "status": "True" if ready else "False"}],
        },
    }


class PreflightTest(unittest.TestCase):
    def setUp(self):
        self.nodes = {"items": [
            node("a", "192.0.2.1"), node("b", "192.0.2.2"),
            node("c", "192.0.2.3"),
        ]}
        self.volumes = {"items": [
            {"metadata": {"name": "vol"}, "status": {"robustness": "healthy"}}
        ]}

    def test_primary_or_nonprimary(self):
        for old in ("a", "c"):
            errors, warnings = replacement.assess(
                self.nodes, self.volumes, old, "new", "192.0.2.4"
            )
            self.assertEqual(errors, [])
            self.assertTrue(any("etcd quorum" in w for w in warnings))
            self.assertTrue(any("fenced" in w for w in warnings))

    def test_refuses_conflicts_and_unhealthy_storage(self):
        self.volumes["items"][0]["status"]["robustness"] = "degraded"
        errors, _ = replacement.assess(self.nodes, self.volumes, "c", "a", "192.0.2.1")
        self.assertTrue(any("already registered" in e for e in errors))
        self.assertTrue(any("already assigned" in e for e in errors))
        self.assertTrue(any("not healthy" in e for e in errors))

    def test_requires_two_survivors(self):
        self.nodes["items"][0] = node("a", "192.0.2.1", False)
        errors, _ = replacement.assess(self.nodes, self.volumes, "c", "new", "192.0.2.4")
        self.assertTrue(any("fewer than two" in e for e in errors))

    def test_invalid_ip_and_missing_old(self):
        errors, _ = replacement.assess(self.nodes, self.volumes, "lost", "new", "invalid")
        self.assertGreaterEqual(len(errors), 2)

    def test_post_loss_blocks_while_node_is_ready(self):
        errors, _ = replacement.assess(
            self.nodes, self.volumes, "c", "new", "192.0.2.4", "after-loss"
        )
        self.assertTrue(any("still Ready" in e for e in errors))
        self.nodes["items"][2] = node("c", "192.0.2.3", False)
        errors, warnings = replacement.assess(
            self.nodes, self.volumes, "c", "new", "192.0.2.4", "after-loss"
        )
        self.assertEqual(errors, [])
        self.assertTrue(any("not fencing" in w for w in warnings))

    def test_ipv6_is_not_supported(self):
        errors, _ = replacement.assess(self.nodes, self.volumes, "c", "new", "2001:db8::1")
        self.assertTrue(any("valid IP" in e for e in errors))

    def test_partial_checks_never_authorize_execution(self):
        replicas = {"items": [{"spec": {"volumeName": "vol", "nodeID": "a",
                                        "healthyAt": "2026-01-01", "failedAt": ""},
                               "status": {"currentState": "running"}}]}
        with patch.object(replacement, "get_json", side_effect=[self.nodes, self.volumes, replicas]):
            result = replacement.main([
                "--old-node", "c", "--new-node", "new", "--new-ip", "192.0.2.4"
            ])
        self.assertEqual(result, 2)

    def test_replica_only_on_lost_node_blocks(self):
        replicas = {"items": [{"spec": {"volumeName": "vol", "nodeID": "c",
                                        "healthyAt": "2026-01-01", "failedAt": ""},
                               "status": {"currentState": "running"}}]}
        errors, _ = replacement.assess(
            self.nodes, self.volumes, "c", "new", "192.0.2.4", replicas=replicas
        )
        self.assertTrue(any("no running healthy-marked replica" in e for e in errors))

    def test_degraded_allowed_only_after_loss_with_surviving_replica(self):
        self.volumes["items"][0]["status"]["robustness"] = "degraded"
        self.nodes["items"][2] = node("c", "192.0.2.3", False)
        replicas = {"items": [{"spec": {"volumeName": "vol", "nodeID": "a",
                                        "healthyAt": "2026-01-01", "failedAt": ""},
                               "status": {"currentState": "running"}}]}
        errors, warnings = replacement.assess(
            self.nodes, self.volumes, "c", "new", "192.0.2.4", "after-loss", replicas
        )
        self.assertEqual(errors, [])
        self.assertTrue(any("only one" in w for w in warnings))

    def test_etcd_members_and_survivors_are_correlated_by_ip(self):
        members = {"header": {"cluster_id": 9}, "members": [
            {"ID": i, "name": f"member-{i}", "clientURLs": [f"https://192.0.2.{i}:2379"]}
            for i in (1, 2, 3)
        ]}
        for i, node_item in enumerate(self.nodes["items"], start=1):
            node_item["metadata"]["annotations"] = {
                "etcd.k3s.cattle.io/node-address": f"192.0.2.{i}",
                "etcd.k3s.cattle.io/node-name": f"member-{i}",
            }
        statuses = [{"Status": {"header": {"cluster_id": 9, "member_id": i},
                                 "leader": 1}} for i in (1, 2)]
        self.assertEqual(replacement.assess_etcd(self.nodes, "c", members, statuses), [])
        statuses[0]["Status"]["leader"] = statuses[1]["Status"]["leader"] = 3
        self.assertEqual(replacement.assess_etcd(
            self.nodes, "c", members, statuses, before_loss=True), [])
        self.assertTrue(replacement.assess_etcd(self.nodes, "c", members, statuses))
        statuses[0]["Status"]["leader"] = 1
        statuses[1]["Status"]["leader"] = 3
        self.assertTrue(replacement.assess_etcd(self.nodes, "c", members, statuses))
        statuses[1]["Status"]["leader"] = 1
        self.nodes["items"][2]["metadata"]["annotations"]["etcd.k3s.cattle.io/node-name"] = "wrong"
        self.assertTrue(replacement.assess_etcd(self.nodes, "c", members, statuses))
        members["members"][2]["clientURLs"] = []
        self.assertTrue(replacement.assess_etcd(self.nodes, "c", members, statuses))

    def test_etcd_refuses_missing_survivor(self):
        members = {"header": {"cluster_id": 9}, "members": [
            {"ID": i, "clientURLs": [f"https://192.0.2.{i}:2379"]}
            for i in (1, 2, 3)
        ]}
        statuses = [{"Status": {"header": {"cluster_id": 9, "member_id": 1}, "leader": 1}}]
        self.assertTrue(replacement.assess_etcd(self.nodes, "c", members, statuses))


if __name__ == "__main__":
    unittest.main()
