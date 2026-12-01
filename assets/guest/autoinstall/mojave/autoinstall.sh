#!/bin/sh
# platform: macOS-only -- runs in macOS 10.14's installer environment, never on the build host
# Install macOS 10.14.6 unattended, from the stage disk, with no network.
#
# WHERE THIS RUNS
#
# Injected onto the boot media (10.14.6's BaseSystem) as
# /private/etc/rc.cdrom.local, which 10.14.6's /etc/rc.install sources as
# 10.9's does (MEASURED 2026-11-29: rc.install lines 51-52). It returns at
# once; the work runs in the background, so rc.install goes on to its
# usual window, which startosinstall's restart ends.
#
# WHAT IT DOES (each step MEASURED 2026-11-29 on 10.14.6, docs/decisions/0049)
#
#   1. Assembles "Install macOS Mojave.app" onto the stage disk, an empty
#      HFS+ volume, from Apple's catalogue files, which the media carries
#      in $FILES/installer: `installer -pkg 061-26589.English.dist`. Linux,
#      where the media is built, has no installer(8), and the booted
#      media's root is read-only.
#   2. Erases the target, the one unpartitioned disk of 16 GiB or more,
#      as APFS, one volume named for the release.
#   3. Runs the app's startosinstall onto it, with our first-boot product
#      archive as --installpackage. The installer copies what it needs
#      onto the target and restarts into it; the package's postinstall
#      runs at the installed system's first boot.
#
# Once startosinstall starts, nothing of ours writes to the target again
# (docs/decisions/0027).
#
# THE LOG, AND A FAILURE, ARE 10.9'S HOOK'S
#
# 10.9's hook rides on the media beside this one, as COMMON, and this one
# runs two of its parts: its log follower (stream_logs), started once, which
# copies this log to the serial port the build reads (not syslog: 10.14's
# media has no syslog.conf forwarding to it, as 10.9's and 10.6's have); and,
# when this one gives up, its refusal of logins (refuse_logins), which ends
# the build on SSH saying why, rather than leaving it to wait out its
# timeout. That covers a failure before the handoff to startosinstall only:
# once its install has rebooted, no hook of ours runs, and a failure there
# waits out install_timeout.
# Nothing here writes the serial port itself: a write from here to 10.14's
# /dev/cu.serial1 blocked this hook for good after a line or two (MEASURED
# 2026-11-30), where the follower sets the port to 115200 baud, clocal
# -crtscts, before it writes, as on 10.9 and 10.6.

FILES=${GUEST_MACOSX_FILES:-/guest-macosx}
STAGE=${GUEST_MACOSX_STAGE:-/Volumes/guest-macosx-stage}
VOLNAME=${GUEST_MACOSX_TARGET_VOLUME:-Mojave}
DIST=${GUEST_MACOSX_DIST:-061-26589.English.dist}
APP_NAME="Install macOS Mojave.app"
ARCHIVE=${GUEST_MACOSX_ARCHIVE:-guest-macosx-firstboot.pkg}
MIN_BYTES=17179869184
WAIT_SECONDS=${GUEST_MACOSX_TARGET_WAIT:-120}
LOG=${GUEST_MACOSX_AUTOINSTALL_LOG:-/var/tmp/guest-macosx-autoinstall.log}
COMMON=${GUEST_MACOSX_COMMON:-$FILES/autoinstall-common.sh}
PERL=/usr/bin/perl
GIVE_UP_SLEEP=${GUEST_MACOSX_GIVE_UP_SLEEP:-9999999}
DRY_RUN=${GUEST_MACOSX_AUTOINSTALL_DRY_RUN:-0}
DISKUTIL=${GUEST_MACOSX_DISKUTIL:-/usr/sbin/diskutil}
INSTALLER=${GUEST_MACOSX_INSTALLER:-/usr/sbin/installer}
LOGGER=${GUEST_MACOSX_LOGGER:-/usr/bin/logger}

# say: to the log, which the follower copies to the serial port, and to
# syslog.
say() {
    echo "guest-macosx-autoinstall: $*" >> "$LOG" 2>/dev/null
    "$LOGGER" -t guest-macosx-autoinstall -p install.info "$*" 2>/dev/null
    return 0
}

# common <part> [args]: one part of 10.9's hook, for this release's volume,
# with the perl and port its refusal needs named, since it runs from
# COMMON's path rather than as rc.cdrom.local.
common() {
    GUEST_MACOSX_AUTOINSTALL_ONLY=$1 GUEST_MACOSX_TARGET_VOLUME=$VOLNAME \
        GUEST_MACOSX_AUTOINSTALL_LOG=$LOG GUEST_MACOSX_PERL=$PERL \
        GUEST_MACOSX_REFUSE_PORT=22 /bin/sh "$COMMON" "$2"
}

# give_up: say why, refuse logins so the build ends saying so, and sleep
# rather than exit: rc.install would go on to its window, and the console
# keeps what it said.
give_up() {
    say "GIVING UP: $*"
    [ "$DRY_RUN" = 1 ] || common refuse_logins "the autoinstall hook gave up: $*"
    sleep "$GIVE_UP_SLEEP"
    exit 1
}

# run: a step, logged, or only logged under DRY_RUN.
run() {
    say "running: $*"
    [ "$DRY_RUN" = 1 ] && return 0
    "$@" >> "$LOG" 2>&1
}

# target_disk: the one whole disk with no partitions and at least
# MIN_BYTES, as 10.9's hook chooses (the media and the stage disk both
# carry partition tables).
target_disk() {
    found=""
    for d in $("$DISKUTIL" list | /usr/bin/awk '/^\/dev\/disk[0-9]+ \(/ { sub("/dev/", "", $1); print $1 }'); do
        info=$("$DISKUTIL" info "$d")
        echo "$info" | /usr/bin/grep -q 'Content (IOContent): *GUID_partition_scheme' && continue
        "$DISKUTIL" list "$d" | /usr/bin/grep -q "${d}s1" && continue
        bytes=$(echo "$info" | /usr/bin/sed -n 's/.*Disk Size:.*(\([0-9]*\) Bytes).*/\1/p')
        if [ -z "$bytes" ] || [ "$bytes" -lt "$MIN_BYTES" ]; then continue; fi
        [ -n "$found" ] && { echo "TWO"; return; }
        found=$d
    done
    echo "$found"
}

main() {
    say "started; files $FILES, stage $STAGE, target volume $VOLNAME"
    [ "$DRY_RUN" = 1 ] || common stream_logs "" &
    [ -f "$FILES/installer/$DIST" ] || give_up "no $FILES/installer/$DIST on the media"
    [ -f "$FILES/$ARCHIVE" ] || give_up "no $FILES/$ARCHIVE on the media"

    # rc.install sources this before DiskArbitration has mounted the stage
    # volume (MEASURED 2026-11-30: it was mounted moments after a check
    # here found it missing), so the stage is waited for with the target.
    waited=0
    disk=$(target_disk)
    while { [ ! -d "$STAGE" ] || [ -z "$disk" ]; } && [ "$waited" -lt "$WAIT_SECONDS" ]; do
        sleep 2; waited=$((waited + 2)); disk=$(target_disk)
    done
    [ -d "$STAGE" ] || give_up "no $STAGE after ${waited}s: is the stage disk attached?"
    [ -n "$disk" ] || give_up "no unpartitioned disk of $MIN_BYTES bytes or more after ${waited}s"
    [ "$disk" = TWO ] && give_up "more than one unpartitioned disk could be the target; erasing none"
    say "target: $disk"

    if [ ! -d "$STAGE/Applications/$APP_NAME/Contents/SharedSupport" ]; then
        CM_BUILD=CM_BUILD; export CM_BUILD
        run "$INSTALLER" -pkg "$FILES/installer/$DIST" -target "$STAGE" || give_up "assembling $APP_NAME failed"
    fi
    run "$DISKUTIL" eraseDisk APFS "$VOLNAME" GPT "$disk" || give_up "erasing $disk failed"
    say "handing off to startosinstall"
    run "$STAGE/Applications/$APP_NAME/Contents/Resources/startosinstall" \
        --volume "/Volumes/$VOLNAME" --agreetolicense --nointeraction \
        --installpackage "$FILES/$ARCHIVE" --rebootdelay 10 \
        || give_up "startosinstall failed"
    say "startosinstall returned"
}

# GUEST_MACOSX_AUTOINSTALL_FOREGROUND=1 runs it in the foreground, for
# internal/media's test of it; rc.install never sets it.
if [ "${GUEST_MACOSX_AUTOINSTALL_FOREGROUND:-0}" = 1 ]; then
    main
    exit $?
fi
main &
exit 0
