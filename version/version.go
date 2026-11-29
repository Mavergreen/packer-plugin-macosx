// Package version carries the plugin's own version. Version is "0.0.0"
// in a plain go build, and <line>.999999 in bin/dev-install.sh's, the
// line being UPSTREAM_VERSION's 0.YYYYMMDD, still -dev: no release's N, so
// Packer never runs a release in its place, and within the templates'
// constraint (docs/decisions/0012); .goreleaser.yml's release build sets
// both vars with -ldflags, from the release tag ({{ .Version }}, the
// v<line>.<N> that release-version.sh derives from INGREDIENTS.md's
// "- counter UPSTREAM_VERSION"), never from UPSTREAM_VERSION directly --
// there is no N (the release count on that line) to read outside the tags.
package version

import "github.com/hashicorp/packer-plugin-sdk/version"

var (
	Version           = "0.0.0"
	VersionPrerelease = "dev"
	PluginVersion     = version.NewPluginVersion(Version, VersionPrerelease, "")
)
