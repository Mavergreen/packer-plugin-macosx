# 0047 — macOS 10.14 Mojave, from Apple's catalogue

Date: 2026-11-30
Status: accepted, on measurement (2026-11-29/30, minty: i7, KVM, QEMU 8.2.2)

## Decision

The plugin builds 10.14 guests the way it builds 10.9 ones. It has three
data sources of its own (`mojave-installer`, `mojave-firmware`,
`mojave-media`; `macosx-mojave-*` in a template) and a template of its
own (`templates/mojave/`). Its box keeps 10.9's contract: the `vagrant`
user, the insecure first-boot key, passwordless sudo through
`sudoers.d`, sshd, `guest-macosx-shutdown` and the `GUEST_MACOSX_*`
settings. What differs, and why:

1. **The installer is Apple's, from its catalogue.** The files are
   product 061-26589 (10.14.6, 18G103) and Security Update 2021-005
   (071-44390), each pinned (`assets/pins/sources.tsv`). The plugin
   fetches them as a user's build does, and the gate needs no disc.
2. **The install is `startosinstall` after an in-guest assembly**
   (`docs/decisions/0049`). 10.9's route through `rc.install` is still in
   10.14.6's recovery, but it was not measured, so it is the fallback.
3. **The SMC is QEMU's `isa-applesmc`, with Apple's OSK string.**
   OpenCore loads no Lilu and no VirtualSMC (`docs/decisions/0048`). The
   boot gate holds both kexts absent.
4. **OpenCore scans and starts APFS.** 10.14 installs onto APFS.
   `mojave/config.plist` is 10.9's with that scan policy and APFS's
   minimum-version gate lifted (`assets/firmware/README.md`,
   `TestMojaveConfigDiffersOnlyAsDocumented`).
5. **The CPU must have SSE4.2 and POPCNT.** The default `cpu` line
   carries both. The mojave build refuses a KVM host without them before
   anything boots (`docs/decisions/0009`, amended).
6. **The SMBIOS model is 10.9's, `iMac14,2`,** which 10.14 supports
   (`docs/decisions/0010`, amended).
7. **The guest keeps Apple's OpenSSH 7.9.** The family's OpenSSH is built
   for 10.9, and the template has no `openssh` variable. 7.9 needs no
   legacy algorithms, so the box declares `modern-ssh` and `vagrant ssh`
   gets no `ssh-rsa` options. Ed25519 keys are accepted.
8. **Updates: `none` or `security`, default `security`.** `security` is
   Security Update 2021-005, the last for 10.14. It goes in last, at the
   end of first boot, and the guest restarts into 18G9323. No `all`.
9. **First boot differs where 10.14 does:**
   - **The first-boot job starts itself.** The payload's `postinstall`
     runs on the booted system after launchd has read
     `/Library/LaunchDaemons`, so it loads the first-boot job itself,
     only when its target is the running root (`/`). It is inert on
     10.9's and 10.6's install targets.
   - **sshd is enabled for the next boot** with `launchctl enable
     system/com.openssh.sshd`. 10.10 and later have no overrides file.
   - **None of 10.9's set-asides runs here.** The telemetry plugin and
     the systemstats jobs (ADRs 0020, 0022) live on 10.14's
     SIP-protected `/System`, and 10.14 has no measured need for them.
   - **10.9's kextd hold is skipped.** It held kextd off while a
     kernel-installing update went in; 10.14's update was measured fine
     without it.
   - **The shutdown helper does not wait on UserEventAgent.** SIP refuses
     its unload ("Operation not permitted while System Integrity
     Protection is engaged"). The helper detects that refusal and skips
     the 30 s wait. That needed no change on 10.9, which has no SIP.
10. **The build's machine has two more devices than 10.9's.** In the build
    only, a stage disk with `snapshot=on`; in the build and the box,
    `isa-applesmc` (`docs/decisions/0035`, amended). Memory defaults to
    8192 MiB, the value the install was measured with; nothing lower was
    tried. The disk is 60 GiB, of which the installed 10.14.6 plus its
    update uses 12. The build has two CPUs.

## What the box can do (`docs/decisions/0050`)

The box declares `ssh modern-ssh sudo security-updates` and nothing
else.

- **`prompt-shutdown`: not declared.** 10.14's `displaypolicyd` waits
  about 80-100 s after every boot for a GPU the VM does not have, and a
  shutdown in that window stalls and files a `.shutdownStall` report
  (QUEUE F46): 4 of the gate's 10 restarts did. Fixing that is 10.14's
  path to this capability.
- **`quiet-diagnostics`: not declared.** Over the gate's boot and 10
  restarts, `apsd` filed 51 crash reports, `mds` 24 and `systemstats` 5
  (QUEUE F48). 10.9 sets `systemstats`' jobs aside (ADRs 0020, 0022);
  10.14 does not yet, for want of a measured need, which this now is.
- **`distinct-identity`: not declared yet.** `host-uuid` passed in both
  complete gate runs. It is declared only after N≥3 clean runs, by a
  reviewed template change.
- **`outbound-tls`: not declared.** `reach` failed on DNS, not on TLS:
  every lookup timed out inside the guest, where 10.9's resolve under the
  same gate networking (QUEUE F48). DNS comes first.

## Measurements

- **The build** (2026-11-30, unattended, build 3): 42m07s, `verify.sh`
  passed. The box is 8.54 GB.
- **The boot gate** (`bin/gate.sh --release 10.14`, run 5, 2026-11-30),
  on the box's own machine (its CPU line with POPCNT, 8192 MiB,
  `isa-applesmc`): passed every step that applies, with 10 restarts.
  - build-base took 2759 s, boot 107 s, each restart about 106 s.
  - `versions` held OpenCore to its pin and Lilu and VirtualSMC absent.
  - `host-uuid` passed, and the shutdown passed in 33 s.
  - Known issues: `health` and every restart (the crash reports above,
    and 4 `.shutdownStall` reports), and `reach` (DNS) each time.

  After run 5, `health` also holds 10.14 to SIP enabled and the
  appearance Light, as installed and as Apple ships it: the spec's two
  10.14-specific gate checks. Run 5 predates that check; build 3's
  `verify.sh` printed both as wanted (`sip=… enabled.`,
  `appearance=Light`), and the CI leg is the first gate to require them.

  Earlier runs are not evidence about the box. Run 3 failed `versions`
  because the gate held 10.14 to 10.9's kext pins; it now holds both kexts
  absent. Run 4 passed, but the gate booted the box on 10.9's machine:
  no `isa-applesmc`, no POPCNT, 4096 MiB. The gate now reads the box's
  machine from its Vagrantfile. Run 4 does show that the installed
  10.14.6 boots with no SMC at all (boot 263 s, every restart back);
  only the installer was measured needing one (`docs/decisions/0048`).
  It filed one `.shutdownStall` per restart and fewer crash reports.
- **On AMD** (GitHub's `ubuntu-latest`, `gate_only` run 46559339690,
  2026-12-01): the same verdict. build-base took 3295 s, boot 107 s, each
  restart about 104 s, and the shutdown 26 s, with the same known issues.
  It was the first gate to require SIP enabled and the appearance Light,
  and both passed.
