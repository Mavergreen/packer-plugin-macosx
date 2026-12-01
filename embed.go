// Package macosx is the repository root. It exists to carry files into
// the plugin's binary with go:embed, which cannot reach outside the
// directory of the package that uses it.
package macosx

import "embed"

// UpstreamVersion is this product's own version line, 0.YYYYMMDD, exactly
// as UPSTREAM_VERSION holds it (docs/decisions/0012).
//
//go:embed UPSTREAM_VERSION
var UpstreamVersion string

// Files is the data the plugin carries inside its binary, at the paths
// the repository keeps them under assets/.
//
// pins.Ingredients globs components/*/version to find every component
// pin: naming a second component's version file here is what makes that
// glob find it, since go:embed only carries paths named explicitly below.
//
// assets/firmware/patches/*.patch are also embedded: the firmware build
// applies them from the binary, not from the checkout, so a build can
// run from nothing but the plugin's binary itself.
//
// The microVM's scripts travel in the binary for the same reason: its
// /init (assets/privops/init.sh) and the media build's payloads
// (assets/privops/*.sh) run inside the privops guest, and the
// unattended-install hooks (assets/guest/autoinstall/*) are injected into
// the installer media it assembles.
//
// assets/vagrant/vagrant.pub.rsa and
// assets/vagrant/vagrant-standard-insecure-first-boot-only.key.rsa are
// Vagrant's own published insecure RSA keypair (assets/vagrant/README.md).
// payload.VagrantDefaults uses the public key and payload.VagrantPrivateKey
// reads its matching private key from here, not from disk.
//
//go:embed assets/pins/sources.tsv components/openssh/version assets/firmware/config.plist assets/firmware/snowleopard/config.plist assets/firmware/mojave/config.plist assets/pins/apple-packages.sha256 assets/pins/snowleopard-packages.sha256 assets/guest/firstboot.sh assets/guest/postinstall assets/guest/guest-macosx.firstboot.plist assets/firmware/patches/*.patch assets/privops/*.sh assets/privops/disc/*.sh assets/privops/mojave/*.sh assets/guest/autoinstall/autoinstall.sh assets/guest/autoinstall/minstallconfig.xml assets/guest/autoinstall/OSInstall.collection assets/guest/autoinstall/mojave/autoinstall.sh assets/vagrant/vagrant.pub.rsa assets/vagrant/vagrant-standard-insecure-first-boot-only.key.rsa
var Files embed.FS
