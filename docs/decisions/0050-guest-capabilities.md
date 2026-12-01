# 0050: Each box names the capabilities it keeps, and the gate holds it to them

Date: 2026-11-30

Status: accepted (the owner, 2026-11-30)

## Context

Until now every release the plugin builds met one bar: 10.9's. Each
release's rough edges were root-caused and fixed before it shipped, and
each difference from 10.9 got an ADR. That polish is worth having, but it
is costly and mostly fresh work for each release, and many releases are
coming: 10.14 now, then Tiger, 10.7 to 10.13, 10.15 and PowerPC.

10.14 showed the cost. Its shutdowns within about 80 to 100 seconds of
boot stall for 11 to 40 seconds (MEASURED 2026-11-30, a 10.14.6 box under
KVM: 3 of 4 plain shutdowns at 76 to 81 s uptime, 4 of 5 through the
guest's shutdown helper at 44 s), and the stall reports name
displaypolicyd waiting on a GPU the guest does not have, among others.
Outside that window, 15 shutdowns stalled none. Fixing it is its own work
(the plugin's queue, F46); 10.14 is wanted now.

A tier ("polished", "workable") was considered and rejected: it tells
nobody what they can do with a box. A capability does.

## Decision

1. **A capability** is a named promise about a box: what it is, in one
   line, and what proves it. `lib/capabilities.tsv` is the one list, read
   by the gate (`lib/common.sh`) and by the templates' tests
   (`internal/capability`). No capability without a check.
2. **Each box names the ones it keeps**, on its Vagrantfile's one
   `# guest-macosx-capabilities:` line, beside `# guest-macosx-release:`.
   The template declares them, in review; the gate never writes them, so
   they cannot flicker between builds. A release earns one by a reviewed
   change to its template, which the gate then proves.
3. **Some are the builder's to choose.** A template offers them behind a
   setting, and the box names them only when built with it:
   `security-updates` with `updates` other than `none`; `outbound-tls`
   with the Aqua Transport layer, whose box keeps its base's Vagrantfile
   with that name added (`box-vagrantfile.sh`).
4. **A capability is an outcome, not a means.** Aqua Transport is how
   10.9 gets `outbound-tls`; the family OpenSSH, or Apple's 7.9 on
   10.14, how a box gets `modern-ssh`. The means are each release's
   ADRs' to record.
5. **The floor holds every box**, whatever it names: the gate fails it on
   a hang, panic, spin or diag report, on launchd's own crash sample, and
   on a guest that does not come back from a boot, restart or shutdown.
   Every box names `ssh`: the gate drives every guest over it.
6. **The gate holds a box to each capability it names**, and only those
   (`bin/gate.sh`): `reach` proves `outbound-tls`, `host-uuid`
   `distinct-identity`, health's crash reports `quiet-diagnostics` and its
   shutdownStall reports `prompt-shutdown`; `sudo` and `security-updates`
   are proved by the template's own `verify.sh` and health's OS build, and
   `modern-ssh` by every connection `bin/gate-vm.sh` makes without legacy
   algorithms. A check for a capability the box does not name still runs;
   what it finds is a `known` step, kept, named in the verdict and listed
   under the summary's Known issues, never a fail.
7. **A job can say what it needs.** `bin/gate-vm.sh boot` refuses a box
   lacking any capability `GATE_NEEDS` names, naming them, before QEMU
   starts; `bin/gate.sh --needs` passes it on. mavericks-vm takes the same
   contract next.

## The first set

| | 10.9 | 10.9 with Aqua Transport | 10.6 | 10.14 |
| --- | --- | --- | --- | --- |
| `ssh`, `sudo`, `security-updates` | ✓ | ✓ | ✓ | ✓ |
| `modern-ssh` | ✓ | ✓ | — (OpenSSH 5.2: ssh-rsa only) | ✓ |
| `quiet-diagnostics`, `distinct-identity` | ✓ | ✓ | ✓ | not yet measured |
| `prompt-shutdown` | ✓ | ✓ | ✓ | — (the stalls above) |
| `outbound-tls` | — | ✓ | — (no layer yet: G5) | not yet measured |

10.9's and 10.6's gate verdicts do not change: each names everything it
was held to before. 10.6's `reach`, until now not applicable, runs, and
its failure (MEASURED 2026-10-29: its curl fails all three hosts) is a
known issue.

Next, each needing a check the gate does not run yet: `screen` (its
display can be seen), `flat-pkg` (it installs flat packages, which Tiger
cannot), `x86_64-code`, `multi-cpu`, and `gui-session` (a logged-in
desktop, which sets a password and auto-login, so a box has it only when
its owner asks).

## Consequences

- A new release ships when it keeps the floor, naming what it keeps; its
  rough edges are recorded, not hidden, and polishing it is earning more
  capabilities.
- A box built before this has no capabilities line, and `bin/gate-vm.sh`
  and the Aqua Transport layer refuse it: rebuild it.
- A job that needs a promise asks for it and is refused up front, instead
  of meeting a slow shutdown or a failed TLS handshake later.
