# Compatibility and verification evidence

## Supported profile

| Field              | Value                                                                                                                                                                             |
| ------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Profile            | `xiaomi-rd08-1.1.96`                                                                                                                                                              |
| Device             | Xiaomi BE6500 Pro                                                                                                                                                                 |
| Hardware           | `RD08` (display-name fallback: BE6500 Pro)                                                                                                                                        |
| Firmware           | Exact `1.1.96`, after trimming surrounding whitespace only                                                                                                                        |
| Management         | HTTP 80, SSH 22, Telnet 23                                                                                                                                                        |
| Real-device status | On one device: read-only checks and backup (2026-12-04), then a guided SSH enable, backup and soft persistence (2026-12-13); **reboot verification and deep persistence not run** |

No other model or firmware is accepted automatically. There is no `--force` compatibility bypass. `routerctl profiles` (and the GUI `Catalog()` binding) list the registered profiles; registered means implemented and tested offline, not verified on hardware, which this table records separately.

## Offline evidence

- Fixed SHA-1/SHA-256 login vectors and deterministic nonce.
- Login-page/init-info/API parser and redirect/limit/cookie/form tests.
- SSH loopback tests for authentication, host keys, large stderr, nonzero exits, multiple commands, timeout, and binary streams.
- Telnet loopback tests for negotiation, login, markers, nonzero exits, and timeout; incremental decoder tests cover IAC splitting/subnegotiation/escaped IAC.
- Enable fixed commands, Base64 password handling, attempted-MAC cleanup, add failure, cleanup failure, unknown write, and already-verified state.
- Exact soft script bytes/Base64/SHA-256, transaction ordering, conflicts, idempotency, removal, and hash-read failures.
- MTD parsing, binary backup, short-read retry, disk-space precheck, local manifest/sums verification, tampering, traversal, and symlinks.
- Reboot disconnect/new-`boot_id` requirements.
- Deep success and release-blocking failures: missing crash, invalid/unchanged `boot_id`, first/second reboot failure, bad flags, erase failure, unknown writes, final SSH failure, and existing journal.
- CLI secret lines, JSON output, configuration precedence, flags, exit codes, and report permissions.

These tests establish implementation behavior against the written contract, not physical-device compatibility.

## Ordered real-device QA — requires separate authorization

Record tool version/commit, redacted device identifier, firmware, date, tester, and outcome for every step. Do not reorder steps to make progress after a failure.

1. `doctor`: confirm identity and no configuration change.
2. `enable`: verify root login and complete MAC cleanup.
3. `backup create` + `backup verify`: verify every partition and local hash before any persistence test.
4. `persist soft`: verify file and UCI read-back.
5. `reboot-verify`: verify real boot-time restoration, changed `boot_id`, and final SSH root.
6. `persist remove`: verify that only managed auto-start state was removed.
7. Reinstall soft persistence and create a fresh current-boot backup; verify it locally and online.
8. Only after independent high-risk authorization, run `deep-persist` on a recoverable test device and retain the complete journal.
9. After deep success, manually log in with SSH and check all four `bdata` values again.

Firmware-upgrade and factory-reset persistence are separate destructive tests. They are not implied by a successful three-reboot sequence and require their own authorization.

## Real-device observations

RD08 1.1.96 (Xiaomi BE6500 Pro), one router, tested by its owner with the help of the maintainers' tooling. These are the only real-device results so far; nothing here is inferred from offline tests.

| Date       | Version              | Step                                                                                                     | Result                                                                                                                                                                                                                                   |
| ---------- | -------------------- | -------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 2026-11-28 | v0.1.1               | Guided backup (desktop, Windows)                                                                         | Failed: `BACKUP_INCOMPLETE: MTD 31 download failed`. mtd0-mtd30 were complete with exact sizes; the cause was not recorded.                                                                                                              |
| 2026-12-04 | v0.1.1               | Guided SSH enable (desktop)                                                                              | Reported `unknown` (`REMOTE_RESULT_UNKNOWN: MAC add result is unknown`), yet SSH root login worked afterwards: the commands had run.                                                                                                     |
| 2026-12-04 | —                    | Read-only inspection over SSH                                                                            | Kernel 5.4.213. sysfs type `nand` for mtd0-mtd28 (together 0x20000000 bytes), `ubi` for mtd29-mtd36; `ubi24:cfg` mounted at `/data`; opening `/dev/mtd31` fails with `Resource busy` (`ubi_open_volume ... error -16`).                  |
| 2026-12-04 | —                    | Read-only inspection over SSH                                                                            | `/etc` is a RAM disk; `/etc/dropbear` is not persisted, so the RSA host key is generated again at the first Dropbear start after each boot. One RSA-2048 generation took 3.77 s, and the MAC add that starts Dropbear waits for it.      |
| 2026-12-04 | v0.2.0-dev           | `doctor --with-admin-auth --with-root-verify`, `verify` (Linux CLI on the router's LAN, host key pinned) | Succeeded: `admin_auth` and `root_verify` verified over SSH.                                                                                                                                                                             |
| 2026-12-04 | v0.2.0-dev           | `setup --plan-only`                                                                                      | `enable_ssh` skipped (root verified); backup and soft persistence planned; the soft step lists `host_key_save`.                                                                                                                          |
| 2026-12-04 | v0.2.0-dev           | `backup create`, `backup verify` (local and `--online`)                                                  | Succeeded in 52 s: schema 2, 37 entries in `/proc/mtd` order, 29 `nand` partitions read (536870912 bytes, every size matches), mtd29-mtd36 recorded as `ubi` without reading; both verifications valid.                                  |
| 2026-12-04 | v0.2.0-dev           | Changed host key (known_hosts holding another RSA key)                                                   | `--non-interactive verify`: exit 5, `HOST_KEY_MISMATCH` naming both fingerprints, known_hosts unchanged. Interactive `verify` answering `yes`: exit 0, known_hosts holds only the router's key; the next `verify` without a pin: exit 0. |
| 2026-12-13 | v0.2.0-dev (84634ef) | Guided run (desktop, Windows): enable SSH, backup, soft persistence                                      | Each step succeeded. Before the run SSH was closed, there was no verified managed backup, and soft persistence was not installed. Reboot verification was not selected, so the saved host key has not been checked across a reboot.      |

## Current release labels

| Area              | Offline implementation tests       | Real-device acceptance                                                                                                |
| ----------------- | ---------------------------------- | --------------------------------------------------------------------------------------------------------------------- |
| Doctor/Web auth   | Passed                             | Passed on one RD08 1.1.96 (2026-12-04)                                                                                |
| SSH/Telnet verify | Loopback passed                    | SSH passed (2026-12-04); Telnet not run                                                                               |
| Enable            | Fake/HTTP contract passed          | Passed on one RD08 1.1.96 (2026-12-13, desktop guided run)                                                            |
| Soft/reboot       | Fake state-machine passed          | Soft install passed (2026-12-13); reboot verification and the saved host key across a reboot not run                  |
| Backup            | Filesystem/loopback passed         | Passed, schema 2 (2026-12-04)                                                                                         |
| Deep persistence  | Release-blocking fake tests passed | **Not run; independent authorization required**                                                                       |
| Desktop GUI       | Go/Vitest/build and browser QA     | Guided enable, backup and soft persistence passed on Windows (2026-12-13); no device run recorded for the other pages |
