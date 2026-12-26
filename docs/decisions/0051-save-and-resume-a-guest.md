# 0051: A guest is saved by migrating it to a file, and resumed by the rules here

Date: 2026-12-26

Status: accepted (the shipyard coordinator's ruling, 2026-12-26, shipyard
QUEUE 412)

## Context

A cold boot of a 10.9.5 box answers SSH in about 30 s (Green Box's Gate 0,
Penryn, the stock OpenCore), and in about 84 s with Lilu and VirtualSMC
disabled. A test loop that wants a fresh guest each run pays it every
time. Resuming a saved guest instead took about 5 s to SSH from a 1.14 GB
state file (Green Box, Gate 0, Task 0, on pet-power-plant). Through
`bin/gate-vm.sh` (MEASURED 2026-12-26, pet-power-plant, KVM, QEMU 10.2.1,
the stock 10.9.5 box at 4 GiB): a save took 9 s and 1.2 GB; four resumes
answered SSH 1 to 3 s after QEMU started, with the saved UUID, NIC address
and files, the clock within a second of the host's, and a `-gdb` socket;
a resumed guest restarted and shut down as a booted one does, and one
saved again resumed. A cold boot of the same box answered in 32 to 37 s.

Two programs need it: brig, whose `internal/backend/qemu/faststart.go`
resumes an image's saved state for each session, and Green Box, which is
not written in Go. The ruling: brig keeps its own code, since much of it
is brig's policy (sessions, which one holds the identity, falling back to
a cold boot); `bin/gate-vm.sh`, the family's launcher, gains `save` and
`resume`; and what both must do is written once, here. brig's comments
point here. When a second Go program needs it, it becomes a package.

QEMU's `savevm` does not work on this machine: the firmware's variable
store is a writable pflash drive, and QEMU refuses ("Device 'pflash1' is
writable but does not support snapshots"; Green Box, Gate 0). That is no
bug of brig's or of the launcher's: both save by migrating the stopped
guest to a file (`migrate "exec:cat > FILE"`) and resume with
`-incoming "exec:cat FILE"`, which needs no snapshot support from any
drive.

## Decision

Whatever saves and resumes a guest of this project's boxes keeps these
rules.

1. **What is saved.** The guest is stopped, then migrated to a file: its
   RAM and its devices' state, the firmware's variables among them. The
   disk the guest was running on (its overlay) is kept beside the file,
   unchanged from then on, as the disk this state belongs to. Neither is
   ever written again; `bin/gate-vm.sh save` makes both read-only.
2. **The saved identity.** A resumed guest is the saved one: it keeps the
   saved QEMU `-uuid`, which the guest already read as its system-id
   (0024), and the NIC address derived from it. A resume never draws a new
   identity for a state, since the guest inside would not see it.
3. **A fresh overlay on the saved disk**, for each resume. A resumed guest
   writes to its own overlay, never to the saved disk, so every resume of
   one state starts from the same disk.
4. **One live resume at a time per state.** Two guests running at once
   with one UUID and one NIC address are one machine twice. A resume is
   refused while another resume of the same state runs (a QEMU with its
   `-uuid` is alive) or is starting. Resumes one after another are fine:
   Green Box resumed one state file twice, in turn, and both ran. A resume
   that died while it started leaves its lock (a symlink naming its pid)
   for a person to remove, once no QEMU runs with that `-uuid`: taking a
   dead lock over safely needs `flock`, which macOS lacks.
5. **The guest's clock is set** from the host's, in UTC, as the first
   thing done over SSH: the saved clock is the moment of the save.
6. **Its `/dev/random` is reseeded**, in the same SSH, with 256 bytes of
   the host's randomness: every resume of one state starts from the same
   random state, and 10.9's Yarrow takes what is written to `/dev/random`
   as entropy.
7. **A state is resumed only by the machine that saved it.** A resume is
   refused when any of these differs from the save: the state file, or any
   disk under the guest (the box's own disk, each saved disk under it when
   a resumed guest was saved again, and the saved one), each changed since
   by its device, inode, size, modification or change time; the QEMU
   version that booted the guest; the CPU line; and every other QEMU
   argument, the extra ones too. The arguments are compared with what
   belongs to one run written in its place: a path in the state directory,
   the QMP directory and the SSH port. So a file named inside the state
   directory is compared by its name alone. A state loaded into another
   machine either fails to load or, worse, loads and misbehaves later.
8. **The saved guest comes back paused.** It was stopped before it was
   saved, so QEMU loads it paused; the resume waits until it is (a `cont`
   sent while it still loads is lost), then continues it, once. A save
   that fails continues the guest it stopped, after cancelling the
   migration; a save that is itself killed leaves the guest stopped.

How `bin/gate-vm.sh` keeps them: `save <state-dir> <saved-dir>` and
`resume <state-dir> <box-dir> <saved-dir> [-- <qemu-arg>...]`, in its
header; `tests/gate_vm.bats` holds each refusal.

## Consequences

- A firmware-variables file given with `GATE_VARS` is used in place
  (writable), and its path is one of the arguments a resume must repeat.
  A resumed guest gets the variables it had when it was saved, from the
  state file; what it writes afterwards goes to that file, which the next
  resume does not read back. To give each resumed guest its own copy, keep
  the copy at the same place inside each state directory.
- A saved guest is as large as its RAM in use plus its overlay; it is
  kept where its maker keeps it, never in the plugin's cache.
- A save made by one QEMU version is not resumed by another. Upgrading
  QEMU means saving again.
