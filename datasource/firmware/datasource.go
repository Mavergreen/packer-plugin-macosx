// Package firmware is the mavericks-firmware data source: OVMF and the
// OpenCore EFI image, built once from pinned source -- in a persistent
// firmware workspace under the shared cache, or, when that path is too
// long for EDK II, in a per-user workspace -- and reused from
// internal/store on every later Execute whose listing (the pinned
// sources, the patches, the compiler, the smbios model and the debug
// switch) hasn't changed.
package firmware

//go:generate packer-sdc mapstructure-to-hcl2 -type Config,DatasourceOutput -output datasource.hcl2spec.go

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hashicorp/hcl/v2/hcldec"
	"github.com/hashicorp/packer-plugin-sdk/hcl2helper"
	packersdk "github.com/hashicorp/packer-plugin-sdk/packer"
	configHelper "github.com/hashicorp/packer-plugin-sdk/template/config"
	"github.com/zclconf/go-cty/cty"

	"github.com/Mavergreen/packer-plugin-macosx/internal/config"
	"github.com/Mavergreen/packer-plugin-macosx/internal/fetch"
	"github.com/Mavergreen/packer-plugin-macosx/internal/firmware"
	"github.com/Mavergreen/packer-plugin-macosx/internal/inputs"
	"github.com/Mavergreen/packer-plugin-macosx/internal/lock"
	"github.com/Mavergreen/packer-plugin-macosx/internal/pins"
	"github.com/Mavergreen/packer-plugin-macosx/internal/proc"
	"github.com/Mavergreen/packer-plugin-macosx/internal/store"
)

// Config is mavericks-firmware's HCL configuration.
type Config struct {
	// SMBIOS is the guest's SMBIOS model (SystemProductName); "" means
	// firmware.DefaultSMBIOS. Refused, at Configure time, when
	// firmware.SMBIOSWellformed says it cannot go into config.plist.
	SMBIOS string `mapstructure:"smbios"`
	// Debug turns on OpenCore's and the kernel's three debug settings
	// (firmware.DebugSettings: AppleDebug, a DisplayLevel with
	// DEBUG_INFO, and debug=0x100 in boot-args), for diagnosing a boot.
	// Off by default: the image then ships assets/firmware/config.plist
	// as it is.
	Debug bool `mapstructure:"debug"`
	// Ccache compiles the firmware through ccache, if it is installed
	// (off by default: firmware.CcacheDefault).
	Ccache bool `mapstructure:"ccache"`
	// Compiler treats the host compiler as "NAME VERSION" for the
	// firmware's range check, instead of asking the real compiler.
	// "" asks the real compiler.
	Compiler string `mapstructure:"compiler"`
	// CacheDir names where the built store -- and, under it, the shared
	// download cache and the firmware build workspace -- live. ""
	// means packer.CachePath("guest-macosx"). A CacheDir too long for
	// EDK II's debug-symbol paths builds in a per-user workspace instead
	// (buildWorkspace).
	CacheDir string `mapstructure:"cache_dir"`
}

// DatasourceOutput is Execute's result: the three files a firmware build
// ships, and the SHA256SUMS naming all three. (The entry also holds
// OVMF.fd, the combined image, which nothing downstream reads.)
type DatasourceOutput struct {
	OVMFCode      string `mapstructure:"ovmf_code"`
	OVMFVars      string `mapstructure:"ovmf_vars"`
	OpenCoreImage string `mapstructure:"opencore_image"`
	SHA256Sums    string `mapstructure:"sha256sums"`
}

// recipe is a row in every listing, standing for the Go that shapes this
// data source's output and that no other row names: internal/firmware
// (the builder, efi.go's EFI image and serial seed, smbios.go's and
// debug.go's config.plist edits), internal/diskimg's FAT and GPT
// writers, and make below (which files the entry holds, and how). Bump
// its number whenever that code changes what an entry holds, so users'
// cached firmware from an older plugin is rebuilt rather than reused.
// The goldens part is the digest of that code's goldens (recipe_test.go's
// recipeGoldens), and TestRecipePinsTheGoldens fails when they change
// and this does not.
const recipe = "7 goldens:77daf461416ecf61"

// Datasource is a release's firmware data source: mavericks-firmware
// when Release is zero, snowleopard-firmware with firmware.SnowLeopard.
type Datasource struct {
	Release firmware.Release
	config  Config
}

// rel is the release this data source builds for: Mavericks unless
// Release says otherwise.
func (d *Datasource) rel() firmware.Release {
	if d.Release.Name == "" {
		return firmware.Mavericks
	}
	return d.Release
}

var _ packersdk.Datasource = new(Datasource)

func (d *Datasource) ConfigSpec() hcldec.ObjectSpec {
	return d.config.FlatMapstructure().HCL2Spec()
}

func (d *Datasource) Configure(raws ...interface{}) error {
	if err := configHelper.Decode(&d.config, nil, raws...); err != nil {
		return err
	}
	if d.config.SMBIOS == "" {
		d.config.SMBIOS = d.rel().DefaultSMBIOS
	}
	if !firmware.SMBIOSWellformed(d.config.SMBIOS) {
		return fmt.Errorf("smbios %q is not a usable SMBIOS model identifier (letters, digits, comma, dot, dash, underscore; 64 at most)", d.config.SMBIOS)
	}
	return nil
}

func (d *Datasource) OutputSpec() hcldec.ObjectSpec {
	return new(DatasourceOutput).FlatMapstructure().HCL2Spec()
}

// dedupeRows is rows with every repeat of an identical (Key, Value) pair
// dropped, keeping the first: inputs.Listing sorts anyway, so only
// whether a row is there at all -- not which occurrence -- can affect
// the digest.
func dedupeRows(rows []inputs.Row) []inputs.Row {
	seen := make(map[inputs.Row]bool, len(rows))
	out := make([]inputs.Row, 0, len(rows))
	for _, r := range rows {
		if seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	return out
}

// loadRegistry is a test seam: production always reads the registry this
// binary was built with.
var loadRegistry = pins.Embedded

// buildFirmware is what make asks of firmware itself: build OpenCore,
// OVMF, the kexts and the EFI image into b's workspace (b.Paths), from
// in, shipping model's config.plist with the debug settings on or off
// as debug says. A test replaces this var with a fake that writes known
// bytes at b.Paths.Firmware()'s three files and b.Paths.OpenCoreImage(),
// so no test runs a real EDK II build.
var buildFirmware = func(ctx context.Context, b *firmware.Builder, in firmware.Inputs, rel firmware.Release, model string, debug bool) error {
	if _, err := b.OpenCore(ctx, in); err != nil {
		return fmt.Errorf("opencore: %w", err)
	}
	if _, err := b.OVMF(ctx); err != nil {
		return fmt.Errorf("ovmf: %w", err)
	}
	if _, err := b.Kexts(ctx, in); err != nil {
		return fmt.Errorf("kexts: %w", err)
	}
	if _, err := b.EFIImage(ctx, rel, model, debug); err != nil {
		return fmt.Errorf("efi image: %w", err)
	}
	return nil
}

// listing is the store's key: the boot stack's pins and patches, the
// compiler, the release's EFI inputs (its own config.plist among them),
// the model and debug settings, and the recipe. A release other than
// Mavericks also names itself, so two releases never share an entry;
// Mavericks names none, so the entries it made before there were two
// releases stay valid.
func (d *Datasource) listing(reg *pins.Registry, compiler string) ([]string, error) {
	efi := "efi"
	if d.rel().Name != firmware.Mavericks.Name {
		efi = "efi-" + d.rel().Name
	}
	var repo []inputs.Row
	for _, part := range []string{"opencore", "ovmf", efi} {
		rows, err := inputs.RepoRows(reg, part, compiler)
		if err != nil {
			return nil, err
		}
		repo = append(repo, rows...)
	}
	extras := []inputs.Row{
		{Key: "smbios", Value: d.config.SMBIOS},
		{Key: "debug", Value: strconv.FormatBool(d.config.Debug)},
		{Key: "recipe", Value: recipe},
	}
	if d.rel().Name != firmware.Mavericks.Name {
		extras = append(extras, inputs.Row{Key: "release", Value: d.rel().Name})
	}
	// opencore and ovmf share the boot-stack pins, the patch rows, the
	// compiler and build-options rows: deduped so the listing (and its
	// digest) does not carry the same row twice.
	return inputs.Listing(dedupeRows(repo), extras), nil
}

// logf reaches Packer's log (PACKER_LOG=1): a data source gets no UI, and
// nothing here may print to stdout, which the plugin's RPC owns.
func logf(format string, a ...any) { log.Printf("guest-macosx-firmware: "+format, a...) }

func (d *Datasource) Execute() (cty.Value, error) {
	ctx := context.Background()

	reg, err := loadRegistry()
	if err != nil {
		return cty.NullVal(cty.EmptyObject), err
	}

	tc := firmware.Toolchain{Runner: proc.Exec{}, GCCBin: os.Getenv("GCC_BIN"), Override: d.config.Compiler}
	compiler := tc.CompilerLine(ctx)

	listing, err := d.listing(reg, compiler)
	if err != nil {
		return cty.NullVal(cty.EmptyObject), err
	}

	cacheDir := d.config.CacheDir
	if cacheDir == "" {
		if cacheDir, err = packersdk.CachePath("guest-macosx"); err != nil {
			return cty.NullVal(cty.EmptyObject), err
		}
	}

	st := store.Store{Root: cacheDir, Log: logf}
	dir, _, err := st.Get(ctx, "firmware", listing, func(ctx context.Context, dir string) error {
		return d.make(ctx, cacheDir, reg, tc, dir)
	})
	if err != nil {
		return cty.NullVal(cty.EmptyObject), err
	}

	// A fresh build just wrote dir/SHA256SUMS itself, but a cache hit
	// reuses a directory this process did not just write: the store's
	// own "complete" marker says the make finished, not that nothing has
	// touched the pflash images or opencore.img since. Checked on every
	// Execute, fresh build or cache hit alike, before anything
	// downstream trusts them.
	if err := firmware.VerifyShipped(dir); err != nil {
		return cty.NullVal(cty.EmptyObject), err
	}

	output := DatasourceOutput{
		OVMFCode:      filepath.Join(dir, "OVMF_CODE.fd"),
		OVMFVars:      filepath.Join(dir, "OVMF_VARS.fd"),
		OpenCoreImage: filepath.Join(dir, "opencore.img"),
		SHA256Sums:    filepath.Join(dir, "SHA256SUMS"),
	}
	return hcl2helper.HCL2ValueFromConfig(output, d.OutputSpec()), nil
}

// make is store.Get's make: it fetches every pinned firmware source
// through the Getter into the shared cache, builds OpenCore, OVMF, the
// kexts and the EFI image in a workspace (buildWorkspace), then links
// the OVMF images and opencore.img into dir and writes dir/SHA256SUMS
// for the three it ships (firmware.ShippedFiles).
//
// The workspace is normally <cacheDir>/firmware-build, persistent and
// warm across store keys, so a listing change -- another smbios, say --
// rebuilds nothing that is still pinned the same. It is shared by every
// store key (it is not itself part of the digest), so two Executes whose
// listings differ -- another smbios, compiler or ccache -- could
// otherwise build in it at once and corrupt each other's tree:
// store.Get's own lock only serializes same-listing callers. make takes
// its own lock on the workspace, held for all of make, so a second build
// refuses rather than races, naming the holder, exactly as
// internal/store's own lock does for a repeated key. The lock is held
// even when the build goes to the per-user workspace instead, whose own
// lock buildWorkspace takes as well.
func (d *Datasource) make(ctx context.Context, cacheDir string, reg *pins.Registry, tc firmware.Toolchain, dir string) (err error) {
	l, err := lock.Acquire(filepath.Join(cacheDir, "firmware-build.lock"), 0)
	if err != nil {
		return err
	}
	defer func() {
		if rerr := l.Release(); err == nil {
			err = rerr
		}
	}()

	workspace, release, err := d.buildWorkspace(cacheDir)
	if err != nil {
		return err
	}
	defer func() {
		if rerr := release(); err == nil {
			err = rerr
		}
	}()

	g := &fetch.Getter{Paths: config.Paths{Home: cacheDir}, Log: logf}
	in := firmware.Inputs{}
	for _, n := range firmware.SourceNames() {
		p, err := g.Pinned(ctx, reg, n)
		if err != nil {
			return err
		}
		in[n] = p
	}

	b := &firmware.Builder{
		Paths:     workspace,
		Registry:  reg,
		Runner:    proc.Exec{},
		Toolchain: tc,
		Ccache:    d.config.Ccache,
		Env:       os.Environ(),
		Log:       logf,
	}
	if err := buildFirmware(ctx, b, in, d.rel(), d.config.SMBIOS, d.config.Debug); err != nil {
		return err
	}

	for _, n := range firmware.OVMFFiles {
		if err := linkOrCopy(filepath.Join(workspace.Firmware(), n), filepath.Join(dir, n)); err != nil {
			return err
		}
	}
	if err := linkOrCopy(workspace.OpenCoreImage(), filepath.Join(dir, "opencore.img")); err != nil {
		return err
	}
	return firmware.WriteSums(dir, firmware.ShippedFiles)
}

// buildTargets are the builds whose debug-symbol paths bound the
// workspace's length (firmware.CheckBuildPath).
var buildTargets = []string{"opencore", "ovmf"}

// tempWorkspaceFallbacks are where buildWorkspace looks for a short
// enough per-user workspace after os.TempDir(), in order. A variable so a
// test can make every location too long.
var tempWorkspaceFallbacks = []string{"/tmp"}

// getuid is os.Getuid, a variable so a test can ask for a workspace it
// does not own.
var getuid = os.Getuid

// checkBuildPath is firmware.CheckBuildPath, a variable so a test can
// fail it some other way than "too long".
var checkBuildPath = firmware.CheckBuildPath

// afterWorkspaceOpen and afterWorkspaceLock are test seams, no-ops in a
// build: a test swaps the workspace there, between a check and its use.
// afterWorkspaceList, likewise, is where a test removes an entry of the
// workspace between freshenWorkspace's listing and its walk.
var (
	afterWorkspaceOpen = func(home string) {}
	afterWorkspaceLock = func(home string) {}
	afterWorkspaceList = func(home string) {}
)

// workspaceLock is the lock's name inside a workspace that is not under
// a cacheDir of its own.
const workspaceLock = "firmware-build.lock"

// workspaceUsedStamp, in a per-user workspace, is touched by every build
// that uses it.
const workspaceUsedStamp = ".guest-macosx-used"

// staleWorkspaceAge is how long a per-user workspace may go unused and
// still be built in warm. The OS cleans its temp directories by age, a
// file at a time -- macOS's daily periodic job removes files in /tmp not
// accessed for 3 days, systemd-tmpfiles commonly 10 days -- and can leave
// a tree whose markers say it is complete with files gone under them.
// Each build refreshes every file's access time, so a workspace used
// within this age has lost nothing; one older starts cold.
const staleWorkspaceAge = 48 * time.Hour

// buildWorkspace is where make builds, and what to release afterwards,
// decided before anything is fetched or unpacked: EDK II refuses a
// debug-symbol path over firmware.DebugPathLimit only after minutes of
// compiling.
//
// <cacheDir>/firmware-build when CheckBuildPath allows it for both
// targets. Otherwise -- a long cache_dir, PACKER_CACHE_DIR or home
// directory -- <base>/gmfw-<uid>, for the first base, os.TempDir() then
// each of tempWorkspaceFallbacks, that is safe (safeBase) and that
// CheckBuildPath allows. Either way the workspace is kept, warm for the
// next build: one per user, at one path, so a rebuild of the same pins
// gives the same bytes (docs/decisions/0004). The per-user workspace is
// in a shared directory, so userWorkspace makes or vets it, and it is
// locked as the cacheDir is (make holds both): two of one user's
// cache_dirs cannot build in it at once. The check is on an open
// descriptor but the build uses the path; what makes that hold is the
// base, in which no one else can rename or replace gmfw-<uid>. The vet
// is repeated under the lock all the same. The download cache and the
// store stay in cacheDir, and nothing in the listing, the digest or the
// store records which workspace built an entry. With no location left,
// the refusal names each one tried, and why it was passed over.
func (d *Datasource) buildWorkspace(cacheDir string) (config.Paths, func() error, error) {
	workspace := config.Paths{Home: filepath.Join(cacheDir, "firmware-build")}
	cacheErr := checkBuildPaths(workspace)
	if cacheErr == nil {
		return workspace, func() error { return nil }, nil
	}
	if !errors.Is(cacheErr, firmware.ErrBuildPathTooLong) {
		return config.Paths{}, nil, cacheErr
	}

	var tried []string
	for _, base := range tempRoots() {
		if why := safeBase(base); why != "" {
			tried = append(tried, fmt.Sprintf("%s (%s)", base, why))
			continue
		}
		home := filepath.Join(base, fmt.Sprintf("gmfw-%d", getuid()))
		user := config.Paths{Home: home}
		// An entry already there is judged as itself before its length:
		// the length check follows a symlink, and someone else's symlink
		// to a long path must not read as "too long".
		if _, err := os.Lstat(home); err == nil {
			if err := userWorkspace(home); err != nil {
				return config.Paths{}, nil, err
			}
		}
		if err := checkBuildPaths(user); err != nil {
			if !errors.Is(err, firmware.ErrBuildPathTooLong) {
				return config.Paths{}, nil, err
			}
			tried = append(tried, base+" (too long)")
			continue
		}
		if err := userWorkspace(home); err != nil {
			return config.Paths{}, nil, err
		}
		l, err := lock.Acquire(filepath.Join(home, workspaceLock), 0)
		if err != nil {
			return config.Paths{}, nil, err
		}
		afterWorkspaceLock(home)
		// Vetted again under the lock: what was checked is what is used.
		if err := userWorkspace(home); err != nil {
			return config.Paths{}, nil, errors.Join(err, l.Release())
		}
		if err := freshenWorkspace(home); err != nil {
			return config.Paths{}, nil, errors.Join(err, l.Release())
		}
		logf("%s/firmware-build is too long a path for EDK II's debug-symbol limit, so this build is in the per-user workspace %s", cacheDir, home)
		return user, l.Release, nil
	}
	return config.Paths{}, nil, fmt.Errorf("%w -- for %s-firmware, that means a shorter cache_dir (or PACKER_CACHE_DIR, which packer.CachePath honors, since cache_dir defaults to it), or a short, private TMPDIR: a per-user workspace was tried under %s, and none could be used",
		cacheErr, d.rel().Name, strings.Join(tried, " and "))
}

// safeBase is why base cannot hold a per-user workspace, or "" if it
// can: it must be a directory (symlinks followed, as macOS's /tmp is
// one) owned by root or this user, in which no one else can rename an
// entry -- sticky, as /tmp is, or writable by its owner alone.
func safeBase(base string) string {
	fi, err := os.Stat(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "it does not exist"
		}
		return err.Error()
	}
	if !fi.IsDir() {
		return "it is not a directory"
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "its owner cannot be read"
	}
	if st.Uid != 0 && int(st.Uid) != getuid() {
		return fmt.Sprintf("owned by uid %d", st.Uid)
	}
	if fi.Mode().Perm()&0o022 != 0 && fi.Mode()&fs.ModeSticky == 0 {
		return "writable by group or others and not sticky"
	}
	return ""
}

// userWorkspace makes home, mode 0700, or accepts it as it is only if it
// is a real directory -- not a symlink -- owned by this user, mode 0700:
// in a shared directory (/tmp) anything else may be someone else's, put
// there for this build to write into or through. It is opened
// O_NOFOLLOW and the open directory is the one judged, and the path is
// then required to name that same directory.
func userWorkspace(home string) error {
	if err := os.Mkdir(home, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	refuse := func(why string) error {
		return fmt.Errorf("refusing the per-user firmware workspace %s: %s; it must be a directory, not a symlink, owned by uid %d, mode 0700 -- remove it if it is yours; otherwise set TMPDIR to a short private directory (it must itself be short: Packer's plugin socket lives there too)", home, why, getuid())
	}
	fd, err := syscall.Open(home, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		if fi, lerr := os.Lstat(home); lerr == nil {
			switch {
			case fi.Mode()&fs.ModeSymlink != 0:
				return refuse("it is a symlink")
			case !fi.IsDir():
				return refuse("it is not a directory")
			}
		}
		return refuse(err.Error())
	}
	f := os.NewFile(uintptr(fd), home)
	defer f.Close()
	afterWorkspaceOpen(home)
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	st, ok := opened.Sys().(*syscall.Stat_t)
	if !ok {
		return refuse("its owner cannot be read")
	}
	if int(st.Uid) != getuid() {
		return refuse(fmt.Sprintf("it is owned by uid %d", st.Uid))
	}
	if perm := opened.Mode().Perm(); perm != 0o700 {
		return refuse(fmt.Sprintf("its mode is %#o", perm))
	}
	named, err := os.Lstat(home)
	if err != nil {
		return err
	}
	if !os.SameFile(opened, named) {
		return refuse("it changed while it was checked")
	}
	return nil
}

// freshenWorkspace keeps a per-user workspace's warm tree whole against
// the OS's temp cleaner (staleWorkspaceAge): one unused for longer is
// emptied so the build starts cold; one used since has every file's
// access time set to now, its modification time left alone for the
// builds' own up-to-date checks. Then it stamps the use. Either way the
// lock and the directories the lock package makes beside it are left
// be (lock.Owns): a builder of this user being refused makes and removes
// them while this one holds the lock, so one may also vanish mid-walk,
// which is no error.
func freshenWorkspace(home string) error {
	stamp := filepath.Join(home, workspaceUsedStamp)
	des, err := os.ReadDir(home)
	if err != nil {
		return err
	}
	var tree []string
	for _, de := range des {
		if !lock.Owns(workspaceLock, de.Name()) {
			tree = append(tree, filepath.Join(home, de.Name()))
		}
	}
	afterWorkspaceList(home)
	fi, err := os.Stat(stamp)
	if err == nil && time.Since(fi.ModTime()) < staleWorkspaceAge {
		now := time.Now()
		touch := func(path string, de fs.DirEntry, err error) error {
			if err == nil && de.Type()&fs.ModeSymlink == 0 {
				err = os.Chtimes(path, now, time.Time{})
			}
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for _, p := range tree {
			if err := filepath.WalkDir(p, touch); err != nil {
				return err
			}
		}
	} else {
		if len(tree) > 1 || len(tree) == 1 && filepath.Base(tree[0]) != workspaceUsedStamp {
			logf("the per-user workspace %s has not been used for %s, longer than the OS's temp cleaners can be trusted to leave it whole: starting it cold", home, staleWorkspaceAge)
		}
		for _, p := range tree {
			if err := os.RemoveAll(p); err != nil {
				return err
			}
		}
	}
	return writeStamp(stamp)
}

// writeStamp makes path, empty, with its modification time now.
func writeStamp(path string) error {
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		return err
	}
	now := time.Now()
	return os.Chtimes(path, now, now)
}

// checkBuildPaths is CheckBuildPath for every one of buildTargets.
func checkBuildPaths(p config.Paths) error {
	for _, target := range buildTargets {
		if err := checkBuildPath(p, target); err != nil {
			return err
		}
	}
	return nil
}

// tempRoots is os.TempDir() and then tempWorkspaceFallbacks, each once.
func tempRoots() []string {
	var roots []string
	for _, r := range append([]string{os.TempDir()}, tempWorkspaceFallbacks...) {
		if !slices.Contains(roots, filepath.Clean(r)) {
			roots = append(roots, filepath.Clean(r))
		}
	}
	return roots
}

// linkOrCopy places src at dst: a hard link, cheap when the workspace
// shares the store's filesystem (<cacheDir>/firmware-build does), or,
// when the link fails -- across filesystems, as from a per-user
// workspace on a tmpfs /tmp -- a full copy. A later build overwriting src
// (an atomic rename onto the same workspace path) leaves an
// already-linked dst untouched: rename replaces the directory entry, not
// the inode a hard link shares.
func linkOrCopy(src, dst string) error {
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	return copyFile(src, dst)
}

func copyFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()
	_, err = io.Copy(out, in)
	return err
}
