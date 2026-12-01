#!/bin/sh
# platform: macOS-only -- runs in the guest over SSH, never on the build host
# Guest-side: what the 10.14 guest is, printed into the build's log, and
# then judged. The template runs this over SSH as the build's own user,
# after firstboot-wait.sh, as `sh verify.sh` -- 10.14's /bin/sh, its bash
# 3.2 in POSIX mode -- so it is POSIX sh throughout (bin/bash32-check.sh
# covers it too). templates/mavericks/verify.sh is its 10.9 twin; this
# one asks only what 10.14 is known to need (docs/decisions/0049).
#
# WHAT IT REQUIRES. After printing everything, it exits non-zero -- which
# fails the build before a broken guest is packaged as a box -- unless
# every one of these holds, and it names each one that does not:
#
#   - `sw_vers -productVersion` is 10.14.6, and its build is 18G9323 with
#     updates=security (Security Update 2021-005), 18G103 with none;
#   - /private/var/db/.guest-macosx-firstboot/.done exists: the first-boot
#     payload finished (it writes the marker last);
#   - `sudo -n true` succeeds: passwordless sudo, which the template's
#     shutdown_command and the box's halt trigger both need;
#   - /usr/local/sbin/guest-macosx-shutdown is an executable file: the
#     shutdown_command and the restart into the update go through it;
#   - the auto-login, kcpassword and firstboot.conf rules 10.9's verify.sh
#     states, which hold trivially in a build that sets no password;
#   - with updates=security, the update's receipt is there, and the first
#     boot's log says it restarted into the updated system: the build's
#     provisioners then ran on 18G9323, not on the boot that installed it;
#   - the first boot's log says it wrote the account's Setup Assistant
#     keys ("setup assistant: 7 keys written"), and never that it could
#     not: without them a GUI login meets iCloud, Siri and Appearance;
#   - /Library/Preferences/com.apple.keyboardtype.plist has an entry for
#     QEMU's usb-kbd ("1-1575-0") (docs/decisions/0035).
#
# UPDATES is the template's updates variable, passed in by the
# provisioner's environment_vars. Unset or unknown is a failure.

# GUEST_MACOSX_VERIFY_* are test seams (tests/template_verify.bats), never
# set by the template.
MARKER=${GUEST_MACOSX_VERIFY_MARKER:-/private/var/db/.guest-macosx-firstboot/.done}
HELPER=${GUEST_MACOSX_VERIFY_HELPER:-/usr/local/sbin/guest-macosx-shutdown}
POSTLOG=${GUEST_MACOSX_VERIFY_POSTLOG:-/private/var/db/.guest-macosx-firstboot/postinstall.log}
KCPASSWORD_FILE=${GUEST_MACOSX_VERIFY_KCPASSWORD:-/private/etc/kcpassword}
FBLOG=${GUEST_MACOSX_VERIFY_FBLOG:-/private/var/log/guest-macosx-firstboot.log}
FBCONF=${GUEST_MACOSX_VERIFY_CONF:-/private/var/db/.guest-macosx-firstboot/firstboot.conf}
SECUPD_RECEIPT=com.apple.pkg.update.os.SecUpd2021-005Mojave.18G9323

sw_vers
echo "hostname=$(hostname)"
echo "id=$(id)"
echo "hw=$(sysctl -n hw.model) $(sysctl -n hw.ncpu)cpu $(sysctl -n hw.memsize)"
echo "cpubrand=$(sysctl -n machdep.cpu.brand_string)"
echo "cpufeatures=$(sysctl -n machdep.cpu.features)"
echo "cpuleaf7=$(sysctl -n machdep.cpu.leaf7_features 2>/dev/null)"
echo "sha256-64MiB=$(dd if=/dev/zero bs=1m count=64 2>/dev/null | openssl dgst -sha256)"
echo "updatepkgs=$(pkgutil --pkgs 2>/dev/null | grep -iE "^com\.apple\.pkg\.update" | xargs echo)"
echo "sshd=$(launchctl list | grep -c com.openssh.sshd) job(s)"
echo "ssh=$(ssh -V 2>&1)"
echo "setupdone=$([ -e /var/db/.AppleSetupDone ] && echo yes || echo no)"
echo "firstboot-daemon=$([ -e /Library/LaunchDaemons/guest-macosx.firstboot.plist ] && echo STILL-THERE || echo removed)"
echo "firstboot-ran=$(cat "$MARKER" 2>&1)"
echo "postinstall-daemon=$(grep '^LaunchDaemon' "$POSTLOG" 2>&1 | xargs echo)"
autologin=$(defaults read /Library/Preferences/com.apple.loginwindow autoLoginUser 2>/dev/null)
echo "autologin=${autologin:-off}"
style=$(defaults read -g AppleInterfaceStyle 2>/dev/null)
echo "appearance=${style:-Light}"
echo "diskbus=$(diskutil info disk0 2>/dev/null | grep -i Protocol | sed -e "s/.*: *//")"
echo "sip=$(csrutil status 2>&1)"

# --- the verdict -------------------------------------------------------------

failures=0
fail() {
    echo "verify: FAILED: $*" >&2
    failures=$((failures + 1))
}

me=$(id -un 2>/dev/null)

version=$(sw_vers -productVersion 2>/dev/null)
build=$(sw_vers -buildVersion 2>/dev/null)
want_build=18G9323
[ "${UPDATES:-}" = none ] && want_build=18G103
if [ "$version" != "10.14.6" ] || [ "$build" != "$want_build" ]; then
    fail "sw_vers is '$version' ($build), not 10.14.6 ($want_build): this is not the OS" \
        "the template installs with updates=${UPDATES:-(unset)}"
fi

if [ -e "$MARKER" ] || sudo -n test -e "$MARKER" 2>/dev/null; then
    :
else
    fail "$MARKER does not exist: the first-boot payload never finished" \
        "(its log is $FBLOG in the guest)"
fi

if ! sudo -n true 2>/dev/null; then
    fail "'sudo -n true' fails for $me: no passwordless sudo, so the" \
        "shutdown_command cannot run (the first boot writes /etc/sudoers.d/$me;" \
        "see $FBLOG in the guest)"
fi

if [ ! -x "$HELPER" ] || [ ! -f "$HELPER" ]; then
    fail "$HELPER is not an executable file: the shutdown_command and the restart" \
        "into the update go through it (the first boot writes it, see $FBLOG)"
fi

# has <fixed string> <file>: grep -qF, through sudo when the file is root's.
has() {
    grep -qF -- "$1" "$2" 2>/dev/null || sudo -n grep -qF -- "$1" "$2" 2>/dev/null
}

if [ -n "$autologin" ]; then
    if [ ! -s "$KCPASSWORD_FILE" ]; then
        fail "autoLoginUser is $autologin but $KCPASSWORD_FILE is missing or empty:" \
            "loginwindow then fails at every boot and the login window stays"
    elif ! has "dscl . -authonly: verified" "$FBLOG" ||
        ! has "auto-login: on: $autologin's password" "$FBLOG"; then
        fail "autoLoginUser is $autologin and $KCPASSWORD_FILE is there, but $FBLOG" \
            "does not say the first boot verified a password and wrote kcpassword from it"
    fi
elif [ -e "$KCPASSWORD_FILE" ]; then
    fail "$KCPASSWORD_FILE is there with auto-login off: a password, obfuscated but not" \
        "encrypted, that nothing uses (the first boot removes it, see $FBLOG)"
fi

if has "GUEST_MACOSX_FB_PASSWORD=" "$FBCONF"; then
    fail "$FBCONF still holds the account password in plain text: the first boot" \
        "removes it once auto-login is done (see $FBLOG in the guest)"
fi

case ${UPDATES:-} in
    none)
        ;;
    security)
        if ! pkgutil --pkgs 2>/dev/null | grep -qxF "$SECUPD_RECEIPT"; then
            fail "updates=$UPDATES, but pkgutil --pkgs has no $SECUPD_RECEIPT receipt:" \
                "Security Update 2021-005 did not install (see $FBLOG in the guest)"
        fi
        if ! has "restarting into the updated system:" "$FBLOG"; then
            fail "updates=$UPDATES, but $FBLOG never says the first boot restarted into the" \
                "updated system: the build's provisioners ran on the boot that installed it"
        fi
        ;;
    '')
        fail "UPDATES is not set: the template's verify.sh provisioner must pass" \
            "environment_vars = [\"UPDATES=\${var.updates}\"], so this can tell which" \
            "updates to expect"
        ;;
    *)
        fail "UPDATES is '$UPDATES', not one of none, security"
        ;;
esac

if has "setup assistant: COULD NOT write" "$FBLOG"; then
    fail "$FBLOG says the first boot could not write every Setup Assistant key: a GUI" \
        "login meets those panes"
elif ! has "setup assistant: 7 keys written" "$FBLOG"; then
    fail "$FBLOG never says the first boot wrote the account's Setup Assistant keys:" \
        "a GUI login meets iCloud, Siri, Data & Privacy, Appearance and True Tone"
fi

KEYBOARDTYPE_DOMAIN=/Library/Preferences/com.apple.keyboardtype
QEMU_KEYBOARD_TYPE_KEY=1-1575-0
kbd_type=$(defaults read "$KEYBOARDTYPE_DOMAIN" keyboardtype 2>/dev/null |
    sed -n "s/^[[:space:]]*\"\{0,1\}$QEMU_KEYBOARD_TYPE_KEY\"\{0,1\}[[:space:]]*=[[:space:]]*\([^;]*\);.*/\1/p")
echo "keyboardtype=${kbd_type:-none}"
if [ -z "$kbd_type" ]; then
    fail "$KEYBOARDTYPE_DOMAIN has no entry for QEMU's keyboard ($QEMU_KEYBOARD_TYPE_KEY):" \
        "Keyboard Setup Assistant opens for it (docs/decisions/0035; the first boot writes it," \
        "see $FBLOG)"
fi

if [ "$failures" -gt 0 ]; then
    echo "verify: $failures check(s) failed; this guest will not be packaged as a box" >&2
    exit 1
fi
echo "verify: ok: 10.14.6 ($build), first boot finished, passwordless sudo for $me, guest-macosx-shutdown, Setup Assistant keys, keyboard type $kbd_type, updates=$UPDATES as asked"
