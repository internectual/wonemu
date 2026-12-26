import subprocess
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "python"))
import wonemu  # noqa: E402


class PythonWrapperTests(unittest.TestCase):
    def test_backend_metadata_and_parsing(self):
        self.assertEqual(
            wonemu.BACKEND_KINDS,
            {
                "tribesnext": {"auth": None, "master": "url", "irc": "chat"},
                "native": {"auth": None, "master": None, "irc": None},
                "torque": {"master": "endpoint"},
                "mesh": {"auth": None, "master": None, "irc": None},
            },
        )
        defaults = wonemu.default_backends()
        self.assertEqual(len(defaults), 2)
        self.assertEqual(wonemu.parse_backends(wonemu.format_backends(defaults)), defaults)
        with self.assertRaises(ValueError):
            wonemu.parse_backends('[{"kind":"native","auth":false}]')
        mesh = defaults + [{"kind": "mesh", "auth": True, "master": True, "irc": True}]
        self.assertEqual(wonemu.parse_backends(wonemu.format_backends(mesh)), mesh)
        mesh_only = [{"kind": "mesh", "auth": True, "master": True, "irc": True}]
        self.assertEqual(wonemu.parse_backends(wonemu.format_backends(mesh_only)), mesh_only)
        with self.assertRaises(ValueError):
            wonemu.parse_backends('[{"kind":"unknown","auth":true}]')

    def test_cd_key_and_user_ids(self):
        key = wonemu.generate_cd_key()
        self.assertTrue(wonemu.cd_key_is_valid(key))
        self.assertFalse(wonemu.cd_key_is_valid("AAAA-AAAA-AAAA-AAAA-AAAA"))
        self.assertGreaterEqual(wonemu.local_auth_user_id("Tester"), 1000000000)

    def test_in_process_emulator_and_health(self):
        cfg = {
            "base_port": 0,
            "backends": [{"kind": "native", "auth": True, "master": False, "irc": False}],
        }
        with wonemu.Emulator(cfg) as emu:
            ports = emu.ports
            self.assertGreater(ports["directory"], 0)
            info = wonemu.health(ports["directory"])
            self.assertIsNotNone(info)
            self.assertEqual(info["identity"], wonemu.IDENTITY.decode("ascii"))
            self.assertEqual(emu.identity()["ports"]["directory"], ports["directory"])

    def test_cli_forwarding(self):
        res = subprocess.run(
            [sys.executable, str(Path(__file__).resolve().parent.parent / "python/wonemu.py"), "--generate-cd-key"],
            check=True,
            capture_output=True,
            text=True,
        )
        self.assertTrue(wonemu.cd_key_is_valid(res.stdout.strip()))


if __name__ == "__main__":
    unittest.main()
