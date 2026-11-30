#!/usr/bin/env bats
# platform: host-agnostic
#
# templates/mojave/verify.sh's verdict, against stubs of the guest's
# commands and files in the test's own directory. tests/template_verify.bats
# is 10.9's and 10.6's.

setup() {
    REPO="$(cd "$BATS_TEST_DIRNAME/.." && pwd)"
    STUB="$BATS_TEST_TMPDIR/stub"
    mkdir -p "$STUB"
    cat > "$STUB/sw_vers" <<'EOF'
#!/bin/sh
case ${1:-} in
    -productVersion) echo "$STUB_VERSION" ;;
    -buildVersion) echo "$STUB_BUILD" ;;
    *) printf 'ProductName:\tMac OS X\nProductVersion:\t%s\nBuildVersion:\t%s\n' "$STUB_VERSION" "$STUB_BUILD" ;;
esac
EOF
    cat > "$STUB/sudo" <<'EOF'
#!/bin/sh
[ "$STUB_SUDO" = ok ] || { echo "sudo: a password is required" >&2; exit 1; }
[ "$1" = -n ] && shift
exec "$@"
EOF
    cat > "$STUB/pkgutil" <<'EOF'
#!/bin/sh
for p in $STUB_PKGS; do echo "$p"; done
EOF
    cat > "$STUB/defaults" <<'EOF'
#!/bin/sh
if [ "$1 $2 $3" = "read /Library/Preferences/com.apple.keyboardtype keyboardtype" ]; then
    [ -n "${STUB_KEYBOARDTYPE:-}" ] || { echo "does not exist" >&2; exit 1; }
    printf '{\n    %s\n}\n' "$STUB_KEYBOARDTYPE"
    exit 0
fi
if [ "$1 $3" = "read autoLoginUser" ] && [ -n "${STUB_AUTOLOGIN:-}" ]; then
    echo "$STUB_AUTOLOGIN"
    exit 0
fi
echo "does not exist" >&2
exit 1
EOF
    chmod +x "$STUB"/*
    MARKER="$BATS_TEST_TMPDIR/.done"
    date > "$MARKER"
    HELPER="$BATS_TEST_TMPDIR/guest-macosx-shutdown"
    cat > "$HELPER" <<'EOF'
#!/bin/sh
exit 0
EOF
    chmod 755 "$HELPER"
    KC="$BATS_TEST_TMPDIR/kcpassword"
    POSTLOG="$BATS_TEST_TMPDIR/postinstall.log"
    echo "LaunchDaemon loaded: the target is the running system" > "$POSTLOG"
    FBLOG="$BATS_TEST_TMPDIR/guest-macosx-firstboot.log"
    {
        echo "2026-11-30T00:00:00Z guest-macosx-firstboot: setup assistant: 7 keys written to /Users/vagrant/Library/Preferences/com.apple.SetupAssistant"
        echo "2026-11-30T00:01:00Z guest-macosx-firstboot: restarting into the updated system: guest-macosx-update-01-SecUpd2021-005Mojave.pkg asks for a restart"
    } > "$FBLOG"
    FBCONF="$BATS_TEST_TMPDIR/firstboot.conf"
    printf 'GUEST_MACOSX_FB_USER=vagrant\n' > "$FBCONF"
    export STUB_VERSION=10.14.6 STUB_BUILD=18G9323 STUB_SUDO=ok
    export STUB_KEYBOARDTYPE='"1-1575-0" = 40;'
    export STUB_PKGS="com.apple.pkg.Core com.apple.pkg.update.os.SecUpd2021-005Mojave.18G9323"
}

verify() {  # $1 = UPDATES, or "-" to leave it unset
    local u=()
    [ "$1" = - ] || u=(UPDATES="$1")
    run env -u UPDATES "${u[@]}" PATH="$STUB:$PATH" GUEST_MACOSX_VERIFY_MARKER="$MARKER" \
        GUEST_MACOSX_VERIFY_HELPER="$HELPER" GUEST_MACOSX_VERIFY_POSTLOG="$POSTLOG" \
        GUEST_MACOSX_VERIFY_KCPASSWORD="$KC" GUEST_MACOSX_VERIFY_FBLOG="$FBLOG" \
        GUEST_MACOSX_VERIFY_CONF="$FBCONF" /bin/sh "$REPO/templates/mojave/verify.sh"
}

@test "10.14 verify.sh passes a good guest, and says what it checked" {
    verify security
    [ "$status" -eq 0 ]
    [[ "$output" == *"verify: ok: 10.14.6 (18G9323), first boot finished"*"Setup Assistant keys, keyboard type 40, updates=security as asked"* ]] || false
    [[ "$output" == *"appearance=Light"* ]] || false
}

@test "10.14 verify.sh with updates=none wants 18G103, no receipt and no restart" {
    export STUB_BUILD=18G103 STUB_PKGS=com.apple.pkg.Core
    sed -i.bak '/restarting into/d' "$FBLOG"
    verify none
    [ "$status" -eq 0 ]
}

@test "10.14 verify.sh fails a guest on the wrong build for its updates, naming both" {
    export STUB_BUILD=18G103
    verify security
    [ "$status" -eq 1 ]
    [[ "$output" == *"FAILED: sw_vers is '10.14.6' (18G103), not 10.14.6 (18G9323)"* ]] || false
}

@test "10.14 verify.sh fails a guest without the update's receipt or its restart, naming each" {
    export STUB_PKGS=com.apple.pkg.Core
    sed -i.bak '/restarting into/d' "$FBLOG"
    verify security
    [ "$status" -eq 1 ]
    [[ "$output" == *"no com.apple.pkg.update.os.SecUpd2021-005Mojave.18G9323 receipt"* ]] || false
    [[ "$output" == *"never says the first boot restarted into the updated system"* ]] || false
}

@test "10.14 verify.sh fails a guest whose first boot wrote no Setup Assistant keys, or not all" {
    sed -i.bak '/setup assistant/d' "$FBLOG"
    verify security
    [ "$status" -eq 1 ]
    [[ "$output" == *"never says the first boot wrote the account's Setup Assistant keys"* ]] || false
    echo "x guest-macosx-firstboot: setup assistant: COULD NOT write DidSeeSiriSetup to y" >> "$FBLOG"
    verify security
    [ "$status" -eq 1 ]
    [[ "$output" == *"could not write every Setup Assistant key"* ]] || false
}

@test "10.14 verify.sh fails each missing basic: marker, sudo, helper, keyboard type, UPDATES" {
    for broken in marker sudo helper kbd updates; do
        setup
        case $broken in
            marker) rm "$MARKER" ;;
            sudo) export STUB_SUDO=no ;;
            helper) chmod 644 "$HELPER" ;;
            kbd) export STUB_KEYBOARDTYPE= ;;
        esac
        if [ "$broken" = updates ]; then verify -; else verify security; fi
        [ "$status" -eq 1 ] || { echo "$broken: $output"; false; }
        case $broken in
            marker) [[ "$output" == *"FAILED: $MARKER does not exist"* ]] ;;
            sudo) [[ "$output" == *"'sudo -n true' fails"* ]] ;;
            helper) [[ "$output" == *"FAILED: $HELPER is not an executable file"* ]] ;;
            kbd) [[ "$output" == *"has no entry for QEMU's keyboard (1-1575-0)"* ]] ;;
            updates) [[ "$output" == *"UPDATES is not set"* ]] ;;
        esac || { echo "$broken: $output"; false; }
    done
}

@test "10.14 verify.sh fails a kcpassword with auto-login off, and a password left in the conf" {
    printf 'x' > "$KC"
    printf 'GUEST_MACOSX_FB_PASSWORD=hunter2\n' >> "$FBCONF"
    verify security
    [ "$status" -eq 1 ]
    [[ "$output" == *"FAILED: $KC is there with auto-login off"* ]] || false
    [[ "$output" == *"FAILED: $FBCONF still holds the account password"* ]] || false
    [[ "$output" != *hunter2* ]] || false
}

@test "the 10.14 template passes verify.sh the updates it asked for" {
    run grep -F 'environment_vars = ["UPDATES=${var.updates}"]' "$REPO/templates/mojave/mojave.pkr.hcl"
    [ "$status" -eq 0 ]
}
