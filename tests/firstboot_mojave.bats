#!/usr/bin/env bats
# platform: host-agnostic
#
# firstboot.sh on 10.14: its kernel's paths, and the per-user Setup
# Assistant keys that keep a vagrant GUI login from opening the iCloud,
# Siri, Data & Privacy, Appearance and True Tone panes (the spec's first
# boot). .AppleSetupDone, the postinstall's, covers the system's own.
#
# SAFETY: firstboot runs as root on a guest, and these tests run its
# functions on this machine, with PATH=stubs:/usr/bin:/bin (no sbin) and
# every path in the test's own directory. defaults, chown and sw_vers are
# stubs that record their arguments and touch nothing else.

setup() {
    REPO="$(cd "$BATS_TEST_DIRNAME/.." && pwd)"
    FB="$REPO/assets/guest/firstboot.sh"
    FNS="$BATS_TEST_TMPDIR/fns.sh"
    : > "$FNS"
    for f in say release_paths seed_setup_assistant; do
        fn=$(awk "/^$f\\(\\) \\{/,/^\\}/" "$FB")
        [ -n "$fn" ] || { echo "firstboot.sh has no function $f" >&2; return 1; }
        printf '%s\n' "$fn" >> "$FNS"
    done
    G="$BATS_TEST_TMPDIR/guest"
    STUB="$G/stub"
    mkdir -p "$STUB" "$G/Users/vagrant/Library/Preferences"
    CALLS="$G/calls"
    : > "$CALLS"
    cat > "$STUB/defaults" <<'EOF'
#!/bin/sh
echo "defaults $*" >> "$CALLS"
[ -z "${STUB_FAIL:-}" ] || exit 1
EOF
    cat > "$STUB/chown" <<'EOF'
#!/bin/sh
echo "chown $*" >> "$CALLS"
EOF
    cat > "$STUB/sw_vers" <<'EOF'
#!/bin/sh
echo 18G103
EOF
    chmod +x "$STUB"/*
}

fb() {
    run env -i PATH="$STUB:/usr/bin:/bin" G="$G" FNS="$FNS" CALLS="$CALLS" STUB_FAIL="${STUB_FAIL:-}" /bin/sh -c '
        . "$FNS"
        LOG=$G/guest-macosx-firstboot.log
        DEFAULTS=defaults
        KERNEL_FILE=/mach_kernel
        KERNELCACHE=/System/Library/Caches/com.apple.kext.caches/Startup/kernelcache
        GUEST_MACOSX_FB_UID=501 GUEST_MACOSX_FB_GID=20
        '"$1"
}

@test "10.14's kernel and prelinked kernel are where 10.10 put them" {
    fb 'GUEST_MACOSX_FB_RELEASE=mojave; release_paths; echo "$KERNEL_FILE $KERNELCACHE"'
    [ "$status" -eq 0 ]
    [ "$output" = "/System/Library/Kernels/kernel /System/Library/PrelinkedKernels/prelinkedkernel" ]
}

@test "inert: 10.9's and 10.6's paths stay theirs" {
    for rel in "" snowleopard; do
        fb "GUEST_MACOSX_FB_RELEASE=$rel; release_paths; echo \"\$KERNEL_FILE \$KERNELCACHE\""
        [ "$output" = "/mach_kernel /System/Library/Caches/com.apple.kext.caches/Startup/kernelcache" ]
    done
}

@test "the Setup Assistant keys go into the account's own preferences, owned by it" {
    fb 'seed_setup_assistant "$G/Users/vagrant"'
    [ "$status" -eq 0 ]
    d="$G/Users/vagrant/Library/Preferences/com.apple.SetupAssistant"
    for k in DidSeeCloudSetup DidSeeSiriSetup DidSeePrivacy DidSeeAppearanceSetup DidSeeTrueTonePrivacy; do
        grep -qx "defaults write $d $k -bool true" "$CALLS"
    done
    grep -qx "defaults write $d LastSeenCloudProductVersion -string 10.14" "$CALLS"
    grep -qx "defaults write $d LastSeenBuddyBuildVersion -string 18G103" "$CALLS"
    [ "$(tail -1 "$CALLS")" = "chown 501:20 $d.plist" ]
    grep -q "setup assistant: 7 keys written to $d" "$G/guest-macosx-firstboot.log"
}

@test "a key that cannot be written is logged, and the run goes on" {
    STUB_FAIL=1
    fb 'seed_setup_assistant "$G/Users/vagrant"; echo went-on'
    [ "$status" -eq 0 ]
    [ "${lines[-1]}" = went-on ]
    grep -q "setup assistant: COULD NOT write" "$G/guest-macosx-firstboot.log"
}

@test "firstboot seeds the keys on 10.14 alone, after the home directory exists" {
    home=$(grep -n 'createhomedir -c -u' "$FB" | head -1 | cut -d: -f1)
    seed=$(grep -n '^    seed_setup_assistant "/Users/\$GUEST_MACOSX_FB_USER"$' "$FB" | cut -d: -f1)
    [ -n "$home" ]
    [ -n "$seed" ]
    [ "$seed" -gt "$home" ]
    grep -B1 '^    seed_setup_assistant "/Users/\$GUEST_MACOSX_FB_USER"$' "$FB" | grep -q 'GUEST_MACOSX_FB_RELEASE" = mojave'
}

@test "no auto-login or kcpassword is anything 10.14 asks for" {
    ! grep -n 'mojave' "$FB" | grep -i -E 'autoLoginUser|kcpassword' || false
}
