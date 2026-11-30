# 0049 — The unattended 10.14 install: assemble, then startosinstall

Date: 2026-11-30
Status: accepted, on measurement (2026-11-29/30, minty: i7, KVM, QEMU 8.2.2)

## Decision

A 10.14 build installs 10.14.6 from Apple's catalogue with no one at the
keyboard and nothing fetched during the build:

1. **The files are Apple's, pinned.** `mojave-installer` fetches the
   catalogue product 061-26589 (18G103): its 11 files plus its
   `English.dist`. From 071-44390 it fetches only
   `SecUpd2021-005Mojave.pkg`. Each one is verified against its pin
   (`assets/pins/sources.tsv`).
2. **Two disks, made on the host.** `mojave-media` writes
   - the boot media: an HFS+ volume holding `BaseSystem.dmg`'s contents,
     whose `/etc/rc.cdrom.local` is the hook
     (`assets/guest/autoinstall/mojave/autoinstall.sh`);
   - the stage: an empty HFS+ disk, volume `guest-macosx-stage`, which
     the template attaches with `snapshot=on`, so every build gets the
     same empty disk.

   The media carries the installer files, the security update and the
   payload, a product archive (a Distribution plus a component) built
   in Go (`internal/payload`). Linux cannot run `installer(8)`, so the
   app is assembled in the guest, not on the host.
3. **The hook, in 10.14.6's recovery:**

   ```
   CM_BUILD=CM_BUILD installer -pkg 061-26589.English.dist -target /Volumes/guest-macosx-stage
   diskutil eraseDisk APFS Mojave GPT <target>
   startosinstall --volume /Volumes/Mojave --agreetolicense --nointeraction \
       --installpackage <product archive> --rebootdelay 10
   ```
4. **The payload runs at the installed system's first boot.**
   `installd` queues the product archive as a boot-time item, and
   PackageKit runs its `postinstall` with target `/`. That `postinstall`
   loads the first-boot job itself (`launchctl load -w`), since launchd
   has already read `/Library/LaunchDaemons` by then. The job installs
   Security Update 2021-005 last and restarts into 18G9323.

## Why, each step measured

- **Assembly with `installer(8)` works offline.** In 10.14.6 recovery,
  `installer -pkg 061-26589.English.dist -target <HFS+ volume>` builds
  "Install macOS Mojave.app" from the local files. Its SharedSupport
  holds `InstallESD.dmg`, `BaseSystem.dmg` with its chunklist,
  `AppleDiagnostics.*` and `InstallInfo.plist` (MEASURED 2026-11-29).
  Assembly needs both `RecoveryHDMetaDmg.pkg` and `MajorOSInfo.pkg`:
  - without either, it fails with "can't locate the data";
  - with `MajorOSInfo.pkg` alone, it fails;
  - with both, it succeeds (MEASURED).

  `CM_BUILD=CM_BUILD` is set as Mist sets it. Recovery passed without
  it, but it makes the dist's install check host-independent.
- **`startosinstall` takes an unsigned product archive.** It refuses a
  component package ("not a valid product archive") and accepts a
  Distribution plus a component. With `--nointeraction`, the install ran
  offline to Setup Assistant in about 27 minutes (MEASURED).
- **The archive's `postinstall` ran at first boot.** installd logged
  "Queued boot time installable item", then PackageKit ran
  `./postinstall` with target `/` (MEASURED). So no offline write to the
  target is needed.
- **Security Update 2021-005 is a package.** `installer -pkg
  SecUpd2021-005Mojave.pkg -target /` on the running 18G103 system
  (root, no network) exited 0, said it "requires restarting", and came
  back as 18G9323. The install and restart take about 16 minutes. None
  of the update's other members (macOSBrain, SecureBoot, the firmware
  packages, RecoveryHDUpdate) was needed (MEASURED).
- **The other route.** `/etc/rc.install` in 10.14.6 still sources
  `/etc/rc.cdrom.local` and reads `minstallconfig.xml`, so 10.9's route
  is still there (MEASURED). It was not run, because `startosinstall` was
  measured end to end. It stays the fallback.

## ADR 0027's window

Nothing of ours writes to the target while the installer checks it
(`docs/decisions/0027`). The hook erases the target and then hands it to
`startosinstall`, and nothing of ours touches it again until the
installed system's own first boot.

A failure before the handoff (the assembly, the erase) ends the build
within a minute or two: the hook refuses SSH logins, saying why. A
failure inside `startosinstall`'s install, after its reboot, runs no hook
of ours and waits out `install_timeout` (2 h).

The 10.14 hook also writes nothing to the serial port itself. Its own
`echo >> /dev/cu.serial1` blocked for good after a line or two in build
2 (MEASURED 2026-11-30). So it runs 10.9's hook, carried on the media as
`/guest-macosx/autoinstall-common.sh`, whose follower sets
`115200 clocal -crtscts` before it writes. If the port blocks again, it
blocks in that background process: the install goes on, and only the
serial log is lost. Whether `-crtscts` is the whole cause is REASONED,
not measured.

## What it builds

Build 3 (2026-11-30, unattended) assembled the app, erased disk0 as
APFS, handed off to `startosinstall`, rebooted, ran the first boot and
the update, and passed `verify.sh` in 42 minutes. The guest reported
10.14.6 (18G9323), with sudo, the shutdown helper, the box's SSH keys,
`updates = security`, keyboard type 40 and SIP enabled. The box,
`output/mojave-10.14.6-libvirt.box`, is 8.54 GB.

## Prior art

Mist (ninxsoft/Mist) assembles the app with the same `installer -pkg
<id>.English.dist -target` and `CM_BUILD`. macUSB (Kruszoneq/macUSB)
assembles it by hand from the packages, without `installer(8)`. Neither
runs on Linux, and neither installs unattended (`docs/prior-art.md`).
