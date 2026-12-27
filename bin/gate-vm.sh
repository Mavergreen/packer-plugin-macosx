#!/usr/bin/env bash
# platform: host-agnostic -- tested on Linux with KVM only
# Boot a Mac OS X box (10.9 or 10.6) under QEMU, run commands in the guest over SSH, restart it,
# shut it down. Every wait is bounded and every failure names what failed.
#
#   usage: bin/gate-vm.sh boot       <state-dir> <box-dir> [-- <qemu-arg>...]
#                                                            box-dir: box_0.img OVMF_CODE.fd OVMF_VARS.fd
#                                                            opencore.img Vagrantfile
#          bin/gate-vm.sh save       <state-dir> <saved-dir>
#          bin/gate-vm.sh resume     <state-dir> <box-dir> <saved-dir> [-- <qemu-arg>...]
#          bin/gate-vm.sh ssh        <state-dir> <command...>
#          bin/gate-vm.sh put        <state-dir> <local> <remote>
#          bin/gate-vm.sh restart    <state-dir>
#          bin/gate-vm.sh shutdown   <state-dir>
#          bin/gate-vm.sh screenshot <state-dir> <out.png>
#          bin/gate-vm.sh kill       <state-dir>
#
#   exit: 0 pass, 1 a check ran and failed, 2 usage, 3 could not run (environment)
#   env:  GATE_ACCEL kvm|hvf|nvmm (kvm), GATE_SSH_PORT (2223), GATE_SSH_TIMEOUT (600),
#         GATE_RESTART_TIMEOUT (600), GATE_SHUTDOWN_TIMEOUT (180), GATE_CMD_TIMEOUT (300),
#         GATE_CPU, GATE_MEM (MiB), GATE_SMP (each the box's own by default: its Vagrantfile's
#         CPU line, qe.memory and qe.smp),
#         GATE_NEEDS (capabilities the box must declare, commas or spaces between),
#         GATE_VARS (a firmware-variables file booted in place of the box's, used in place and
#         writable, so what the guest writes to NVRAM stays in it; never two guests on one),
#         GATE_OPENCORE (an OpenCore image booted in place of the box's, read-only as the box's is);
#         seams:
#         GATE_KVM (/dev/kvm), GATE_POLL_INTERVAL (5 seconds between polls), GATE_KILL_WAIT (10 s
#         total cleanup polling)
#
# THE RELEASE is the box's own word: its Vagrantfile's `# guest-macosx-release: <release>` line,
# which its template renders (templates/*/box.Vagrantfile.pkrtpl), read at boot and kept in
# <state-dir>/release for the commands after it. Everything below is the same for both releases
# but two things, each what that box's own Vagrantfile does, for the reason it gives
# (docs/decisions/0014, "The boot gate"):
#   - a box without modern-ssh (10.6) also gets ssh-rsa: its sshd is Apple's OpenSSH 5.2, whose
#     host keys and signatures are ssh-rsa alone, which a current client refuses (MEASURED
#     2026-10-04);
#   - 10.6 shuts down with a bare /sbin/shutdown: its images carry no guest-macosx-shutdown, whose
#     two causes it does not have (assets/guest/firstboot.sh; 0.4 s shutdowns, MEASURED 2026-10-14).
# THE CAPABILITIES are the box's own word too: its Vagrantfile's one `# guest-macosx-capabilities:`
# line, each name in lib/capabilities.tsv, ssh among them (docs/decisions/0050), kept in
# <state-dir>/capabilities. A box lacking one GATE_NEEDS names is refused before QEMU starts.
# THE CPU COUNT is the box's own word too, on either release: its Vagrantfile's `qe.smp` line, which
# its template renders from the build's settings (10.6's: docs/decisions/0014 item 8).
#
# save stops the guest, migrates it to <saved-dir>/state and keeps its overlay as
# <saved-dir>/disk.qcow2, both read-only, with what it was booted with; resume boots a fresh
# overlay on that disk, loads the state into the same machine, sets the guest's clock and reseeds
# its /dev/random, and refuses a state another resume holds or a machine that differs in any way.
# The rules, and why, are docs/decisions/0051; brig's faststart.go keeps them too.
# boot's and resume's arguments after `--` go to QEMU as they are, each one argument, after
# everything else but resume's own -incoming (a -gdb socket, a -monitor). With none and neither
# GATE_VARS nor GATE_OPENCORE set,
# the argv is byte for byte what it was before they existed (tests/gate_vm.bats).
# The QEMU argv is what the box boots with: templates/*/box.Vagrantfile.pkrtpl (q35,
# vmport=off; the box's own CPU line, memory and CPU count, read from its Vagrantfile, with its
# isa-applesmc where it has one, 10.14's: docs/decisions/0048; e1000-82545em; ide-hd target; the pflash pair;
# OpenCore's disk on virtio-blk with bootindex=0; EHCI alone at 0x1d.0, with usb-kbd and usb-tablet; VGA:
# docs/decisions/0035) and mavericks-vm's scripts/boot.sh, which agree since its v1.0.134
# (80188251, checked 2026-12-26; it adds its scratch disk, a usb-storage on that EHCI). The
# accelerator is `-accel`, where the Vagrantfile and boot.sh put `accel=` in -machine: the same
# setting.
# Cleanup polling: GATE_KILL_WAIT=N permits at most N one-second sleeps,
# max(N-1, 0) after TERM and the remaining budget after KILL. Default 10 means
# 9 + 1; zero has no asynchronous grace. Process inspection/signal command
# overhead is additional; this is a sleep budget, not a wall-clock deadline.
set -euo pipefail

GUEST_MACOSX_REPO_ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
export GUEST_MACOSX_REPO_ROOT
GUEST_MACOSX_LOG_PREFIX=gate-vm
export GUEST_MACOSX_LOG_PREFIX
# shellcheck source=../lib/common.sh
. "$GUEST_MACOSX_REPO_ROOT/lib/common.sh"

KEY_SRC=$GUEST_MACOSX_REPO_ROOT/templates/mavericks/vagrant-standard-insecure-first-boot-only.key.rsa

accel=${GATE_ACCEL:-kvm}
port=${GATE_SSH_PORT:-2223}
ssh_timeout=${GATE_SSH_TIMEOUT:-600}
restart_timeout=${GATE_RESTART_TIMEOUT:-600}
shutdown_timeout=${GATE_SHUTDOWN_TIMEOUT:-180}
cmd_timeout=${GATE_CMD_TIMEOUT:-300}
cpu=${GATE_CPU:-}
mem=${GATE_MEM:-}
smc=               # the box's isa-applesmc device, if it has one (10.14): box_smc
smp=${GATE_SMP:-}
kvm=${GATE_KVM:-/dev/kvm}
every=${GATE_POLL_INTERVAL:-5}
kill_wait=${GATE_KILL_WAIT:-10}
RELEASE=           # the box's, from boot: box_release; after it, state_release
CAPABILITIES=      # the box's, from boot: box_capabilities; after it, state_release
needs=${GATE_NEEDS:-}
EXTRA=()            # boot's and resume's arguments after --: extra_said
QARGV=()            # the QEMU argv: qemu_argv
RESUME_LOCK=        # resume's lock beside the saved guest, while it starts
vars_file=${GATE_VARS:-}
opencore_file=${GATE_OPENCORE:-}

usage() {
    printf 'usage: %s boot|save|resume|ssh|put|restart|shutdown|screenshot|kill <state-dir> [args...]\n' "${0##*/}" >&2
    exit 2
}

# The guest's pid from <state>/qemu.pid, when it is a number.
pid_of() {
    local p
    p=$(cat "$1/qemu.pid" 2>/dev/null) || return 1
    case $p in ''|*[!0-9]*) return 1 ;; esac
    # 0 would signal the caller's process group, 1 is init: neither is ever QEMU
    [ "$p" -gt 1 ] || return 1
    printf '%s\n' "$p"
}

# is_qemu <pid>: the process is QEMU. A stale pidfile's pid can be reused by anything.
is_qemu() { ps -p "$1" -o comm= 2>/dev/null | grep -q qemu; }

# alive <pid>: a live QEMU, for polling only; signaling also requires owned_qemu.
alive() { kill -0 "$1" 2>/dev/null && is_qemu "$1"; }

# A denied kill -0 is not proof of exit (a stale PID may belong to another user).
process_present() {
    local stat
    # ps stat on Linux/macOS/NetBSD: a zombie has exited even while its
    # parent has yet to reap it. Missing/unknown state is never proof of exit.
    stat=$(ps -p "$1" -o stat= 2>/dev/null) || stat=
    read -r stat <<< "$stat"
    case $stat in Z*) return 1 ;; esac
    env kill -0 "$1" 2>/dev/null || ps -p "$1" -o pid= >/dev/null 2>&1
}

# Wide argv is portable across Linux, macOS and NetBSD. Match literal option/value
# boundaries (not regexes); comm alone cannot distinguish another run's QEMU.
owned_qemu() {
    local args
    [ -n "$uuid" ] || return 1
    is_qemu "$1" || return 1
    args=$(ps -ww -p "$1" -o args= 2>/dev/null) ||
        args=$(ps -ww -p "$1" -o command= 2>/dev/null) || return 1
    case " $args " in *" -uuid $uuid "*) ;; *) return 1 ;; esac
    case " $args " in *" -pidfile $state/qemu.pid "*) ;; *) return 1 ;; esac
}

# The socket path of a unix socket is limited (108 bytes on Linux, 104 on macOS), and a state
# dir deep in a work tree can exceed it, so QMP lives in a short directory of its own.
qmp_sock() {
    local d
    d=$(cat "$1/qmp.dir" 2>/dev/null) || return 1
    printf '%s/qmp.sock\n' "$d"
}
qmp_cleanup() {
    local d
    d=$(cat "$1/qmp.dir" 2>/dev/null) || return 0
    if is_gate_qmp_dir "$d"; then
        rm -rf "$d"
    else
        warn "not removing $d: not a QMP directory gate-vm.sh made"
    fi
    rm -f "$1/qmp.dir"
}

# box_release <box>: the release its Vagrantfile names, on stdout; otherwise a warning naming what
# is wrong, and status 1.
box_release() {
    local vf=$1/Vagrantfile lines n
    [ -f "$vf" ] || { warn "the box has no Vagrantfile ($1)"; return 1; }
    n=$(grep -c '^# guest-macosx-release: ' "$vf" || true)
    lines=$(sed -n 's/^# guest-macosx-release: //p' "$vf")
    case $n in
        0) warn "$vf names no release (no '# guest-macosx-release: ' line): a box built before the gate knew releases; rebuild it"; return 1 ;;
        1) ;;
        *) warn "$vf names more than one release: $(printf '%s' "$lines" | tr '\n' ' ')"; return 1 ;;
    esac
    known_release "$lines" || { warn "$vf names release '$lines'; gate-vm.sh knows $(releases_said)"; return 1; }
    printf '%s\n' "$lines"
}

# box_capabilities <box>: the capabilities its Vagrantfile declares (docs/decisions/0050), on
# stdout; otherwise a warning naming what is wrong, and status 1. Each must be known, none twice,
# and ssh among them: the gate drives every guest over SSH.
box_capabilities() {
    local vf=$1/Vagrantfile line n c seen=' '
    n=$(grep -c '^# guest-macosx-capabilities: ' "$vf" || true)
    case $n in
        0) warn "$vf names no capabilities (no '# guest-macosx-capabilities: ' line): a box built before boxes named them; rebuild it"; return 1 ;;
        1) ;;
        *) warn "$vf names its capabilities on more than one line"; return 1 ;;
    esac
    line=$(sed -n 's/^# guest-macosx-capabilities: //p' "$vf")
    set -f  # names, never globs
    for c in $line; do
        known_capability "$c" || { warn "$vf names capability '$c'; gate-vm.sh knows $(capabilities_said)"; return 1; }
        case $seen in *" $c "*) warn "$vf names capability '$c' twice"; return 1 ;; esac
        seen="$seen$c "
    done
    case $seen in
        *' ssh '*) ;;
        *) warn "$vf does not declare ssh: the gate drives every guest over SSH, so it cannot hold this box to anything"; return 1 ;;
    esac
    printf '%s\n' "$line" | sed -e 's/  */ /g' -e 's/^ //' -e 's/ $//'
}

# needs_said: GATE_NEEDS's names, commas or spaces between them, one space apart; a usage error
# naming one nobody knows.
needs_said() {
    local c out=''
    set -f  # names, never globs
    for c in $(printf '%s\n' "$needs" | tr ',' ' '); do
        known_capability "$c" || { warn "GATE_NEEDS names capability '$c'; gate-vm.sh knows $(capabilities_said)"; exit 2; }
        out="$out${out:+ }$c"
    done
    set +f
    printf '%s\n' "$out"
}

# box_smp <box>: the CPU count its Vagrantfile boots, its one `qe.smp = "<n>"` line, on stdout;
# otherwise a warning naming what is wrong, and status 1. The template renders it from the build's
# settings (templates/*/box.Vagrantfile.pkrtpl; 10.6's count: docs/decisions/0014 item 8).
box_smp() {
    local vf=$1/Vagrantfile lines n
    n=$(grep -c '^ *qe\.smp = ' "$vf" || true)
    lines=$(sed -n 's/^ *qe\.smp = "\(.*\)"$/\1/p' "$vf")
    case $n in
        0) warn "$vf gives no CPU count (no 'qe.smp = \"<n>\"' line): a box built before the gate read it; rebuild it"; return 1 ;;
        1) ;;
        *) warn "$vf gives more than one CPU count: $(printf '%s' "$lines" | tr '\n' ' ')"; return 1 ;;
    esac
    case $lines in
        ''|*[!0-9]*|0*) warn "$vf gives a CPU count of '$lines'; want a whole number, 1 or more"; return 1 ;;
    esac
    printf '%s\n' "$lines"
}

# box_cpu <box>: the -cpu line its Vagrantfile boots with no instruction-set level asked for: the
# one `when "" then "<line>"` (10.9, 10.14), else the one `qe.cpu = "<line>"` (10.6); on stdout,
# or a warning naming what is wrong, and status 1.
box_cpu() {
    local vf=$1/Vagrantfile lines n
    n=$(grep -c '^ *when "" then "' "$vf" || true)
    lines=$(sed -n 's/^ *when "" then "\(.*\)"$/\1/p' "$vf")
    if [ "$n" -eq 0 ]; then
        n=$(grep -c '^ *qe\.cpu = "' "$vf" || true)
        lines=$(sed -n 's/^ *qe\.cpu = "\(.*\)"$/\1/p' "$vf")
    fi
    case $n in
        0) warn "$vf gives no CPU line (no 'when \"\" then \"<line>\"' or 'qe.cpu = \"<line>\"'): a box built before the gate read it; rebuild it"; return 1 ;;
        1) ;;
        *) warn "$vf gives more than one CPU line: $(printf '%s' "$lines" | tr '\n' ' ')"; return 1 ;;
    esac
    case $lines in
        ''|*[!A-Za-z0-9,.=_+-]*) warn "$vf gives a CPU line of '$lines'"; return 1 ;;
    esac
    printf '%s\n' "$lines"
}

# box_mem <box>: the memory its Vagrantfile boots, its one `qe.memory = "<n>G|<n>M"` line, in MiB
# on stdout; or a warning naming what is wrong, and status 1.
box_mem() {
    local vf=$1/Vagrantfile lines n
    n=$(grep -c '^ *qe\.memory = ' "$vf" || true)
    lines=$(sed -n 's/^ *qe\.memory = "\(.*\)"$/\1/p' "$vf")
    case $n in
        0) warn "$vf gives no memory (no 'qe.memory = \"<n>G|<n>M\"' line): a box built before the gate read it; rebuild it"; return 1 ;;
        1) ;;
        *) warn "$vf gives more than one memory: $(printf '%s' "$lines" | tr '\n' ' ')"; return 1 ;;
    esac
    case $lines in
        [1-9]*G) n=${lines%G}; case $n in *[!0-9]*) ;; *) printf '%s\n' $((n * 1024)); return 0 ;; esac ;;
        [1-9]*M) n=${lines%M}; case $n in *[!0-9]*) ;; *) printf '%s\n' "$n"; return 0 ;; esac ;;
    esac
    warn "$vf gives a memory of '$lines'; want <n>G or <n>M"
    return 1
}

# box_smc <box>: the isa-applesmc device its Vagrantfile adds (10.14's SMC: docs/decisions/0048),
# on stdout, or nothing when it adds none; more than one is a warning and status 1.
box_smc() {
    local vf=$1/Vagrantfile lines n
    n=$(grep -c '^ *-device isa-applesmc,' "$vf" || true)
    lines=$(sed -n 's/^ *-device \(isa-applesmc,[^ ]*\)$/\1/p' "$vf")
    case $n in
        0) return 0 ;;
        1) [ -n "$lines" ] || { warn "$vf has an isa-applesmc line the gate cannot read"; return 1; } ;;
        *) warn "$vf adds more than one isa-applesmc"; return 1 ;;
    esac
    printf '%s\n' "$lines"
}

# state_release <state>: the release its boot recorded; a usage error without one, since nothing
# about that guest is known.
state_release() {
    local r
    r=$(cat "$1/release" 2>/dev/null) || r=
    known_release "$r" || { warn "no release recorded in $1/release (got '$r'; boot it with gate-vm.sh boot)"; exit 2; }
    RELEASE=$r
    CAPABILITIES=$(cat "$1/capabilities" 2>/dev/null) || CAPABILITIES=
    [ -n "$CAPABILITIES" ] || { warn "no capabilities recorded in $1/capabilities (boot it with gate-vm.sh boot)"; exit 2; }
}

# sshopts <state>: SSHOPTS for ssh and scp, by CAPABILITIES.
sshopts() {
    SSHOPTS=(-i "$1/ssh-key" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null
             -o IdentitiesOnly=yes -o ConnectTimeout=10 -o LogLevel=ERROR
             -o ServerAliveInterval=15 -o ServerAliveCountMax=8)
    # 10.6 alone: Apple's OpenSSH 5.2 offers ssh-rsa (SHA-1) host keys and signatures and nothing
    # newer, which a current client refuses unless told; its box's Vagrantfile tells `vagrant ssh`
    # the same (templates/snowleopard/box.Vagrantfile.pkrtpl).
    if ! has_capability modern-ssh; then
        SSHOPTS+=(-o HostKeyAlgorithms=+ssh-rsa -o PubkeyAcceptedAlgorithms=+ssh-rsa)
    fi
}

# gsh <state> <seconds> <command...>: the guest, bounded by `timeout`.
gsh() {
    local state=$1 secs=$2
    shift 2
    sshopts "$state"
    timeout "$secs" ssh "${SSHOPTS[@]}" -p "$port" vagrant@127.0.0.1 "$@"
}

# boottime <state>: the guest's kern.boottime seconds on stdout; fails when it cannot be read.
boottime() {
    local out sec
    out=$(gsh "$1" 30 sysctl -n kern.boottime 2>/dev/null) || return 1
    # "{ sec = 1760263200, usec = 0 } Sun Oct 12 ..." -- anchored so usec never matches
    sec=$(printf '%s\n' "$out" | sed -n 's/.*[{ ]sec = \([0-9][0-9]*\).*/\1/p' | head -n 1)
    [ -n "$sec" ] || return 1
    printf '%s\n' "$sec"
}

need_state() {
    [ -d "$1" ] || { warn "no state directory: $1"; exit 2; }
}

abs_dir() { ( cd "$1" && pwd ); }

# guest_down <state> -r|-h: ask the guest to shut down. The connection dropping (255) or the
# command timing out (124) is expected; anything else is a refusal worth stopping for.
#
# Through the box's own /usr/local/sbin/guest-macosx-shutdown (assets/guest/firstboot.sh), never a bare
# `shutdown`: launchd's userspace shutdown waits out a job's 20 s exit timeout, and the shutdown
# monitor files a .shutdownStall report, when loginwindow's ManagedClient still holds a
# DiskArbitration session, or when UserEventAgent still has a preference to write and cfprefsd is
# already gone, or when a job is still starting. The helper stops the first two, UserEventAgent
# while cfprefsd still runs (docs/decisions/0019), and first waits out the third (0021).
#
# 105 s: the helper waits at most 30 s for jobs still starting, 30 s for UserEventAgent (System)
# to go and 30 s more for any other UserEventAgent or AppleIDAuthAgent to settle, then shuts
# down; 15 s more covers the rest. What it says on the way (the line each bounded wait ends in)
# is logged here, so a slow guest reads as one.
#
# 10.6 alone: a bare `sudo /sbin/shutdown -r|-h now`, as its box's halt trigger. Its images carry
# no guest-macosx-shutdown: it has neither cause (no cfprefsd, no XPC activity scheduler), and its
# shutdowns 70 s after boot, ManagedClient running, took 0.4 s (assets/guest/firstboot.sh, MEASURED
# 2026-10-14). The same 105 s bounds it: a limit, never a wait.
guest_down() {
    local out rc=0 cmd
    if [ "$RELEASE" = 10.6 ]; then
        cmd="sudo /sbin/shutdown $2 now"
    else
        cmd="sudo /usr/local/sbin/guest-macosx-shutdown $2"
    fi
    out=$(gsh "$1" 105 "$cmd" 2>&1) || rc=$?
    case $rc in
        0|124|255) [ -z "$out" ] || log "the guest said: $out" ;;
        *) warn "$cmd failed in the guest (status $rc): $out"; exit 1 ;;
    esac
}

# qemu_opt <value>: a value for a QEMU option list (-drive's file=), its commas doubled.
qemu_opt() { printf '%s\n' "$1" | sed 's/,/,,/g'; }

# extra_said <arg...>: EXTRA, the arguments after `--`; a usage error for one holding a newline,
# since a saved guest's argv is kept one argument a line.
extra_said() {
    local a
    EXTRA=()
    for a in "$@"; do
        case $a in *$'\n'*) warn "a QEMU argument holds a newline: $a"; exit 2 ;; esac
        EXTRA+=("$a")
    done
}

# machine <state-dir> <box-dir>: what boot and resume check and record before QEMU starts. Sets
# state, box, RELEASE, CAPABILITIES, cpu, mem, smp, smc, vars_drive and oc_drive; installs the ssh
# key and records the release, the capabilities and the box in the state dir.
machine() {
    local f p wanted missing c
    # What this run needs, checked against the box before QEMU starts; a name nobody knows is a
    # usage error, before the box is read.
    wanted=$(needs_said)
    mkdir -p "$1" 2>/dev/null || { warn "cannot create the state directory $1"; exit 3; }
    state=$(abs_dir "$1") || { warn "cannot enter the state directory $1"; exit 3; }
    box=$(abs_dir "$2" 2>/dev/null) || { warn "no box directory: $2"; exit 3; }
    if p=$(pid_of "$state"); then
        if alive "$p"; then
            warn "QEMU is already running (pid $p, $state/qemu.pid); never two guests on one overlay"
            exit 3
        elif kill -0 "$p" 2>/dev/null; then
            warn "stale qemu.pid names pid $p, which is not QEMU"
        fi
    fi
    for f in box_0.img OVMF_CODE.fd OVMF_VARS.fd opencore.img; do
        [ -f "$box/$f" ] || { warn "the box has no $f ($box)"; exit 3; }
    done
    RELEASE=$(box_release "$box") || exit 3
    CAPABILITIES=$(box_capabilities "$box") || exit 3
    missing=''
    for c in $wanted; do
        has_capability "$c" || missing="$missing${missing:+ }$c"
    done
    # a verdict on the box, not a host that could not run it
    [ -z "$missing" ] || { warn "the box ($box) lacks what this run needs: $missing"; exit 1; }
    # The box's own CPU count, CPU line and memory, unless GATE_SMP, GATE_CPU or GATE_MEM say
    # otherwise; and its SMC, if it has one: the machine its Vagrantfile boots.
    [ -n "$smp" ] || smp=$(box_smp "$box") || exit 3
    [ -n "$cpu" ] || cpu=$(box_cpu "$box") || exit 3
    [ -n "$mem" ] || mem=$(box_mem "$box") || exit 3
    smc=$(box_smc "$box") || exit 3
    vars_drive="snapshot=on,file=$box/OVMF_VARS.fd"
    if [ -n "$vars_file" ]; then
        [ -f "$vars_file" ] || { warn "GATE_VARS names no file: $vars_file"; exit 3; }
        [ -w "$vars_file" ] || { warn "GATE_VARS ($vars_file) is not writable: it is used in place"; exit 3; }
        vars_drive="file=$(qemu_opt "$vars_file")"
    fi
    oc_drive="file=$box/opencore.img"
    if [ -n "$opencore_file" ]; then
        [ -f "$opencore_file" ] || { warn "GATE_OPENCORE names no file: $opencore_file"; exit 3; }
        oc_drive="file=$(qemu_opt "$opencore_file")"
    fi
    case $accel in
        kvm) [ -w "$kvm" ] || { warn "$kvm is not writable: this host cannot run KVM"; exit 3; } ;;
        hvf|nvmm) ;;
        *) warn "GATE_ACCEL wants kvm, hvf or nvmm (got $accel)"; exit 3 ;;
    esac
    install -m 0600 "$KEY_SRC" "$state/ssh-key" || { warn "cannot install the ssh key in $state"; exit 3; }
    printf '%s\n' "$RELEASE" > "$state/release" || { warn "cannot write $state/release"; exit 3; }
    printf '%s\n' "$CAPABILITIES" > "$state/capabilities" || { warn "cannot write $state/capabilities"; exit 3; }
    printf '%s\n' "$box" > "$state/box" || { warn "cannot write $state/box"; exit 3; }
    log "the box is Mac OS X $RELEASE ($box/Vagrantfile): $smp CPU(s)"
    log "its machine: -cpu $cpu, ${mem} MiB${smc:+, -device $smc}"
    log "it keeps: $CAPABILITIES"
    [ -z "$vars_file" ] || log "firmware variables: $vars_file (in place, writable)"
    [ -z "$opencore_file" ] || log "OpenCore: $opencore_file"
    [ "${#EXTRA[@]}" -eq 0 ] || log "extra QEMU arguments: ${#EXTRA[@]}"
}

# qemu_argv <uuid> <mac> <qmp-dir>: QARGV, the argv the guest boots with, EXTRA last.
qemu_argv() {
    QARGV=(-name gate -uuid "$1" -machine "q35,vmport=off" -accel "$accel"
        -cpu "$cpu" -m "${mem}M" -smp "$smp" -parallel none
        -drive "if=pflash,format=raw,unit=0,readonly=on,file=$box/OVMF_CODE.fd"
        -drive "if=pflash,format=raw,unit=1,$vars_drive"
        -drive "id=target,if=none,format=qcow2,detect-zeroes=unmap,discard=unmap,file=$state/overlay.qcow2"
        -device "ide-hd,bus=ide.0,drive=target"
        -drive "id=opencore,if=none,format=raw,snapshot=on,$oc_drive"
        -device "virtio-blk-pci,drive=opencore,bootindex=0,bus=pcie.0,addr=0x10"
        -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:$port-:22" -device "e1000-82545em,netdev=net0,mac=$2"
        -device "ich9-usb-ehci1,id=ehci,bus=pcie.0,addr=0x1d.0" -device "usb-kbd,bus=ehci.0" -device "usb-tablet,bus=ehci.0"
        -device "VGA,vgamem_mb=64")
    [ -z "$smc" ] || QARGV+=(-device "$smc")
    QARGV+=(-display none -serial "file:$state/serial.log"
        -qmp "unix:$3/qmp.sock,server=on,wait=off"
        -daemonize -pidfile "$state/qemu.pid")
    [ "${#EXTRA[@]}" -eq 0 ] || QARGV+=("${EXTRA[@]}")
}

# argv_said <qmp-dir>: QARGV one argument a line, what differs between two runs of one machine
# written as a placeholder: a path in the state dir (@STATE@/...), the QMP directory (@QMP@/...)
# and the ssh port (@PORT@). Two runs whose lines are equal boot the same machine
# (docs/decisions/0051); a file named inside the state dir is the run's own, compared by name.
argv_said() {
    printf '%s\n' "${QARGV[@]}" |
        GATE_SAID_STATE="$state/" GATE_SAID_QMP="$1/" GATE_SAID_PORT="tcp:127.0.0.1:$port-:22" awk '
            function put(s, from, to,    out, i) {
                out = ""
                while ((i = index(s, from)) > 0) { out = out substr(s, 1, i - 1) to; s = substr(s, i + length(from)) }
                return out s
            }
            { s = put($0, ENVIRON["GATE_SAID_STATE"], "@STATE@/")
              s = put(s, ENVIRON["GATE_SAID_QMP"], "@QMP@/")
              print put(s, ENVIRON["GATE_SAID_PORT"], "tcp:127.0.0.1:@PORT@-:22") }'
}

# new_qmp_dir <state>: a fresh short directory for QMP's socket, recorded in the state dir, on stdout.
new_qmp_dir() {
    local qdir
    rm -f "$1/qemu.pid"
    qmp_cleanup "$1"
    qdir=$(mktemp -d /tmp/gate-qmp.XXXXXX) || { warn "cannot create a QMP socket directory in /tmp"; exit 3; }
    printf '%s\n' "$qdir" > "$1/qmp.dir"
    printf '%s\n' "$qdir"
}

# await_ssh <state> <pid> <what>: until the guest answers SSH, or GATE_SSH_TIMEOUT, or QEMU exits.
await_ssh() {
    local start=$SECONDS
    until gsh "$1" 30 true >/dev/null 2>&1; do
        if [ $((SECONDS - start)) -ge "$ssh_timeout" ]; then
            warn "$3: SSH did not answer within ${ssh_timeout}s; the end of the serial log follows"
            tail -n 40 "$1/serial.log" >&2 2>/dev/null || true
            exit 1
        fi
        if ! alive "$2"; then
            warn "$3: QEMU (pid $2) exited before SSH answered; the end of the serial log follows"
            tail -n 40 "$1/serial.log" >&2 2>/dev/null || true
            exit 1
        fi
        sleep "$every"
    done
    log "the guest answered SSH after $((SECONDS - start))s"
}

cmd_boot() {
    [ "$#" -ge 2 ] || usage
    [ "$#" -eq 2 ] || [ "$3" = -- ] || usage
    local state box p qdir uuid mac
    if [ "$#" -gt 3 ]; then extra_said "${@:4}"; else extra_said; fi
    machine "$1" "$2"
    qdir=$(new_qmp_dir "$state")
    # A host UUID of its own, fresh at every boot (each boot is a new guest on a new overlay), kept
    # in the state dir for the evidence: QEMU's -uuid, which OpenCore makes the guest's system-id
    # (SystemUUID OEM), so the guest has it before its first daemon asks (docs/decisions/0024).
    uuid=$(new_uuid) || { warn "cannot make a UUID for QEMU's -uuid (no uuidgen, no /dev/urandom?)"; exit 3; }
    printf '%s\n' "$uuid" > "$state/uuid" || { warn "cannot write $state/uuid"; exit 3; }
    # And a NIC address of its own, derived from it as the box Vagrantfiles derive theirs: every
    # machine, distinct, never QEMU's one default.
    mac=$(derived_mac "$uuid") || { warn "cannot derive a NIC address from $uuid (no sha256sum or shasum?)"; exit 3; }
    log "QEMU's -uuid: $uuid; the NIC's address: $mac"
    qemu-img create -f qcow2 -F qcow2 -b "$box/box_0.img" "$state/overlay.qcow2" >/dev/null \
        || { warn "could not create the overlay over $box/box_0.img"; exit 3; }
    qemu_argv "$uuid" "$mac" "$qdir"
    argv_said "$qdir" > "$state/argv" || { warn "cannot write $state/argv"; exit 3; }
    # what a save records of it: the QEMU that boots it, and the disk under its overlay
    qemu_version > "$state/qemu" || { warn "cannot write $state/qemu"; exit 3; }
    base_line "$box/box_0.img" > "$state/bases" || exit 3
    qemu-system-x86_64 "${QARGV[@]}" || { warn "QEMU did not start"; exit 3; }
    p=$(pid_of "$state") || { warn "QEMU started but wrote no pid to $state/qemu.pid"; exit 3; }
    await_ssh "$state" "$p" boot
}

# stat_key <file>: the file's device, inode, size, modification and change times (to the
# nanosecond where the host keeps them), on stdout; fails, printing nothing, when the host's stat
# gives neither form. A write, a chmod, a rename or a replacement each changes it, and nobody but
# root can set a change time back, so a file whose key is unchanged is the file it was.
stat_key() {
    local k
    k=$(stat -L -c '%d:%i:%s:%y:%z' "$1" 2>/dev/null) || k=$(stat -L -f '%d:%i:%z:%Fm:%Fc' "$1" 2>/dev/null) || k=
    [ -n "$k" ] || return 1
    printf '%s\n' "$k"
}

# base_line <file>: one line of a guest's bases: the file, a tab, its stat_key.
base_line() {
    local k
    k=$(stat_key "$1") || { warn "cannot read $1's device, inode, size and times with stat"; return 1; }
    printf '%s\t%s\n' "$1" "$k"
}

# qemu_version: the first line of `qemu-system-x86_64 --version`.
qemu_version() { qemu-system-x86_64 --version 2>/dev/null | head -n 1; }

# qmp <state> save <file> <seconds> | resume <seconds>: one QMP conversation with the guest's
# QEMU. save stops the guest, migrates its RAM and devices to <file> and quits QEMU; when the
# migration fails it lets the guest run again. resume waits for an incoming migration to finish
# loading (the guest comes up as it was saved: paused), then continues it and waits for it to
# run. A failure says why on stderr and is status 1. tests/gate_vm.bats runs the program below
# against a stand-in QMP server.
qmp() {
    local sock
    sock=$(qmp_sock "$1") || { warn "no QMP socket recorded in $1"; return 1; }
    timeout "$(( ${4:-$3} + 60 ))" python3 -I - "$sock" "$2" "${3:-}" "${4:-}" <<'QMPPY'
import json, socket, sys, time
sock, op = sys.argv[1], sys.argv[2]
s = socket.socket(socket.AF_UNIX)
s.settimeout(30)
t0 = time.time()
while True:
    try:
        s.connect(sock)
        break
    except OSError:
        if time.time() - t0 > 30:
            sys.exit("QMP (%s) did not answer within 30 s" % sock)
        time.sleep(0.1)
f = s.makefile("rw")
json.loads(f.readline())
def send(cmd, **args):
    f.write(json.dumps({"execute": cmd, "arguments": args}) + "\n")
    f.flush()
def call(cmd, **args):
    send(cmd, **args)
    while True:
        r = json.loads(f.readline())
        if "return" in r:
            return r["return"]
        if "error" in r:
            sys.exit("QMP %s: %s" % (cmd, r["error"].get("desc", r["error"])))
def status():
    return call("query-status")["status"]
call("qmp_capabilities")
if op == "save":
    path, limit = sys.argv[3], float(sys.argv[4])
    end = time.time() + limit
    call("stop")
    st = status()
    if st != "paused":
        sys.exit("after stop the guest is %s, not paused" % st)
    def failed(why):
        call("cont")
        sys.exit(why + "; the guest runs again")
    # the path is single-quoted for the shell QEMU's exec: runs; gate-vm.sh refuses a quote in it
    send("migrate", uri="exec:cat > '%s'" % path)
    while True:
        r = json.loads(f.readline())
        if "return" in r:
            break
        if "error" in r:
            failed("QMP migrate: %s" % r["error"].get("desc", r["error"]))
    while True:
        m = call("query-migrate").get("status")
        if m == "completed":
            break
        if m in ("failed", "cancelled"):
            failed("saving the guest to %s %s" % (path, m))
        if time.time() > end:
            # the guest runs again only once the cancel has ended the migration
            call("migrate_cancel")
            settle = time.time() + 30
            while call("query-migrate").get("status") not in ("cancelled", "failed", "completed", None):
                if time.time() > settle:
                    sys.exit("saving the guest to %s did not complete within %g s, nor cancel; the guest stays stopped" % (path, limit))
                time.sleep(0.2)
            failed("saving the guest to %s did not complete within %g s" % (path, limit))
        time.sleep(0.2)
    send("quit")
elif op == "resume":
    limit = float(sys.argv[3])
    end = time.time() + limit
    # A cont sent while the state still loads ("inmigrate") is lost: continue only once it is
    # "paused", as the saved guest was (brig's faststart.go waits the same way).
    sent = False
    while True:
        st = status()
        if st == "running":
            break
        if st == "paused" and not sent:
            call("cont")
            sent = True
            continue
        if st not in ("inmigrate", "paused"):
            sys.exit("the saved guest did not load: QEMU says %s" % st)
        if time.time() > end:
            sys.exit("the saved guest did not %s within %g s" % ("run after cont" if sent else "load", limit))
        time.sleep(0.05)
else:
    sys.exit("qmp: no operation %s" % op)
QMPPY
}

# saved_get <saved-dir> <key>: one value of the saved guest's manifest.
saved_get() { sed -n "s/^$2=//p" "$1/manifest"; }

# live_holder <uuid>: the pid of a running QEMU booted with this -uuid, if there is one.
live_holder() {
    ps -ww -e -o pid= -o args= 2>/dev/null |
        awk -v u=" -uuid $1 " 'index(" " $0 " ", u) && $2 ~ /qemu/ { print $1; exit }'
}

# path_ok <path>: the path can go, single-quoted, into the shell command QEMU's exec: runs.
path_ok() {
    case $1 in *\'*|*\"*|*\\*|*$'\n'*) return 1 ;; esac
}

# The rules a saved guest is resumed by, and why, are docs/decisions/0051; brig's faststart.go
# keeps the same ones. In short: the saved UUID and NIC address, a fresh overlay on the disk the
# state was saved with, one live resume at a time, the guest's clock set and its /dev/random
# reseeded before anything else; and a resume is refused when any disk under it, the state, the
# CPU line, QEMU's version or any other argument differs from the save's.
cmd_save() {
    [ "$#" -eq 2 ] || usage
    need_state "$1"
    local state saved uuid p mac start f
    state=$(abs_dir "$1")
    state_release "$state"
    uuid=$(cat "$state/uuid" 2>/dev/null) || uuid=
    for f in argv box uuid qemu bases; do
        [ -s "$state/$f" ] || { warn "save: $state has no $f: boot it with this gate-vm.sh"; exit 3; }
    done
    p=$(pid_of "$state") || { warn "save: no qemu.pid in $state"; exit 3; }
    owned_qemu "$p" || { warn "save: pid $p is not this guest's QEMU"; exit 3; }
    mkdir "$2" 2>/dev/null || { warn "save: cannot make $2 (it must not exist yet)"; exit 3; }
    saved=$(cd "$2" && pwd -P)
    path_ok "$saved" || { rmdir "$saved"; warn "save: the saved guest's path may hold no quote, backslash or newline: $saved"; exit 2; }
    mac=$(derived_mac "$uuid") || exit 3
    log "save: stopping the guest and saving it to $saved"
    start=$SECONDS
    if ! qmp "$state" save "$saved/state" "$shutdown_timeout"; then
        warn "save: the guest was not saved"
        rm -rf "$saved"; exit 1
    fi
    [ -s "$saved/state" ] || { warn "save: QEMU said the guest was saved, and $saved/state is empty"; rm -rf "$saved"; exit 1; }
    while process_present "$p"; do
        [ $((SECONDS - start)) -lt "$shutdown_timeout" ] || {
            warn "save: QEMU (pid $p) still running ${shutdown_timeout}s after it saved the guest; $saved is incomplete"
            exit 1; }
        sleep 1
    done
    rm -f "$state/qemu.pid"
    qmp_cleanup "$state"
    mv "$state/overlay.qcow2" "$saved/disk.qcow2" || { warn "save: cannot move the overlay into $saved"; exit 3; }
    cp "$state/argv" "$saved/argv"
    chmod a-w "$saved/state" "$saved/disk.qcow2" "$saved/argv"
    # the disks under this one, then this one: a resume checks each is the file it was
    { cat "$state/bases"; base_line "$saved/disk.qcow2"; } > "$saved/bases" || exit 3
    {
        printf 'uuid=%s\nmac=%s\nrelease=%s\ncapabilities=%s\n' "$uuid" "$mac" "$RELEASE" "$CAPABILITIES"
        printf 'cpu=%s\n' "$(sed -n '/^-cpu$/{n;p;}' "$saved/argv")"
        printf 'qemu=%s\nbox=%s\n' "$(cat "$state/qemu")" "$(cat "$state/box")"
        printf 'state-key=%s\n' "$(stat_key "$saved/state")"
    } > "$saved/manifest"
    chmod a-w "$saved/manifest" "$saved/bases"
    log "save: saved after $((SECONDS - start))s; $state has no guest now"
}

cmd_resume() {
    [ "$#" -ge 3 ] || usage
    [ "$#" -eq 3 ] || [ "$4" = -- ] || usage
    local state box saved uuid mac qdir p holder f want got start seed_rc file key
    if [ "$#" -gt 4 ]; then extra_said "${@:5}"; else extra_said; fi
    saved=$(cd "$3" 2>/dev/null && pwd -P) || { warn "resume: no saved guest: $3"; exit 3; }
    path_ok "$saved" || { warn "resume: the saved guest's path may hold no quote, backslash or newline: $saved"; exit 3; }
    for f in manifest argv bases state disk.qcow2; do
        [ -f "$saved/$f" ] || { warn "resume: $saved has no $f: not a guest gate-vm.sh saved"; exit 3; }
    done
    # Every disk under the guest, and its state, as they were saved: a changed one never loads.
    while IFS=$'\t' read -r file key; do
        got=$(stat_key "$file") || got=
        [ -n "$key" ] && [ "$got" = "$key" ] || { warn "resume: $file changed since the guest was saved"; exit 3; }
    done < "$saved/bases"
    got=$(stat_key "$saved/state") || got=
    want=$(saved_get "$saved" state-key)
    [ -n "$want" ] && [ "$got" = "$want" ] || { warn "resume: $saved/state changed since the guest was saved"; exit 3; }
    want=$(saved_get "$saved" qemu); got=$(qemu_version)
    [ "$got" = "$want" ] || { warn "resume: the guest was saved by $want; this is $got"; exit 3; }
    machine "$1" "$2"
    [ "$box" = "$(saved_get "$saved" box)" ] ||
        { warn "resume: the guest was saved from the box $(saved_get "$saved" box), not $box"; exit 3; }
    want=$(saved_get "$saved" cpu)
    [ "$cpu" = "$want" ] || { warn "resume: the guest was saved with -cpu $want; this resume would give it $cpu"; exit 3; }
    uuid=$(saved_get "$saved" uuid); mac=$(saved_get "$saved" mac)
    # One live resume at a time: the guest keeps the saved UUID and NIC address. The lock, a
    # symlink naming its resume's pid (made in one step, so never seen empty), covers the look for
    # a live one and the start, so two resumes at once cannot both see none. A lock whose resume
    # died is left for a person to remove: taking it over cannot be made safe without flock.
    RESUME_LOCK=$saved.resume-lock
    if ! ln -s "$$" "$RESUME_LOCK" 2>/dev/null; then
        holder=$(readlink "$RESUME_LOCK" 2>/dev/null) || holder=
        if [ -n "$holder" ] && kill -0 "$holder" 2>/dev/null; then
            warn "resume: another resume of $saved is starting (pid $holder)"
        else
            warn "resume: $RESUME_LOCK names pid ${holder:-none}, which is gone: a resume died while it started; check no QEMU runs as $uuid, then remove $RESUME_LOCK"
        fi
        RESUME_LOCK=; exit 3
    fi
    trap 'rm -f "$RESUME_LOCK"' EXIT
    holder=$(live_holder "$uuid")
    [ -z "$holder" ] || { warn "resume: $saved is already resumed and running (QEMU pid $holder); one live resume at a time"; exit 3; }
    qdir=$(new_qmp_dir "$state")
    qemu_argv "$uuid" "$mac" "$qdir"
    if ! argv_said "$qdir" | cmp -s - "$saved/argv"; then
        warn "resume: this guest's QEMU arguments are not the saved guest's; they differ:"
        argv_said "$qdir" | diff "$saved/argv" - >&2 || true
        qmp_cleanup "$state"
        exit 3
    fi
    printf '%s\n' "$uuid" > "$state/uuid"
    cp "$saved/argv" "$state/argv"
    cp "$saved/bases" "$state/bases"
    qemu_version > "$state/qemu"
    rm -f "$state/overlay.qcow2"
    qemu-img create -f qcow2 -F qcow2 -b "$saved/disk.qcow2" "$state/overlay.qcow2" >/dev/null \
        || { warn "could not create the overlay over $saved/disk.qcow2"; exit 3; }
    log "resume: QEMU's -uuid: $uuid; the NIC's address: $mac (the saved guest's)"
    start=$SECONDS
    qemu-system-x86_64 "${QARGV[@]}" -incoming "exec:cat '$saved/state'" || { warn "QEMU did not start"; exit 3; }
    p=$(pid_of "$state") || { warn "QEMU started but wrote no pid to $state/qemu.pid"; exit 3; }
    rm -f "$RESUME_LOCK"; RESUME_LOCK=; trap - EXIT
    qmp "$state" resume "$ssh_timeout" || { warn "resume: the saved guest did not run"; kill_qemu "$state" || true; exit 1; }
    log "resume: the guest runs after $((SECONDS - start))s"
    # Its clock is the saved one, and every resume of this state starts from the same random
    # state: set the one from the host's and reseed the other, the first thing over SSH, which
    # is the readiness probe too.
    while :; do
        seed_rc=0
        head -c 256 /dev/urandom |
            gsh "$state" 30 "sudo -n /bin/date -u $(date -u +%m%d%H%M%Y.%S) >/dev/null && cat > /dev/random" \
            >/dev/null 2>&1 || seed_rc=$?
        [ "$seed_rc" -ne 0 ] || break
        if [ "$seed_rc" -ne 255 ] && [ "$seed_rc" -ne 124 ]; then
            warn "resume: setting the guest's clock and reseeding /dev/random failed (status $seed_rc)"
            kill_qemu "$state" || true; exit 1
        fi
        if [ $((SECONDS - start)) -ge "$ssh_timeout" ] || ! alive "$p"; then
            warn "resume: SSH did not answer within ${ssh_timeout}s, or QEMU exited; the end of the serial log follows"
            tail -n 40 "$state/serial.log" >&2 2>/dev/null || true
            kill_qemu "$state" || true; exit 1
        fi
        sleep 1
    done
    log "resume: the guest answered SSH after $((SECONDS - start))s; its clock is set and /dev/random reseeded"
}

cmd_ssh() {
    [ "$#" -ge 2 ] || usage
    need_state "$1"
    local state rc=0
    state=$(abs_dir "$1")
    state_release "$state"
    shift
    gsh "$state" "$cmd_timeout" "$@" || rc=$?
    if [ "$rc" -eq 124 ]; then
        warn "ssh: the command did not finish within ${cmd_timeout}s: $*"
    fi
    return "$rc"
}

cmd_put() {
    [ "$#" -eq 3 ] || usage
    need_state "$1"
    local state
    state=$(abs_dir "$1")
    state_release "$state"
    sshopts "$state"
    timeout "$cmd_timeout" scp "${SSHOPTS[@]}" -P "$port" "$2" "vagrant@127.0.0.1:$3"
}

cmd_restart() {
    [ "$#" -eq 1 ] || usage
    need_state "$1"
    local state before now start answered_same=false
    state=$(abs_dir "$1")
    state_release "$state"
    before=$(boottime "$state") || { warn "restart: cannot read kern.boottime before the restart"; exit 1; }
    # the connection drops as the guest goes down; that is not a failure
    guest_down "$state" -r
    start=$SECONDS
    while :; do
        if now=$(boottime "$state"); then
            # an NTP step moves kern.boottime a little without a restart
            if [ "$now" -gt $((before + 10)) ]; then
                log "restart: the guest is on a new boot after $((SECONDS - start))s"
                return 0
            fi
            answered_same=true
        else
            answered_same=false
        fi
        if [ $((SECONDS - start)) -ge "$restart_timeout" ]; then
            if [ "$answered_same" = true ]; then
                warn "restart: the guest answered on the same boot (did not restart)"
            else
                warn "restart: SSH never came back within ${restart_timeout}s"
            fi
            exit 1
        fi
        sleep "$every"
    done
}

cmd_shutdown() {
    [ "$#" -eq 1 ] || usage
    need_state "$1"
    local state p start
    state=$(abs_dir "$1")
    state_release "$state"
    p=$(pid_of "$state") || { warn "shutdown: no qemu.pid in $state"; exit 3; }
    guest_down "$state" -h
    start=$SECONDS
    while kill -0 "$p" 2>/dev/null; do
        if [ $((SECONDS - start)) -ge "$shutdown_timeout" ]; then
            warn "shutdown: QEMU still running after ${shutdown_timeout}s"
            exit 1
        fi
        sleep "$every"
    done
    rm -f "$state/qemu.pid"
    qmp_cleanup "$state"
    log "shutdown: QEMU exited after $((SECONDS - start))s"
}

cmd_screenshot() {
    [ "$#" -eq 2 ] || usage
    # never fatal: a screenshot is evidence, not a check
    [ -d "$1" ] || { warn "screenshot: no state directory: $1"; return 0; }
    local state out sock
    state=$(abs_dir "$1")
    case $2 in /*) out=$2 ;; *) out=$PWD/$2 ;; esac
    sock=$(qmp_sock "$state") || { warn "screenshot: no QMP socket recorded in $state"; return 0; }
    # QEMU writes the file itself, so the path must be absolute
    timeout 30 python3 -I - "$sock" "$out" <<'PY' || warn "screenshot: could not capture $out"
import json, socket, sys
sock, out = sys.argv[1], sys.argv[2]
s = socket.socket(socket.AF_UNIX)
s.settimeout(10)
s.connect(sock)
f = s.makefile("rw")
json.loads(f.readline())
def call(cmd, **args):
    f.write(json.dumps({"execute": cmd, "arguments": args}) + "\n")
    f.flush()
    while True:
        r = json.loads(f.readline())
        if "return" in r or "error" in r:
            return r
call("qmp_capabilities")
r = call("screendump", filename=out, format="png")
if "error" in r:
    sys.exit(r["error"].get("desc", "screendump failed"))
PY
    return 0
}

cmd_kill() {
    [ "$#" -eq 1 ] || usage
    kill_qemu "$1"
    qmp_cleanup "$1"
    return 0
}

kill_qemu() {
    local p i=0 term_wait=$kill_wait state uuid
    p=$(pid_of "$1") || return 0
    state=$(abs_dir "$1") || return 3
    uuid=$(cat "$state/uuid" 2>/dev/null) || uuid=
    # Recheck ownership immediately before each signal, including escalation:
    # the PID may have been reused while we waited for TERM.
    if ! process_present "$p"; then
        rm -f "$state/qemu.pid"
        return 0
    fi
    owned_qemu "$p" || { warn "cannot establish QEMU ownership for pid $p; refusing to signal"; return 3; }
    env kill -TERM "$p" 2>/dev/null || true
    # One total sleep budget: reserve its last second for KILL acknowledgment.
    # Zero explicitly allows no asynchronous grace; observations still occur.
    [ "$term_wait" -eq 0 ] || term_wait=$((term_wait - 1))
    while process_present "$p" && [ "$i" -lt "$term_wait" ]; do
        sleep 1
        i=$((i + 1))
    done
    if process_present "$p"; then
        owned_qemu "$p" || { warn "cannot establish QEMU ownership for pid $p; refusing to signal"; return 3; }
        env kill -KILL "$p" 2>/dev/null || true
        while process_present "$p" && [ "$i" -lt "$kill_wait" ]; do
            sleep 1
            i=$((i + 1))
        done
    fi
    if process_present "$p"; then
        warn "QEMU pid $p has not exited; retaining pidfile"
        return 3
    fi
    rm -f "$state/qemu.pid"
}

[ "$#" -ge 2 ] || usage
cmd=$1
shift
case $cmd in
    boot) cmd_boot "$@" ;;
    save) cmd_save "$@" ;;
    resume) cmd_resume "$@" ;;
    ssh) cmd_ssh "$@" ;;
    put) cmd_put "$@" ;;
    restart) cmd_restart "$@" ;;
    shutdown) cmd_shutdown "$@" ;;
    screenshot) cmd_screenshot "$@" ;;
    kill) cmd_kill "$@" ;;
    *) usage ;;
esac
