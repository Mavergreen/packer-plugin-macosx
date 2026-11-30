# 0048 — 10.14 needs QEMU's emulated SMC, and not VirtualSMC

Date: 2026-11-30
Status: accepted, on measurement (2026-11-29, minty: i7, KVM, QEMU 8.2.2)

## Decision

1. **Every 10.14 build and box runs QEMU's `isa-applesmc`**, with Apple's
   OSK string as the device's `osk` argument:

   ```
   -device isa-applesmc,osk=ourhardworkbythesewordsguardedpleasedontsteal(c)AppleComputerInc
   ```

   in `templates/mojave/mojave.pkr.hcl` and the box Vagrantfile it renders.
   10.9 and 10.6 do not change: they run no `isa-applesmc`, and VirtualSMC
   answers for the SMC there (`docs/configuration-register.md`).
2. **10.14's OpenCore loads neither Lilu nor VirtualSMC.** Both kexts
   stay in the image, disabled in `assets/firmware/mojave/config.plist`
   (`TestMojaveConfigDiffersOnlyAsDocumented`), so the boot stack is still
   one image built one way. The boot gate's `versions` check holds both
   absent on 10.14: either one loaded is a fail (`docs/decisions/0017`).
3. **`Kernel > Emulate > DummyPowerManagement` stays on, as 10.9's.**
   Every 10.14 boot measured had it on; nothing measured it off
   (`assets/firmware/README.md`).

## Why

- **Without an SMC that answers with Apple's key, 10.14's installer does
  not boot.** Its kernel stalled in kextd on `AppleACPICPU` with no
  `isa-applesmc` (MEASURED 2026-11-29). With it, `AppleSMC` registered,
  matched and went active in the boot-time daemon's log. The installed
  system did boot without one, in a gate run that left the device out by
  mistake. It took 263 s to answer SSH, against 107 s with it, and every
  restart came back (MEASURED 2026-11-30, `docs/decisions/0047`). The box
  keeps the device, as the build has it.
- **With `isa-applesmc`, VirtualSMC is not needed.** With Lilu and
  VirtualSMC disabled, 10.14.6 build 18G9323 booted to Setup Assistant.
  The log showed no `as.vit9696.*` kext (MEASURED). VirtualSMC answers
  for an SMC that is missing. Here one is present, so loading it would
  be a second answer to the same question. Lilu is there only for
  VirtualSMC, so it goes too.
- **The spike's second `DummyPowerManagement` was never in effect.** The
  spike also set it under `Kernel > Quirks`, where it has no schema:
  OpenCore 1.0.x logged `OCS: No schema for DummyPowerManagement at 10
  index, context <Quirks>!` on every boot and ignored it. The one under
  `Kernel > Emulate`, which 10.9's config already sets, is the one that
  ran. So `mojave/config.plist` has no `Quirks` copy, and the `Emulate`
  one stays.

## The OSK string

The key is committed as a literal, with the owner's OK (2026-11-29). It
is `isa-applesmc`'s documented argument, as in QEMU's own documentation.
It is not Apple software, and `bin/no-apple-bytes.sh` passes with it in
the template. The plugin ships no Apple bytes for it: the guest reads
the string from QEMU, as a Mac's SMC would give it.

## Costs

- One deviation from 10.9's and 10.6's boot stack, recorded here and in
  `assets/firmware/README.md`. It follows the guest-parity rule: each
  difference has an ADR.
- A host QEMU without `isa-applesmc` cannot run a 10.14 box. Every QEMU
  the project tests has it.
