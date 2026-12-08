import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

DEPLOY_DIR = Path(__file__).resolve().parent
if str(DEPLOY_DIR) not in sys.path:
    sys.path.insert(0, str(DEPLOY_DIR))

import slot_manager  # noqa: E402


class FakeBridge:
    def __init__(self, mem_total_kb=4010000, swap_total_kb=0, cpus=1, precheck_results=None):
        self.mem_total_kb = mem_total_kb
        self.swap_total_kb = swap_total_kb
        self.cpus = cpus
        self.files = {}
        self.perms = {}
        self.commands = []
        self.units_active = set()
        self.closed = False
        self.precheck_results = precheck_results

    def exec(self, node_id, cmd, timeout=45):
        self.commands.append(cmd)
        if "awk '/MemTotal:" in cmd:
            return f"{self.mem_total_kb // 1024} {self.swap_total_kb // 1024}\n{self.cpus}", "", 0
        if "chmod 750 /etc/openflux" in cmd:
            self.perms["prep_cmd"] = cmd
            return "", "", 0
        if "test -x /usr/local/bin/openflux" in cmd:
            return "OK", "", 0
        if cmd.startswith("chown ") and "mv -f " in cmd:
            owner = cmd.split()[1]
            mode = cmd.split("chmod ")[1].split()[0]
            src = cmd.split("mv -f ")[1].split()[0]
            dst = cmd.split("mv -f ")[1].split()[1]
            self.files[dst] = self.files.pop(src)
            self.perms[dst] = (owner, mode)
            return "", "", 0
        if cmd.startswith("python3 /tmp/.of_precheck_"):
            tmp_script = cmd.split("python3 ")[1].split()[0]
            self.files.pop(tmp_script, None)
            if self.precheck_results is not None:
                return json.dumps(self.precheck_results), "", 0
            hashes = cmd.split(";")[0].split()[2:]
            return json.dumps([{"ok": True, "raw431_bytes": 2985, "objects": 0} for _ in hashes]), "", 0
        if "--make-link -" in cmd:
            tmp_path = cmd.split("< ")[1].split(";")[0].strip()
            cfg = json.loads(self.files.pop(tmp_path))
            res = {
                "link": f"openflux://v1/SYNTH_{cfg['secret'][:8]}_{len(cfg['transports'])}",
                "config": cfg,
                "context": cfg["context"],
                "cfg_echo": cfg,
            }
            return json.dumps(res), "", 0
        if "systemctl restart " in cmd:
            svc = cmd.split("systemctl restart ")[1].split()[0]
            self.units_active.add(svc)
            return "inv-12345", "", 0
        if "systemctl is-active" in cmd:
            svc = cmd.split("systemctl is-active ")[1].split()[0]
            state = "active" if svc in self.units_active else "inactive"
            return (
                f"{state}\n---PID---\n1234\n---SS---\n"
                "ESTAB 0 0 198.51.100.1:50000 87.250.251.159:443 users:((\"openflux\",pid=1234,fd=6))\n"
                "---J---\nTransport: boards, boards (session)\nRunning as EXIT NODE (mode=proxy)",
                "",
                0,
            )
        if cmd.startswith("test -f /etc/openflux/slots/"):
            path = cmd.split("test -f ")[1].split(" &&")[0]
            if path in self.files:
                return self.files[path], "", 0
            return "", "", 1
        if "for u in /etc/systemd/system/openflux-slot-*.service" in cmd:
            lines = []
            for p in sorted(self.files):
                if p.startswith("/etc/systemd/system/openflux-slot-") and p.endswith(".service"):
                    svc = p.rsplit("/", 1)[-1]
                    st = "active" if svc in self.units_active else "inactive"
                    lines.append(f"{svc}|{st}|1234|29000|17600000")
            return "\n".join(lines), "", 0
        if "systemctl stop " in cmd and "systemctl daemon-reload" in cmd:
            for p in list(self.files):
                if "s01" in p:
                    del self.files[p]
            return "", "", 0
        return "", "", 0

    def push(self, node_id, local_path, remote_path):
        self.files[remote_path] = Path(local_path).read_text(encoding="utf-8")

    def close(self):
        self.closed = True


class SlotManagerTests(unittest.TestCase):
    def test_rejects_reserved_and_bad_slot_ids(self):
        for bad in ("", "swe", "default", "../x", "BadCase", "a b"):
            with self.assertRaises(ValueError):
                slot_manager.validate_slot_id(bad)
        self.assertEqual("s01", slot_manager.validate_slot_id("s01"))
        self.assertEqual("pro_01-swe", slot_manager.validate_slot_id("pro_01-swe"))

    def test_provision_dual_board_rotate_and_remove_with_permissions(self):
        orig_loader = slot_manager._load_bridge
        try:
            fake_swe = FakeBridge(mem_total_kb=4010000, swap_total_kb=0, cpus=1)
            slot_manager._load_bridge = lambda m=None: fake_swe
            res = slot_manager.provision_slot(
                "s01",
                "swe",
                "https://boards.yandex.ru/whiteboard/?hash=111111aaaa11",
                backup_board_url="https://boards.yandex.ru/whiteboard/?hash=222222bbbb22",
                precheck=True,
            )
            self.assertTrue(res["ok"])
            self.assertEqual(["boards", "boards-2"], res["transports"])
            self.assertEqual("swe_noswap", res["limits"]["tier"])
            self.assertEqual("95MiB", res["limits"]["gomemlimit"])
            self.assertEqual("155M", res["limits"]["memory_max"])
            self.assertEqual("25%", res["limits"]["cpu_quota"])
            self.assertEqual("127.0.0.1:10809", res["outbound_socks5"])

            prep = fake_swe.perms["prep_cmd"]
            self.assertIn("chown root:openflux-pilot /etc/openflux /etc/openflux/slots", prep)
            self.assertIn("chmod 750 /etc/openflux /etc/openflux/slots", prep)
            self.assertIn("chmod 700 /etc/openflux/keys", prep)

            conf = fake_swe.files["/etc/openflux/slots/s01.conf"]
            self.assertEqual(("root:openflux-pilot", "640"), fake_swe.perms["/etc/openflux/slots/s01.conf"])
            self.assertEqual(("root:root", "600"), fake_swe.perms["/etc/openflux/keys/slot_s01.key"])
            self.assertIn("CookieStore = /var/lib/openflux-slot-s01/cookies.json", conf)
            self.assertIn("[Transport boards]\nType = boards\nPriority = 100\nURL = https://boards.yandex.ru/whiteboard/?hash=111111aaaa11", conf)
            self.assertIn("[Transport boards-2]\nType = boards\nPriority = 50\nURL = https://boards.yandex.ru/whiteboard/?hash=222222bbbb22", conf)

            unit = fake_swe.files["/etc/systemd/system/openflux-slot-s01.service"]
            self.assertIn("--config=/etc/openflux/slots/s01.conf --negotiate --encryption-key-file=%d/slot.key --outbound-socks5=127.0.0.1:10809", unit)
            self.assertIn("ReadOnlyPaths=/usr/local/bin/openflux /etc/openflux/slots/s01.conf", unit)

            old_key = fake_swe.files["/etc/openflux/keys/slot_s01.key"]
            rot = slot_manager.rotate_slot(
                "s01",
                "swe",
                backup_board_url="https://boards.yandex.ru/whiteboard/?hash=333333cccc33",
                precheck=True,
            )
            self.assertTrue(rot["ok"])
            self.assertNotEqual(old_key, fake_swe.files["/etc/openflux/keys/slot_s01.key"])
            rot_conf = fake_swe.files["/etc/openflux/slots/s01.conf"]
            self.assertIn("111111aaaa11", rot_conf)
            self.assertIn("333333cccc33", rot_conf)

            rm = slot_manager.remove_slot("s01", "swe")
            self.assertTrue(rm["ok"])
            self.assertNotIn("/etc/openflux/slots/s01.conf", fake_swe.files)
            self.assertNotIn("/etc/openflux/slots/s01.json", fake_swe.files)
            self.assertNotIn("/etc/openflux/keys/slot_s01.key", fake_swe.files)
            self.assertNotIn("/etc/systemd/system/openflux-slot-s01.service", fake_swe.files)
        finally:
            slot_manager._load_bridge = orig_loader

    def test_provision_pool_pairs_precheck_and_pacing(self):
        orig_loader = slot_manager._load_bridge
        try:
            fake = FakeBridge()
            slot_manager._load_bridge = lambda m=None: fake
            with tempfile.NamedTemporaryFile("w", suffix=".txt", delete=False, encoding="utf-8") as fh:
                fh.write(
                    "# primary,backup\n"
                    "https://boards.yandex.ru/whiteboard/?hash=aaaaaa111111,https://boards.yandex.ru/whiteboard/?hash=bbbbbb222222\n"
                    "https://boards.yandex.ru/whiteboard/?hash=cccccc333333,https://boards.yandex.ru/whiteboard/?hash=dddddd444444\n"
                )
                p = Path(fh.name)
            try:
                with patch("slot_manager.time.sleep") as sleep_mock:
                    out = slot_manager.provision_pool("swe", p, prefix="pro", start_index=1, inter_slot_delay_s=2.5)
                self.assertEqual(2, out["count"])
                self.assertEqual("pro01", out["slots"][0]["slot_id"])
                self.assertEqual("pro02", out["slots"][1]["slot_id"])
                sleep_mock.assert_called_once_with(2.5)
            finally:
                p.unlink(missing_ok=True)
        finally:
            slot_manager._load_bridge = orig_loader

    def test_provision_pool_rejects_dirty_board_on_precheck(self):
        orig_loader = slot_manager._load_bridge
        try:
            fake = FakeBridge(precheck_results=[
                {"ok": True, "raw431_bytes": 2985, "objects": 0},
                {"ok": True, "raw431_bytes": 15000, "objects": 12},
            ])
            slot_manager._load_bridge = lambda m=None: fake
            with tempfile.NamedTemporaryFile("w", suffix=".txt", delete=False, encoding="utf-8") as fh:
                fh.write("https://boards.yandex.ru/whiteboard/?hash=aaaaaa111111,https://boards.yandex.ru/whiteboard/?hash=bbbbbb222222\n")
                p = Path(fh.name)
            try:
                with self.assertRaises(ValueError):
                    slot_manager.provision_pool("swe", p, prefix="pro")
                self.assertNotIn("/etc/openflux/slots/pro01.conf", fake.files)
            finally:
                p.unlink(missing_ok=True)
        finally:
            slot_manager._load_bridge = orig_loader


if __name__ == "__main__":
    unittest.main()
