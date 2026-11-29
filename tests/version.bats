#!/usr/bin/env bats
# platform: host-agnostic
#
# The version scheme: YYYYMMDD.N, the family's self-upstream shape, tagged
# v0.YYYYMMDD.N, the semver Packer resolves plugins by. INGREDIENTS.md
# declares it as shipyard's counter scheme on UPSTREAM_VERSION, whose line
# 1 is the counter's MAJOR.MINOR, 0.YYYYMMDD; release-version.sh derives
# every release's tag from it. See docs/decisions/0012-version-scheme.md.

setup() {
    REPO="$(cd "$BATS_TEST_DIRNAME/.." && pwd)"
}

@test "INGREDIENTS.md declares one versioning scheme: a counter on UPSTREAM_VERSION" {
    run bash -c "sed -n '/^## Versioning/,/^## /p' '$REPO/INGREDIENTS.md' | grep '^- '"
    [ "$output" = "- counter UPSTREAM_VERSION" ]
}

@test "UPSTREAM_VERSION's first line is the version line, 0.YYYYMMDD, the counter's MAJOR.MINOR" {
    run sed -n 1p "$REPO/UPSTREAM_VERSION"
    [[ "$output" =~ ^0\.[0-9]{8}$ ]] || false
    run wc -l < "$REPO/UPSTREAM_VERSION"
    [ "$output" -eq 1 ]
}

@test "release-version.sh gives this line's next N, counted numerically, other lines ignored" {
    d="$BATS_TEST_TMPDIR/vt"
    mkdir -p "$d"
    cp "$REPO/UPSTREAM_VERSION" "$d/"
    sed -n '/^## Versioning/,/^## /p' "$REPO/INGREDIENTS.md" | sed '$d' > "$d/INGREDIENTS.md"
    git -C "$d" init -q
    git -C "$d" add -A
    git -C "$d" -c user.email=t@example.invalid -c user.name=t -c commit.gpgsign=false commit -qm first
    line=$(sed -n 1p "$REPO/UPSTREAM_VERSION")
    run sh -c 'sh "$1/release-version.sh" --product packer-plugin-macosx --root "$2" 2>/dev/null' _ "$SHIPYARD_SCRIPTS" "$d"
    [ "$status" -eq 0 ]
    [ "$output" = "v$line.1" ]
    for t in "v$line.2" "v$line.10" "v0.20000101.50" "v$line.x"; do git -C "$d" tag "$t"; done
    run sh -c 'sh "$1/release-version.sh" --product packer-plugin-macosx --root "$2" 2>/dev/null' _ "$SHIPYARD_SCRIPTS" "$d"
    [ "$status" -eq 0 ]
    [ "$output" = "v$line.11" ]
}

@test "VERSION is a build product and is not committed" {
    # Family-conventions check 7. A committed VERSION drifts from the tags.
    run git -C "$REPO" ls-files VERSION
    [ -z "$output" ]
    run grep -c '^/VERSION$' "$REPO/.gitignore"
    [ "$output" = "1" ]
}

@test "no script derives a version but shipyard's release-version.sh" {
    [ ! -e "$REPO/build/version.sh" ]
    run grep -rlE '(^|[^-[:alnum:]_])version\.sh' "$REPO/.github/workflows" "$REPO/bin"
    [ "$status" -eq 1 ]
}

@test "each template takes its plugin from this version line" {
    # Templates ship with the plugin release they came with: a template
    # pinned to another line would refuse its own release, or take an
    # incompatible one.
    line=$(sed -n 1p "$REPO/UPSTREAM_VERSION" | tr -d '[:space:]')
    for t in $(grep -l required_plugins "$REPO"/templates/*/*.pkr.hcl); do
        grep -q "version = \"~> $line.1\"" "$t" || { echo "$t: not pinned to ~> $line.1"; return 1; }
    done
}
