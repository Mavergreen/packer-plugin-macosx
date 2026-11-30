#!/bin/sh
# platform: host-agnostic -- runs on the build host, as a shell-local provisioner
# box-vagrantfile.sh <base-vagrantfile> <out>: the layer's box Vagrantfile, which is the base box's
# with its one '# guest-macosx-capabilities: ' line given outbound-tls, the capability Aqua
# Transport adds (docs/decisions/0050). Any other base line is refused: none (a base box built
# before capabilities; rebuild it), two, or one that already names outbound-tls. <out> appears only
# when it is whole.
set -eu
[ $# -eq 2 ] || { echo "usage: box-vagrantfile.sh <base-vagrantfile> <out>" >&2; exit 2; }
in=$1 out=$2
LINE='# guest-macosx-capabilities: '
n=$(grep -c "^$LINE" "$in" || true)
case $n in
    1) ;;
    0) echo "box-vagrantfile.sh: $in has no '$LINE' line: a base box built before capabilities; rebuild it" >&2; exit 1 ;;
    *) echo "box-vagrantfile.sh: $in has $n '$LINE' lines, want 1" >&2; exit 1 ;;
esac
if grep "^$LINE" "$in" | grep -Eq ' outbound-tls( |$)'; then
    echo "box-vagrantfile.sh: $in's '$LINE' line already names outbound-tls" >&2
    exit 1
fi
rm -f "$out"
sed -e "s/^\\($LINE.*\\)\$/\\1 outbound-tls/" "$in" > "$out.tmp"
mv "$out.tmp" "$out"
