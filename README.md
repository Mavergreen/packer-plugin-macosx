# Packer builder for old Mac OS X VMs

Build a VM image, unattended, of Mac OS X 10.9 Mavericks, 10.6 Snow Leopard
or macOS 10.14 Mojave.

The image, and any box made from it, contain Apple's operating system.
Never publish either one.

## Install

You'll need fast network access and plenty of disk space.

### Supported host platforms

- Linux with KVM enabled (a writable `/dev/kvm`), on an Intel CPU with VT-x
  or an AMD CPU with AMD-V

(On AMD, keep `vendor=GenuineIntel` in the `cpu` variable, as its default has it.
NetBSD and Mac OS X hosts are not yet supported.)

### Prerequisites

- `packer`
- `qemu-system-x86_64`
- `dmg2img`
- `mkfs.hfsplus`
- `gcc` 13 through 16 are known to work

Download and extract
[the template](https://github.com/Mavergreen/packer-plugin-macosx/releases/latest)
for the OS you want.

`cd` into it.

## Build a VM

### Mavericks

To produce 10.9.5 with Security Update 2016-004:

```sh
packer init .
packer build .
```

### Mavericks with Aqua Transport

A stock 10.9.5 guest's `curl` fails on github.com and GitHub's release
downloads with "Invalid certificate chain" (downloads.claude.ai works).
This template builds
a box over the Mavericks box you've already built, with Wowfunhappy's
[Aqua Transport](https://mavericksforever.com/) and its modern root
certificates installed, so the guest's own `curl`, and everything else that
uses the system's TLS, gets through.

Download and extract the `mavericks-aquatransport` template, and `cd` into
it. Unpack your Mavericks box, then build the layer over it:

```sh
mkdir mavericks-base
tar -xzf /path/to/output/mavericks-10.9.5-libvirt.box -C mavericks-base
packer init -upgrade .
packer build -var base_box=mavericks-base .
```

`-upgrade` matters here: the layer needs the plugin release its template came
with, and a plain `packer init` keeps the older plugin you built the base box
with, which fails with "Unknown data type macosx-download".

That makes `output/mavericks-10.9.5-aquatransport-libvirt.box` in a few
minutes. The build restarts the guest, checks it, and makes no box unless
Aqua Transport and its root certificates are installed and its AirDrop
kernel extension is not. Like every build here, the guest has no network
while it builds (`docs/decisions/0034`), so the build does not try the
box's `/usr/bin/curl` itself: the boot gate (`bin/gate.sh`) and
mavericks-vm's self-test show it reaching github.com, GitHub's release
downloads and downloads.claude.ai.

Aqua Transport is downloaded at build time, and the build accepts only the
version its template pins. Upstream's one URL is replaced by each new version,
so the template fetches the pinned version from
[Mavergreen/mavericksforever-mirror](https://github.com/Mavergreen/mavericksforever-mirror),
which keeps every version seen since 2026.10.09. Plugin releases from before
the mirror fetch from upstream, so they can build the layer only while their
version is still the newest; once it moves on, the build fails, naming both
checksums.

### Snow Leopard

Bring your own retail 10.6 install DVD image.

To produce 10.6.8 with Security Update 2013-004:

```sh
packer init .
packer build -var installer=/path/to/your/dvd-image .
```

### Mojave

The build fetches Apple's 10.14.6 installer from Apple's software catalogue
into your cache, and never republishes it. Your host's CPU needs SSE4.2 and
POPCNT, which the build checks before it starts.

To produce 10.14.6 with Security Update 2021-005 (`-var updates=none` for
10.14.6 as it shipped):

```sh
packer init .
packer build .
```

Apple's OpenSSH 7.9 stays; the family's OpenSSH is 10.9's alone.

### Watch a build

A build runs headless. To see its screen, add `-var headless=false` to the
template's own `packer build` line above. `display` picks QEMU's backend
for the window; left empty it is `gtk`:

```sh
packer build -var headless=false .                                         # Mavericks
packer build -var headless=false -var base_box=mavericks-base .            # Aqua Transport
packer build -var headless=false -var installer=/path/to/your/dvd-image .  # Snow Leopard
packer build -var headless=false .                                         # Mojave
packer build -var headless=false -var display=sdl .                        # another backend
```

A macOS host's QEMU usually has `cocoa` rather than `gtk`, so there it
would be `-var display=cocoa`, once macOS hosts are supported. A `display`
without `headless=false` is refused. No build has been run with a window
yet.

## Run it

For example, with Vagrant:

```sh
vagrant plugin install vagrant-qemu
vagrant box add --name mavericks output/mavericks-10.9.5-libvirt.box
# or: vagrant box add --name mavericks output/mavericks-10.9.5-aquatransport-libvirt.box
# or: vagrant box add --name snowleopard output/snowleopard-10.6-libvirt.box
# or: vagrant box add --name mojave output/mojave-10.14.6-libvirt.box
mkdir ~/mavericks-vm
cd ~/mavericks-vm
vagrant init mavericks
vagrant up --provider qemu
vagrant ssh -c sw_vers
vagrant halt
```

Known issue: vagrant-qemu, through its 0.7.0, forwards the guest's SSH
on every interface of the host, not only on 127.0.0.1, and ignores a
`host_ip` set for it. So while a box runs, anything that can reach the
host on that port (50022 unless you set `ssh_port`) can reach the guest's
sshd. Run boxes on a trusted network, or block the port in the host's
firewall. Nothing in the box can change it; the fix belongs in
vagrant-qemu.

It runs headless. To see its screen in a window (`cocoa` on macOS, `gtk`
elsewhere):

```sh
GUEST_MACOSX_GUI=1 vagrant up --provider qemu
```

`GUEST_MACOSX_GUI` takes `1`, `true` or `yes` for a window, and `0`,
`false`, `no` or nothing for none; anything else stops the command, naming
it. The box's VirtualBox and VMware settings read it too, for the day a
box runs on either; today's boxes are QEMU's alone.

The screen shows the login window, not a desktop. That is the owner's
decision: the default build sets no password, so the account cannot log
in at the console, and `vagrant ssh` is the way in. A desktop comes only
when a builder configures a password (`docs/configuration-register.md`,
"auto-login").

To pick QEMU's display yourself, set `GUEST_MACOSX_QEMU_DISPLAY` to what
QEMU's `-display` takes, such as `sdl`. It opens that display without
`GUEST_MACOSX_GUI`, so a VNC server is how to see a guest on a host with no
screen; this one listens on the host's own port 5901 only:

```sh
GUEST_MACOSX_QEMU_DISPLAY=vnc=127.0.0.1:1 vagrant up --provider qemu
```

It wins over `GUEST_MACOSX_GUI=0`, and `none` means no display, the same
as leaving it unset.

To ask for a guest CPU by the instructions it has, set
`GUEST_MACOSX_CPU_ISA` to `none` (no AVX, the default's CPU), `avx` (Sandy
Bridge: AVX but not AVX2, FMA or BMI) or `avx2` (AVX2, FMA, BMI1 and BMI2
too):

```sh
GUEST_MACOSX_CPU_ISA=avx vagrant up --provider qemu
```

`avx` and `avx2` need `kvm.ignore_msrs=Y` on the host, and the box warns
when it is not. Under KVM a level is what the guest is *told*: `none` makes
the AVX family fault, but on a host with AVX2 every other instruction above
a level still runs (`docs/decisions/0009`). Snow Leopard has no levels
measured, so its box warns that it ignores `GUEST_MACOSX_CPU_ISA`, and
boots its build's own CPU. A Mojave box takes all three levels, 10.9's
lines, with `none` given POPCNT, which 10.14 needs; `avx` and `avx2` have
not been booted on 10.14 yet.

The window takes a keyboard and a pointer, on both releases. The pointer
is a USB tablet, so the window needs no grab. It is not one to one: Apple's
HID driver trims 15% off each axis of an absolute pointer
(`IOHIDEventDriver`'s `AbsoluteAxisBoundsRemovalPercentage`), so the
guest's pointer lands about 1.18 times as far from the centre of the
screen as the host's, and reaches each edge a little before the host's
pointer leaves the window (`docs/decisions/0035`).

## What each box can do

Each box names, on a line of its Vagrantfile, the capabilities it keeps:
promises a person or a job can rely on. The boot gate holds the box to
each one it names, and to a floor every box keeps: it never hangs or
panics, and it comes back from every boot, restart and shutdown. A box
that does not name a capability does not promise it; what the gate finds
there is kept and listed as a known issue, not hidden
(`docs/decisions/0050`). The list is `lib/capabilities.tsv`.

| Capability | Promise | Mavericks | Mavericks with Aqua Transport | Snow Leopard | Mojave |
| --- | --- | --- | --- | --- | --- |
| `ssh` | log in over SSH as the box user | ✓ | ✓ | ✓ | ✓ |
| `modern-ssh` | plain ssh and vagrant ssh work, no legacy algorithms re-enabled | ✓ | ✓ | — | ✓ |
| `sudo` | a script runs root commands without a password | ✓ | ✓ | ✓ | ✓ |
| `security-updates` | the release's last security update is installed | ✓ | ✓ | ✓ | ✓ |
| `quiet-diagnostics` | no crash reports beyond the allowlist | ✓ | ✓ | ✓ | — |
| `prompt-shutdown` | shuts down in seconds at any uptime | ✓ | ✓ | ✓ | — |
| `distinct-identity` | its own host UUID and MAC | ✓ | ✓ | ✓ | — |
| `outbound-tls` | modern TLS to today's servers | — | ✓ | — | — |

Two are yours to choose when you build: `updates = "none"` leaves out the
updates, and with them `security-updates`; the Aqua Transport layer adds
`outbound-tls` to Mavericks. Mojave's shutdowns within about two minutes
of its boot can stall for up to 40 seconds, the first of its known issues
(`docs/decisions/0050`); it has not yet been measured for the others it
lacks. To have the gate refuse a box that lacks what you need, before it
boots: `bin/gate.sh --needs prompt-shutdown,outbound-tls`.

## Known limits

- About 2% of cold Mavericks builds on GitHub's AMD EPYC 7763 runners
  stall partway through the install, and the build ends with "Timeout
  waiting for SSH". The cause is not yet known; `docs/decisions/0040`
  describes what is read when it happens.
- If you build in a directory your group can write to, a member of that
  group could replace the QEMU monitor socket's directory just before QEMU
  starts and so take control of the guest being built. The plugin allows
  group-writable directories because a umask of 002 makes them common.

## Check a change: the boot gate

`bin/gate.sh` builds a box from this checkout, with the plugin built from
it, boots the box, and checks inside the guest that it runs the checkout's
boot stack (OpenCore, Lilu, VirtualSMC), that it is healthy, and that it
comes back from restarts; then it shuts the box down. It does that for
Mavericks, then Snow Leopard, then Mojave, because the firmware and boot
stack are every release's, so it needs your Snow Leopard disc image. It needs
60 GiB free and an accelerator, and only KVM is tested (`--accel hvf` and
`--accel nvmm` are accepted, and say they are untested). It takes a
while: on a 12-CPU host a run of 10.9 and 10.6 (10 restarts each,
a fresh Apple download each) took 90 minutes (5,425 s: Mavericks 3,304 s,
Snow Leopard 2,121 s; MEASURED 2026-11-01, N 1), and a Mavericks-only run 45 to 54 minutes (2,675 to 3,265
s, N 5; its base build 1,852 to 2,431 s, the Aqua Transport layer 336 to 348
s, each restart about 40 s). A busier host takes longer: a Snow Leopard build
alone took 93 minutes to answer SSH on one (`docs/decisions/0027`):

```sh
bin/gate.sh --installer /path/to/your/dvd-image
```

Without `--installer` it refuses, and says how to go on. The other options
are `--work-dir` (default below), `--evidence-dir` (default `evidence/` in
the work directory), `--restarts` (10), `--packer-cache` (default a fresh
one in the work directory), `--ssh-port` (2223, which must be free) and
`--needs` (capabilities the box must name, above). To
gate one release on purpose:

```sh
bin/gate.sh --release 10.9                                       # Mavericks: the base and Aqua Transport
bin/gate.sh --release 10.6 --installer /path/to/your/dvd-image   # Snow Leopard 10.6.8
bin/gate.sh --release 10.14                                      # Mojave 10.14.6, from Apple
```

The verdict is the first line of `evidence/summary.md` under the work
directory (`${MAVERICKS_BUILD_ROOT:-${TMPDIR:-/tmp}/mm-build}/gate` by
default). It passes only when every release passes, and each release's own
evidence and verdict are in `evidence/10.9/`, `evidence/10.6/` and
`evidence/10.14/`. A Snow Leopard or Mojave run has no Aqua Transport
layer to build, so it marks that step not applicable, saying why
(`docs/decisions/0014`), and runs every other check as Mavericks does.
What its box does not name is a known issue when it fails, never a
failure: `reach` on both (no `outbound-tls`), and on Mojave its crash and
shutdown-stall reports and `host-uuid` too. The verdict names each known
issue, and `summary.md` lists them with the box's capabilities. The
evidence never holds an image, a box or your disc, and the gate reads the
disc where it is. A build that fails after QEMU started also leaves, in the
release's evidence directory under `build-base/` or `build-layer/`, what shows
why the guest never came up: Packer's debug log, the installer's serial log,
what the still-running QEMU itself says over the QMP socket each template
opens beside its output directory (`qmp/`: status, block counters, the PCI
tree, interrupt and vCPU state, USB, a screen, read twice 30 seconds apart,
and what moved between the reads), the guest's screen, and its logs read from
its disk (`bin/gate-build-evidence.sh`), taken before the next build or the
other release's gate wipes the work directory. The socket is not a guest
device (`docs/decisions/0040`).

On GitHub, `.github/workflows/gate.yml` runs `bin/gate.sh`, once for each
release the change touches, on Renovate's boot-stack and Aqua Transport PRs,
and before every release too (`release.yml`'s `release gate` job calls it,
and `publish` needs it); its required check is `gate`, and its first summary
line is the verdict. Snow Leopard is gated there too, from CI's pinned copy
of its disc (`docs/decisions/0017`).
