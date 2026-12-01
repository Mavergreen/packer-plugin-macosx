#!/bin/sh
# platform: host-agnostic -- a test stub, run on the build host by internal/media's tests
# A stub diskutil for internal/media/mojave_hook_test.go: answers list and
# info from the files the test wrote in $STUB_DIR, and records any other
# call there. It touches no disk.
# STUB_STAGE_LATE: the stage volume, moved into place ($GUEST_MACOSX_STAGE)
# at the first call, as if DiskArbitration mounted it then; never, with
# STUB_STAGE_NEVER set.
if [ -n "${STUB_STAGE_LATE:-}" ] && [ -z "${STUB_STAGE_NEVER:-}" ] && [ ! -d "$GUEST_MACOSX_STAGE" ]; then
    mv "$STUB_STAGE_LATE" "$GUEST_MACOSX_STAGE"
fi
case "$1" in
list)
    if [ -n "${2:-}" ]; then
        grep -A1 "^/dev/$2 " "$STUB_DIR/list"
    else
        cat "$STUB_DIR/list"
    fi ;;
info) cat "$STUB_DIR/info.$2" ;;
*) echo "diskutil $*" >> "$STUB_DIR/calls" ;;
esac
