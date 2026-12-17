# Two installs per Mac (A/B): full OS image testing

Lab-owned Macs in Omarchy Mac Lab configured with two Apple Silicon Linux installs (Slot A and Slot B) can flash and test full Omarchy OS images — including Stage 2 bootloaders, device trees, UKIs, `omarchy-mac-first-boot`, desktop autologin, and benchmarks — completely unattended.

## Architecture

Each A/B-enabled Lab-owned Mac has two independent Linux installs on the internal SSD:

- **Slot A (control):** Persistent default boot volume in `asahi-bless`, running `lab-agent` and connected to `labd`. Its ESP, `/boot`, and btrfs root have isolated UUIDs (`lab-agent ab-prep`) so a stock Omarchy image on Slot B can never collide with Slot A. Never modified by image jobs.
- **Slot B (test target):** Bootstrapped once via the Omarchy Mac installer into free space (giving it its own APFS stub container, Stage 1 boot object, ESP `PARTUUID`, Boot, and Root partitions) and bound in `/etc/maclab/ab.json` via `lab-agent ab-setup`.

## Flow

1. A Maintainer with an active Lease on a Lab-owned Mac runs `lab image <mac> --channel stable|rc|edge` (or `--image-url` + `--sha256`, or `--image-file`). An `oobd` Sighting is required by default (`--allow-no-oob` overrides for uncabled dev Macs).
2. Slot A's `lab-agent` verifies safety invariants before writing a single byte: `/etc/maclab/ab.json` is valid, Slot A is isolated from the stock Omarchy UUIDs, Slot A is still starred as the persistent default in `asahi-bless`, none of Slot B's `PARTUUID`s are mounted or held, Slot B's GPT partition types and sizes match, Slot B's `asahi/stub_info.json` `vgid` matches `ab.json`, the signed catalog lists this Mac's `deviceIdentifier` (unlisted bring-up hardware requires `--allow-unlisted-model`, which is accepted only when every enabled catalog entry shares the same `payloadDigest` and `metadataDigest`, and records the catalog entry used in the result and job events; otherwise pass `--image-url` + `--sha256` or `--image-file`), and Slot B's stub macOS version matches the payload's `supported_fw` (unless `--force-stub` is set).
3. Slot A downloads and SHA-256-verifies the image zip into `/var/cache/maclab-images` (resumable HTTP Range, LRU cap of 2 zips), writes Slot B's board-specific ESP layout (preserving `asahi/` and `vendorfw/`, writing `omarchy/install.conf` with `format=1`, `encrypt=0`, `lane=<lane>`, and appending `panic=10 watchdog.open_timeout=N systemd.watchdog_sec=0` to `limine.conf` without modifying UKI hashes), and streams `boot.img` and `root.img` directly to Slot B's Boot and Root partitions.
4. Slot A mounts Slot B's `@`, removes `/var/lib/omarchy/provisioning/pending`, stages `lab-agent` in offline mode plus test inputs and optional benchmark cache (never copying `labd` secrets), enables `maclab-ab-deadline.service`, `maclab-ab-provision.service`, and `maclab-ab-runner.service`, arms `asahi-bless --next --set-boot <slot_b_index> --yes`, acknowledges `labd`, and reboots.
5. Slot B boots offline: `maclab-ab-deadline` opens `/dev/watchdog0` and enforces the hard reboot ceiling; `omarchy-mac-first-boot` completes; `maclab-ab-provision` creates a disposable `labtest` user, runs `omarchy-provision-user --force --first-install`, and configures autologin (`greetd` `[initial_session]` and SDDM drop-in) plus stay-awake; `maclab-ab-runner` records boot-chain checks, runs the requested tests (`boot-health`, `gui-smoke`, `bench`, `omarchy-m-test`, or custom scripts), writes structured results and artifacts to `/var/log/maclab-ab/` (on `@log`), syncs, and reboots.
6. Because `asahi-bless --next` is one-shot (cleared by iBoot before booting Slot B), any normal reboot, panic, hardware watchdog reset, or OOB hard reset returns straight to Slot A.
   - **Pre-userspace hang limit:** `watchdog.open_timeout` only protects once the kernel's `apple_wdt` driver probes. A hang earlier in Stage 2 (m1n1/U-Boot/Limine) or before `apple_wdt` initializes cannot self-recover and requires an `oobd` Sighting (or a manual power cycle on uncabled dev Macs using `--allow-no-oob`). If Slot A hung before iBoot spent the one-shot, `labd` sends up to two OOB hard resets so the second reset is guaranteed to land on Slot A.
7. Back on Slot A, `lab-agent` mounts Slot B's `@log` subvolume read-only, validates `run_id`, collects results, screenshots, `omarchy-mac-first-boot.log`, and `journalctl -D`, and uploads them to `labd`.

## One-time Mac setup

1. Isolate Slot A UUIDs and initramfs hooks: `sudo lab-agent ab-prep --check` (and `--apply`, plus offline `btrfstune -f -u` + `btrfs rescue zero-log` if Slot A still carries stock root FSID `4f4d5801-524f-4f54-8000-000000000001`).
2. Install Slot B alongside Slot A once (with macOS 1TR Recovery enrolling Slot B's Stage 1). Ensure Slot A remains the starred persistent default in `asahi-bless --list-volumes`.
3. Pin Slot B's partitions and stub binding: `sudo lab-agent ab-setup` (writes `/etc/maclab/ab.json`).
4. Local smoke test (optional): `sudo lab-agent ab-flash --channel edge --test boot-health --gui-test gui-smoke`, then `sudo lab-agent ab-harvest` after Slot A returns.
