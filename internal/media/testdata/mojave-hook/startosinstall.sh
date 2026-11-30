#!/bin/sh
# platform: host-agnostic -- a test stub, run on the build host by internal/media's tests
# A stub startosinstall for internal/media/mojave_hook_test.go: records its
# arguments in $STUB_DIR/calls.
echo "startosinstall $*" >> "$STUB_DIR/calls"
