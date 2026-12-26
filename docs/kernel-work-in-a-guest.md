# Kernel work in a 10.9.5 guest: what Green Box measured

Green Box's Gate 0 (2026-12-25 and 2026-12-26) developed kernel code in disposable guests of this
project's Mavericks box: Mac OS X 10.9.5, build 13F1911, kernel `xnu-2422.115.15~1`, 2 vCPUs, under
KVM with QEMU 10.2.1 on pet-power-plant, the machine `bin/gate-vm.sh` boots
(`docs/decisions/0035`). These are its findings that concern this project, each as measured. The
evidence is Green Box's `GATE-0.md` (its section named in each row) and the logs under
`/home/schmonz/vm-scratch/greenbox/notes/` on that host. "Lilu-free" is the box's OpenCore with
its two `Kernel > Add` entries, Lilu 1.7.2 and VirtualSMC 1.3.8, disabled.

## The boot stack

| Finding | Evidence |
|---|---|
| 10.9.5 boots to SSH Lilu-free, on Penryn and on Ivy Bridge. `Waiting for DSMOS...` never clears and WindowServer never starts, so there is no GUI. | Gate 0 Task 0, `stepA-run.log`, `stepA2-run.log`, `A-none-penryn-up.png`, `A-none-ivy-up.png`; GATE-0.md, "The guest runner, and what is missing" |
| A Lilu-free guest answers SSH about 54 s late (84.4 and 83.9 s against 29.9 and 29.9 s, Penryn, with `-uuid`). With no SMC, a driver under `AppleACPIPlatformExpert/C000@0/AppleACPICPU` never finishes matching; configd logs `InterfaceNamer: timed out waiting for IOKit to quiesce` a minute into boot, and only then brings `en0` up. The kernel itself never waits for DSMOS: `osfmk/kern/page_decrypt.c` returns `KERN_ABORTED`. | `gate0-boot-times.log`, `slow-cold.log`, `slow-reboot.log`, `probe4.log`; GATE-0.md, "The guest runner, and what is missing" |
| QEMU's own `isa-applesmc` (with Apple's key, as the 10.14 box has it, `docs/decisions/0048`) boots 10.9.5 Lilu-free as it boots 10.14: SSH in 39.8 s, `DSMOS has arrived`, WindowServer running, no non-Apple kext in `kextstat`. One boot, Penryn. Not adopted here: a 10.9 box whose kernel is Apple's alone is a candidate, for a ruling (shipyard QUEUE 411). | `A-qemu-smc-*.log`; GATE-0.md, "The guest runner, and what is missing" |
| Lilu 1.7.2 registers a MACF policy on 10.9.5: `Security policy loaded: Lilu Kernel Extension 1.7.2`. | `task0-notes.md`, `slow-cold.log` |

## Boot-args and the variable store

| Finding | Evidence |
|---|---|
| `nvram boot-args=...` in the guest replaces OpenCore's `-v keepsyms=1`, and survives a guest reboot. A writable copy of `OVMF_VARS.fd` that holds the variable delivers it on the first boot (`bin/gate-vm.sh`'s `GATE_VARS`). | `task0-notes.md`; GATE-0.md, "Boot-args: what makes a panic halt, and how they get there" |
| `slide=0` gives a zero kernel slide (three boots); `-no_kaslr` does not, on this kernel. | `task0-notes.md`, `panic-probe-1.log`, `panic-probe-2.log` |
| Any `debug=` boot-arg tried (`0x144`, `0x100`, `0x4`) makes a panic halt and wait for a debugger. With none, the guest reboots and the report is in `/Library/Logs/DiagnosticReports` on the next boot, so it survives a reset with the variable store on `snapshot=on`. | `panic-debug=*.ppm`, `panic-probe-{1,2,3}.log`, `task0-notes.md`; GATE-0.md, "Boot-args: what makes a panic halt, and how they get there" |
| `kern.bootargs` omits `slide=0` though `nvram boot-args` has it; `kextstat` prints addresses with the slide taken out. | `task0-notes.md`, `panic-probe-1.log`, `panic-probe-3.log` |

## Debugging

| Finding | Evidence |
|---|---|
| lldb 21 on QEMU's gdb socket (`-gdb unix:...`) finds the slide and symbolicates from the guest's own `/mach_kernel`, kexts too. No Kernel Debug Kit is needed. | `task0-notes.md`; GATE-0.md, "Debug symbols and the Kernel Debug Kit" |
| Under KVM, QEMU 10.2.1's gdb stub gives lldb reset-state registers (`rip 0xfff0`) for every CPU but the one it stopped on, until the monitor has run `info registers -a`. Three attaches in a row showed it; one after the monitor command did not. | `task0-notes.md`; GATE-0.md, "Loop timings and flake history" (the stale-register read `tools/guest-backtrace` works around) |
| QEMU's `savevm` fails on this machine: "Device 'pflash1' is writable but does not support snapshots". A guest stopped and migrated to a file resumes with `-incoming`, in about 5 s to SSH from 1.14 GB; its gdb stub works, and so do kextload and kextunload. A second resume of one state file, after the first, works too. How to save and resume: `docs/decisions/0051`. | `task0-notes.md`, `step5-run.log` |

## Kernel code

| Finding | Evidence |
|---|---|
| A C kext cross-built on Linux with the family's clang22 loads, runs and unloads on 13F1911. Building guest kernel code on 10.9 is not needed (`prior-art.md`'s ground rules said otherwise until 2026-12-26). | `gate0-kext-*.log`, the 40 runs of `gate0-loop:*.log`; GATE-0.md, "The toolchain" |
| A kext registers a MACF policy on the Lilu-free kernel through `com.apple.kpi.dsep`, is called on fork and exec, and unregisters (`MPC_LOADTIME_FLAG_UNLOADOK`). | `gate0-macf.log`, `task0-notes.md` |

## The 10.9.5 install media's kernel

| Finding | Evidence |
|---|---|
| The pinned 10.9.5 `InstallESD.dmg` (`apple-installesd-10.9.5` in `assets/pins/sources.tsv`) is build 13F34 by its `BaseSystem.dmg`'s `SystemVersion.plist`. Its `/mach_kernel` reads with no install and no root: `7z` opens the dmg and `Packages/BaseSystemBinaries.pkg`, and `cpio -id ./mach_kernel` reads the payload. | GATE-0.md, "The source gap" |
| That kernel is `xnu-2422.115.4~1`, LC_UUID `9477416E-7BCA-3679-AF97-E1EAAD3DD5A0`, built from exactly the newest published xnu source. The box's kernel (13F1911) is `xnu-2422.115.15~1`, LC_UUID `8926E512-6714-34FC-B27C-6AE90EB51D5E`. Between them no text symbol is added or removed, 52 are resized and 76 functions' code changed. | GATE-0.md, "The source gap" |
