// Command packer-plugin-macosx is the Packer plugin for Mac OS X guests:
// each release's data sources (mavericks-installesd, mavericks-firmware
// and mavericks-media for 10.9; snowleopard-installer, snowleopard-firmware
// and snowleopard-media for 10.6; mojave-installer, mojave-firmware and
// mojave-media for 10.14) and the generic pinned download, which wrap
// this repository's fetch/firmware/media/privops libraries.
//
// It lives under cmd/, not the repository root, because the root is
// itself a Go package (macosx, in embed.go) carrying assets into the
// data sources with go:embed -- go:embed cannot reach outside the
// directory of the package that uses it, and a "package main" at the
// root would make that package unimportable by everything that uses it
// today (internal/fetch, internal/firmware, internal/media, ...).
package main

import (
	"fmt"
	"os"

	"github.com/hashicorp/packer-plugin-sdk/plugin"

	"github.com/Mavergreen/packer-plugin-macosx/datasource/download"
	"github.com/Mavergreen/packer-plugin-macosx/datasource/firmware"
	"github.com/Mavergreen/packer-plugin-macosx/datasource/installesd"
	"github.com/Mavergreen/packer-plugin-macosx/datasource/media"
	"github.com/Mavergreen/packer-plugin-macosx/datasource/mojaveinstaller"
	"github.com/Mavergreen/packer-plugin-macosx/datasource/mojavemedia"
	"github.com/Mavergreen/packer-plugin-macosx/datasource/qmpdir"
	"github.com/Mavergreen/packer-plugin-macosx/datasource/snowleopardinstaller"
	"github.com/Mavergreen/packer-plugin-macosx/datasource/snowleopardmedia"
	fw "github.com/Mavergreen/packer-plugin-macosx/internal/firmware"
	"github.com/Mavergreen/packer-plugin-macosx/version"
)

func main() {
	pps := plugin.NewSet()
	pps.RegisterDatasource("mavericks-installesd", new(installesd.Datasource))
	pps.RegisterDatasource("mavericks-firmware", new(firmware.Datasource))
	pps.RegisterDatasource("mavericks-media", new(media.Datasource))
	pps.RegisterDatasource("mojave-installer", new(mojaveinstaller.Datasource))
	pps.RegisterDatasource("mojave-firmware", &firmware.Datasource{Release: fw.Mojave})
	pps.RegisterDatasource("mojave-media", new(mojavemedia.Datasource))
	pps.RegisterDatasource("snowleopard-installer", new(snowleopardinstaller.Datasource))
	pps.RegisterDatasource("snowleopard-firmware", &firmware.Datasource{Release: fw.SnowLeopard})
	pps.RegisterDatasource("snowleopard-media", new(snowleopardmedia.Datasource))
	// The generic pinned download, not tied to a release.
	pps.RegisterDatasource("download", new(download.Datasource))
	// The owner-only directory the templates' QMP socket is made in (docs/decisions/0040).
	pps.RegisterDatasource("qmp-dir", new(qmpdir.Datasource))
	pps.SetVersion(version.PluginVersion)
	if err := pps.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
}
