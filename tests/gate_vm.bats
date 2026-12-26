#!/usr/bin/env bats
# platform: host-agnostic -- tested on Linux with KVM only
#
# bin/gate-vm.sh boots, drives and stops a QEMU guest. Here every command it runs is a stub:
# PATH is the stub directory, /usr/bin and /bin (no sbin); shutdown reboot halt poweroff
# systemctl sudo refuse; ssh and scp record argv in $STUB_LOG and print canned output, never
# running the remote command; kill only records. The "QEMU" pid is the test shell, never signaled.

bats_require_minimum_version 1.5.0

# The capabilities each release's box declares (templates/*/box.Vagrantfile.pkrtpl, docs/decisions/0050).
CAPS_10_9='ssh modern-ssh sudo security-updates quiet-diagnostics prompt-shutdown distinct-identity'
CAPS_10_6='ssh sudo security-updates quiet-diagnostics prompt-shutdown distinct-identity'
CAPS_10_14='ssh modern-ssh sudo security-updates'
CPU_PENRYN='Penryn,vendor=GenuineIntel,+ssse3,+sse4.1,+sse4.2'
SMC_10_14='isa-applesmc,osk=ourhardworkbythesewordsguardedpleasedontsteal(c)AppleComputerInc'

setup() {
    REPO="$(cd "$BATS_TEST_DIRNAME/.." && pwd)"
    SCRIPT="$REPO/bin/gate-vm.sh"
    STUBS="$BATS_TEST_TMPDIR/stubs"
    STATE="$BATS_TEST_TMPDIR/state"
    BOX="$BATS_TEST_TMPDIR/box"
    export STUB_LOG="$BATS_TEST_TMPDIR/stub.log"
    export STUB_QEMU_ARGV="$BATS_TEST_TMPDIR/qemu.argv"
    export HOME="$BATS_TEST_TMPDIR/home"
    mkdir -p "$STUBS" "$STATE" "$BOX" "$HOME"
    : > "$STUB_LOG"
    for f in box_0.img OVMF_CODE.fd OVMF_VARS.fd opencore.img; do : > "$BOX/$f"; done
    # The box's Vagrantfile names its release on a line of its own (templates/*/box.Vagrantfile.pkrtpl);
    # a 10.9 box unless a test says otherwise. A state dir a 10.9 box booted records it, as boot does,
    # for the tests that drive a guest without booting one.
    box_release 10.9
    echo 10.9 > "$STATE/release"
    echo "$CAPS_10_9" > "$STATE/capabilities"
    for c in shutdown reboot halt poweroff systemctl sudo; do
        cat > "$STUBS/$c" <<'STUB'
#!/bin/sh
echo "stub: ${0##*/} refused"
exit 1
STUB
    done
    # a stand-in QEMU: records argv, "daemonizes" by writing the pidfile with a pid this test owns
    cat > "$STUBS/qemu-system-x86_64" <<'STUB'
#!/bin/sh
[ "$1" != --version ] || { printf 'QEMU emulator version %s\nCopyright\n' "${STUB_QEMU_VERSION:-10.2.1}"; exit 0; }
[ -z "${STUB_QEMU_FAIL:-}" ] || { echo "qemu: failed" >&2; exit 1; }
rm -f "$STUB_LOG.dead" "$STUB_LOG.pending" "$STUB_LOG.zombie"
printf 'qemu-system-x86_64 %s\n' "$*" > "$STUB_LOG.args"
printf '%s\n' "$@" > "$STUB_QEMU_ARGV"
pid=""; prev=""
for a in "$@"; do [ "$prev" = -pidfile ] && pid="$a"; prev="$a"; done
echo "${STUB_QEMU_PID:-999999}" > "$pid"
STUB
    cat > "$STUBS/qemu-img" <<'STUB'
#!/bin/sh
printf 'qemu-img %s\n' "$*" >> "$STUB_LOG"
case "$1" in create) for last; do :; done; : > "$last";; esac
STUB
    # ssh/scp: record, never run the remote command. STUB_SSH_UP=1 reaches the guest.
    # STUB_BOOTTIMES: file of canned boottimes, one per kern.boottime call; the last repeats;
    # a line "down" fails that call.
    cat > "$STUBS/ssh" <<'STUB'
#!/bin/sh
printf 'ssh %s\n' "$*" >> "$STUB_LOG"
[ -n "${STUB_SSH_UP:-}" ] || { echo "ssh: connect to host 127.0.0.1: Connection refused" >&2; exit 255; }
case "$*" in
*shutdown*) [ -z "${STUB_SHUTDOWN_SAYS:-}" ] || echo "$STUB_SHUTDOWN_SAYS" >&2; exit "${STUB_SHUTDOWN_RC:-0}" ;;
*kern.boottime*)
    [ -n "${STUB_BOOTTIMES:-}" ] || exit 0
    n=$(cat "$STUB_BOOTTIMES.n" 2>/dev/null || echo 0)
    n=$((n + 1)); echo "$n" > "$STUB_BOOTTIMES.n"
    total=$(wc -l < "$STUB_BOOTTIMES")
    [ "$n" -le "$total" ] || n=$total
    line=$(sed -n "${n}p" "$STUB_BOOTTIMES")
    [ "$line" != down ] || exit 255
    echo "{ sec = $line, usec = 0 } Sun Oct 12 10:00:00 2026"
    ;;
esac
exit 0
STUB
    cat > "$STUBS/scp" <<'STUB'
#!/bin/sh
printf 'scp %s\n' "$*" >> "$STUB_LOG"
[ -n "${STUB_SSH_UP:-}" ] || exit 255
exit 0
STUB
    cat > "$STUBS/python3" <<'STUB'
#!/bin/sh
printf "python3 %s\n" "$*" >> "$STUB_LOG"
[ -z "${STUB_PY_FAIL:-}" ] || exit 1
cat > /dev/null
# a QMP save writes the state and ends with QEMU quitting
prev=
for a in "$@"; do [ "$prev" != save ] || echo "saved RAM" > "$a"; prev=$a; done
case " $* " in *" save "*) : > "$STUB_LOG.dead" ;; esac
STUB
    # Full argv comes from the fake launch, never from the host's process table.
    cat > "$STUBS/ps" <<'STUB'
#!/bin/sh
[ "$1" != -ww ] || shift
# every process, as resume looks for a live one: STUB_PS_LIVE's lines
[ "$1" != -e ] || { [ -z "${STUB_PS_LIVE:-}" ] || printf '%s\n' "$STUB_PS_LIVE"; exit 0; }
pid=$2
[ "$pid" != "$STUB_DEAD_PID" ] || exit 1
[ ! -e "$STUB_LOG.dead" ] || exit 1
case " ${STUB_PS_QEMU-$STUB_QEMU_PID} " in *" $pid "*) ;; *) echo sleep; exit 0 ;; esac
[ "$4" != pid= ] || { echo "$pid"; exit 0; }
if [ "$4" = stat= ]; then
    [ "${STUB_STAT:-S}" != unknown ] || exit 1
    if [ -e "$STUB_LOG.zombie" ]; then echo 'Z+'; else echo "${STUB_STAT:-S}"; fi
    exit 0
fi
[ "$4" != comm= ] || { echo qemu-system-x86_64; exit 0; }
[ "${STUB_IDENTITY:-}" != unknown ] || exit 1
[ "${STUB_ARGS_UNSUPPORTED:-}" != 1 ] || [ "$4" != args= ] || exit 1
if [ "${STUB_IDENTITY:-}" = unrelated ] || [ -e "$STUB_LOG.reused" ]; then
    echo 'qemu-system-x86_64 -uuid unrelated -pidfile /other/qemu.pid'
elif [ "${STUB_IDENTITY:-}" = truncated ]; then
    echo 'qemu-system-x86_64 -uuid'
else
    cat "$STUB_LOG.args"
fi
STUB
    cat > "$STUBS/kill" <<'STUB'
#!/bin/sh
if [ "$1" = -0 ]; then
    [ "$2" != "$STUB_DEAD_PID" ] && [ ! -e "$STUB_LOG.dead" ]
    exit $?
fi
printf "kill %s\n" "$*" >> "$STUB_LOG"
if [ "$1" = -KILL ]; then
    case ${STUB_KILL_EXIT:-immediate} in
        immediate) : > "$STUB_LOG.dead" ;;
        delayed|zombie) : > "$STUB_LOG.pending" ;;
        never) ;;
    esac
elif [ "${STUB_TERM_EXITS:-}" = 1 ]; then
    : > "$STUB_LOG.dead"
fi
[ "${STUB_REUSE:-}" != 1 ] || : > "$STUB_LOG.reused"
exit 0
STUB
    chmod +x "$STUBS"/*
    export PATH="$STUBS:/usr/bin:/bin"
    export GATE_KVM="$BATS_TEST_TMPDIR/kvm"; : > "$GATE_KVM"
    export GATE_POLL_INTERVAL=1 GATE_KILL_WAIT=1
    export GATE_SSH_TIMEOUT=2 GATE_RESTART_TIMEOUT=2 GATE_SHUTDOWN_TIMEOUT=2 GATE_CMD_TIMEOUT=5
    # The stand-in uses the existing test shell pid; no teardown signal is needed.
    OWNED=$$ # existing test shell: only presence probes, never signaled
    export STUB_QEMU_PID=$OWNED STUB_PS_QEMU=$OWNED
    # a pid that was live and is gone: a "stale" pid that cannot be anyone else's right now
    sleep 0 & REAPED=$!
    wait "$REAPED" || true
    export STUB_DEAD_PID=$REAPED
    echo 'f33.[literal]*' > "$STATE/uuid"
    printf 'qemu-system-x86_64 -uuid f33.[literal]* -pidfile %s/qemu.pid\n' "$STATE" > "$STUB_LOG.args"
}

# box_release <release> [<smp>]: the box's Vagrantfile, as its template renders it, naming
# <release>, that release's capabilities (or STUB_BOX_CAPS), and booting <smp> CPUs (2 unless given)
box_release() {
    printf '%s\n' 'Vagrant.configure("2") do |config|' > "$BOX/Vagrantfile"
    printf '# guest-macosx-release: %s\n' "$1" >> "$BOX/Vagrantfile"
    local caps=$CAPS_10_9
    [ "$1" != 10.6 ] || caps=$CAPS_10_6
    [ "$1" != 10.14 ] || caps=$CAPS_10_14
    printf '# guest-macosx-capabilities: %s\n' "${STUB_BOX_CAPS:-$caps}" >> "$BOX/Vagrantfile"
    printf '%s\n' '  config.vm.guest = :darwin' '  config.vm.provider "qemu" do |qe|' >> "$BOX/Vagrantfile"
    # each template's own spelling of the machine (templates/*/box.Vagrantfile.pkrtpl)
    case $1 in
        10.6) printf '    qe.cpu = "%s"\n' "$CPU_PENRYN" >> "$BOX/Vagrantfile" ;;
        10.14) printf '    qe.cpu = case isa\n      when "" then "%s"\n      when "none" then "%s"\n      end\n' \
                   "$CPU_PENRYN,+popcnt" "$CPU_PENRYN,+popcnt" >> "$BOX/Vagrantfile" ;;
        *) printf '    qe.cpu = case isa\n      when "" then "%s"\n      when "none" then "%s"\n      end\n' \
               "$CPU_PENRYN" "$CPU_PENRYN" >> "$BOX/Vagrantfile" ;;
    esac
    printf '    qe.smp = "%s"\n' "${2:-2}" >> "$BOX/Vagrantfile"
    if [ "$1" = 10.14 ]; then
        printf '    qe.memory = "8G"\n    qe.extra_qemu_args = %%W(\n      -device VGA,vgamem_mb=64\n      -device %s\n    )\n' \
            "$SMC_10_14" >> "$BOX/Vagrantfile"
    else
        printf '    qe.memory = "4G"\n' >> "$BOX/Vagrantfile"
    fi
    printf '%s\n' '  end' 'end' >> "$BOX/Vagrantfile"
}

teardown() {
    [ ! -f "$STATE/qmp.dir" ] || case "$(cat "$STATE/qmp.dir")" in /tmp/gate-qmp.example) ;; *) rm -rf "$(cat "$STATE/qmp.dir")" ;; esac
}

@test "safety: the dangerous names refuse, and the stub ssh never runs the remote command" {
    for c in shutdown reboot halt poweroff systemctl sudo; do
        run "$STUBS/$c" now
        [ "$status" -eq 1 ]
        [ "$output" = "stub: $c refused" ]
        [ "$(command -v "$c")" = "$STUBS/$c" ]
    done
    marker="$BATS_TEST_TMPDIR/ran"
    STUB_SSH_UP=1 run "$STUBS/ssh" host "touch $marker"
    [ ! -e "$marker" ]
    [[ "$PATH" != *sbin* ]] || false
    # scp: nothing is copied or executed locally
    echo data > "$BATS_TEST_TMPDIR/src"
    STUB_SSH_UP=1 run "$STUBS/scp" "$BATS_TEST_TMPDIR/src" "$BATS_TEST_TMPDIR/dst"
    [ ! -e "$BATS_TEST_TMPDIR/dst" ]
    STUB_SSH_UP=1 run "$STUBS/scp" -o "ProxyCommand=touch $marker" "$BATS_TEST_TMPDIR/src" vagrant@127.0.0.1:/x
    [ ! -e "$marker" ]
    grep -q '^scp ' "$STUB_LOG"
}

@test "no command, or an unknown one, is a usage error" {
    run "$SCRIPT"
    [ "$status" -eq 2 ]
    run "$SCRIPT" frobnicate "$STATE"
    [ "$status" -eq 2 ]
    run "$SCRIPT" boot "$STATE"
    [ "$status" -eq 2 ]
}

@test "boot: the QEMU argv, with an overlay, snapshot=on, kvm, serial log, qmp and the ssh port" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    argv=$(cat "$STUB_QEMU_ARGV")
    [[ "$argv" == *$'\n-accel\nkvm\n'* ]] || false
    [[ "$argv" == *"q35,vmport=off"* ]] || false
    [[ "$argv" == *$'\n-cpu\nPenryn,vendor=GenuineIntel,+ssse3,+sse4.1,+sse4.2\n'* ]] || false
    [[ "$argv" == *$'\n-m\n4096M\n'* ]] || false
    [[ "$argv" == *$'\n-smp\n2\n'* ]] || false
    grep -qxF "if=pflash,format=raw,unit=0,readonly=on,file=$BOX/OVMF_CODE.fd" "$STUB_QEMU_ARGV"
    grep -qxF "if=pflash,format=raw,unit=1,snapshot=on,file=$BOX/OVMF_VARS.fd" "$STUB_QEMU_ARGV"
    grep -qxF "id=opencore,if=none,format=raw,snapshot=on,file=$BOX/opencore.img" "$STUB_QEMU_ARGV"
    grep -qxF "id=target,if=none,format=qcow2,detect-zeroes=unmap,discard=unmap,file=$STATE/overlay.qcow2" "$STUB_QEMU_ARGV"
    grep -qxF "ide-hd,bus=ide.0,drive=target" "$STUB_QEMU_ARGV"
    grep -qxF "user,id=net0,hostfwd=tcp:127.0.0.1:2223-:22" "$STUB_QEMU_ARGV"
    # the NIC's address, derived from this boot's -uuid (derived_mac), never QEMU's one default
    grep -qxF "e1000-82545em,netdev=net0,mac=$(bash -c ". '$REPO/lib/common.sh'; derived_mac $(cat "$STATE/uuid")")" "$STUB_QEMU_ARGV"
    ! grep -qF "52:54:00:12:34:56" "$STUB_QEMU_ARGV" || false
    grep -qxF "VGA,vgamem_mb=64" "$STUB_QEMU_ARGV"
    grep -qxF "file:$STATE/serial.log" "$STUB_QEMU_ARGV"
    qdir=$(cat "$STATE/qmp.dir")
    grep -qxF "unix:$qdir/qmp.sock,server=on,wait=off" "$STUB_QEMU_ARGV"
    [ "${#qdir}" -lt 60 ]
    grep -qxF "$STATE/qemu.pid" "$STUB_QEMU_ARGV"
    grep -qxF -- "-daemonize" "$STUB_QEMU_ARGV"
    grep -qxF -- "-display" "$STUB_QEMU_ARGV"
    grep -q "^qemu-img create -f qcow2 -F qcow2 -b $BOX/box_0.img $STATE/overlay.qcow2" "$STUB_LOG"
    [[ "$(ls -l "$STATE/ssh-key")" == -rw-------* ]] || false
    cmp "$STATE/ssh-key" "$REPO/templates/mavericks/vagrant-standard-insecure-first-boot-only.key.rsa"
}

@test "boot: QEMU gets a -uuid of its own, fresh at every boot, kept in the state dir (docs/decisions/0024)" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    first=$(cat "$STATE/uuid")
    [[ "$first" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] || false
    [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-uuid\n'"$first"$'\n'* ]] || false
    [ "$(grep -cxF -- -uuid "$STUB_QEMU_ARGV")" -eq 1 ]
    [[ "$output" == *"QEMU's -uuid: $first"* ]] || false
    # a second boot is a fresh guest on a fresh overlay: a machine of its own
    rm -f "$STATE/qemu.pid"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    [ "$(cat "$STATE/uuid")" != "$first" ]
    [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-uuid\n'"$(cat "$STATE/uuid")"$'\n'* ]] || false
}

@test "boot: the box's devices, the one shape (docs/decisions/0035): OpenCore on virtio-blk, USB for input alone" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    # Every device and drive line that is USB, a host controller, an input device or OpenCore's,
    # exactly these, in this order: OpenCore's disk on virtio-blk, booted first; EHCI with no
    # companion; a usb-kbd and a usb-tablet on it. No XHCI, UHCI, OHCI or usb-storage.
    got=$(grep -E 'usb|hci|kbd|mouse|tablet|keyboard|opencore|bootindex|virtio' "$STUB_QEMU_ARGV")
    want="id=opencore,if=none,format=raw,snapshot=on,file=$BOX/opencore.img
virtio-blk-pci,drive=opencore,bootindex=0,bus=pcie.0,addr=0x10
ich9-usb-ehci1,id=ehci,bus=pcie.0,addr=0x1d.0
usb-kbd,bus=ehci.0
usb-tablet,bus=ehci.0"
    [ "$got" = "$want" ]
    # and no USB from q35 itself
    run grep -qxE -- '-usb|-usbdevice' "$STUB_QEMU_ARGV"
    [ "$status" -eq 1 ]
    run grep -qE 'usb=on' "$STUB_QEMU_ARGV"
    [ "$status" -eq 1 ]
}

@test "boot: GATE_ACCEL=hvf, GATE_SSH_PORT and GATE_CPU change the argv, and hvf needs no /dev/kvm" {
    export STUB_SSH_UP=1 GATE_ACCEL=hvf GATE_SSH_PORT=2999 GATE_CPU=SandyBridge GATE_KVM="$BATS_TEST_TMPDIR/nokvm"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    argv=$(cat "$STUB_QEMU_ARGV")
    [[ "$argv" == *$'\n-accel\nhvf\n'* ]] || false
    [[ "$argv" == *$'\n-cpu\nSandyBridge\n'* ]] || false
    grep -qxF "user,id=net0,hostfwd=tcp:127.0.0.1:2999-:22" "$STUB_QEMU_ARGV"
    grep -q 'vagrant@127.0.0.1' "$STUB_LOG"
    grep -q -- '-p 2999' "$STUB_LOG"
}

@test "boot: a live qemu.pid is refused with status 3, naming the pid, and nothing starts" {
    echo "$OWNED" > "$STATE/qemu.pid"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$OWNED"* ]] || false
    [ ! -e "$STUB_QEMU_ARGV" ]
}

@test "boot: a stale qemu.pid does not block" {
    export STUB_SSH_UP=1
    echo "$REAPED" > "$STATE/qemu.pid"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
}

@test "boot: a qemu.pid naming a live non-QEMU process is stale: warned about and not an obstacle" {
    export STUB_SSH_UP=1 STUB_PS_QEMU=""
    echo "$OWNED" > "$STATE/qemu.pid"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    [[ "$output" == *"stale qemu.pid names pid $OWNED, which is not QEMU"* ]] || false
    [ -e "$STUB_QEMU_ARGV" ]
}

@test "boot: QEMU dying before SSH answers is status 1, naming it" {
    export STUB_QEMU_PID=$REAPED STUB_PS_QEMU=$REAPED GATE_SSH_TIMEOUT=30
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 1 ]
    [[ "$output" == *"exited before SSH answered"* ]] || false
}

@test "boot: a state directory that cannot be created is status 3" {
    : > "$BATS_TEST_TMPDIR/afile"
    run "$SCRIPT" boot "$BATS_TEST_TMPDIR/afile/state" "$BOX"
    [ "$status" -eq 3 ]
}

@test "a missing state directory is a usage error, except for screenshot, which is never fatal" {
    for c in ssh put restart shutdown; do
        run "$SCRIPT" $c "$BATS_TEST_TMPDIR/nonexistent" a b
        [ "$status" -eq 2 ] || { echo "$c: $status"; false; }
    done
    run "$SCRIPT" screenshot "$BATS_TEST_TMPDIR/nonexistent" "$BATS_TEST_TMPDIR/o.png"
    [ "$status" -eq 0 ]
    [[ "$output" == *warning* ]] || false
}

@test "a deep state directory still gets a short QMP socket path" {
    export STUB_SSH_UP=1
    deep="$STATE/$(printf 'd%.0s' $(seq 1 60))/$(printf 'e%.0s' $(seq 1 60))"
    run "$SCRIPT" boot "$deep" "$BOX"
    [ "$status" -eq 0 ]
    sock=$(grep '^unix:' "$STUB_QEMU_ARGV" | sed 's/^unix://; s/,.*//')
    [ "${#sock}" -lt 100 ]
    [ -d "$(dirname "$sock")" ]
    run "$SCRIPT" kill "$deep"
    [ ! -d "$(dirname "$sock")" ]
    [ ! -e "$deep/qmp.dir" ]
}

@test "boot: a missing box file, or no /dev/kvm, is status 3" {
    rm "$BOX/opencore.img"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *opencore.img* ]] || false
    : > "$BOX/opencore.img"
    rm "$GATE_KVM"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$GATE_KVM"* ]] || false
    [ ! -e "$STUB_QEMU_ARGV" ]
}

@test "boot: QEMU failing to start is status 3" {
    export STUB_QEMU_FAIL=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
}

@test "boot: SSH never answering is status 1 within the limit, with the serial log's end" {
    for i in $(seq 1 60); do echo "serial line $i"; done > "$STATE/serial.log"
    SECONDS=0
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 1 ]
    [ "$SECONDS" -lt 10 ]
    [[ "$output" == *"SSH did not answer within 2s"* ]] || false
    [[ "$output" == *"serial line 60"* ]] || false
    [[ "$output" == *"serial line 21"* ]] || false
    [[ "$output" != *"serial line 20"$'\n'* ]] || false
}

@test "ssh: the options, the key, the command, and no ~/.ssh/config written" {
    export STUB_SSH_UP=1
    run "$SCRIPT" ssh "$STATE" uname -a
    [ "$status" -eq 0 ]
    line=$(grep '^ssh ' "$STUB_LOG" | tail -n 1)
    [[ "$line" == *"-i $STATE/ssh-key"* ]] || false
    [[ "$line" == *"-p 2223"* ]] || false
    [[ "$line" == *"StrictHostKeyChecking=no"* ]] || false
    [[ "$line" == *"UserKnownHostsFile=/dev/null"* ]] || false
    [[ "$line" == *"IdentitiesOnly=yes"* ]] || false
    [[ "$line" == *"ConnectTimeout=10"* ]] || false
    [[ "$line" == *"LogLevel=ERROR"* ]] || false
    [[ "$line" == *"ServerAliveInterval=15"* ]] || false
    [[ "$line" == *"ServerAliveCountMax=8"* ]] || false
    [[ "$line" == *"vagrant@127.0.0.1 uname -a" ]] || false
    [ ! -e "$HOME/.ssh" ]
}

@test "ssh: the guest's exit status comes back" {
    cat > "$STUBS/ssh" <<'STUB'
#!/bin/sh
exit 7
STUB
    run "$SCRIPT" ssh "$STATE" false
    [ "$status" -eq 7 ]
}

@test "put: scp with the same options" {
    export STUB_SSH_UP=1
    run "$SCRIPT" put "$STATE" /tmp/local.txt /Users/vagrant/gate/x
    [ "$status" -eq 0 ]
    line=$(grep '^scp ' "$STUB_LOG")
    [[ "$line" == *"-i $STATE/ssh-key"* ]] || false
    [[ "$line" == *"-P 2223"* ]] || false
    [[ "$line" == *"StrictHostKeyChecking=no"* ]] || false
    [[ "$line" == *"ServerAliveInterval=15"* ]] || false
    [[ "$line" == *"/tmp/local.txt vagrant@127.0.0.1:/Users/vagrant/gate/x" ]] || false
    [ ! -e "$HOME/.ssh" ]
}

@test "restart: passes when the second boottime differs, and asks the guest itself" {
    export STUB_SSH_UP=1 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt"
    printf '%s\n' 1000 down 2000 > "$STUB_BOOTTIMES"
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 0 ]
    grep -q 'sysctl -n kern.boottime' "$STUB_LOG"
    grep -q 'sudo /usr/local/sbin/guest-macosx-shutdown -r' "$STUB_LOG"
    [[ "$output" != *refused* ]] || false
}

@test "restart, shutdown: through the guest's own guest-macosx-shutdown, or 10.9 can stall 20 s" {
    # The box's /usr/local/sbin/guest-macosx-shutdown (assets/guest/firstboot.sh) stops what would hold
    # launchd's userspace shutdown for its 20 s exit timeout: loginwindow's ManagedClient, and an
    # unwritten preference in UserEventAgent (docs/decisions/0019). The gate asks for exactly
    # that, nothing more and nothing of its own.
    export STUB_SSH_UP=1 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt"
    printf '%s\n' 1000 2000 > "$STUB_BOOTTIMES"
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 0 ]
    line=$(grep 'guest-macosx-shutdown' "$STUB_LOG")
    [[ "$line" == *" sudo /usr/local/sbin/guest-macosx-shutdown -r" ]] || false
    run grep -q 'shutdown -r now\|killall' "$STUB_LOG"
    [ "$status" -eq 1 ]
    : > "$STUB_LOG"
    sleep 1 & short=$!
    export STUB_PS_QEMU="$OWNED $short"
    echo "$short" > "$STATE/qemu.pid"
    run "$SCRIPT" shutdown "$STATE"
    [ "$status" -eq 0 ]
    line=$(grep 'guest-macosx-shutdown' "$STUB_LOG")
    [[ "$line" == *" sudo /usr/local/sbin/guest-macosx-shutdown -h" ]] || false
    run grep -q 'shutdown -h now\|killall' "$STUB_LOG"
    [ "$status" -eq 1 ]
}

@test "restart, shutdown: what guest-macosx-shutdown says reaches the step's log" {
    # Its bounded waits end in a line like this one, which system.log keeps in the guest; the
    # gate's log must have it too, or a slow guest's shutdown reads as a plain one.
    export STUB_SSH_UP=1 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt"
    export STUB_SHUTDOWN_SAYS="guest-macosx-shutdown: UserEventAgent (LoginWindow) still dirty after 30s; shutting down anyway"
    printf '%s\n' 1000 2000 > "$STUB_BOOTTIMES"
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 0 ]
    [[ "$output" == *"the guest said: guest-macosx-shutdown: UserEventAgent (LoginWindow) still dirty after 30s; shutting down anyway"* ]] || false
}

@test "restart, shutdown: the guest command outlasts guest-macosx-shutdown's three 30 s waits" {
    # A stand-in timeout(1) that records its limit and runs the stub ssh: never the real one.
    cat > "$STUBS/timeout" <<'STUB'
#!/bin/sh
echo "timeout $1" >> "$STUB_LOG"
shift
exec "$@"
STUB
    chmod +x "$STUBS/timeout"
    export STUB_SSH_UP=1 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt"
    printf '%s\n' 1000 2000 > "$STUB_BOOTTIMES"
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 0 ]
    limit=$(grep -B1 'guest-macosx-shutdown -r' "$STUB_LOG" | sed -n 's/^timeout \([0-9]*\)$/\1/p')
    [ -n "$limit" ]
    [ "$limit" -ge 105 ]
}

@test "restart: a clock step of a second is not a restart" {
    export STUB_SSH_UP=1 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt"
    printf '%s\n' 1000 1001 > "$STUB_BOOTTIMES"
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 1 ]
    [[ "$output" == *"did not restart"* ]] || false
}

@test "restart, shutdown: a sudo shutdown the guest refuses fails at once with its status" {
    export STUB_SSH_UP=1 STUB_SHUTDOWN_RC=5 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt" GATE_RESTART_TIMEOUT=30 GATE_SHUTDOWN_TIMEOUT=30
    printf '%s\n' 1000 > "$STUB_BOOTTIMES"
    SECONDS=0
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 1 ]
    [[ "$output" == *"sudo /usr/local/sbin/guest-macosx-shutdown -r failed in the guest (status 5)"* ]] || false
    echo "$OWNED" > "$STATE/qemu.pid"
    run "$SCRIPT" shutdown "$STATE"
    [ "$status" -eq 1 ]
    [[ "$output" == *"sudo /usr/local/sbin/guest-macosx-shutdown -h failed in the guest (status 5)"* ]] || false
    [ "$SECONDS" -lt 10 ]
}

@test "restart: the same boottime until the limit is status 1, did not restart" {
    export STUB_SSH_UP=1 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt"
    printf '%s\n' 1000 > "$STUB_BOOTTIMES"
    SECONDS=0
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 1 ]
    [ "$SECONDS" -lt 10 ]
    [[ "$output" == *"restart: the guest answered on the same boot (did not restart)"* ]] || false
}

@test "restart: no answer after the shutdown is status 1, never came back" {
    export STUB_SSH_UP=1 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt"
    printf '%s\n' 1000 down > "$STUB_BOOTTIMES"
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 1 ]
    [[ "$output" == *"restart: SSH never came back within 2s"* ]] || false
}

@test "restart: a usec is never mistaken for sec" {
    export STUB_SSH_UP=1
    cat > "$STUBS/ssh" <<'STUB'
#!/bin/sh
echo "{ sec = 1000, usec = 2000 } Sun"
STUB
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 1 ]
    [[ "$output" == *"did not restart"* ]] || false
}

@test "restart: a guest whose boottime cannot be read is status 1" {
    export STUB_SSH_UP=1
    cat > "$STUBS/ssh" <<'STUB'
#!/bin/sh
echo garbage
STUB
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 1 ]
    [[ "$output" == *"kern.boottime"* ]] || false
}

@test "shutdown: waits for the QEMU pid to vanish" {
    export STUB_SSH_UP=1
    sleep 1 & short=$!
    export STUB_PS_QEMU="$OWNED $short"
    echo "$short" > "$STATE/qemu.pid"
    run "$SCRIPT" shutdown "$STATE"
    [ "$status" -eq 0 ]
    grep -q 'sudo /usr/local/sbin/guest-macosx-shutdown -h' "$STUB_LOG"
}

@test "shutdown: QEMU still running at the limit is status 1" {
    export STUB_SSH_UP=1
    echo "$OWNED" > "$STATE/qemu.pid"
    run "$SCRIPT" shutdown "$STATE"
    [ "$status" -eq 1 ]
    [[ "$output" == *"shutdown: QEMU still running after 2s"* ]] || false
}

@test "screenshot: a QMP screendump through python3, and a failure is only a warning" {
    run "$SCRIPT" screenshot "$STATE" "$BATS_TEST_TMPDIR/out.png"
    [ "$status" -eq 0 ]
    [[ "$output" == *"no QMP socket"* ]] || false
    echo /tmp/gate-qmp.example > "$STATE/qmp.dir"
    run "$SCRIPT" screenshot "$STATE" "$BATS_TEST_TMPDIR/out.png"
    [ "$status" -eq 0 ]
    grep -q "python3 .*/tmp/gate-qmp.example/qmp.sock" "$STUB_LOG"
    STUB_PY_FAIL=1 run "$SCRIPT" screenshot "$STATE" "$BATS_TEST_TMPDIR/out.png"
    [ "$status" -eq 0 ]
    [[ "$output" == *warning* ]] || false
}

@test "kill: signals the owned pid through TERM and KILL" {
    echo "$OWNED" > "$STATE/qemu.pid"
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ]
    grep -q "^kill -TERM $OWNED" "$STUB_LOG"
    grep -qxF "kill -KILL $OWNED" "$STUB_LOG"
    [ ! -e "$STATE/qemu.pid" ]
    : > "$STUB_LOG"
    rm -f "$STATE/qemu.pid"
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ]
    run "$SCRIPT" kill "$BATS_TEST_TMPDIR/nonexistent"
    [ "$status" -eq 0 ]
    [ "$(grep -c '^kill ' "$STUB_LOG")" -eq 0 ]
}

@test "kill: a pidfile naming a live process that is not QEMU signals nothing" {
    export STUB_PS_QEMU=""
    echo "$OWNED" > "$STATE/qemu.pid"
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 3 ]
    [ "$(grep -c '^kill ' "$STUB_LOG")" -eq 0 ]
    kill -0 "$OWNED"
}

@test "kill: pidfiles naming 0, 1 or junk signal nothing" {
    for v in 0 1 -1 "" abc "12 34"; do
        printf '%s\n' "$v" > "$STATE/qemu.pid"
        run "$SCRIPT" kill "$STATE"
        [ "$status" -eq 0 ]
    done
    [ "$(grep -c '^kill ' "$STUB_LOG")" -eq 0 ]
}

@test "kill: a qmp.dir that climbs out of /tmp/gate-qmp.* is never removed" {
    qdir=$(mktemp -d /tmp/gate-qmp.XXXXXX)
    mkdir -p "$BATS_TEST_TMPDIR/victim"
    : > "$BATS_TEST_TMPDIR/victim/keep"
    echo "$qdir/../..$BATS_TEST_TMPDIR/victim" > "$STATE/qmp.dir"
    run "$SCRIPT" kill "$STATE"
    rm -rf "$qdir"
    [ "$status" -eq 0 ]
    [ -f "$BATS_TEST_TMPDIR/victim/keep" ]
    rm -f "$STATE/qmp.dir"
}

@test "boot: the box's release is its Vagrantfile's guest-macosx-release line, kept in the state dir" {
    export STUB_SSH_UP=1
    for r in 10.9 10.6; do
        box_release "$r"
        rm -f "$STATE/qemu.pid" "$STATE/release"
        run "$SCRIPT" boot "$STATE" "$BOX"
        [ "$status" -eq 0 ] || { echo "$r: $output"; false; }
        [ "$(cat "$STATE/release")" = "$r" ]
        [[ "$output" == *"the box is Mac OS X $r ($BOX/Vagrantfile)"* ]] || false
    done
}

@test "boot: a box that names no release, two, or one gate-vm.sh does not know is status 3, and nothing starts" {
    rm "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"the box has no Vagrantfile ($BOX)"* ]] || false
    printf 'Vagrant.configure("2") do |config|\nend\n' > "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile names no release (no '# guest-macosx-release: ' line): a box built before the gate knew releases; rebuild it"* ]] || false
    box_release 10.9
    echo '# guest-macosx-release: 10.6' >> "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile names more than one release"* ]] || false
    for r in 10.4 '10.9 ' 10.9.5 ''; do
        box_release "$r"
        run "$SCRIPT" boot "$STATE" "$BOX"
        [ "$status" -eq 3 ] || { echo "'$r': $output"; false; }
        [[ "$output" == *"$BOX/Vagrantfile names release '$r'; gate-vm.sh knows 10.9, 10.6 or 10.14"* ]] || false
    done
    [ ! -e "$STUB_QEMU_ARGV" ]
}

@test "boot: the CPU count is the box's own, its Vagrantfile's qe.smp, on either release; GATE_SMP overrides it" {
    export STUB_SSH_UP=1
    for c in 10.9:2 10.6:2 10.6:1 10.9:4; do
        box_release "${c%%:*}" "${c#*:}"
        rm -f "$STATE/qemu.pid"
        run "$SCRIPT" boot "$STATE" "$BOX"
        [ "$status" -eq 0 ] || { echo "$c: $output"; false; }
        [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-smp\n'"${c#*:}"$'\n'* ]] || { echo "$c"; false; }
        [[ "$output" == *"the box is Mac OS X ${c%%:*} ($BOX/Vagrantfile): ${c#*:} CPU(s)"* ]] || { echo "$c: $output"; false; }
    done
    for r in 10.9 10.6; do
        box_release "$r" 1
        rm -f "$STATE/qemu.pid"
        GATE_SMP=3 run "$SCRIPT" boot "$STATE" "$BOX"
        [ "$status" -eq 0 ]
        [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-smp\n3\n'* ]] || false
    done
}

@test "boot: the CPU line, memory and SMC are the box's own, as its Vagrantfile boots it; GATE_CPU and GATE_MEM override" {
    export STUB_SSH_UP=1
    for r in 10.9 10.6 10.14; do
        box_release "$r" 2
        rm -f "$STATE/qemu.pid"
        run "$SCRIPT" boot "$STATE" "$BOX"
        [ "$status" -eq 0 ] || { echo "$r: $output"; false; }
        a=$(cat "$STUB_QEMU_ARGV")
        case $r in
            10.14) [[ "$a" == *$'\n-cpu\n'"$CPU_PENRYN,+popcnt"$'\n'* ]] || { echo "$r: $a"; false; }
                   [[ "$a" == *$'\n-m\n8192M\n'* ]] || { echo "$r: $a"; false; }
                   [[ "$a" == *$'\n-device\n'"$SMC_10_14"$'\n'* ]] || { echo "$r: $a"; false; } ;;
            *) [[ "$a" == *$'\n-cpu\n'"$CPU_PENRYN"$'\n'* ]] || { echo "$r: $a"; false; }
               [[ "$a" == *$'\n-m\n4096M\n'* ]] || { echo "$r: $a"; false; }
               [[ "$a" != *isa-applesmc* ]] || { echo "$r: $a"; false; } ;;
        esac
        [[ "$output" == *"the box is Mac OS X $r ($BOX/Vagrantfile): 2 CPU(s)"* ]] || { echo "$r: $output"; false; }
    done
    box_release 10.14 2
    rm -f "$STATE/qemu.pid"
    GATE_CPU=Haswell GATE_MEM=2048 run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-cpu\nHaswell\n'* ]] || false
    [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-m\n2048M\n'* ]] || false
}

@test "boot: the templates' own rendered box Vagrantfiles give the gate their machine" {
    export STUB_SSH_UP=1
    for g in snowleopard:4096M mojave:8192M; do
        cp "$REPO/templates/${g%%:*}/testdata/box.Vagrantfile.golden" "$BOX/Vagrantfile"
        rm -f "$STATE/qemu.pid"
        run "$SCRIPT" boot "$STATE" "$BOX"
        [ "$status" -eq 0 ] || { echo "$g: $output"; false; }
        [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-m\n'"${g#*:}"$'\n'* ]] || { echo "$g"; false; }
    done
    [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-cpu\n'"$CPU_PENRYN,+popcnt"$'\n'* ]] || false
    [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-device\n'"$SMC_10_14"$'\n'* ]] || false
}

@test "boot: a box whose Vagrantfile gives no single CPU line or memory is refused before QEMU starts" {
    export STUB_SSH_UP=1
    box_release 10.14 2
    sed -i.bak '/qe\.memory = /d' "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile gives no memory (no 'qe.memory = \"<n>G|<n>M\"' line): a box built before the gate read it; rebuild it"* ]] || false
    box_release 10.9 2
    sed -i.bak '/when "" then/d' "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile gives no CPU line"* ]] || false
    box_release 10.9 2
    sed -i.bak 's/qe\.memory = "4G"/qe.memory = "lots"/' "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile gives a memory of 'lots'"* ]] || false
    [ ! -e "$STATE/qemu.pid" ]
}

@test "boot: a box whose Vagrantfile gives no single CPU count is refused before QEMU starts" {
    export STUB_SSH_UP=1
    printf '%s\n' 'Vagrant.configure("2") do |config|' '# guest-macosx-release: 10.6' "# guest-macosx-capabilities: $CAPS_10_6" 'end' > "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile gives no CPU count (no 'qe.smp = \"<n>\"' line): a box built before the gate read it; rebuild it"* ]] || false
    box_release 10.6 2
    printf '%s\n' '  config.vm.provider "qemu" do |qe|' '    qe.smp = "1"' '  end' >> "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile gives more than one CPU count"* ]] || false
    for n in 0 two '2 ' -1; do
        box_release 10.6 "$n"
        run "$SCRIPT" boot "$STATE" "$BOX"
        [ "$status" -eq 3 ] || { echo "'$n': $output"; false; }
        [[ "$output" == *"$BOX/Vagrantfile gives a CPU count of '$n'; want a whole number, 1 or more"* ]] || { echo "'$n': $output"; false; }
    done
    GATE_SMP=2 run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    [ -e "$STUB_QEMU_ARGV" ]
}

@test "boot: everything else in the argv is the same for both releases" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    # the per-boot values aside: the UUID, and the NIC address derived from it
    grep -v -e "$(cat "$STATE/uuid")" -e 'mac=' -e 'qmp.sock' -e '^-smp$' -e '^[12]$' "$STUB_QEMU_ARGV" > "$BATS_TEST_TMPDIR/argv-10.9"
    box_release 10.6
    rm -f "$STATE/qemu.pid"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    grep -v -e "$(cat "$STATE/uuid")" -e 'mac=' -e 'qmp.sock' -e '^-smp$' -e '^[12]$' "$STUB_QEMU_ARGV" > "$BATS_TEST_TMPDIR/argv-10.6"
    cmp "$BATS_TEST_TMPDIR/argv-10.9" "$BATS_TEST_TMPDIR/argv-10.6"
}

# argv_today: the whole argv a 10.9 boot gives QEMU with no extra arguments and no overrides, one per line,
# as it was before they existed (main 998d909); a change to it is a change to every gate boot.
argv_today() {
    local uuid mac qdir
    uuid=$(cat "$STATE/uuid")
    mac=$(bash -c ". '$REPO/lib/common.sh'; derived_mac $uuid")
    qdir=$(cat "$STATE/qmp.dir")
    printf '%s\n' -name gate -uuid "$uuid" -machine q35,vmport=off -accel kvm \
        -cpu "$CPU_PENRYN" -m 4096M -smp 2 -parallel none \
        -drive "if=pflash,format=raw,unit=0,readonly=on,file=$BOX/OVMF_CODE.fd" \
        -drive "if=pflash,format=raw,unit=1,snapshot=on,file=$BOX/OVMF_VARS.fd" \
        -drive "id=target,if=none,format=qcow2,detect-zeroes=unmap,discard=unmap,file=$STATE/overlay.qcow2" \
        -device ide-hd,bus=ide.0,drive=target \
        -drive "id=opencore,if=none,format=raw,snapshot=on,file=$BOX/opencore.img" \
        -device virtio-blk-pci,drive=opencore,bootindex=0,bus=pcie.0,addr=0x10 \
        -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:2223-:22" -device "e1000-82545em,netdev=net0,mac=$mac" \
        -device ich9-usb-ehci1,id=ehci,bus=pcie.0,addr=0x1d.0 -device usb-kbd,bus=ehci.0 -device usb-tablet,bus=ehci.0 \
        -device VGA,vgamem_mb=64 \
        -display none -serial "file:$STATE/serial.log" \
        -qmp "unix:$qdir/qmp.sock,server=on,wait=off" \
        -daemonize -pidfile "$STATE/qemu.pid"
}

@test "boot: with no extra arguments and no overrides, the argv is byte for byte what it always was" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    argv_today > "$BATS_TEST_TMPDIR/want"
    cmp "$BATS_TEST_TMPDIR/want" "$STUB_QEMU_ARGV"
    # and an empty list after -- is no list
    rm -f "$STATE/qemu.pid"
    run "$SCRIPT" boot "$STATE" "$BOX" --
    [ "$status" -eq 0 ]
    argv_today > "$BATS_TEST_TMPDIR/want"
    cmp "$BATS_TEST_TMPDIR/want" "$STUB_QEMU_ARGV"
}

@test "boot: arguments after -- reach QEMU whole and last, a value with spaces and commas as one" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX" -- -gdb "unix:$BATS_TEST_TMPDIR/g d.sock,server=on,wait=off" \
        -incoming "exec:cat '$BATS_TEST_TMPDIR/a state, saved'"
    [ "$status" -eq 0 ]
    { argv_today
      printf '%s\n' -gdb "unix:$BATS_TEST_TMPDIR/g d.sock,server=on,wait=off" \
          -incoming "exec:cat '$BATS_TEST_TMPDIR/a state, saved'"; } > "$BATS_TEST_TMPDIR/want"
    cmp "$BATS_TEST_TMPDIR/want" "$STUB_QEMU_ARGV"
    [[ "$output" == *"extra QEMU arguments: 4"* ]] || false
    # anything but -- after the box is a usage error, and nothing starts
    rm -f "$STATE/qemu.pid" "$STUB_QEMU_ARGV"
    run "$SCRIPT" boot "$STATE" "$BOX" -gdb x
    [ "$status" -eq 2 ]
    [ ! -e "$STUB_QEMU_ARGV" ]
}

@test "boot: GATE_VARS is used in place and writable, GATE_OPENCORE in place of the box's; a comma in either is doubled" {
    export STUB_SSH_UP=1
    mkdir -p "$BATS_TEST_TMPDIR/mine, too"
    vars="$BATS_TEST_TMPDIR/mine, too/vars.fd"; oc="$BATS_TEST_TMPDIR/mine, too/oc.img"
    : > "$vars"; : > "$oc"
    GATE_VARS=$vars GATE_OPENCORE=$oc run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    # each path's comma doubled, as QEMU's option lists escape one
    vq=$BATS_TEST_TMPDIR/mine,,\ too/vars.fd; oq=$BATS_TEST_TMPDIR/mine,,\ too/oc.img
    argv_today | sed -e "s|^if=pflash,format=raw,unit=1,snapshot=on,file=.*|if=pflash,format=raw,unit=1,file=$vq|" \
        -e "s|^id=opencore,if=none,format=raw,snapshot=on,file=.*|id=opencore,if=none,format=raw,snapshot=on,file=$oq|" \
        > "$BATS_TEST_TMPDIR/want"
    cmp "$BATS_TEST_TMPDIR/want" "$STUB_QEMU_ARGV"
    [[ "$output" == *"firmware variables: $vars (in place, writable)"* ]] || false
    [[ "$output" == *"OpenCore: $oc"* ]] || false
}

@test "boot: a GATE_VARS that is missing or not writable, or a GATE_OPENCORE that is missing, is status 3 before QEMU" {
    export STUB_SSH_UP=1
    GATE_VARS=$BATS_TEST_TMPDIR/none.fd run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"GATE_VARS"*"none.fd"* ]] || false
    : > "$BATS_TEST_TMPDIR/ro.fd"; chmod a-w "$BATS_TEST_TMPDIR/ro.fd"
    GATE_VARS=$BATS_TEST_TMPDIR/ro.fd run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"GATE_VARS"*"not writable"* ]] || false
    GATE_OPENCORE=$BATS_TEST_TMPDIR/none.img run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"GATE_OPENCORE"*"none.img"* ]] || false
    [ ! -e "$STUB_QEMU_ARGV" ]
}

@test "ssh, put, boot: a box without modern-ssh (10.6) accepts ssh-rsa, as its box's Vagrantfile does, for Apple's OpenSSH 5.2; one with it never" {
    export STUB_SSH_UP=1
    run "$SCRIPT" ssh "$STATE" true
    [ "$status" -eq 0 ]
    run "$SCRIPT" put "$STATE" /tmp/local.txt /Users/vagrant/gate/x
    [ "$status" -eq 0 ]
    run grep -c 'ssh-rsa' "$STUB_LOG"
    [ "$output" = 0 ]
    : > "$STUB_LOG"
    echo "$CAPS_10_6" > "$STATE/capabilities"
    run "$SCRIPT" ssh "$STATE" true
    [ "$status" -eq 0 ]
    run "$SCRIPT" put "$STATE" /tmp/local.txt /Users/vagrant/gate/x
    [ "$status" -eq 0 ]
    for c in ssh scp; do
        line=$(grep "^$c " "$STUB_LOG")
        [[ "$line" == *"-o HostKeyAlgorithms=+ssh-rsa -o PubkeyAcceptedAlgorithms=+ssh-rsa"* ]] || { echo "$c: $line"; false; }
    done
    # and the boot's own wait for SSH, from the box's line, before any state says so
    : > "$STUB_LOG"
    rm -f "$STATE/release"
    box_release 10.6
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    grep -q '^ssh .*-o HostKeyAlgorithms=+ssh-rsa -o PubkeyAcceptedAlgorithms=+ssh-rsa' "$STUB_LOG"
}

@test "restart, shutdown: 10.6 through a bare /sbin/shutdown, as its box's halt trigger: it has no guest-macosx-shutdown" {
    # 10.6 has neither cause guest-macosx-shutdown stops, and its images do not carry it: its
    # shutdowns took 0.4 s, ManagedClient running (assets/guest/firstboot.sh, MEASURED 2026-10-14).
    export STUB_SSH_UP=1 STUB_BOOTTIMES="$BATS_TEST_TMPDIR/bt"
    echo 10.6 > "$STATE/release"
    printf '%s\n' 1000 2000 > "$STUB_BOOTTIMES"
    run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 0 ]
    line=$(grep 'shutdown' "$STUB_LOG")
    [[ "$line" == *" sudo /sbin/shutdown -r now" ]] || false
    run grep -q 'guest-macosx-shutdown' "$STUB_LOG"
    [ "$status" -eq 1 ]
    : > "$STUB_LOG"
    sleep 1 & short=$!
    export STUB_PS_QEMU="$OWNED $short"
    echo "$short" > "$STATE/qemu.pid"
    run "$SCRIPT" shutdown "$STATE"
    [ "$status" -eq 0 ]
    line=$(grep 'shutdown' "$STUB_LOG")
    [[ "$line" == *" sudo /sbin/shutdown -h now" ]] || false
    run grep -q 'guest-macosx-shutdown' "$STUB_LOG"
    [ "$status" -eq 1 ]
    # a refusal names the command that was refused
    STUB_SHUTDOWN_RC=5 run "$SCRIPT" restart "$STATE"
    [ "$status" -eq 1 ]
    [[ "$output" == *"sudo /sbin/shutdown -r now failed in the guest (status 5)"* ]] || false
}

@test "ssh, put, restart, shutdown: a state dir with no release, or a release gate-vm.sh does not know, is a usage error" {
    export STUB_SSH_UP=1
    for v in none 10.4 ''; do
        if [ "$v" = none ]; then rm -f "$STATE/release"; else printf '%s\n' "$v" > "$STATE/release"; fi
        for c in ssh restart shutdown; do
            if [ "$c" = ssh ]; then run "$SCRIPT" ssh "$STATE" true; else run "$SCRIPT" "$c" "$STATE"; fi
            [ "$status" -eq 2 ] || { echo "$c '$v': $status $output"; false; }
            [[ "$output" == *"no release recorded in $STATE/release (got '${v#none}'; boot it with gate-vm.sh boot)"* ]] || { echo "$c '$v': $output"; false; }
        done
        run "$SCRIPT" put "$STATE" /tmp/a /tmp/b
        [ "$status" -eq 2 ]
    done
    [ "$(grep -c '^ssh \|^scp ' "$STUB_LOG")" -eq 0 ]
}

@test "F33: unrelated QEMU, truncated and unknown identity never receive signals" {
    for identity in unrelated truncated unknown; do
        echo "$OWNED" > "$STATE/qemu.pid"
        STUB_IDENTITY=$identity run "$SCRIPT" kill "$STATE"
        [ "$(grep -c '^kill ' "$STUB_LOG")" -eq 0 ]
        [ "$status" -ne 0 ]
        [[ "$output" == *ownership* ]] || false
    done
}

@test "F33: PID reused after TERM never receives KILL" {
    echo "$OWNED" > "$STATE/qemu.pid"
    STUB_REUSE=1 run "$SCRIPT" kill "$STATE"
    grep -qxF "kill -TERM $OWNED" "$STUB_LOG"
    ! grep -q 'kill -KILL' "$STUB_LOG" || false
    [ "$status" -ne 0 ]
    [ -e "$STATE/qemu.pid" ]
}

@test "F33: owned TERM exit cleans pidfile with spaces in state path" {
    mv "$STATE" "$STATE with spaces"
    STATE="$STATE with spaces"
    printf 'qemu-system-x86_64 -uuid f33.[literal]* -pidfile %s/qemu.pid\n' "$STATE" > "$STUB_LOG.args"
    echo "$OWNED" > "$STATE/qemu.pid"
    STUB_TERM_EXITS=1 run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ]
    grep -qxF "kill -TERM $OWNED" "$STUB_LOG"
    ! grep -q 'kill -KILL' "$STUB_LOG" || false
    [ ! -e "$STATE/qemu.pid" ]
}

@test "F33: old state without UUID refuses a live QEMU" {
    echo "$OWNED" > "$STATE/qemu.pid"
    rm "$STATE/uuid"
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 3 ]
    ! grep -q '^kill ' "$STUB_LOG" || false
    [ -e "$STATE/qemu.pid" ]
}

@test "F33: UUID and pidfile matches are literal and complete" {
    echo "$OWNED" > "$STATE/qemu.pid"
    for args in "-uuid f33Xliteral -pidfile $STATE/qemu.pid" \
                "-uuid f33.[literal]*extra -pidfile $STATE/qemu.pid" \
                "-uuid f33.[literal]* -pidfile $STATE/qemu.pid.other"; do
        echo "qemu-system-x86_64 $args" > "$STUB_LOG.args"
        run "$SCRIPT" kill "$STATE"
        [ "$status" -eq 3 ]
        ! grep -q '^kill ' "$STUB_LOG" || false
    done
}

@test "F33: dead stale PID is removed without signals" {
    echo "$REAPED" > "$STATE/qemu.pid"
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ]
    [ ! -e "$STATE/qemu.pid" ]
    ! grep -q '^kill ' "$STUB_LOG" || false
}

@test "F33: wide command fallback still proves ownership" {
    echo "$OWNED" > "$STATE/qemu.pid"
    STUB_ARGS_UNSUPPORTED=1 STUB_TERM_EXITS=1 run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ]
    grep -qxF "kill -TERM $OWNED" "$STUB_LOG"
    [ ! -e "$STATE/qemu.pid" ]
}

# Deterministic acknowledgment model: KILL leaves the process running until the
# next polling sleep. No wall-clock race, native ps, or real signal is involved.
cleanup_clock() {
    cat > "$STUBS/sleep" <<'STUB'
#!/bin/sh
printf 'poll %s\n' "$*" >> "$STUB_LOG"
if [ -e "$STUB_LOG.pending" ]; then
    if [ "${STUB_KILL_EXIT:-}" = zombie ]; then
        : > "$STUB_LOG.zombie"
    else
        : > "$STUB_LOG.dead"
    fi
    rm -f "$STUB_LOG.pending"
fi
STUB
    chmod +x "$STUBS/sleep"
}

@test "F33 followup: delayed KILL exit uses reserved acknowledgment budget" {
    echo "$OWNED" > "$STATE/qemu.pid"
    cleanup_clock
    export GATE_KILL_WAIT=3 STUB_KILL_EXIT=delayed
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ] || { echo "$status: $output"; false; }
    grep -qxF "kill -TERM $OWNED" "$STUB_LOG"
    grep -qxF "kill -KILL $OWNED" "$STUB_LOG"
    [ ! -e "$STATE/qemu.pid" ]
    # All cleanup sleeps share the original total budget, including acknowledgment.
    [ "$(awk '/^kill -TERM / { active=1 } active && /^poll 1$/ { n++ } END { print n+0 }' "$STUB_LOG")" -eq 3 ]
}

@test "F33 followup: unconfirmed KILL exit retains PID and fails" {
    echo "$OWNED" > "$STATE/qemu.pid"
    cleanup_clock
    export GATE_KILL_WAIT=3 STUB_KILL_EXIT=never
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 3 ] || { echo "$status: $output"; false; }
    grep -qxF "kill -TERM $OWNED" "$STUB_LOG"
    grep -qxF "kill -KILL $OWNED" "$STUB_LOG"
    [ "$(cat "$STATE/qemu.pid")" = "$OWNED" ]
    # All cleanup sleeps share the original total budget, including acknowledgment.
    [ "$(awk '/^kill -TERM / { active=1 } active && /^poll 1$/ { n++ } END { print n+0 }' "$STUB_LOG")" -eq 3 ]
}

@test "F33 followup: zero budget gives no asynchronous grace" {
    echo "$OWNED" > "$STATE/qemu.pid"
    cleanup_clock
    export GATE_KILL_WAIT=0 STUB_KILL_EXIT=delayed
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 3 ] || { echo "$status: $output"; false; }
    grep -qxF "kill -TERM $OWNED" "$STUB_LOG"
    grep -qxF "kill -KILL $OWNED" "$STUB_LOG"
    [ "$(cat "$STATE/qemu.pid")" = "$OWNED" ]
    # All cleanup sleeps share the original total budget, including acknowledgment.
    [ "$(awk '/^kill -TERM / { active=1 } active && /^poll 1$/ { n++ } END { print n+0 }' "$STUB_LOG")" -eq 0 ]
}

@test "F33 followup: zombie after KILL is terminal" {
    echo "$OWNED" > "$STATE/qemu.pid"
    cleanup_clock
    export GATE_KILL_WAIT=3 STUB_KILL_EXIT=zombie
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ] || { echo "$status: $output"; false; }
    grep -qxF "kill -TERM $OWNED" "$STUB_LOG"
    grep -qxF "kill -KILL $OWNED" "$STUB_LOG"
    [ ! -e "$STATE/qemu.pid" ]
    # All cleanup sleeps share the original total budget, including acknowledgment.
    [ "$(awk '/^kill -TERM / { active=1 } active && /^poll 1$/ { n++ } END { print n+0 }' "$STUB_LOG")" -eq 3 ]
}

@test "F33 followup: unknown state remains conservative" {
    echo "$OWNED" > "$STATE/qemu.pid"
    cleanup_clock
    export GATE_KILL_WAIT=3 STUB_KILL_EXIT=never
    export STUB_STAT=unknown
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 3 ] || { echo "$status: $output"; false; }
    grep -qxF "kill -TERM $OWNED" "$STUB_LOG"
    grep -qxF "kill -KILL $OWNED" "$STUB_LOG"
    [ "$(cat "$STATE/qemu.pid")" = "$OWNED" ]
    # All cleanup sleeps share the original total budget, including acknowledgment.
    [ "$(awk '/^kill -TERM / { active=1 } active && /^poll 1$/ { n++ } END { print n+0 }' "$STUB_LOG")" -eq 3 ]
}

@test "F33 followup: one-second budget reserves exactly one KILL poll" {
    echo "$OWNED" > "$STATE/qemu.pid"
    cleanup_clock
    export GATE_KILL_WAIT=1
    export STUB_KILL_EXIT=delayed
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ] || { echo "$status: $output"; false; }
    [ ! -e "$STATE/qemu.pid" ]
    [ "$(awk '/^kill -TERM / { phase=1 } /^kill -KILL / { phase=2 } /^poll 1$/ { if (phase==1) term++; if (phase==2) ack++ } END { print term+0, ack+0 }' "$STUB_LOG")" = "0 1" ]
}

@test "F33 followup: default budget reserves exactly one KILL poll" {
    echo "$OWNED" > "$STATE/qemu.pid"
    cleanup_clock
    unset GATE_KILL_WAIT
    export STUB_KILL_EXIT=delayed
    run "$SCRIPT" kill "$STATE"
    [ "$status" -eq 0 ] || { echo "$status: $output"; false; }
    [ ! -e "$STATE/qemu.pid" ]
    [ "$(awk '/^kill -TERM / { phase=1 } /^kill -KILL / { phase=2 } /^poll 1$/ { if (phase==1) term++; if (phase==2) ack++ } END { print term+0, ack+0 }' "$STUB_LOG")" = "9 1" ]
}

@test "boot: the box's capabilities are its Vagrantfile's guest-macosx-capabilities line, kept in the state dir" {
    export STUB_SSH_UP=1
    for r in 10.9 10.6; do
        box_release "$r"
        rm -f "$STATE/qemu.pid" "$STATE/capabilities"
        run "$SCRIPT" boot "$STATE" "$BOX"
        [ "$status" -eq 0 ] || { echo "$r: $output"; false; }
        if [ "$r" = 10.6 ]; then want=$CAPS_10_6; else want=$CAPS_10_9; fi
        [ "$(cat "$STATE/capabilities")" = "$want" ]
        [[ "$output" == *"it keeps: $want"* ]] || { echo "$output"; false; }
    done
}

@test "boot: a box naming no capabilities, two lines of them, an unknown one, one twice, or none without ssh is status 3, and nothing starts" {
    export STUB_SSH_UP=1
    printf '%s\n' 'Vagrant.configure("2") do |config|' '# guest-macosx-release: 10.9' '  config.vm.provider "qemu" do |qe|' '    qe.smp = "2"' '  end' 'end' > "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile names no capabilities (no '# guest-macosx-capabilities: ' line): a box built before boxes named them; rebuild it"* ]] || { echo "$output"; false; }
    box_release 10.9
    echo '# guest-macosx-capabilities: ssh' >> "$BOX/Vagrantfile"
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile names its capabilities on more than one line"* ]] || false
    STUB_BOX_CAPS='ssh teleport' box_release 10.9
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile names capability 'teleport'; gate-vm.sh knows "*" or outbound-tls"* ]] || { echo "$output"; false; }
    STUB_BOX_CAPS='ssh sudo ssh' box_release 10.9
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile names capability 'ssh' twice"* ]] || false
    STUB_BOX_CAPS='sudo modern-ssh' box_release 10.9
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$BOX/Vagrantfile does not declare ssh: the gate drives every guest over SSH, so it cannot hold this box to anything"* ]] || false
    [ ! -e "$STUB_QEMU_ARGV" ]
}

@test "boot: GATE_NEEDS naming a capability the box lacks is status 1, a verdict on the box, before QEMU starts, naming each one" {
    export STUB_SSH_UP=1
    box_release 10.6
    GATE_NEEDS='modern-ssh,outbound-tls sudo' run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 1 ]
    [[ "$output" == *"the box ($BOX) lacks what this run needs: modern-ssh outbound-tls"* ]] || { echo "$output"; false; }
    [ ! -e "$STUB_QEMU_ARGV" ]
    # names, never globs: a file named ssh in the cwd does not make '*' a capability
    ( cd "$BATS_TEST_TMPDIR" && : > ssh && GATE_NEEDS='*' "$SCRIPT" boot "$STATE" "$BOX" ) && false
    [ ! -e "$STUB_QEMU_ARGV" ]
    GATE_NEEDS='sudo, prompt-shutdown' run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ] || { echo "$output"; false; }
}

@test "boot: GATE_NEEDS naming a capability nobody knows is a usage error, before the box is read" {
    rm "$BOX/Vagrantfile"
    GATE_NEEDS='ssh teleport' run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 2 ]
    [[ "$output" == *"GATE_NEEDS names capability 'teleport'; gate-vm.sh knows "* ]] || { echo "$output"; false; }
}

@test "ssh: a state dir with no capabilities recorded is a usage error, as one with no release is" {
    rm "$STATE/capabilities"
    run "$SCRIPT" ssh "$STATE" true
    [ "$status" -eq 2 ]
    [[ "$output" == *"no capabilities recorded in $STATE/capabilities (boot it with gate-vm.sh boot)"* ]] || { echo "$output"; false; }
}

# saved_guest: a booted guest, saved to $SAVED (docs/decisions/0051)
saved_guest() {
    SAVED=$BATS_TEST_TMPDIR/saved
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    BOOTED_UUID=$(cat "$STATE/uuid")
    run "$SCRIPT" save "$STATE" "$SAVED"
    [ "$status" -eq 0 ]
    # gate-vm.sh names a saved guest by its physical path
    SAVED=$(cd "$SAVED" && pwd -P)
    rm -f "$STUB_LOG.dead" "$STUB_QEMU_ARGV"
    : > "$STUB_LOG"
}

@test "save: stops the guest, saves it through QMP, and keeps its overlay as the saved disk, read-only" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    uuid=$(cat "$STATE/uuid")
    cp "$STATE/argv" "$BATS_TEST_TMPDIR/argv"
    echo overlay > "$STATE/overlay.qcow2"
    run "$SCRIPT" save "$STATE" "$BATS_TEST_TMPDIR/saved"
    [ "$status" -eq 0 ] || { echo "$output"; false; }
    S=$(cd "$BATS_TEST_TMPDIR/saved" && pwd -P)
    grep -q "^python3 -I - /tmp/gate-qmp\.[A-Za-z0-9]*/qmp.sock save $S/state 2$" "$STUB_LOG"
    [ "$(cat "$S/disk.qcow2")" = overlay ]
    [ ! -e "$STATE/overlay.qcow2" ]
    [ ! -e "$STATE/qemu.pid" ]
    [ ! -e "$STATE/qmp.dir" ]
    for f in state disk.qcow2 argv bases manifest; do [ ! -w "$S/$f" ] || { echo "$f is writable"; false; }; done
    # the disks under it, each with its key: the box's, then the saved overlay
    [ "$(cut -f1 "$S/bases")" = "$BOX/box_0.img
$S/disk.qcow2" ]
    cmp "$S/argv" "$BATS_TEST_TMPDIR/argv"
    grep -qxF "uuid=$uuid" "$S/manifest"
    grep -qxF "mac=$(bash -c ". '$REPO/lib/common.sh'; derived_mac $uuid")" "$S/manifest"
    grep -qxF "cpu=$CPU_PENRYN" "$S/manifest"
    grep -qxF "qemu=QEMU emulator version 10.2.1" "$S/manifest"
    grep -qxF "box=$BOX" "$S/manifest"
    # the state dir, the QMP directory and the port are the run's, not the machine's
    grep -qxF "file:@STATE@/serial.log" "$S/argv"
    grep -qxF "unix:@QMP@/qmp.sock,server=on,wait=off" "$S/argv"
    grep -qxF "user,id=net0,hostfwd=tcp:127.0.0.1:@PORT@-:22" "$S/argv"
}

@test "save: refused for a guest booted before save existed, a target that exists, or a quote in its path" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    mkdir "$BATS_TEST_TMPDIR/there"
    run "$SCRIPT" save "$STATE" "$BATS_TEST_TMPDIR/there"
    [ "$status" -eq 3 ]
    [[ "$output" == *"must not exist yet"* ]] || false
    for f in argv bases qemu; do
        mv "$STATE/$f" "$STATE/$f.kept"
        run "$SCRIPT" save "$STATE" "$BATS_TEST_TMPDIR/new"
        [ "$status" -eq 3 ]
        [[ "$output" == *"has no $f"* ]] || false
        mv "$STATE/$f.kept" "$STATE/$f"
    done
    # the quote is looked for in the whole path, the working directory's part too
    mkdir "$BATS_TEST_TMPDIR/it's"
    cd "$BATS_TEST_TMPDIR/it's"
    run "$SCRIPT" save "$STATE" relative
    [ "$status" -eq 2 ]
    [ ! -e "$BATS_TEST_TMPDIR/it's/relative" ]
    ! grep -q ' save ' "$STUB_LOG" || false
}

@test "save: a migration that fails is status 1 and leaves no saved guest" {
    export STUB_SSH_UP=1
    run "$SCRIPT" boot "$STATE" "$BOX"
    [ "$status" -eq 0 ]
    STUB_PY_FAIL=1 run "$SCRIPT" save "$STATE" "$BATS_TEST_TMPDIR/saved"
    [ "$status" -eq 1 ]
    [ ! -e "$BATS_TEST_TMPDIR/saved" ]
}

@test "resume: the saved UUID and NIC address, a fresh overlay over the saved disk, then the clock set and /dev/random reseeded" {
    saved_guest
    S2="$BATS_TEST_TMPDIR/state two"
    GATE_SSH_PORT=2400 run "$SCRIPT" resume "$S2" "$BOX" "$SAVED"
    [ "$status" -eq 0 ]
    mac=$(bash -c ". '$REPO/lib/common.sh'; derived_mac $BOOTED_UUID")
    [[ "$(cat "$STUB_QEMU_ARGV")" == *$'\n-uuid\n'"$BOOTED_UUID"$'\n'* ]] || false
    grep -qxF "e1000-82545em,netdev=net0,mac=$mac" "$STUB_QEMU_ARGV"
    grep -qxF "user,id=net0,hostfwd=tcp:127.0.0.1:2400-:22" "$STUB_QEMU_ARGV"
    [ "$(tail -n 2 "$STUB_QEMU_ARGV")" = "-incoming
exec:cat '$SAVED/state'" ]
    grep -qxF "qemu-img create -f qcow2 -F qcow2 -b $SAVED/disk.qcow2 $S2/overlay.qcow2" "$STUB_LOG"
    grep -q "^python3 -I - /tmp/gate-qmp\.[A-Za-z0-9]*/qmp.sock resume 2 $" "$STUB_LOG"
    grep -q 'sudo -n /bin/date -u [0-9]\{12\}\.[0-9][0-9] >/dev/null && cat > /dev/random' "$STUB_LOG"
    [ "$(cat "$S2/uuid")" = "$BOOTED_UUID" ]
    [ ! -e "$SAVED.resume-lock" ]
    # the resumed guest is driven as a booted one is
    run "$SCRIPT" ssh "$S2" true
    [ "$status" -eq 0 ]
    # and, once it is gone, the same state resumes again
    : > "$STUB_LOG.dead"; rm -f "$STUB_QEMU_ARGV"
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/state three" "$BOX" "$SAVED"
    [ "$status" -eq 0 ]
    [ -e "$STUB_QEMU_ARGV" ]
}

@test "resume: arguments after -- reach QEMU, and must be the save's" {
    export STUB_SSH_UP=1
    SAVED=$BATS_TEST_TMPDIR/saved
    run "$SCRIPT" boot "$STATE" "$BOX" -- -gdb "unix:$STATE/gdb.sock,server=on,wait=off"
    [ "$status" -eq 0 ]
    run "$SCRIPT" save "$STATE" "$SAVED"
    [ "$status" -eq 0 ]
    rm -f "$STUB_LOG.dead" "$STUB_QEMU_ARGV"
    # the gdb socket in the new state dir is the same argument, said in its place
    S2=$BATS_TEST_TMPDIR/s2
    run "$SCRIPT" resume "$S2" "$BOX" "$SAVED" -- -gdb "unix:$S2/gdb.sock,server=on,wait=off"
    [ "$status" -eq 0 ]
    grep -qxF "unix:$S2/gdb.sock,server=on,wait=off" "$STUB_QEMU_ARGV"
    : > "$STUB_LOG.dead"; rm -f "$STUB_QEMU_ARGV"
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/s3" "$BOX" "$SAVED"
    [ "$status" -eq 3 ]
    [[ "$output" == *"not the saved guest's"* ]] || false
    [[ "$output" == *"-gdb"* ]] || false
    [ ! -e "$STUB_QEMU_ARGV" ]
}

@test "resume: refused, before QEMU starts, for a changed disk or state, another QEMU, CPU line, memory or box" {
    saved_guest
    refused() {
        rm -f "$STUB_QEMU_ARGV"
        run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r" "$BOX" "$SAVED"
        [ "$status" -eq 3 ] || { echo "$output"; false; }
        [[ "$output" == *"$1"* ]] || { echo "want '$1' in: $output"; false; }
        [ ! -e "$STUB_QEMU_ARGV" ]
    }
    STUB_QEMU_VERSION=10.1.0 refused "saved by QEMU emulator version 10.2.1; this is QEMU emulator version 10.1.0"
    GATE_CPU=IvyBridge refused "saved with -cpu $CPU_PENRYN; this resume would give it IvyBridge"
    GATE_MEM=8192 refused "not the saved guest's"
    mkdir "$BATS_TEST_TMPDIR/otherbox"; cp -p "$BOX"/* "$BATS_TEST_TMPDIR/otherbox/"
    rm -f "$STUB_QEMU_ARGV"
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r" "$BATS_TEST_TMPDIR/otherbox" "$SAVED"
    [ "$status" -eq 3 ]
    [[ "$output" == *"saved from the box $BOX, not $BATS_TEST_TMPDIR/otherbox"* ]] || false
    [ ! -e "$STUB_QEMU_ARGV" ]
    chmod u+w "$SAVED/disk.qcow2"; echo more >> "$SAVED/disk.qcow2"
    refused "disk.qcow2 changed since the guest was saved"
}

@test "resume: refused for a changed state file or box disk" {
    saved_guest
    chmod u+w "$SAVED/state" 2>/dev/null || : > "$SAVED/state"
    echo more >> "$SAVED/state"
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r" "$BOX" "$SAVED"
    [ "$status" -eq 3 ]
    [[ "$output" == *"state changed since the guest was saved"* ]] || false
    rm -rf "$SAVED"
    rm -f "$STATE/qemu.pid"
    saved_guest_again() { rm -rf "$SAVED"; run "$SCRIPT" boot "$STATE" "$BOX"; run "$SCRIPT" save "$STATE" "$SAVED"; rm -f "$STUB_LOG.dead"; }
    saved_guest_again
    echo more >> "$BOX/box_0.img"
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r" "$BOX" "$SAVED"
    [ "$status" -eq 3 ]
    [[ "$output" == *"box_0.img changed since the guest was saved"* ]] || false
}

@test "resume: one live resume at a time; a second is refused while the first runs or starts" {
    saved_guest
    STUB_PS_LIVE="4242 qemu-system-x86_64 -name gate -uuid $BOOTED_UUID -machine q35" \
        run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r" "$BOX" "$SAVED"
    [ "$status" -eq 3 ]
    [[ "$output" == *"already resumed and running (QEMU pid 4242)"* ]] || false
    [ ! -e "$STUB_QEMU_ARGV" ]
    # a process that is not QEMU, or a QEMU with another -uuid, holds nothing
    STUB_PS_LIVE="4242 vim notes -uuid $BOOTED_UUID x
4343 qemu-system-x86_64 -uuid 00000000-0000-4000-8000-000000000000 -m 1" \
        run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r" "$BOX" "$SAVED"
    [ "$status" -eq 0 ]
    # another resume of it, still starting (its lock names a live pid), is refused
    : > "$STUB_LOG.dead"; rm -f "$STUB_QEMU_ARGV"
    ln -s "$$" "$SAVED.resume-lock"
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r2" "$BOX" "$SAVED"
    [ "$status" -eq 3 ]
    [[ "$output" == *"another resume of $SAVED is starting (pid $$)"* ]] || false
    # and a lock whose resume died is left for a person, never taken over
    rm "$SAVED.resume-lock"; ln -s "$STUB_DEAD_PID" "$SAVED.resume-lock"
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r3" "$BOX" "$SAVED"
    [ "$status" -eq 3 ]
    [[ "$output" == *"names pid $STUB_DEAD_PID, which is gone"*"then remove $SAVED.resume-lock"* ]] || false
    [ -L "$SAVED.resume-lock" ]
    [ ! -e "$STUB_QEMU_ARGV" ]
}

@test "resume: a guest that does not answer SSH is status 1, and its QEMU is stopped" {
    saved_guest
    STUB_SSH_UP= run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r" "$BOX" "$SAVED"
    [ "$status" -eq 1 ]
    [[ "$output" == *"SSH did not answer"* ]] || false
    grep -q "^kill -TERM $OWNED" "$STUB_LOG"
}

@test "resume: a saved guest saved again is resumed only while every disk under it is unchanged" {
    saved_guest
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r" "$BOX" "$SAVED"
    [ "$status" -eq 0 ]
    run "$SCRIPT" save "$BATS_TEST_TMPDIR/r" "$BATS_TEST_TMPDIR/saved2"
    [ "$status" -eq 0 ]
    rm -f "$STUB_LOG.dead" "$STUB_QEMU_ARGV"
    [ "$(cut -f1 "$BATS_TEST_TMPDIR/saved2/bases")" = "$BOX/box_0.img
$SAVED/disk.qcow2
$(cd "$BATS_TEST_TMPDIR/saved2" && pwd -P)/disk.qcow2" ]
    # the first save's disk, under the second's, changes
    chmod u+w "$SAVED/disk.qcow2"; echo more >> "$SAVED/disk.qcow2"
    run "$SCRIPT" resume "$BATS_TEST_TMPDIR/r2" "$BOX" "$BATS_TEST_TMPDIR/saved2"
    [ "$status" -eq 3 ]
    [[ "$output" == *"$SAVED/disk.qcow2 changed since the guest was saved"* ]] || false
    [ ! -e "$STUB_QEMU_ARGV" ]
}

# qmp_program: gate-vm.sh's QMP conversation (its QMPPY heredoc), as a file; and fake_qmp SCRIPT: a
# stand-in QMP server on $QSOCK that answers query-status from SCRIPT's statuses in turn (the last
# repeats, "after-cont" switching to the next list once cont arrives), query-migrate likewise from
# MIGRATE, and logs each command it gets to $QLOG.
qmp_program() {
    sed -n "/<<'QMPPY'\$/,/^QMPPY\$/p" "$SCRIPT" | sed '1d;$d' > "$BATS_TEST_TMPDIR/qmp.py"
    [ -s "$BATS_TEST_TMPDIR/qmp.py" ]
}
fake_qmp() {
    QSOCK=$(mktemp -d /tmp/gate-qmp-test.XXXXXX)/qmp.sock
    QLOG=$BATS_TEST_TMPDIR/qmp.log
    /usr/bin/python3 -I - "$QSOCK" "$QLOG" "$1" "${2:-completed}" <<'FAKE' &
import json, socket, sys
path, log, statuses, migrate = sys.argv[1], sys.argv[2], sys.argv[3].split(","), sys.argv[4].split(",")
srv = socket.socket(socket.AF_UNIX); srv.bind(path); srv.listen(1)
c, _ = srv.accept(); f = c.makefile("rw")
def out(o): f.write(json.dumps(o) + "\n"); f.flush()
out({"QMP": {"version": {}}})
before, after = statuses, None
if "after-cont" in statuses:
    i = statuses.index("after-cont"); before, after = statuses[:i], statuses[i + 1:]
cur, mig = before, migrate
for line in f:
    cmd = json.loads(line)["execute"]
    open(log, "a").write(cmd + "\n")
    if cmd == "query-status":
        st = cur.pop(0) if len(cur) > 1 else cur[0]
        out({"event": "NOISE"})
        out({"return": {"status": st, "running": st == "running"}})
    elif cmd == "query-migrate":
        m = mig.pop(0) if len(mig) > 1 else mig[0]
        out({"return": {"status": m}})
    elif cmd == "cont" and after is not None:
        cur = after; out({"return": {}})
    elif cmd == "quit":
        break
    else:
        out({"return": {}})
FAKE
    FAKE_PID=$!
    local n=0
    while [ ! -S "$QSOCK" ]; do
        n=$((n + 1)); [ "$n" -lt 200 ] || { echo "the stand-in QMP server did not start"; return 1; }
        sleep 0.05
    done
}
fake_done() { wait "$FAKE_PID" 2>/dev/null || true; rm -rf "$(dirname "$QSOCK")"; }

@test "qmp resume: waits out the load, sends cont only once the guest is paused, and wants it running" {
    [ -x /usr/bin/python3 ] || skip "needs /usr/bin/python3"
    qmp_program
    # QEMU brings a guest saved paused back paused: cont, then running
    fake_qmp "inmigrate,inmigrate,inmigrate,paused,after-cont,running"
    run /usr/bin/python3 -I "$BATS_TEST_TMPDIR/qmp.py" "$QSOCK" resume 10
    fake_done
    [ "$status" -eq 0 ] || { echo "$output"; false; }
    [ "$(tr '\n' ' ' < "$QLOG")" = "qmp_capabilities query-status query-status query-status query-status cont query-status " ]
    # a load that never finishes is a failure within the limit, with no cont
    rm -f "$QLOG"
    fake_qmp "inmigrate"
    run /usr/bin/python3 -I "$BATS_TEST_TMPDIR/qmp.py" "$QSOCK" resume 0.5
    kill "$FAKE_PID" 2>/dev/null || true; fake_done
    [ "$status" -ne 0 ]
    [[ "$output" == *"did not load within 0.5 s"* ]] || false
    ! grep -qx cont "$QLOG" || false
    # one that fails is said so
    rm -f "$QLOG"
    fake_qmp "inmigrate,shutdown"
    run /usr/bin/python3 -I "$BATS_TEST_TMPDIR/qmp.py" "$QSOCK" resume 5
    kill "$FAKE_PID" 2>/dev/null || true; fake_done
    [ "$status" -ne 0 ]
    [[ "$output" == *"did not load: QEMU says shutdown"* ]] || false
    # cont is sent once: a guest that stays paused after it is a failure at the limit
    rm -f "$QLOG"
    fake_qmp "inmigrate,paused"
    run /usr/bin/python3 -I "$BATS_TEST_TMPDIR/qmp.py" "$QSOCK" resume 0.5
    kill "$FAKE_PID" 2>/dev/null || true; fake_done
    [ "$status" -ne 0 ]
    [[ "$output" == *"did not run after cont within 0.5 s"* ]] || false
    [ "$(grep -cx cont "$QLOG")" -eq 1 ]
}

@test "qmp save: stops, migrates, waits for completed, quits; a failed migration lets the guest run again" {
    [ -x /usr/bin/python3 ] || skip "needs /usr/bin/python3"
    qmp_program
    fake_qmp "paused" "active,active,completed"
    run /usr/bin/python3 -I "$BATS_TEST_TMPDIR/qmp.py" "$QSOCK" save /saved/state 10
    fake_done
    [ "$status" -eq 0 ] || { echo "$output"; false; }
    [ "$(tr '\n' ' ' < "$QLOG")" = "qmp_capabilities stop query-status migrate query-migrate query-migrate query-migrate quit " ]
    rm -f "$QLOG"
    fake_qmp "paused" "active,failed"
    run /usr/bin/python3 -I "$BATS_TEST_TMPDIR/qmp.py" "$QSOCK" save /saved/state 10
    kill "$FAKE_PID" 2>/dev/null || true; fake_done
    [ "$status" -ne 0 ]
    [[ "$output" == *"saving the guest to /saved/state failed; the guest runs again"* ]] || false
    [ "$(tail -n 1 "$QLOG")" = cont ]
}
