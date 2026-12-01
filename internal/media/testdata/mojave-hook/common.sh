#!/bin/sh
# platform: host-agnostic -- a test stub, run on the build host by internal/media's tests
# A stub for 10.9's hook as the 10.14 hook runs it (GUEST_MACOSX_COMMON):
# records, in the hook's own log, which entry point it was asked for, with
# what, and the perl and port it was given. It binds nothing and follows
# nothing.
echo "common-stub: only=${GUEST_MACOSX_AUTOINSTALL_ONLY:-} perl=${GUEST_MACOSX_PERL:-} port=${GUEST_MACOSX_REFUSE_PORT:-} volume=${GUEST_MACOSX_TARGET_VOLUME:-} args=$*" >> "$GUEST_MACOSX_AUTOINSTALL_LOG"
