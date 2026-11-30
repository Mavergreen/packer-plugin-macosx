# shellcheck shell=sh
# platform: host-agnostic -- runs under busybox in the privops Linux microVM, never on the build host
# 10.14'S MEDIA, READ BACK by a fresh microVM: every file under
# guest-macosx/installer, checksummed, for internal/media to hold against
# the pinned values. Sourced by path, like assets/privops/verify-packages.sh.
d=$GUEST_MACOSX_MNT/guest-macosx/installer
if [ ! -d "$d" ]; then
    echo "no installer directory on the media at $d"
    exit 1
fi
n=0
cd "$d" || exit 1
for f in *; do
    [ -f "$f" ] || continue
    echo "GUEST-MACOSX-SUM-MOJAVE $($B sha256sum "$f")"
    n=$((n + 1))
done
echo "checksummed $n files in guest-macosx/installer"
[ "$n" -gt 0 ] || exit 1
