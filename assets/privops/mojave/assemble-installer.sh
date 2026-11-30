# shellcheck shell=sh
# platform: host-agnostic -- runs under busybox in the privops Linux microVM, never on the build host
# 10.14'S MEDIA, ASSEMBLED INSIDE THE MICROVM: 10.14.6's BaseSystem, made
# unattended. Sourced by path, not executed, like assets/privops/assemble.sh.
#
# Runs as uid 0 with:
#   $GUEST_MACOSX_MNT   the media's volume, read-write
#   $GUEST_MACOSX_SRC1  BaseSystem.dmg's volume, read-only
#   $GUEST_MACOSX_RAW2  a tar of what goes onto it beside BaseSystem, named
#              for where it goes: the hook (private/etc/rc.cdrom.local), and
#              under guest-macosx/ Apple's installer files, the first-boot
#              package and the updates (internal/media's Injectables).
#
# The installer itself is assembled later, in the guest, by the hook:
# Linux has no installer(8). NOTHING HERE CHOWNS ANYTHING:
# assets/privops/fix-ownership.sh does, in a pass of its own.

T0=$($B date +%s)
step() { echo "[$(( $($B date +%s) - T0 ))s] $*"; }

[ -n "${GUEST_MACOSX_RAW2:-}" ] || { echo "no injectables: 10.14's media is nothing without its hook and files"; exit 1; }
step "copying BaseSystem onto the media"
$B cp -a "$GUEST_MACOSX_SRC1/." "$GUEST_MACOSX_MNT/" || { echo "cp of BaseSystem failed"; exit 1; }
step "injecting the hook and the installer's files"
if ! $B tar xvf "$GUEST_MACOSX_RAW2" -C "$GUEST_MACOSX_MNT" > /inject.log 2>&1; then
    $B sed 's/^/  /' /inject.log
    echo "extracting the injectables failed"
    exit 1
fi
$B sed 's/^/  /' /inject.log
[ -x "$GUEST_MACOSX_MNT/private/etc/rc.cdrom.local" ] || { echo "no executable rc.cdrom.local on the media"; exit 1; }
echo "free space on the media:"
$B df -h "$GUEST_MACOSX_MNT" | $B sed 's/^/  /'
step "done"
