#!/usr/bin/env python3
"""OpenFlux dual-board multi-slot deployment & key-rotation manager for AeroTun nodes.

All node addresses/credentials come from infra/manifest.json via ClusterBridge.
Never stores real board URLs, private keys, or openflux:// URIs in the repo.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import secrets
import sys
import tempfile
import time
from pathlib import Path
from typing import Any
from urllib.parse import parse_qs, urlparse

DEPLOY_DIR = Path(__file__).resolve().parent
UNIT_TEMPLATE_PATH = DEPLOY_DIR / "openflux-slot.service.tmpl"

DEFAULT_BOT_ROOT = Path(os.environ.get("AEROTUN_ROOT", r"a:\Program\aerotunvpn_bot"))
if not DEFAULT_BOT_ROOT.exists():
    DEFAULT_BOT_ROOT = DEPLOY_DIR.parent.parent

SLOT_ID_RE = re.compile(r"^[a-z0-9][a-z0-9_-]{0,31}$")
RESERVED_SLOT_IDS = {"swe", "default"}

DEFAULT_NODE_ID = "swe"
DEFAULT_SWE_SOCKS5 = "127.0.0.1:10809"
KEY_DIR = "/etc/openflux/keys"
META_DIR = "/etc/openflux/slots"
REMOTE_BIN = "/usr/local/bin/openflux"
MAX_CLEAN_431_BYTES = 10 * 1024
MAX_CLEAN_OBJECTS = 0
DEFAULT_POOL_DELAY_SEC = 2.5

_CONF_URL_RE = re.compile(r"^\s*URL\s*=\s*(.+?)\s*$")
_CONF_SECTION_RE = re.compile(r"^\s*\[Transport\s+([^\]]+)\]\s*$")

_REMOTE_PRECHECK_SCRIPT = r"""import base64, hashlib, http.cookiejar, json, os, secrets, socket, ssl, struct, sys, urllib.error, urllib.request
HOST = "boards.yandex.ru"
DEF_WS = "socket33.boards.yandex.ru"
UA = "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/153.0.0.0 Mobile Safari/537.36"

class NoRedir(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None

def post_api(op, h, act, content, to):
    b = base64.b64encode(json.dumps(content, separators=(",", ":")).encode()).decode()
    req = urllib.request.Request(f"https://{HOST}/api", data=json.dumps({"action": act, "content": b}).encode(), method="POST",
        headers={"User-Agent": UA, "Content-Type": "application/json", "X-Requested-With": "XMLHttpRequest",
                 "Referer": f"https://{HOST}/guest/?hash={h}", "Origin": f"https://{HOST}"})
    with op.open(req, timeout=to) as r:
        d = r.read()
        return json.loads(d.decode()) if d else {}

def rx(s, n):
    out = bytearray()
    while len(out) < n:
        c = s.recv(n - len(out))
        if not c: raise ConnectionError("eof")
        out.extend(c)
    return bytes(out)

def ws_tx(s, p, op=0x1):
    m = os.urandom(4); l = len(p); hdr = bytearray([0x80 | op])
    if l < 126: hdr.append(0x80 | l)
    elif l < 65536: hdr.append(0x80 | 126); hdr.extend(struct.pack("!H", l))
    else: hdr.append(0x80 | 127); hdr.extend(struct.pack("!Q", l))
    hdr.extend(m); s.sendall(bytes(hdr) + bytes(b ^ m[i % 4] for i, b in enumerate(p)))

def ws_rx(s):
    buf = bytearray()
    while True:
        h = rx(s, 2); fin = (h[0] & 0x80) != 0; op = h[0] & 0x0F; msk = (h[1] & 0x80) != 0; l = h[1] & 0x7F
        if l == 126: l = struct.unpack("!H", rx(s, 2))[0]
        elif l == 127: l = struct.unpack("!Q", rx(s, 8))[0]
        mk = rx(s, 4) if msk else b""; d = rx(s, l)
        if msk: d = bytes(b ^ mk[i % 4] for i, b in enumerate(d))
        if op == 0x8: return op, bytes(buf)
        if op == 0x9: ws_tx(s, d, 0xA); continue
        if op == 0xA: continue
        buf.extend(d)
        if fin: return op, bytes(buf)

def probe(h):
    jar = http.cookiejar.CookieJar()
    op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar), NoRedir())
    try:
        with op.open(urllib.request.Request(f"https://{HOST}/whiteboard/?hash={h}", headers={"User-Agent": UA}), timeout=12) as r:
            r.read()
    except urllib.error.HTTPError as e:
        loc = e.headers.get("Location", "") if e.headers else ""
        if 300 <= e.code < 400:
            if "showcaptchafast" in loc: return {"ok": False, "error": "captcha required"}
        else: return {"ok": False, "error": f"http {e.code}"}
    name = "chk_" + secrets.token_hex(3)
    post_api(op, h, "request-guest-token", {"name": name, "hash": h}, 12)
    jwt = ""; cks = []
    for c in jar:
        cks.append(f"{c.name}={c.value}")
        if c.name == f"token_{h}": jwt = c.value
    if not jwt: return {"ok": False, "error": "jwt missing"}
    p = jwt.split(".")[1]; p += "=" * ((4 - len(p) % 4) % 4)
    uh = str(json.loads(base64.urlsafe_b64decode(p).decode()).get("u", ""))
    info = post_api(op, h, "get-whiteboard-info", {"hash": h}, 12)
    err = info.get("error")
    if isinstance(err, dict) and (err.get("code") or err.get("description")):
        return {"ok": False, "error": f"api {err.get('code')}: {err.get('description')}"}
    pres = info.get("presentation", {}); props = pres.get("properties", {}) if isinstance(pres, dict) else {}
    slide = str(props.get("current_slide") or h)
    ws = DEF_WS
    srvs = info.get("socket_servers") or []
    if srvs and isinstance(srvs[0], dict) and srvs[0].get("ip"): ws = str(srvs[0]["ip"])
    ctx = ssl.create_default_context()
    rs = socket.create_connection((ws, 443), timeout=20)
    s = ctx.wrap_socket(rs, server_hostname=ws)
    try:
        s.settimeout(20)
        k = base64.b64encode(os.urandom(16)).decode()
        s.sendall((f"GET /socket.io/?EIO=4&transport=websocket HTTP/1.1\r\nHost: {ws}\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: {k}\r\nSec-WebSocket-Version: 13\r\nOrigin: https://{HOST}\r\nUser-Agent: {UA}\r\nCookie: {'; '.join(cks)}\r\n\r\n").encode())
        hdr = bytearray()
        while b"\r\n\r\n" not in hdr:
            ch = s.recv(4096)
            if not ch: raise ConnectionError("ws eof")
            hdr.extend(ch)
        if b" 101 " not in hdr.split(b"\r\n", 1)[0]: return {"ok": False, "error": "ws upgrade failed"}
        ws_rx(s); ws_tx(s, b"40"); ws_rx(s)
        ws_tx(s, b"420" + json.dumps(["im", {"operation": "subscribe", "user": None}], separators=(",", ":")).encode())
        while True:
            oc, m = ws_rx(s)
            if oc == 0x8: return {"ok": False, "error": "ws closed before subscribed"}
            if b'"subscribed"' in m: break
        sub = {"action": "subscribe-slide-dashboard", "participant": uh, "data": {
            "session": "", "dashboard": slide, "presentation": h,
            "properties": {"guest_mode": True, "guest_role": 1, "current_slide": slide},
            "participant_team_role": -1, "participant": uh,
            "options": {"type": "landing", "participant": {"hash": uh, "partner": "yandex", "userHash": uh, "name": name, "additional": {"guest": True}, "module": "yandex", "presentation": h}}}}
        ws_tx(s, b"421" + json.dumps(["dashboard", sub], separators=(",", ":")).encode())
        while True:
            oc, m = ws_rx(s)
            if oc == 0x8: return {"ok": False, "error": "ws closed before 431"}
            if m.startswith(b"431"):
                idx = m.find(b"[")
                objs = []
                if idx >= 0:
                    arr = json.loads(m[idx:].decode())
                    if isinstance(arr, list) and arr and isinstance(arr[0], dict):
                        objs = arr[0].get("objects") or []
                return {"ok": True, "raw431_bytes": len(m), "objects": len(objs)}
    finally:
        s.close()

out = []
for h in sys.argv[1:]:
    try: out.append(probe(h))
    except Exception as ex: out.append({"ok": False, "error": str(ex)})
print(json.dumps(out))
"""


def _load_bridge(manifest_path: Path | None = None):
    bot_root = manifest_path.parent.parent if manifest_path else DEFAULT_BOT_ROOT
    tools_dir = str(bot_root / "tools")
    if tools_dir not in sys.path:
        sys.path.insert(0, tools_dir)
    from cluster_bridge import ClusterBridge  # type: ignore

    mpath = manifest_path or (bot_root / "infra" / "manifest.json")
    return ClusterBridge(str(mpath))


def validate_slot_id(slot_id: str) -> str:
    """Validate slot identifier so it stays safe for systemd and filenames."""
    sid = (slot_id or "").strip()
    if not SLOT_ID_RE.match(sid) or sid in RESERVED_SLOT_IDS:
        raise ValueError(
            f"Invalid slot_id {slot_id!r}: must match ^[a-z0-9][a-z0-9_-]{{0,31}}$ "
            f"and not be in {sorted(RESERVED_SLOT_IDS)}"
        )
    return sid


def validate_board_url(url: str) -> str:
    """Validate an HTTPS Yandex Boards (or carrier) document URL."""
    cleaned = (url or "").strip()
    parsed = urlparse(cleaned)
    if parsed.scheme != "https" or not parsed.netloc:
        raise ValueError("board_url must be a valid https:// URL")
    return cleaned


def _extract_board_hash(board_url: str) -> str:
    parsed = urlparse(board_url)
    hashes = parse_qs(parsed.query).get("hash") or []
    h = (hashes[0] if hashes else "").strip()
    if not h or not re.fullmatch(r"[A-Za-z0-9_-]{6,128}", h):
        raise ValueError(f"Board URL missing valid ?hash= parameter")
    return h


def _mask_hash(board_hash: str) -> str:
    return f"{board_hash[:8]}..." if len(board_hash) > 8 else board_hash


def service_name_for(slot_id: str) -> str:
    return f"openflux-slot-{slot_id}.service"


def conf_path_for(slot_id: str) -> str:
    return f"{META_DIR}/{slot_id}.conf"


def _node_tier_defaults(bridge, node_id: str, outbound_socks5: str | None) -> dict[str, Any]:
    """Choose safe GOMEMLIMIT / MemoryHigh / MemoryMax / CPUQuota from remote RAM, swap, and vCPU count."""
    probe_cmd = (
        "awk '/MemTotal:/ {mt=int($2/1024)} /SwapTotal:/ {st=int($2/1024)} "
        "END {print mt, st}' /proc/meminfo; nproc"
    )
    out, _, code = bridge.exec(node_id, probe_cmd)
    mem_mb, swap_mb, cpus = 1024, 0, 1
    if code == 0 and out.strip():
        lines = out.strip().splitlines()
        mem_parts = lines[0].split()
        if mem_parts and mem_parts[0].isdigit():
            mem_mb = int(mem_parts[0])
        if len(mem_parts) > 1 and mem_parts[1].isdigit():
            swap_mb = int(mem_parts[1])
        if len(lines) > 1 and lines[1].strip().isdigit():
            cpus = max(1, int(lines[1].strip()))

    low_ram = mem_mb <= 1536
    no_swap = swap_mb == 0
    eff_socks = outbound_socks5
    if eff_socks is None and node_id == "swe":
        eff_socks = DEFAULT_SWE_SOCKS5

    after_units = ["network-online.target"]
    wants_units = ["network-online.target"]
    if eff_socks:
        after_units.append("xray-openflux.service")
        wants_units.append("xray-openflux.service")

    if low_ram:
        tier = "compact_1gb"
        gomemlimit, memory_high, memory_max = "95MiB", "120M", "155M"
    elif no_swap:
        tier = "swe_noswap" if node_id == "swe" else "standard_noswap"
        gomemlimit, memory_high, memory_max = "95MiB", "120M", "155M"
    else:
        tier = "standard"
        gomemlimit, memory_high, memory_max = "110MiB", "140M", "180M"

    cpu_quota = "25%" if cpus <= 1 else "40%"

    return {
        "mem_total_mb": mem_mb,
        "swap_total_mb": swap_mb,
        "cpus": cpus,
        "tier": tier,
        "gomemlimit": gomemlimit,
        "memory_high": memory_high,
        "memory_max": memory_max,
        "cpu_quota": cpu_quota,
        "outbound_socks5": eff_socks or "",
        "after_units": after_units,
        "wants_units": wants_units,
    }


def _render_slot_conf(slot_id: str, primary_url: str, backup_url: str, outbound_socks5: str = "") -> str:
    lines = [
        "[Interface]",
        "Role = exit",
        "Mode = l4",
        "Transport = boards",
        f"CookieStore = /var/lib/openflux-slot-{slot_id}/cookies.json",
    ]
    if outbound_socks5:
        lines.append(f"OutboundSOCKS5 = {outbound_socks5}")
        lines.append("BlockQUIC = true")
    lines.extend([
        "",
        "[Transport boards]",
        "Type = boards",
        "Priority = 100",
        f"URL = {primary_url}",
        "",
        "[Transport boards-2]",
        "Type = boards",
        "Priority = 50",
        f"URL = {backup_url}",
        "",
    ])
    return "\n".join(lines)


def _render_unit(slot_id: str, node_id: str, cfg: dict[str, Any]) -> str:
    exec_parts = [
        REMOTE_BIN,
        f"--config={conf_path_for(slot_id)}",
        "--negotiate",
        "--encryption-key-file=%d/slot.key",
    ]
    if cfg["outbound_socks5"]:
        exec_parts.append(f"--outbound-socks5={cfg['outbound_socks5']}")

    tpl = UNIT_TEMPLATE_PATH.read_text(encoding="utf-8")
    replacements = {
        "{{SLOT_ID}}": slot_id,
        "{{NODE_ID}}": node_id,
        "{{AFTER_LINE}}": "After=" + " ".join(cfg["after_units"]),
        "{{WANTS_LINE}}": "Wants=" + " ".join(cfg["wants_units"]),
        "{{GOMEMLIMIT}}": cfg["gomemlimit"],
        "{{MEMORY_HIGH}}": cfg["memory_high"],
        "{{MEMORY_MAX}}": cfg["memory_max"],
        "{{CPU_QUOTA}}": cfg["cpu_quota"],
        "{{EXEC_START}}": " ".join(exec_parts),
    }
    for k, v in replacements.items():
        tpl = tpl.replace(k, v)
    return tpl


def _push_text(bridge, node_id: str, content: str, remote_tmp: str, remote_dest: str, mode: str, owner: str = "root:root") -> None:
    fd, local_tmp = tempfile.mkstemp(prefix="of_slot_")
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(content)
        bridge.push(node_id, local_tmp, remote_tmp)
        cmd = (
            f"chown {owner} {remote_tmp} && chmod {mode} {remote_tmp} && "
            f"mv -f {remote_tmp} {remote_dest}"
        )
        out, err, code = bridge.exec(node_id, cmd)
        if code != 0:
            raise RuntimeError(f"Failed installing {remote_dest}: {out} {err}".strip())
    finally:
        if os.path.exists(local_tmp):
            os.remove(local_tmp)


def ensure_node_ready(bridge, node_id: str, openflux_bin: Path | None = None) -> dict[str, Any]:
    """Ensure service user, permissions (0750 conf dirs, 0700 keys dir), and binary exist on node."""
    prep_cmd = (
        "id -u openflux-pilot >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin openflux-pilot; "
        f"mkdir -p {KEY_DIR} {META_DIR} && "
        f"chown root:openflux-pilot /etc/openflux {META_DIR} && "
        f"chmod 750 /etc/openflux {META_DIR} && "
        f"chown root:root {KEY_DIR} && "
        f"chmod 700 {KEY_DIR}"
    )
    out, err, code = bridge.exec(node_id, prep_cmd)
    if code != 0:
        raise RuntimeError(f"Node {node_id} prep failed: {out} {err}".strip())

    out, _, code = bridge.exec(node_id, f"test -x {REMOTE_BIN} && echo OK || echo MISSING")
    bin_installed = code == 0 and "OK" in out
    if not bin_installed:
        if not openflux_bin or not openflux_bin.is_file():
            raise FileNotFoundError(
                f"{REMOTE_BIN} missing on '{node_id}' and no valid --openflux-bin provided"
            )
        local_sha = hashlib.sha256(openflux_bin.read_bytes()).hexdigest()
        bridge.push(node_id, str(openflux_bin), f"{REMOTE_BIN}.new")
        install_cmd = (
            f"echo '{local_sha}  {REMOTE_BIN}.new' | sha256sum -c - && "
            f"chmod 755 {REMOTE_BIN}.new && mv -f {REMOTE_BIN}.new {REMOTE_BIN}"
        )
        out, err, code = bridge.exec(node_id, install_cmd, timeout=60)
        if code != 0:
            raise RuntimeError(f"Failed deploying {REMOTE_BIN} to {node_id}: {out} {err}".strip())
    return {"node_id": node_id, "binary_ready": True}


def verify_boards_clean(
    bridge,
    node_id: str,
    board_urls: list[str],
    max_bytes: int = MAX_CLEAN_431_BYTES,
    max_objects: int = MAX_CLEAN_OBJECTS,
) -> list[dict[str, Any]]:
    """Run read-only 431 snapshot check from `node_id` and enforce clean empty boards (<10 KB, 0 objects)."""
    hashes = [_extract_board_hash(u) for u in board_urls]
    remote_tmp = f"/tmp/.of_precheck_{secrets.token_hex(4)}.py"
    _push_text(bridge, node_id, _REMOTE_PRECHECK_SCRIPT, f"{remote_tmp}.in", remote_tmp, "700")
    try:
        args_str = " ".join(hashes)
        out, err, code = bridge.exec(node_id, f"python3 {remote_tmp} {args_str}; rc=$?; rm -f {remote_tmp}; exit $rc", timeout=60)
    except Exception:
        bridge.exec(node_id, f"rm -f {remote_tmp}", timeout=10)
        raise
    if code != 0 or not out.strip():
        raise RuntimeError(f"Board cleanliness precheck failed on {node_id}: {out} {err}".strip())
    results = json.loads(out.strip())
    if not isinstance(results, list) or len(results) != len(hashes):
        raise RuntimeError(f"Unexpected precheck output count ({len(results) if isinstance(results, list) else 'non-list'})")
    for h, res in zip(hashes, results):
        masked = _mask_hash(h)
        if not res.get("ok"):
            raise ValueError(f"Board {masked} precheck failed: {res.get('error', 'unknown error')}")
        raw_bytes = int(res.get("raw431_bytes", -1))
        objects = int(res.get("objects", -1))
        if raw_bytes < 0 or raw_bytes >= max_bytes or objects < 0 or objects > max_objects:
            raise ValueError(
                f"Board {masked} is not clean (raw431_bytes={raw_bytes}, objects={objects}; "
                f"require < {max_bytes}B and <= {max_objects} objects)"
            )
    return results


def _wait_slot_ready(bridge, node_id: str, svc: str, invocation_id: str, timeout_s: int = 35) -> None:
    deadline = time.time() + timeout_s
    last_journal = ""
    j_filter = f"_SYSTEMD_INVOCATION_ID={invocation_id}" if invocation_id else f"-u {svc}"
    while time.time() < deadline:
        cmd = (
            f"systemctl is-active {svc} || true; "
            "echo '---PID---'; "
            f"pid=$(systemctl show -p MainPID --value {svc} 2>/dev/null || echo 0); "
            "echo \"$pid\"; "
            "echo '---SS---'; "
            "case \"$pid\" in ''|0) ;; *) ss -tnp 2>/dev/null | grep \"pid=${pid},\" || true ;; esac; "
            "echo '---J---'; "
            f"journalctl {j_filter} -n 35 --no-pager || true"
        )
        out, _, _ = bridge.exec(node_id, cmd)
        state = out.split("---PID---", 1)[0].strip().splitlines()[0] if "---PID---" in out and out.split("---PID---", 1)[0].strip() else ""
        ss_out = ""
        if "---SS---" in out and "---J---" in out:
            ss_out = out.split("---SS---", 1)[1].split("---J---", 1)[0]
            last_journal = out.split("---J---", 1)[1]
        elif "---J---" in out:
            last_journal = out.split("---J---", 1)[1]
        session_started = (
            "Transport: boards, boards (session)" in last_journal
            or "Mode: Session" in last_journal
            or 'carrier "boards" started' in last_journal
            or "ESTAB" in ss_out
        )
        if state == "active" and "Running as EXIT NODE" in last_journal and session_started:
            return
        if state in ("failed", "inactive", "deactivating"):
            break
        time.sleep(2)
    raise RuntimeError(
        f"Slot service {svc} on {node_id} did not become ready within {timeout_s}s.\n"
        f"Recent status:\n{last_journal[-1200:]}"
    )


def _make_openflux_uri(
    bridge,
    node_id: str,
    slot_id: str,
    label: str,
    primary_url: str,
    backup_url: str,
    secret: str,
) -> dict[str, Any]:
    payload = json.dumps(
        {
            "name": label,
            "negotiate": True,
            "codec": "batched",
            "secret": secret,
            "context": primary_url,
            "transports": [
                {"name": "boards", "type": "boards", "url": primary_url, "priority": 100},
                {"name": "boards-2", "type": "boards", "url": backup_url, "priority": 50},
            ],
        },
        ensure_ascii=False,
    )
    req_tmp = f"{META_DIR}/.makelink_{slot_id}.tmp"
    _push_text(bridge, node_id, payload, f"{req_tmp}.in", req_tmp, "600")
    out, err, code = bridge.exec(
        node_id,
        f"{REMOTE_BIN} --make-link - < {req_tmp}; rc=$?; rm -f {req_tmp}; exit $rc",
    )
    if code != 0:
        raise RuntimeError(f"--make-link failed on {node_id}: {out} {err}".strip())
    parsed = json.loads(out.strip())
    if parsed.get("error"):
        raise RuntimeError(f"--make-link returned error: {parsed}")
    return parsed


def _parse_boards_from_conf(conf_text: str) -> list[str]:
    entries: dict[str, str] = {}
    current_name: str | None = None
    for raw_line in conf_text.splitlines():
        line = raw_line.split("#", 1)[0].split(";", 1)[0].strip()
        if not line:
            continue
        sec_m = _CONF_SECTION_RE.match(line)
        if sec_m:
            current_name = sec_m.group(1).strip()
            continue
        if line.startswith("["):
            current_name = None
            continue
        if current_name:
            url_m = _CONF_URL_RE.match(line)
            if url_m:
                entries[current_name] = url_m.group(1).strip()
    ordered = []
    if "boards" in entries:
        ordered.append(entries["boards"])
    if "boards-2" in entries:
        ordered.append(entries["boards-2"])
    for k, v in entries.items():
        if k not in ("boards", "boards-2"):
            ordered.append(v)
    return ordered


def _load_remote_meta(bridge, node_id: str, slot_id: str) -> dict[str, Any]:
    meta_path = f"{META_DIR}/{slot_id}.json"
    out, _, code = bridge.exec(node_id, f"test -f {meta_path} && cat {meta_path}")
    if code == 0 and out.strip():
        meta = json.loads(out)
        if not meta.get("backup_board_url") and isinstance(meta.get("board_urls"), list) and len(meta["board_urls"]) >= 2:
            meta["backup_board_url"] = meta["board_urls"][1]
        return meta

    # Fallback: read `<slot_id>.conf` or unit ExecStart flags
    cpath = conf_path_for(slot_id)
    cout, _, ccode = bridge.exec(node_id, f"test -f {cpath} && cat {cpath}")
    svc = service_name_for(slot_id)
    uout, _, ucode = bridge.exec(node_id, f"systemctl cat {svc} 2>/dev/null || true")
    m_socks = re.search(r"--outbound-socks5=(\S+)", uout) if ucode == 0 else None
    if ccode == 0 and cout.strip():
        urls = _parse_boards_from_conf(cout)
        if len(urls) >= 2:
            return {
                "slot_id": slot_id,
                "node_id": node_id,
                "board_url": urls[0],
                "backup_board_url": urls[1],
                "board_urls": urls[:2],
                "outbound_socks5": m_socks.group(1) if m_socks else "",
            }

    if ucode == 0 and "ExecStart=" in uout:
        m_url = re.search(r"--url=(\S+)", uout)
        if m_url:
            return {
                "slot_id": slot_id,
                "node_id": node_id,
                "board_url": m_url.group(1),
                "backup_board_url": "",
                "outbound_socks5": m_socks.group(1) if m_socks else "",
            }
    raise FileNotFoundError(f"Slot '{slot_id}' metadata/conf/unit not found on node '{node_id}'")


def _apply_slot_state(
    bridge,
    node_id: str,
    slot_id: str,
    primary_url: str,
    backup_url: str,
    label: str | None,
    outbound_socks5: str | None,
    action: str,
    clear_state: bool,
    secret: str | None = None,
) -> dict[str, Any]:
    if primary_url == backup_url:
        raise ValueError("board_url (primary) and backup_board_url must be distinct Yandex Boards")
    svc = service_name_for(slot_id)
    tier_cfg = _node_tier_defaults(bridge, node_id, outbound_socks5)
    eff_label = label or f"AeroTun {node_id.upper()} {slot_id}"
    if secret is not None:
        cleaned_secret = secret.strip()
        if len(cleaned_secret) != 64 or not re.fullmatch(r"[0-9a-fA-F]{64}", cleaned_secret):
            raise ValueError("Provided secret must be a 64-character hex key")
        eff_secret = cleaned_secret
    else:
        eff_secret = secrets.token_hex(32)

    key_dest = f"{KEY_DIR}/slot_{slot_id}.key"
    conf_dest = conf_path_for(slot_id)
    meta_dest = f"{META_DIR}/{slot_id}.json"
    unit_dest = f"/etc/systemd/system/{svc}"

    _push_text(bridge, node_id, eff_secret, f"{key_dest}.tmp", key_dest, "600", owner="root:root")

    conf_text = _render_slot_conf(slot_id, primary_url, backup_url, tier_cfg["outbound_socks5"])
    _push_text(bridge, node_id, conf_text, f"{conf_dest}.tmp", conf_dest, "640", owner="root:openflux-pilot")

    unit_text = _render_unit(slot_id, node_id, tier_cfg)
    _push_text(bridge, node_id, unit_text, f"{unit_dest}.tmp", unit_dest, "644", owner="root:root")

    meta = {
        "slot_id": slot_id,
        "node_id": node_id,
        "service_name": svc,
        "config_path": conf_dest,
        "label": eff_label,
        "transport": "boards",
        "transports": ["boards", "boards-2"],
        "negotiate": True,
        "board_url": primary_url,
        "backup_board_url": backup_url,
        "board_urls": [primary_url, backup_url],
        "outbound_socks5": tier_cfg["outbound_socks5"],
        "tier": tier_cfg["tier"],
        "gomemlimit": tier_cfg["gomemlimit"],
        "memory_high": tier_cfg["memory_high"],
        "memory_max": tier_cfg["memory_max"],
        "updated_at": int(time.time()),
    }
    _push_text(bridge, node_id, json.dumps(meta, indent=2), f"{meta_dest}.tmp", meta_dest, "600", owner="root:root")

    state_cleanup = f"rm -rf /var/lib/openflux-slot-{slot_id}/* && " if clear_state else ""
    restart_cmd = (
        f"mkdir -p /var/lib/openflux-slot-{slot_id} && "
        f"chown openflux-pilot:openflux-pilot /var/lib/openflux-slot-{slot_id} && "
        f"chmod 700 /var/lib/openflux-slot-{slot_id} && "
        + state_cleanup +
        "systemctl daemon-reload && "
        f"systemctl enable {svc} && "
        f"systemctl restart {svc} && "
        f"systemctl show -p InvocationID --value {svc}"
    )
    out, err, code = bridge.exec(node_id, restart_cmd, timeout=45)
    if code != 0:
        raise RuntimeError(f"Failed starting {svc} on {node_id}: {out} {err}".strip())

    invocation_id = out.strip().splitlines()[-1].strip() if out.strip() else ""
    _wait_slot_ready(bridge, node_id, svc, invocation_id)
    link_res = _make_openflux_uri(bridge, node_id, slot_id, eff_label, primary_url, backup_url, eff_secret)
    ctx_short = hashlib.sha256(primary_url.encode("utf-8")).hexdigest()[:12]

    return {
        "ok": True,
        "action": action,
        "slot_id": slot_id,
        "node_id": node_id,
        "service_name": svc,
        "config_path": conf_dest,
        "label": eff_label,
        "transport": "boards",
        "transports": ["boards", "boards-2"],
        "negotiate": True,
        "outbound_socks5": tier_cfg["outbound_socks5"] or None,
        "limits": {
            "tier": tier_cfg["tier"],
            "gomemlimit": tier_cfg["gomemlimit"],
            "memory_high": tier_cfg["memory_high"],
            "memory_max": tier_cfg["memory_max"],
            "cpu_quota": tier_cfg["cpu_quota"],
        },
        "context_sha256_short": ctx_short,
        "openflux_uri": link_res["link"],
    }


def provision_slot(
    slot_id: str,
    node_id: str = DEFAULT_NODE_ID,
    board_url: str = "",
    backup_board_url: str = "",
    label: str | None = None,
    outbound_socks5: str | None = None,
    openflux_bin: Path | None = None,
    manifest_path: Path | None = None,
    secret: str | None = None,
    precheck: bool = False,
) -> dict[str, Any]:
    """Create/update a dual-board slot (.conf, key, unit, state dir); return dual-board openflux:// URI."""
    sid = validate_slot_id(slot_id)
    primary_url = validate_board_url(board_url)
    backup_url = validate_board_url(backup_board_url)
    bridge = _load_bridge(manifest_path)
    try:
        ensure_node_ready(bridge, node_id, openflux_bin=openflux_bin)
        if precheck:
            verify_boards_clean(bridge, node_id, [primary_url, backup_url])
        return _apply_slot_state(
            bridge,
            node_id=node_id,
            slot_id=sid,
            primary_url=primary_url,
            backup_url=backup_url,
            label=label,
            outbound_socks5=outbound_socks5,
            action="provision_slot",
            clear_state=True,
            secret=secret,
        )
    finally:
        bridge.close()


def rotate_slot(
    slot_id: str,
    node_id: str = DEFAULT_NODE_ID,
    board_url: str | None = None,
    backup_board_url: str | None = None,
    label: str | None = None,
    outbound_socks5: str | None = None,
    manifest_path: Path | None = None,
    precheck: bool = False,
) -> dict[str, Any]:
    """Atomically rotate a slot's encryption key and optionally primary/backup board URL(s)."""
    sid = validate_slot_id(slot_id)
    bridge = _load_bridge(manifest_path)
    try:
        ensure_node_ready(bridge, node_id)
        meta = _load_remote_meta(bridge, node_id, sid)
        eff_primary = validate_board_url(board_url) if board_url else validate_board_url(meta["board_url"])
        existing_backup = meta.get("backup_board_url") or ""
        if not backup_board_url and not existing_backup:
            raise ValueError(f"Slot '{sid}' has no existing backup_board_url; supply --backup-board-url")
        eff_backup = validate_board_url(backup_board_url) if backup_board_url else validate_board_url(existing_backup)
        eff_label = label or meta.get("label")
        eff_socks = outbound_socks5 if outbound_socks5 is not None else meta.get("outbound_socks5")
        urls_to_check = []
        if board_url and eff_primary != meta.get("board_url"):
            urls_to_check.append(eff_primary)
        if backup_board_url and eff_backup != existing_backup:
            urls_to_check.append(eff_backup)
        if precheck and urls_to_check:
            verify_boards_clean(bridge, node_id, urls_to_check)
        url_changed = bool(urls_to_check)
        return _apply_slot_state(
            bridge,
            node_id=node_id,
            slot_id=sid,
            primary_url=eff_primary,
            backup_url=eff_backup,
            label=eff_label,
            outbound_socks5=eff_socks,
            action="rotate_slot",
            clear_state=url_changed,
        )
    finally:
        bridge.close()


def list_slots(node_id: str = DEFAULT_NODE_ID, manifest_path: Path | None = None) -> dict[str, Any]:
    """List deployed OpenFlux slots on node with systemd state and current RSS."""
    bridge = _load_bridge(manifest_path)
    try:
        cmd = (
            "for u in /etc/systemd/system/openflux-slot-*.service; do "
            "  [ -e \"$u\" ] || continue; "
            "  svc=$(basename \"$u\"); "
            "  st=$(systemctl is-active \"$svc\" || true); "
            "  pid=$(systemctl show -p MainPID --value \"$svc\" 2>/dev/null || echo 0); "
            "  case \"$pid\" in ''|0) rss=0 ;; *) rss=$(ps -p \"$pid\" -o rss= 2>/dev/null | tr -d ' ' || echo 0) ;; esac; "
            "  mc=$(systemctl show -p MemoryCurrent --value \"$svc\" 2>/dev/null || echo 0); "
            "  echo \"$svc|$st|$pid|${rss:-0}|${mc:-0}\"; "
            "done"
        )
        out, err, code = bridge.exec(node_id, cmd)
        if code != 0:
            raise RuntimeError(f"list_slots failed on {node_id}: {out} {err}".strip())
        slots = []
        for line in out.strip().splitlines():
            parts = line.split("|")
            if len(parts) != 5:
                continue
            svc, st, pid, rss, mc = parts
            slots.append({
                "slot_id": svc.removeprefix("openflux-slot-").removesuffix(".service"),
                "service_name": svc,
                "active_state": st,
                "pid": int(pid) if pid.isdigit() else 0,
                "rss_kb": int(rss) if rss.isdigit() else 0,
                "memory_current_bytes": int(mc) if mc.isdigit() else 0,
            })
        return {"ok": True, "node_id": node_id, "slots": slots}
    finally:
        bridge.close()


def parse_pool_entries(boards_file: Path, prefix: str = "s", start_index: int = 1) -> list[dict[str, str]]:
    """Parse dual-board pairs (`primary,backup` in .txt or object/pair in .json) with validation."""
    raw = boards_file.read_text(encoding="utf-8").strip()
    entries: list[dict[str, str]] = []
    if raw.startswith("["):
        data = json.loads(raw)
        for i, item in enumerate(data):
            sid = f"{prefix}{start_index + i:02d}"
            if isinstance(item, (list, tuple)):
                if len(item) != 2:
                    raise ValueError(f"Pool item #{i + 1} list must contain exactly 2 URLs [primary, backup]")
                entries.append({
                    "slot_id": sid,
                    "board_url": validate_board_url(str(item[0])),
                    "backup_board_url": validate_board_url(str(item[1])),
                })
            elif isinstance(item, dict):
                primary = item.get("board_url") or item.get("primary") or ""
                backup = item.get("backup_board_url") or item.get("backup") or ""
                entries.append({
                    "slot_id": item.get("slot_id") or sid,
                    "board_url": validate_board_url(str(primary)),
                    "backup_board_url": validate_board_url(str(backup)),
                    "label": str(item.get("label") or ""),
                })
            else:
                raise ValueError(f"Pool item #{i + 1} must be an object or 2-URL list")
    else:
        idx = start_index
        for line_no, raw_line in enumerate(raw.splitlines(), start=1):
            line = raw_line.strip()
            if not line or line.startswith("#"):
                continue
            parts = [p.strip() for p in re.split(r"[\s,;]+", line) if p.strip()]
            if len(parts) != 2:
                raise ValueError(
                    f"{boards_file.name}:{line_no}: expected 'primary_url,backup_url' pair (got {len(parts)} URLs)"
                )
            entries.append({
                "slot_id": f"{prefix}{idx:02d}",
                "board_url": validate_board_url(parts[0]),
                "backup_board_url": validate_board_url(parts[1]),
            })
            idx += 1

    seen_urls: set[str] = set()
    for item in entries:
        u1, u2 = item["board_url"], item["backup_board_url"]
        if u1 == u2:
            raise ValueError(f"Slot {item['slot_id']} uses identical primary and backup URL")
        if u1 in seen_urls or u2 in seen_urls:
            raise ValueError(f"Duplicate board URL across pool entries near slot {item['slot_id']}")
        seen_urls.add(u1)
        seen_urls.add(u2)
    return entries


def provision_pool(
    node_id: str,
    boards_file: Path,
    prefix: str = "s",
    start_index: int = 1,
    outbound_socks5: str | None = None,
    openflux_bin: Path | None = None,
    manifest_path: Path | None = None,
    skip_precheck: bool = False,
    inter_slot_delay_s: float = DEFAULT_POOL_DELAY_SEC,
) -> dict[str, Any]:
    """Batch-provision dual-board slots after prechecking every board (<10 KB, 0 objects) with pacing."""
    entries = parse_pool_entries(boards_file, prefix=prefix, start_index=start_index)
    if not entries:
        raise ValueError("No valid dual-board pairs found in boards_file")

    bridge = _load_bridge(manifest_path)
    try:
        ensure_node_ready(bridge, node_id, openflux_bin=openflux_bin)
        if not skip_precheck:
            all_urls = [u for item in entries for u in (item["board_url"], item["backup_board_url"])]
            verify_boards_clean(bridge, node_id, all_urls)

        results = []
        for idx, item in enumerate(entries):
            if idx > 0 and inter_slot_delay_s > 0:
                time.sleep(inter_slot_delay_s)
            sid = validate_slot_id(item["slot_id"])
            res = _apply_slot_state(
                bridge,
                node_id=node_id,
                slot_id=sid,
                primary_url=item["board_url"],
                backup_url=item["backup_board_url"],
                label=item.get("label") or None,
                outbound_socks5=outbound_socks5,
                action="provision_slot",
                clear_state=True,
            )
            results.append(res)
        return {"ok": True, "action": "provision_pool", "node_id": node_id, "count": len(results), "slots": results}
    finally:
        bridge.close()


def remove_slot(slot_id: str, node_id: str = DEFAULT_NODE_ID, manifest_path: Path | None = None) -> dict[str, Any]:
    """Stop, disable, and delete an isolated OpenFlux slot (.service, .conf, .json, .key, state)."""
    sid = validate_slot_id(slot_id)
    svc = service_name_for(sid)
    bridge = _load_bridge(manifest_path)
    try:
        cmd = (
            f"systemctl stop {svc} 2>/dev/null || true; "
            f"systemctl disable {svc} 2>/dev/null || true; "
            f"rm -f /etc/systemd/system/{svc} {KEY_DIR}/slot_{sid}.key {META_DIR}/{sid}.json {META_DIR}/{sid}.conf; "
            f"rm -rf /var/lib/openflux-slot-{sid}; "
            "systemctl daemon-reload"
        )
        out, err, code = bridge.exec(node_id, cmd)
        if code != 0:
            raise RuntimeError(f"remove_slot failed: {out} {err}".strip())
        return {"ok": True, "action": "remove_slot", "slot_id": sid, "node_id": node_id, "service_name": svc}
    finally:
        bridge.close()


def main() -> int:
    parser = argparse.ArgumentParser(description="OpenFlux dual-board slot & key-rotation CLI")
    sub = parser.add_subparsers(dest="cmd", required=True)

    def add_common(p: argparse.ArgumentParser):
        p.add_argument("--node", default=DEFAULT_NODE_ID, help=f"Target node ID from infra/manifest.json (default: {DEFAULT_NODE_ID})")
        p.add_argument("--manifest", type=Path, default=None, help="Optional path to manifest.json")

    p_prov = sub.add_parser("provision_slot", help="Provision an isolated 2-board exit slot and output openflux:// URI JSON")
    add_common(p_prov)
    p_prov.add_argument("--slot-id", required=True)
    p_prov.add_argument("--board-url", required=True, help="Primary Yandex Board URL (priority 100)")
    p_prov.add_argument("--backup-board-url", required=True, help="Backup Yandex Board URL (priority 50)")
    p_prov.add_argument("--label", default=None)
    p_prov.add_argument("--outbound-socks5", default=None)
    p_prov.add_argument("--openflux-bin", type=Path, default=None)
    p_prov.add_argument("--secret-file", type=Path, default=None, help="Optional existing 64-char hex key file")
    p_prov.add_argument("--precheck", action="store_true", help="Verify both boards are clean (<10 KB, 0 objects) before start")

    p_rot = sub.add_parser("rotate_slot", help="Rotate key (and optionally primary/backup board URL) on an existing slot")
    add_common(p_rot)
    p_rot.add_argument("--slot-id", required=True)
    p_rot.add_argument("--board-url", default=None, help="Optional replacement primary board URL")
    p_rot.add_argument("--backup-board-url", default=None, help="Optional replacement backup board URL")
    p_rot.add_argument("--label", default=None)
    p_rot.add_argument("--outbound-socks5", default=None)
    p_rot.add_argument("--precheck", action="store_true", help="Verify new board(s) are clean (<10 KB, 0 objects)")

    p_list = sub.add_parser("list_slots", help="List active slot units on node")
    add_common(p_list)

    p_rm = sub.add_parser("remove_slot", help="Stop and remove an isolated slot unit and config")
    add_common(p_rm)
    p_rm.add_argument("--slot-id", required=True)

    p_boot = sub.add_parser("bootstrap_node", help="Install /usr/local/bin/openflux and dirs on a fresh node")
    add_common(p_boot)
    p_boot.add_argument("--openflux-bin", type=Path, required=True)

    p_pool = sub.add_parser("provision_pool", help="Batch-provision 2-board slots from a local boards file (.txt or .json)")
    add_common(p_pool)
    p_pool.add_argument("--boards-file", type=Path, required=True)
    p_pool.add_argument("--prefix", default="s")
    p_pool.add_argument("--start-index", type=int, default=1)
    p_pool.add_argument("--outbound-socks5", default=None)
    p_pool.add_argument("--openflux-bin", type=Path, default=None)
    p_pool.add_argument("--skip-precheck", action="store_true", help="Skip 431 cleanliness check")
    p_pool.add_argument("--delay-sec", type=float, default=DEFAULT_POOL_DELAY_SEC, help="Delay between slot starts (default: 2.5s)")

    args = parser.parse_args()
    try:
        if args.cmd == "provision_slot":
            secret_val = args.secret_file.read_text(encoding="utf-8").strip() if args.secret_file else None
            res = provision_slot(
                slot_id=args.slot_id,
                node_id=args.node,
                board_url=args.board_url,
                backup_board_url=args.backup_board_url,
                label=args.label,
                outbound_socks5=args.outbound_socks5,
                openflux_bin=args.openflux_bin,
                manifest_path=args.manifest,
                secret=secret_val,
                precheck=args.precheck,
            )
        elif args.cmd == "rotate_slot":
            res = rotate_slot(
                slot_id=args.slot_id,
                node_id=args.node,
                board_url=args.board_url,
                backup_board_url=args.backup_board_url,
                label=args.label,
                outbound_socks5=args.outbound_socks5,
                manifest_path=args.manifest,
                precheck=args.precheck,
            )
        elif args.cmd == "list_slots":
            res = list_slots(node_id=args.node, manifest_path=args.manifest)
        elif args.cmd == "remove_slot":
            res = remove_slot(slot_id=args.slot_id, node_id=args.node, manifest_path=args.manifest)
        elif args.cmd == "bootstrap_node":
            bridge = _load_bridge(args.manifest)
            try:
                res = ensure_node_ready(bridge, args.node, openflux_bin=args.openflux_bin)
            finally:
                bridge.close()
        elif args.cmd == "provision_pool":
            res = provision_pool(
                node_id=args.node,
                boards_file=args.boards_file,
                prefix=args.prefix,
                start_index=args.start_index,
                outbound_socks5=args.outbound_socks5,
                openflux_bin=args.openflux_bin,
                manifest_path=args.manifest,
                skip_precheck=args.skip_precheck,
                inter_slot_delay_s=args.delay_sec,
            )
        else:
            raise ValueError(args.cmd)
        print(json.dumps(res, ensure_ascii=False))
        return 0
    except Exception as exc:
        print(json.dumps({"ok": False, "error": str(exc)}, ensure_ascii=False), file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
