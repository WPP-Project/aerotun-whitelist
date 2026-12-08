# OpenFlux Multi-Slot Contract & Resource Sizing (`swe`)

## 1. Архитектурное решение и целевой узел
После закрытия Этапа 1 узел Германии (`de`) остаётся **чистым Xray/Caddy VPN Data Plane 2** без OpenFlux.
Целевым узлом для пилота и клиентского пула слотов OpenFlux является **`swe` (Швеция / Стокгольм)**.

### Характеристики `swe` и квоты слота (`tier=swe_noswap`)
- Конфигурация `swe`: **1 vCPU**, **3916 MiB RAM** (`~3263 MiB` доступно поверх `x-ui`, `caddy`, `aerotun-ai-test`, `xray-openflux`, `openflux-swe`), **Swap 0 MB**.
- `GOMEMLIMIT=95MiB`, `MemoryHigh=120M`, `MemoryMax=155M`
- `CPUQuota=25%`, `CPUWeight=20`, `Nice=10`
- `OOMScoreAdjust=500`, `TasksMax=64`
- **Безопасная ёмкость клиентского пула поверх личного `openflux-swe.service`:** первая волна **3–5 индивидуальных `PRO`-слотов**, потолок для `1 vCPU` без swap — **8–10 клиентских слотов** (1 активный клиент на слот).

---

## 2. Изоляция 2-досочного слота на сервере `swe`
Каждый слот `openflux-slot-<slot_id>.service` полностью автономен и работает в режиме 2-досочной `Session` (`--negotiate`):
- Конфигурация: `/etc/openflux/slots/<slot_id>.conf` (`0640 root:openflux-pilot`, `[Transport boards]` Priority `100` + `[Transport boards-2]` Priority `50`, `CookieStore = /var/lib/openflux-slot-<slot_id>/cookies.json`).
- Ключ: `/etc/openflux/keys/slot_<slot_id>.key` (`0600 root:root`, через systemd `LoadCredential=slot.key:...`, `--encryption-key-file=%d/slot.key`).
- Метаданные (без ключей): `/etc/openflux/slots/<slot_id>.json` (`0600 root:root`).
- Каталог состояния/cookies: `/var/lib/openflux-slot-<slot_id>` (`0700 openflux-pilot:openflux-pilot`).
- По умолчанию на `swe` включается `--outbound-socks5=127.0.0.1:10809` (`After/Wants=xray-openflux.service`) для AI IPv6.

---

## 3. CLI / Python контракт (`deploy/slot_manager.py`)

### `provision_slot`
```bash
a:\Program\aerotunvpn_bot\venv\Scripts\python.exe deploy/slot_manager.py provision_slot \
  --slot-id s01 --node swe \
  --board-url "https://boards.yandex.ru/whiteboard/?hash=..." \
  --backup-board-url "https://boards.yandex.ru/whiteboard/?hash=..." \
  --label "AeroTun SWE s01" --precheck
```

### `rotate_slot`
Перегенерирует ключ и при необходимости меняет основную (`--board-url`), резервную (`--backup-board-url`) или обе доски:
```bash
a:\Program\aerotunvpn_bot\venv\Scripts\python.exe deploy/slot_manager.py rotate_slot \
  --slot-id s01 --node swe [--board-url "..."] [--backup-board-url "..."] [--precheck]
```

### `provision_pool`
Принимает пары `primary,backup` в `.txt` или `[{"slot_id": "s01", "board_url": "...", "backup_board_url": "..."}]` в `.json`. По умолчанию выполняет предпроверку чистоты `431` (`< 10 КБ`, `0` объектов) с `swe` и паузу `2.5 с` (`--delay-sec`) между стартами:
```bash
a:\Program\aerotunvpn_bot\venv\Scripts\python.exe deploy/slot_manager.py provision_pool \
  --node swe --boards-file boards_pairs.txt --prefix pro --start-index 1
```

### Формат JSON-ответа (`provision_slot` / `rotate_slot`)
```json
{
  "ok": true,
  "action": "provision_slot",
  "slot_id": "s01",
  "node_id": "swe",
  "service_name": "openflux-slot-s01.service",
  "config_path": "/etc/openflux/slots/s01.conf",
  "label": "AeroTun SWE s01",
  "transport": "boards",
  "transports": ["boards", "boards-2"],
  "negotiate": true,
  "outbound_socks5": "127.0.0.1:10809",
  "limits": {
    "tier": "swe_noswap",
    "gomemlimit": "95MiB",
    "memory_high": "120M",
    "memory_max": "155M",
    "cpu_quota": "25%"
  },
  "context_sha256_short": "...",
  "openflux_uri": "openflux://v1/..."
}
```
Также доступны функции `provision_slot(...)`, `rotate_slot(...)`, `list_slots(...)`, `remove_slot(...)`, `provision_pool(...)`, `verify_boards_clean(...)` при импорте `slot_manager` в Python.
