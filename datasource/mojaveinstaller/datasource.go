//go:generate packer-sdc mapstructure-to-hcl2 -type Config,DatasourceOutput

// Package mojaveinstaller is the mojave-installer data source: Apple's
// macOS Mojave 10.14.6 full installer, catalogue product 061-26589,
// fetched from Apple's CDN on the user's machine, each file verified
// against its pin, and kept in the store under Apple's own file names
// while the pins are unchanged.
package mojaveinstaller

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/hashicorp/hcl/v2/hcldec"
	"github.com/hashicorp/packer-plugin-sdk/hcl2helper"
	packersdk "github.com/hashicorp/packer-plugin-sdk/packer"
	configHelper "github.com/hashicorp/packer-plugin-sdk/template/config"
	"github.com/zclconf/go-cty/cty"

	"github.com/Mavergreen/packer-plugin-macosx/internal/config"
	"github.com/Mavergreen/packer-plugin-macosx/internal/fetch"
	"github.com/Mavergreen/packer-plugin-macosx/internal/hostcheck"
	"github.com/Mavergreen/packer-plugin-macosx/internal/inputs"
	"github.com/Mavergreen/packer-plugin-macosx/internal/pins"
	"github.com/Mavergreen/packer-plugin-macosx/internal/store"
)

type Config struct {
	// Where fetched files and the store live; packer's cache directory
	// (guest-macosx) when empty.
	CacheDir string `mapstructure:"cache_dir"`
}

type DatasourceOutput struct {
	// The directory holding every installer file, under Apple's names.
	Path string `mapstructure:"path"`
	// The build the installer installs.
	Build string `mapstructure:"build"`
}

// recipe moves when the way the directory is made changes.
const recipe = "1"

// Build is what product 061-26589 installs.
const Build = "18G103"

type Datasource struct {
	config Config
}

var _ packersdk.Datasource = new(Datasource)

func (d *Datasource) ConfigSpec() hcldec.ObjectSpec { return d.config.FlatMapstructure().HCL2Spec() }

func (d *Datasource) Configure(raws ...interface{}) error {
	return configHelper.Decode(&d.config, nil, raws...)
}

func (d *Datasource) OutputSpec() hcldec.ObjectSpec {
	return new(DatasourceOutput).FlatMapstructure().HCL2Spec()
}

var (
	loadRegistry = pins.Embedded
	// hostCheck refuses, before 6.5 GB of Apple's files come down, a host
	// that could never run 10.14 (no SSE4.2 or POPCNT under KVM): the media
	// data source checks it too, but only after this one has fetched.
	hostCheck = hostcheck.CheckFor
	link      = os.Link
)

func logf(format string, a ...any) { log.Printf("mojave-installer: "+format, a...) }

func (d *Datasource) Execute() (cty.Value, error) {
	if err := hostCheck("mojave"); err != nil {
		return cty.NullVal(cty.EmptyObject), err
	}
	reg, err := loadRegistry()
	if err != nil {
		return cty.NullVal(cty.EmptyObject), err
	}
	rows, err := inputs.RepoRows(reg, "installer-mojave", "")
	if err != nil {
		return cty.NullVal(cty.EmptyObject), err
	}
	listing := inputs.Listing(rows, []inputs.Row{{Key: "recipe", Value: recipe}})

	cacheDir := d.config.CacheDir
	if cacheDir == "" {
		if cacheDir, err = packersdk.CachePath("guest-macosx"); err != nil {
			return cty.NullVal(cty.EmptyObject), err
		}
	}
	st := store.Store{Root: cacheDir, Log: logf}
	dir, _, err := st.Get(context.Background(), "mojave-installer", listing, func(ctx context.Context, dir string) error {
		g := &fetch.Getter{Paths: config.Paths{Home: cacheDir}, Log: logf}
		for _, name := range fetch.MojaveInstallerNames() {
			src, err := reg.Lookup(name)
			if err != nil {
				return err
			}
			p, err := g.Get(ctx, fetch.Item{Name: name, URL: src.URL, SHA256: src.SHA256})
			if err != nil {
				return err
			}
			if err := linkOrCopy(p, filepath.Join(dir, filepath.Base(p))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return cty.NullVal(cty.EmptyObject), err
	}
	return hcl2helper.HCL2ValueFromConfig(DatasourceOutput{Path: dir, Build: Build}, d.OutputSpec()), nil
}

// linkOrCopy hard-links src to dst, or copies it where a link cannot be
// made (another filesystem): streamed, since InstallESDDmg.pkg is 6 GB, to
// a temporary name beside dst that is renamed into place only when whole.
func linkOrCopy(src, dst string) (err error) {
	if link(src, dst) == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(out.Name())
		}
	}()
	if _, err = io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err = out.Chmod(0o644); err != nil {
		out.Close()
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	return os.Rename(out.Name(), dst)
}
