#!/bin/sh
# platform: host-agnostic -- a test stub, run on the build host by internal/payload's tests
# A stub launchctl: records its arguments in $STUB_CALLS and does nothing.
echo "launchctl $*" >> "$STUB_CALLS"
