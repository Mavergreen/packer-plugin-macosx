#!/bin/sh
# platform: host-agnostic -- a test stub, run on the build host by internal/media's tests
# A stub installer(8) for internal/media/mojave_hook_test.go: records its
# arguments and CM_BUILD in $STUB_DIR/calls.
echo "installer CM_BUILD=${CM_BUILD:-} $*" >> "$STUB_DIR/calls"
