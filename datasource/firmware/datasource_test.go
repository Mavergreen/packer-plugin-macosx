package firmware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zclconf/go-cty/cty"

	"github.com/Mavergreen/packer-plugin-macosx/internal/config"
	"github.com/Mavergreen/packer-plugin-macosx/internal/fetch"
	"github.com/Mavergreen/packer-plugin-macosx/internal/firmware"
	"github.com/Mavergreen/packer-plugin-macosx/internal/inputs"
	"github.com/Mavergreen/packer-plugin-macosx/internal/lock"
	"github.com/Mavergreen/packer-plugin-macosx/internal/pins"
)

func decodeOutput(t *testing.T, v cty.Value) DatasourceOutput {
	t.Helper()
	m := v.AsValueMap()
	get := func(k string) string {
		f, ok := m[k]
		if !ok {
			t.Fatalf("output %#v is missing %q", m, k)
		}
		return f.AsString()
	}
	return DatasourceOutput{
		OVMFCode:      get("ovmf_code"),
		OVMFVars:      get("ovmf_vars"),
		OpenCoreImage: get("opencore_image"),
		SHA256Sums:    get("sha256sums"),
	}
}

func TestConfigureDefaultsAndRejectsABadSMBIOS(t *testing.T) {
	var empty Datasource
	if err := empty.Configure(map[string]interface{}{}); err != nil {
		t.Fatalf("Configure(no smbios): %v", err)
	}
	if empty.config.SMBIOS != firmware.DefaultSMBIOS {
		t.Fatalf("smbios = %q, want the default %q", empty.config.SMBIOS, firmware.DefaultSMBIOS)
	}
	if empty.config.Ccache != false {
		t.Fatalf("ccache = %v, want false", empty.config.Ccache)
	}
	if empty.config.Debug != false {
		t.Fatalf("debug = %v, want false", empty.config.Debug)
	}

	var set Datasource
	if err := set.Configure(map[string]interface{}{
		"smbios": "MacPro5,1", "debug": true, "ccache": true, "compiler": "gcc 15.1.0", "cache_dir": "/tmp/somewhere",
	}); err != nil {
		t.Fatalf("Configure(everything set): %v", err)
	}
	if set.config.SMBIOS != "MacPro5,1" || !set.config.Debug || !set.config.Ccache || set.config.Compiler != "gcc 15.1.0" || set.config.CacheDir != "/tmp/somewhere" {
		t.Fatalf("config = %+v", set.config)
	}

	var bad Datasource
	err := bad.Configure(map[string]interface{}{"smbios": "not a valid model!"})
	if err == nil || !strings.Contains(err.Error(), "not a usable SMBIOS model identifier") {
		t.Fatalf("a malformed smbios must be refused with the helper's message, got %v", err)
	}

	var unknown Datasource
	if err := unknown.Configure(map[string]interface{}{"bogus": "y"}); err == nil {
		t.Fatal("an unknown configuration key must be refused")
	}
}

// shortCacheDir is a new, empty directory for cache_dir that
// CheckBuildPath allows on any host: under /tmp, not t.TempDir(), whose
// path already names the test and can run past the 64-byte budget the
// ovmf build allows below the workspace's cache_dir once
// "/firmware-build" is joined on.
func shortCacheDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "vf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// fakeSources is an httptest server standing in for every registry
// source firmware.SourceNames() names: each is served, by name, as a few
// bytes unique to it, and a *pins.Registry pinning each to that content's
// real sha256 -- so fetch.Getter.Pinned's own verification (never
// mocked) passes.
func fakeSources(t *testing.T, names []string) (reg *pins.Registry, srv *httptest.Server, requests *int32) {
	t.Helper()
	content := map[string][]byte{}
	var rows []string
	for _, n := range names {
		b := []byte("pinned bytes for " + n)
		content[n] = b
		sum := sha256.Sum256(b)
		rows = append(rows, n+"\t__BASE__/"+n+"\t"+hex.EncodeToString(sum[:]))
	}
	var n int32
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		name := strings.TrimPrefix(r.URL.Path, "/")
		b, ok := content[name]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	text := strings.ReplaceAll(strings.Join(rows, "\n")+"\n", "__BASE__", srv.URL)
	var err error
	reg, err = pins.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return reg, srv, &n
}

// fakeBuild is a buildFirmware seam that writes known bytes at the
// workspace paths a real build would have shipped to, without running
// Toolchain.Check, requireTools or anything through b.Runner: no test
// runs a real EDK II build.
func fakeBuild(calls *int32) func(context.Context, *firmware.Builder, firmware.Inputs, firmware.Release, string, bool) error {
	return func(_ context.Context, b *firmware.Builder, _ firmware.Inputs, _ firmware.Release, _ string, _ bool) error {
		atomic.AddInt32(calls, 1)
		if err := os.MkdirAll(b.Paths.Firmware(), 0o755); err != nil {
			return err
		}
		for _, n := range firmware.OVMFFiles {
			if err := os.WriteFile(filepath.Join(b.Paths.Firmware(), n), []byte("built "+n), 0o644); err != nil {
				return err
			}
		}
		return os.WriteFile(b.Paths.OpenCoreImage(), []byte("built opencore.img"), 0o644)
	}
}

func TestExecuteBuildsAndReusesTheStore(t *testing.T) {
	reg, _, requests := fakeSources(t, firmware.SourceNames())

	savedLoad, savedBuild := loadRegistry, buildFirmware
	loadRegistry = func() (*pins.Registry, error) { return reg, nil }
	var buildCalls int32
	buildFirmware = fakeBuild(&buildCalls)
	t.Cleanup(func() { loadRegistry, buildFirmware = savedLoad, savedBuild })

	var d Datasource
	if err := d.Configure(map[string]interface{}{"cache_dir": shortCacheDir(t)}); err != nil {
		t.Fatal(err)
	}

	v, err := d.Execute()
	if err != nil {
		t.Fatalf("first Execute: %v", err)
	}
	out := decodeOutput(t, v)

	for path, want := range map[string]string{
		out.OVMFCode:      "built OVMF_CODE.fd",
		out.OVMFVars:      "built OVMF_VARS.fd",
		out.OpenCoreImage: "built opencore.img",
	} {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("reading %s: %v", path, err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q, want %q", path, got, want)
		}
	}

	sums, err := os.ReadFile(out.SHA256Sums)
	if err != nil {
		t.Fatalf("reading %s: %v", out.SHA256Sums, err)
	}
	var wantSums strings.Builder
	for _, n := range []string{"OVMF_CODE.fd", "OVMF_VARS.fd", "opencore.img"} {
		sum, err := fetch.SHA256File(filepath.Join(filepath.Dir(out.OVMFCode), n))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&wantSums, "%s  %s\n", sum, n)
	}
	if string(sums) != wantSums.String() {
		t.Fatalf("SHA256SUMS = %q, want %q", sums, wantSums.String())
	}

	if got := atomic.LoadInt32(&buildCalls); got != 1 {
		t.Fatalf("buildFirmware ran %d times after the first Execute, want 1", got)
	}
	firstRequests := atomic.LoadInt32(requests)
	if firstRequests == 0 {
		t.Fatal("no source was fetched at all")
	}

	v2, err := d.Execute()
	if err != nil {
		t.Fatalf("second Execute: %v", err)
	}
	out2 := decodeOutput(t, v2)
	if out2 != out {
		t.Fatalf("second Execute = %+v, want the same as the first %+v", out2, out)
	}
	if got := atomic.LoadInt32(&buildCalls); got != 1 {
		t.Fatalf("buildFirmware ran %d times after a second Execute, want still 1 (the store must be reused)", got)
	}
	if got := atomic.LoadInt32(requests); got != firstRequests {
		t.Fatalf("%d fetch requests after a second Execute, want still %d (the store must be reused, no re-fetch)", got, firstRequests)
	}

	// TestExecuteRefusesACacheHitWhoseOVMFWasTampered, inline: a cache
	// hit is not a fresh build, and store.Get's own "complete" marker
	// only says the make finished, not that nothing has touched the
	// pflash images since. Corrupting one in the store directory
	// TestExecuteBuildsAndReusesTheStore already built and reused must
	// fail the third Execute, naming the tampered file, without running
	// buildFirmware again (a corrupt cache entry is not a reason to
	// rebuild silently).
	if err := os.WriteFile(out.OVMFVars, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Execute(); err == nil {
		t.Fatal("Execute must refuse a cache hit whose OVMF_VARS.fd no longer matches SHA256SUMS")
	} else if !strings.Contains(err.Error(), out.OVMFVars) {
		t.Fatalf("err = %v, want it to name %s", err, out.OVMFVars)
	}
	if got := atomic.LoadInt32(&buildCalls); got != 1 {
		t.Fatalf("buildFirmware ran %d times after a tampered cache hit, want still 1 (tampering is refused, not silently rebuilt)", got)
	}
}

// TestExecuteRefusesACacheHitWhoseOpenCoreImageWasTampered: opencore.img
// is booted as the guest's first disk, so it is held to the entry's
// SHA256SUMS on every Execute exactly as the pflash pair is.
func TestExecuteRefusesACacheHitWhoseOpenCoreImageWasTampered(t *testing.T) {
	reg, _, _ := fakeSources(t, firmware.SourceNames())
	savedLoad, savedBuild := loadRegistry, buildFirmware
	loadRegistry = func() (*pins.Registry, error) { return reg, nil }
	var buildCalls int32
	buildFirmware = fakeBuild(&buildCalls)
	t.Cleanup(func() { loadRegistry, buildFirmware = savedLoad, savedBuild })

	var d Datasource
	if err := d.Configure(map[string]interface{}{"cache_dir": shortCacheDir(t)}); err != nil {
		t.Fatal(err)
	}
	v, err := d.Execute()
	if err != nil {
		t.Fatal(err)
	}
	out := decodeOutput(t, v)
	// Replaced, not written through: the entry's file is a hard link to
	// the workspace's, which a real tamper need not respect but this
	// test should not corrupt.
	if err := os.Remove(out.OpenCoreImage); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out.OpenCoreImage, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Execute(); err == nil || !strings.Contains(err.Error(), out.OpenCoreImage) {
		t.Fatalf("Execute of a cache hit with a tampered opencore.img = %v, want a refusal naming it", err)
	}
	if got := atomic.LoadInt32(&buildCalls); got != 1 {
		t.Fatalf("buildFirmware ran %d times, want 1", got)
	}
}

func TestTheListingCarriesTheRecipe(t *testing.T) {
	reg, _, _ := fakeSources(t, firmware.SourceNames())
	savedLoad, savedBuild := loadRegistry, buildFirmware
	loadRegistry = func() (*pins.Registry, error) { return reg, nil }
	var buildCalls int32
	buildFirmware = fakeBuild(&buildCalls)
	t.Cleanup(func() { loadRegistry, buildFirmware = savedLoad, savedBuild })

	var d Datasource
	if err := d.Configure(map[string]interface{}{"cache_dir": shortCacheDir(t)}); err != nil {
		t.Fatal(err)
	}
	v, err := d.Execute()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(decodeOutput(t, v).OVMFCode), "inputs"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "recipe\t"+recipe+"\n") {
		t.Fatalf("the listing does not carry recipe %q:\n%s", recipe, b)
	}
}

// TestALongCacheRootIsRefusedBeforeAnyWork: a cache_dir too long for the
// firmware workspace's EDK II build is refused, naming PACKER_CACHE_DIR,
// before any source is fetched or buildFirmware is ever called.
// TestDebugIsARowAndReachesTheBuild: debug off and debug on are two
// store entries in one cache -- the second is built, not reused from the
// first -- and each listing says which it is, and the build is asked for
// that one.
func TestDebugIsARowAndReachesTheBuild(t *testing.T) {
	reg, _, _ := fakeSources(t, firmware.SourceNames())
	savedLoad, savedBuild := loadRegistry, buildFirmware
	loadRegistry = func() (*pins.Registry, error) { return reg, nil }
	var buildCalls int32
	var asked []bool
	fake := fakeBuild(&buildCalls)
	buildFirmware = func(ctx context.Context, b *firmware.Builder, in firmware.Inputs, rel firmware.Release, model string, debug bool) error {
		asked = append(asked, debug)
		return fake(ctx, b, in, rel, model, debug)
	}
	t.Cleanup(func() { loadRegistry, buildFirmware = savedLoad, savedBuild })

	cacheDir := shortCacheDir(t)
	dirs := map[bool]string{}
	for _, debug := range []bool{false, true} {
		var d Datasource
		raw := map[string]interface{}{"cache_dir": cacheDir}
		if debug {
			raw["debug"] = true
		}
		if err := d.Configure(raw); err != nil {
			t.Fatal(err)
		}
		v, err := d.Execute()
		if err != nil {
			t.Fatalf("debug %v: %v", debug, err)
		}
		dirs[debug] = filepath.Dir(decodeOutput(t, v).OVMFCode)
		b, err := os.ReadFile(filepath.Join(dirs[debug], "inputs"))
		if err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("debug\t%v\n", debug); !strings.Contains(string(b), want) {
			t.Fatalf("debug %v: the listing does not carry %q:\n%s", debug, want, b)
		}
	}
	if dirs[false] == dirs[true] {
		t.Fatalf("debug off and on share one store entry, %s", dirs[false])
	}
	if got := atomic.LoadInt32(&buildCalls); got != 2 {
		t.Fatalf("buildFirmware ran %d times, want 2 (debug on is not debug off's entry)", got)
	}
	if want := []bool{false, true}; fmt.Sprint(asked) != fmt.Sprint(want) {
		t.Fatalf("buildFirmware was asked for debug %v, want %v", asked, want)
	}
}

// longDir is an existing directory whose path is too long for either
// EDK II build: many reasonably-sized components (well under a
// filesystem's per-component NAME_MAX), so making it -- unlike the EDK II
// workspace path beneath it -- never itself fails with ENAMETOOLONG.
func longDir(t *testing.T) string {
	t.Helper()
	parts := []string{t.TempDir()}
	for i := 0; i < 40; i++ {
		parts = append(parts, "segment")
	}
	long := filepath.Join(parts...)
	if err := os.MkdirAll(long, 0o755); err != nil {
		t.Fatal(err)
	}
	return long
}

// recordingBuild is fakeBuild that also records the workspace each
// build ran in, and whether that workspace existed while it ran.
func recordingBuild(calls *int32, homes *[]string) func(context.Context, *firmware.Builder, firmware.Inputs, firmware.Release, string, bool) error {
	build := fakeBuild(calls)
	return func(ctx context.Context, b *firmware.Builder, in firmware.Inputs, rel firmware.Release, model string, debug bool) error {
		*homes = append(*homes, b.Paths.Home)
		return build(ctx, b, in, rel, model, debug)
	}
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, de := range des {
		names = append(names, de.Name())
	}
	return names
}

// TestAShortCacheDirBuildsInItsOwnWorkspace: a cache_dir EDK II accepts
// keeps the warm, shared <cache_dir>/firmware-build, exactly as before.
func TestAShortCacheDirBuildsInItsOwnWorkspace(t *testing.T) {
	reg, _, _ := fakeSources(t, firmware.SourceNames())
	savedLoad, savedBuild := loadRegistry, buildFirmware
	loadRegistry = func() (*pins.Registry, error) { return reg, nil }
	var calls int32
	var homes []string
	buildFirmware = recordingBuild(&calls, &homes)
	t.Cleanup(func() { loadRegistry, buildFirmware = savedLoad, savedBuild })

	tmp := shortCacheDir(t)
	t.Setenv("TMPDIR", tmp)
	cacheDir := shortCacheDir(t)
	var d Datasource
	if err := d.Configure(map[string]interface{}{"cache_dir": cacheDir}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Execute(); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cacheDir, "firmware-build"); len(homes) != 1 || homes[0] != want {
		t.Fatalf("built in %v, want only %s", homes, want)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "firmware-build", "build", "opencore.img")); err != nil {
		t.Fatalf("the cache workspace must stay after the build, warm for the next: %v", err)
	}
	if got := entries(t, tmp); len(got) != 0 {
		t.Fatalf("TMPDIR holds %v, want nothing: a short cache_dir needs no per-user workspace", got)
	}
}

// userWorkspacePath is where a build too long for cacheDir goes under tmp.
func userWorkspacePath(tmp string) string {
	return filepath.Join(tmp, fmt.Sprintf("gmfw-%d", os.Getuid()))
}

// withLongCacheDir sets up a too-long cache_dir and a short TMPDIR, the
// seams faked, and returns a Datasource configured with it.
func withLongCacheDir(t *testing.T, build func(context.Context, *firmware.Builder, firmware.Inputs, firmware.Release, string, bool) error) (d *Datasource, cacheDir, tmp string, requests *int32) {
	t.Helper()
	reg, _, requests := fakeSources(t, firmware.SourceNames())
	savedLoad, savedBuild := loadRegistry, buildFirmware
	loadRegistry = func() (*pins.Registry, error) { return reg, nil }
	buildFirmware = build
	t.Cleanup(func() { loadRegistry, buildFirmware = savedLoad, savedBuild })

	cacheDir = longDir(t)
	tmp = shortCacheDir(t)
	t.Setenv("TMPDIR", tmp)
	d = &Datasource{}
	if err := d.Configure(map[string]interface{}{"cache_dir": cacheDir}); err != nil {
		t.Fatal(err)
	}
	return d, cacheDir, tmp, requests
}

// TestALongCacheDirBuildsInAPerUserWorkspace: a cache_dir too long for
// EDK II builds in <TMPDIR>/gmfw-<uid> instead, made 0700, kept warm
// afterwards like <cache_dir>/firmware-build, and reused by the next
// build; the store and the download cache stay in cache_dir, and the
// outputs still reach the store entry.
func TestALongCacheDirBuildsInAPerUserWorkspace(t *testing.T) {
	var calls int32
	var homes []string
	d, cacheDir, tmp, requests := withLongCacheDir(t, recordingBuild(&calls, &homes))

	v, err := d.Execute()
	if err != nil {
		t.Fatalf("a long cache_dir must build in the per-user workspace, got %v", err)
	}
	want := userWorkspacePath(tmp)
	if len(homes) != 1 || homes[0] != want {
		t.Fatalf("built in %v, want %s", homes, want)
	}
	fi, err := os.Lstat(want)
	if err != nil {
		t.Fatalf("the per-user workspace must stay after the build, warm for the next: %v", err)
	}
	if fi.Mode().Perm() != 0o700 || !fi.IsDir() {
		t.Fatalf("%s is %v, want a 0700 directory", want, fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "firmware-build")); !os.IsNotExist(err) {
		t.Fatalf("<cache_dir>/firmware-build must not be made when it is too long to build in: %v", err)
	}
	if atomic.LoadInt32(requests) == 0 {
		t.Fatal("no source was fetched")
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "cache")); err != nil {
		t.Fatalf("the download cache must stay in cache_dir: %v", err)
	}
	out := decodeOutput(t, v)
	if !strings.HasPrefix(out.OpenCoreImage, cacheDir+string(filepath.Separator)) {
		t.Fatalf("opencore_image = %s, want it in the store under %s", out.OpenCoreImage, cacheDir)
	}
	if err := firmware.VerifyShipped(filepath.Dir(out.OVMFCode)); err != nil {
		t.Fatal(err)
	}

	// Another store key builds in the same, still-present workspace.
	if err := d.Configure(map[string]interface{}{"cache_dir": cacheDir, "smbios": "MacPro5,1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Execute(); err != nil {
		t.Fatalf("second build in the per-user workspace: %v", err)
	}
	if len(homes) != 2 || homes[1] != want {
		t.Fatalf("built in %v, want %s both times", homes, want)
	}
}

// TestAFailedPerUserBuildReleasesItsLock: a failed build leaves the
// workspace and lets the next build in.
func TestAFailedPerUserBuildReleasesItsLock(t *testing.T) {
	fail := true
	var calls int32
	ok := fakeBuild(&calls)
	d, _, tmp, _ := withLongCacheDir(t, func(ctx context.Context, b *firmware.Builder, in firmware.Inputs, rel firmware.Release, model string, debug bool) error {
		if fail {
			return fmt.Errorf("the compiler fell over")
		}
		return ok(ctx, b, in, rel, model, debug)
	})
	if _, err := d.Execute(); err == nil || !strings.Contains(err.Error(), "the compiler fell over") {
		t.Fatalf("err = %v, want the build's own failure", err)
	}
	if _, err := os.Lstat(userWorkspacePath(tmp)); err != nil {
		t.Fatalf("the per-user workspace must stay after a failed build: %v", err)
	}
	fail = false
	if _, err := d.Execute(); err != nil {
		t.Fatalf("a build after a failed one must get the workspace: %v", err)
	}
}

// refusedBuild is a buildFirmware that fails the test if it runs.
func refusedBuild(t *testing.T) func(context.Context, *firmware.Builder, firmware.Inputs, firmware.Release, string, bool) error {
	return func(context.Context, *firmware.Builder, firmware.Inputs, firmware.Release, string, bool) error {
		t.Fatal("buildFirmware must not run in a workspace that was refused")
		return nil
	}
}

// TestAnUnsafePerUserWorkspaceIsRefused: TMPDIR may be shared (/tmp),
// so the per-user workspace is used only if it is a real directory, not
// a symlink, owned by this user, mode 0700; anything else is refused
// before any fetch, naming the path, and left as it was.
func TestAnUnsafePerUserWorkspaceIsRefused(t *testing.T) {
	for _, c := range []struct {
		name, want string
		plant      func(t *testing.T, path string)
	}{
		{"symlink", "it is a symlink", func(t *testing.T, path string) {
			if err := os.Symlink(t.TempDir(), path); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlink to a long path", "it is a symlink", func(t *testing.T, path string) {
			// Judged as a symlink, not by where it points: a long target must
			// not turn the refusal into "too long", which sends the user after
			// the wrong fix.
			if err := os.Symlink(longDir(t), path); err != nil {
				t.Fatal(err)
			}
		}},
		{"mode", "its mode is 0755", func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"file", "it is not a directory", func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, _, tmp, requests := withLongCacheDir(t, refusedBuild(t))
			path := userWorkspacePath(tmp)
			c.plant(t, path)
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = d.Execute()
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want a refusal naming %s and saying %q", err, path, c.want)
			}
			for _, advice := range []string{"remove it if it is yours", "set TMPDIR to a short private directory", "plugin socket"} {
				if !strings.Contains(err.Error(), advice) {
					t.Errorf("the refusal lacks the advice %q: %v", advice, err)
				}
			}
			if got := atomic.LoadInt32(requests); got != 0 {
				t.Fatalf("%d fetch requests before the refusal, want 0", got)
			}
			after, err := os.Lstat(path)
			if err != nil || after.Mode() != before.Mode() {
				t.Fatalf("the refused path changed: %v -> %v (%v)", before.Mode(), after, err)
			}
		})
	}

	t.Run("owner", func(t *testing.T) {
		saved := getuid
		real := os.Getuid()
		// A uid this user is not: so the base must be one root owns, as no
		// test-made directory is, and the real /tmp is.
		fake := real + 1000000
		getuid = func() int { return fake }
		t.Cleanup(func() { getuid = saved })
		d, _, _, requests := withLongCacheDir(t, refusedBuild(t))
		tmp := "/tmp"
		if why := safeBase(tmp); why != "" {
			t.Skipf("/tmp cannot hold a per-user workspace here: %s", why)
		}
		t.Setenv("TMPDIR", tmp)
		path := filepath.Join(tmp, fmt.Sprintf("gmfw-%d", fake))
		if _, err := os.Lstat(path); err == nil {
			t.Skipf("%s already exists", path)
		}
		t.Cleanup(func() { os.RemoveAll(path) })
		_, err := d.Execute()
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), fmt.Sprintf("it is owned by uid %d", real)) {
			t.Fatalf("err = %v, want a refusal naming %s and its owner", err, path)
		}
		if got := atomic.LoadInt32(requests); got != 0 {
			t.Fatalf("%d fetch requests before the refusal, want 0", got)
		}
	})
}

// TestAConcurrentBuildInThePerUserWorkspaceIsRefused: two cache_dirs of
// one user share the per-user workspace, so a build while another holds
// its lock is refused, naming the holder, as the cache_dir lock is.
func TestAConcurrentBuildInThePerUserWorkspaceIsRefused(t *testing.T) {
	var calls int32
	d, _, tmp, requests := withLongCacheDir(t, fakeBuild(&calls))
	path := userWorkspacePath(tmp)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := lock.Acquire(filepath.Join(path, "firmware-build.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.Execute()
	if err == nil {
		t.Fatal("a build while the per-user workspace is held elsewhere must be refused")
	}
	for _, want := range []string{"already building", fmt.Sprintf("pid %d", os.Getpid())} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 0 || atomic.LoadInt32(requests) != 0 {
		t.Fatalf("%d builds and %d fetches while the workspace was held, want 0 and 0", got, atomic.LoadInt32(requests))
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Execute(); err != nil {
		t.Fatalf("Execute after the lock is released: %v", err)
	}
}

func TestALongCacheRootIsRefusedBeforeAnyWork(t *testing.T) {
	// Each release's refusal names its own data source: the Datasource
	// type serves both, and a 10.6 build told about mavericks-firmware
	// would be told about the wrong one.
	for _, c := range []struct {
		rel       firmware.Release
		name, not string
	}{
		{firmware.Release{}, "mavericks-firmware", "snowleopard-firmware"},
		{firmware.SnowLeopard, "snowleopard-firmware", "mavericks-firmware"},
	} {
		t.Run(c.name, func(t *testing.T) {
			reg, _, requests := fakeSources(t, firmware.SourceNames())

			savedLoad, savedBuild, savedFallbacks := loadRegistry, buildFirmware, tempWorkspaceFallbacks
			loadRegistry = func() (*pins.Registry, error) { return reg, nil }
			buildFirmware = func(context.Context, *firmware.Builder, firmware.Inputs, firmware.Release, string, bool) error {
				t.Fatal("buildFirmware must not run when every workspace is too long")
				return nil
			}
			// Both temp locations too long as well: TMPDIR, and the
			// fallback that stands in for /tmp.
			cacheDir, tmp, fallback := longDir(t), longDir(t), longDir(t)
			t.Setenv("TMPDIR", tmp)
			tempWorkspaceFallbacks = []string{fallback}
			t.Cleanup(func() { loadRegistry, buildFirmware, tempWorkspaceFallbacks = savedLoad, savedBuild, savedFallbacks })

			d := Datasource{Release: c.rel}
			if err := d.Configure(map[string]interface{}{"cache_dir": cacheDir}); err != nil {
				t.Fatal(err)
			}

			_, err := d.Execute()
			if err == nil {
				t.Fatal("a too-long cache_dir must be refused when no temp workspace is short enough either")
			}
			for _, want := range []string{"PACKER_CACHE_DIR", "TMPDIR", tmp, fallback} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("err = %v, want it to mention %s", err, want)
				}
			}
			if !strings.Contains(err.Error(), "for "+c.name+",") || strings.Contains(err.Error(), c.not) {
				t.Fatalf("err = %v, want it to name %s and not %s", err, c.name, c.not)
			}
			if got := atomic.LoadInt32(requests); got != 0 {
				t.Fatalf("%d fetch requests before the refusal, want 0", got)
			}
			for _, dir := range []string{tmp, fallback} {
				if got := entries(t, dir); len(got) != 0 {
					t.Fatalf("%s holds %v after the refusal, want nothing made in a location too long to use", dir, got)
				}
			}
		})
	}
}

// TestAConcurrentBuildInTheSameWorkspaceIsRefused: the firmware-build
// workspace is shared by every store key, so a second Execute whose
// listing isn't already in the store must not build there while another
// holds the workspace lock -- it is refused, naming the holder, exactly
// as internal/store's own lock refuses a repeated key (store_test.go).
// Once the lock is released, the same Execute succeeds.
func TestAConcurrentBuildInTheSameWorkspaceIsRefused(t *testing.T) {
	reg, _, requests := fakeSources(t, firmware.SourceNames())

	savedLoad, savedBuild := loadRegistry, buildFirmware
	loadRegistry = func() (*pins.Registry, error) { return reg, nil }
	var buildCalls int32
	buildFirmware = fakeBuild(&buildCalls)
	t.Cleanup(func() { loadRegistry, buildFirmware = savedLoad, savedBuild })

	cacheDir := shortCacheDir(t)
	var d Datasource
	if err := d.Configure(map[string]interface{}{"cache_dir": cacheDir, "smbios": "MacPro5,1"}); err != nil {
		t.Fatal(err)
	}

	l, err := lock.Acquire(filepath.Join(cacheDir, "firmware-build.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}

	_, err = d.Execute()
	if err == nil {
		t.Fatal("a build while the workspace lock is held elsewhere must be refused")
	}
	for _, want := range []string{"already building", fmt.Sprintf("pid %d", os.Getpid())} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
	if got := atomic.LoadInt32(&buildCalls); got != 0 {
		t.Fatalf("buildFirmware ran %d times while the workspace was held elsewhere, want 0", got)
	}
	if got := atomic.LoadInt32(requests); got != 0 {
		t.Fatalf("%d fetch requests while the workspace was held elsewhere, want 0", got)
	}

	if err := l.Release(); err != nil {
		t.Fatal(err)
	}

	if _, err := d.Execute(); err != nil {
		t.Fatalf("Execute after the lock is released: %v", err)
	}
	if got := atomic.LoadInt32(&buildCalls); got != 1 {
		t.Fatalf("buildFirmware ran %d times after the lock was released, want 1", got)
	}
}

func listingFor(t *testing.T, d *Datasource) []string {
	t.Helper()
	if err := d.Configure(map[string]interface{}{}); err != nil {
		t.Fatal(err)
	}
	reg, err := pins.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := d.listing(reg, "gcc (GCC) 13.3.0 -std=gnu17")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestTheTwoReleasesNeverShareAnEFIImage: the firmware store is shared,
// so a 10.6 listing that matched a 10.9 one would hand back 10.9's EFI
// image -- 10.9's config.plist -- for a 10.6 guest.
func TestTheTwoReleasesNeverShareAnEFIImage(t *testing.T) {
	mav := listingFor(t, new(Datasource))
	sl := listingFor(t, &Datasource{Release: firmware.SnowLeopard})
	if inputs.Digest(mav) == inputs.Digest(sl) {
		t.Fatal("the Mavericks and Snow Leopard firmware listings are the same")
	}
	if !slices.Contains(sl, "release\tsnowleopard") {
		t.Fatalf("the Snow Leopard listing does not name its release: %v", sl)
	}
}

// TestTheMavericksListingIsUnchanged: a zero Release is Mavericks, and
// its listing carries no release row, so every Mavericks user's cached
// firmware stays valid.
func TestTheMavericksListingIsUnchanged(t *testing.T) {
	for _, row := range listingFor(t, new(Datasource)) {
		if strings.HasPrefix(row, "release\t") {
			t.Fatalf("the Mavericks listing gained %q", row)
		}
	}
}

func TestSnowLeopardFirmwareDefaultsToItsModel(t *testing.T) {
	d := &Datasource{Release: firmware.SnowLeopard}
	if err := d.Configure(map[string]interface{}{}); err != nil {
		t.Fatal(err)
	}
	if d.config.SMBIOS != "iMac9,1" {
		t.Fatalf("smbios = %q; want 10.6's default, iMac9,1", d.config.SMBIOS)
	}
}

// withSeam sets *v to f for the test.
func withSeam[T any](t *testing.T, v *T, f T) {
	t.Helper()
	saved := *v
	*v = f
	t.Cleanup(func() { *v = saved })
}

// chmodDir makes dir mode m, which os.Mkdir's umask may not have allowed.
func chmodDir(t *testing.T, dir string, m os.FileMode) {
	t.Helper()
	if err := os.Chmod(dir, m); err != nil {
		t.Fatal(err)
	}
}

// TestAnUnsafeBaseIsSkipped: the per-user workspace is safe to check and
// then use by path only in a base nobody else can rename it in -- one
// owned by root or this user that is sticky or writable by its owner
// alone. A world-writable, non-sticky TMPDIR is skipped for the next
// base, and named, with why, if no base is left.
func TestAnUnsafeBaseIsSkipped(t *testing.T) {
	t.Run("the next base builds", func(t *testing.T) {
		var calls int32
		var homes []string
		d, _, tmp, _ := withLongCacheDir(t, recordingBuild(&calls, &homes))
		chmodDir(t, tmp, 0o777)
		fallback := shortCacheDir(t)
		withSeam(t, &tempWorkspaceFallbacks, []string{fallback})
		if _, err := d.Execute(); err != nil {
			t.Fatalf("an unsafe TMPDIR must be skipped for a safe fallback, got %v", err)
		}
		if want := userWorkspacePath(fallback); len(homes) != 1 || homes[0] != want {
			t.Fatalf("built in %v, want %s", homes, want)
		}
		if got := entries(t, tmp); len(got) != 0 {
			t.Fatalf("the unsafe TMPDIR holds %v, want nothing made there", got)
		}
	})
	t.Run("named when no base is left", func(t *testing.T) {
		d, _, tmp, requests := withLongCacheDir(t, refusedBuild(t))
		chmodDir(t, tmp, 0o777)
		fallback := longDir(t)
		withSeam(t, &tempWorkspaceFallbacks, []string{fallback})
		_, err := d.Execute()
		if err == nil {
			t.Fatal("no safe, short base: the build must be refused")
		}
		for _, want := range []string{tmp + " (writable by group or others and not sticky)", fallback + " (too long)"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal lacks %q: %v", want, err)
			}
		}
		if got := atomic.LoadInt32(requests); got != 0 {
			t.Fatalf("%d fetch requests before the refusal, want 0", got)
		}
		if got := entries(t, tmp); len(got) != 0 {
			t.Fatalf("the unsafe TMPDIR holds %v, want nothing made there", got)
		}
	})
	t.Run("a base someone else owns", func(t *testing.T) {
		d, _, tmp, _ := withLongCacheDir(t, refusedBuild(t))
		real := os.Getuid()
		withSeam(t, &getuid, func() int { return real + 1000000 })
		withSeam(t, &tempWorkspaceFallbacks, []string{longDir(t)})
		_, err := d.Execute()
		if want := fmt.Sprintf("%s (owned by uid %d)", tmp, real); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err = %v, want it to say %q", err, want)
		}
		if got := entries(t, tmp); len(got) != 0 {
			t.Fatalf("the base holds %v, want nothing made there", got)
		}
	})
	t.Run("a sticky world-writable base is used", func(t *testing.T) {
		var calls int32
		var homes []string
		d, _, tmp, _ := withLongCacheDir(t, recordingBuild(&calls, &homes))
		chmodDir(t, tmp, 0o777|os.ModeSticky)
		if _, err := d.Execute(); err != nil {
			t.Fatalf("a sticky base like /tmp must be used, got %v", err)
		}
		if want := userWorkspacePath(tmp); len(homes) != 1 || homes[0] != want {
			t.Fatalf("built in %v, want %s", homes, want)
		}
	})
}

// TestATooLongTMPDIRFallsBackToTheNextBase: the fallback branch itself.
func TestATooLongTMPDIRFallsBackToTheNextBase(t *testing.T) {
	var calls int32
	var homes []string
	d, _, _, _ := withLongCacheDir(t, recordingBuild(&calls, &homes))
	tmp := longDir(t)
	t.Setenv("TMPDIR", tmp)
	fallback := shortCacheDir(t)
	withSeam(t, &tempWorkspaceFallbacks, []string{fallback})
	if _, err := d.Execute(); err != nil {
		t.Fatal(err)
	}
	if want := userWorkspacePath(fallback); len(homes) != 1 || homes[0] != want {
		t.Fatalf("built in %v, want %s", homes, want)
	}
	if got := entries(t, tmp); len(got) != 0 {
		t.Fatalf("the too-long TMPDIR holds %v, want nothing made there", got)
	}
}

func TestTempRootsNamesEachBaseOnce(t *testing.T) {
	dir := shortCacheDir(t)
	t.Setenv("TMPDIR", dir+"/")
	withSeam(t, &tempWorkspaceFallbacks, []string{dir, "/tmp"})
	if got, want := tempRoots(), []string{dir, "/tmp"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("tempRoots() = %v, want %v", got, want)
	}
}

// TestOnlyATooLongPathFallsBack: the fallback is for the one detected
// precondition, a workspace path too long for EDK II; any other failure
// to judge the path is returned as it is.
func TestOnlyATooLongPathFallsBack(t *testing.T) {
	d, cacheDir, tmp, _ := withLongCacheDir(t, refusedBuild(t))
	withSeam(t, &checkBuildPath, func(p config.Paths, target string) error {
		if strings.HasPrefix(p.Home, cacheDir) {
			return fmt.Errorf("cannot resolve the path")
		}
		return firmware.CheckBuildPath(p, target)
	})
	_, err := d.Execute()
	if err == nil || err.Error() != "cannot resolve the path" {
		t.Fatalf("err = %v, want the path check's own error, unwrapped and with no fallback", err)
	}
	if got := entries(t, tmp); len(got) != 0 {
		t.Fatalf("TMPDIR holds %v, want no fallback taken", got)
	}
}

// TestAWorkspaceSwappedUnderTheLockIsRefused: the re-vet after taking the
// lock judges what the build will use.
func TestAWorkspaceSwappedUnderTheLockIsRefused(t *testing.T) {
	d, _, tmp, _ := withLongCacheDir(t, refusedBuild(t))
	withSeam(t, &afterWorkspaceLock, func(home string) {
		if err := os.Rename(home, home+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), home); err != nil {
			t.Fatal(err)
		}
	})
	_, err := d.Execute()
	if err == nil || !strings.Contains(err.Error(), "it is a symlink") || !strings.Contains(err.Error(), userWorkspacePath(tmp)) {
		t.Fatalf("err = %v, want the swapped-in symlink refused", err)
	}
}

// TestAWorkspaceSwappedWhileCheckedIsRefused: what was opened and judged
// must be what the path names afterwards.
func TestAWorkspaceSwappedWhileCheckedIsRefused(t *testing.T) {
	d, _, _, _ := withLongCacheDir(t, refusedBuild(t))
	withSeam(t, &afterWorkspaceOpen, func(home string) {
		if err := os.Rename(home, home+".moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(home, 0o700); err != nil {
			t.Fatal(err)
		}
	})
	_, err := d.Execute()
	if err == nil || !strings.Contains(err.Error(), "it changed while it was checked") {
		t.Fatalf("err = %v, want the swap caught", err)
	}
}

// TestAStaleWarmTreeStartsCold: an OS temp cleaner deletes old files one
// by one and can leave a tree whose markers say it is complete, so a
// per-user workspace unused for longer than the cleaners keep files
// starts cold; one used recently stays warm.
func TestAStaleWarmTreeStartsCold(t *testing.T) {
	for _, c := range []struct {
		name string
		age  time.Duration
		warm bool
	}{{"recent", time.Hour, true}, {"stale", staleWorkspaceAge + time.Hour, false}} {
		t.Run(c.name, func(t *testing.T) {
			var sawLeftover bool
			var calls int32
			ok := fakeBuild(&calls)
			d, _, tmp, _ := withLongCacheDir(t, func(ctx context.Context, b *firmware.Builder, in firmware.Inputs, rel firmware.Release, model string, debug bool) error {
				_, err := os.Stat(filepath.Join(b.Paths.Build(), "leftover"))
				sawLeftover = err == nil
				return ok(ctx, b, in, rel, model, debug)
			})
			home := userWorkspacePath(tmp)
			if err := os.MkdirAll(filepath.Join(home, "build"), 0o755); err != nil {
				t.Fatal(err)
			}
			chmodDir(t, home, 0o700)
			if err := os.WriteFile(filepath.Join(home, "build", "leftover"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-30 * 24 * time.Hour)
			if err := os.Chtimes(filepath.Join(home, "build", "leftover"), old, old); err != nil {
				t.Fatal(err)
			}
			used := filepath.Join(home, workspaceUsedStamp)
			if err := os.WriteFile(used, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			then := time.Now().Add(-c.age)
			if err := os.Chtimes(used, then, then); err != nil {
				t.Fatal(err)
			}
			if _, err := d.Execute(); err != nil {
				t.Fatal(err)
			}
			if sawLeftover != c.warm {
				t.Fatalf("the build saw the old tree: %v, want %v", sawLeftover, c.warm)
			}
			if c.warm {
				// Kept from the temp cleaner: accessed now, still as modified.
				fi, err := os.Stat(filepath.Join(home, "build", "leftover"))
				if err != nil {
					t.Fatal(err)
				}
				if at, ok := atime(fi); ok && time.Since(at) > time.Minute {
					t.Errorf("the warm tree's access time is %v, want now", at)
				}
				if !fi.ModTime().Equal(old) {
					t.Errorf("the warm tree's modification time moved to %v", fi.ModTime())
				}
			}
			fi, err := os.Stat(used)
			if err != nil || time.Since(fi.ModTime()) > time.Minute {
				t.Fatalf("the workspace's last use must be stamped now: %v, %v", fi, err)
			}
		})
	}
}

// TestOnlyATooLongPerUserPathIsPassedOver: a per-user workspace whose
// path cannot be judged is an error, not a base to pass over as too long.
func TestOnlyATooLongPerUserPathIsPassedOver(t *testing.T) {
	d, _, tmp, _ := withLongCacheDir(t, refusedBuild(t))
	withSeam(t, &tempWorkspaceFallbacks, []string{shortCacheDir(t)})
	withSeam(t, &checkBuildPath, func(p config.Paths, target string) error {
		if strings.HasPrefix(p.Home, tmp) {
			return fmt.Errorf("cannot resolve the path")
		}
		return firmware.CheckBuildPath(p, target)
	})
	_, err := d.Execute()
	if err == nil || err.Error() != "cannot resolve the path" {
		t.Fatalf("err = %v, want the path check's own error, with no fallback", err)
	}
}

// TestFreshenLeavesTheLockPackagesDirectoriesBe: lock.Acquire makes its
// temporary and set-aside directories beside the workspace lock, inside
// the workspace, and a builder that is about to be refused makes them
// while another builds. Emptying a stale workspace keeps them, and
// neither branch fails when one vanishes under the walk.
func TestFreshenLeavesTheLockPackagesDirectoriesBe(t *testing.T) {
	t.Run("kept when emptied", func(t *testing.T) {
		home := t.TempDir()
		sibling := filepath.Join(home, "."+workspaceLock+".tmp-planted")
		if err := os.MkdirAll(sibling, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, "old"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := freshenWorkspace(home); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(sibling); err != nil {
			t.Fatalf("the lock's sibling was removed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(home, "old")); err == nil {
			t.Fatal("the stale tree was kept")
		}
	})
	for _, warm := range []bool{true, false} {
		t.Run(fmt.Sprintf("a refused builder alongside, warm=%v", warm), func(t *testing.T) {
			home := t.TempDir()
			chmodDir(t, home, 0o700)
			for i := 0; i < 200; i++ {
				if err := os.MkdirAll(filepath.Join(home, "build", fmt.Sprint(i)), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			l, err := lock.Acquire(filepath.Join(home, workspaceLock), 0)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Release()
			stop := make(chan struct{})
			done := make(chan struct{})
			go func() {
				defer close(done)
				for {
					select {
					case <-stop:
						return
					default:
					}
					if _, err := lock.Acquire(filepath.Join(home, workspaceLock), 0); err == nil {
						t.Error("a second Acquire was not refused")
						return
					}
				}
			}()
			for i := 0; i < 200; i++ {
				if warm {
					if err := writeStamp(filepath.Join(home, workspaceUsedStamp)); err != nil {
						t.Fatal(err)
					}
				} else {
					os.Remove(filepath.Join(home, workspaceUsedStamp))
				}
				if err := freshenWorkspace(home); err != nil {
					close(stop)
					<-done
					t.Fatalf("freshen beside a refused builder: %v", err)
				}
			}
			close(stop)
			<-done
		})
	}
}

// TestAnEntryVanishingMidWalkIsNoError: whatever the walk finds gone was
// not this build's to keep warm.
func TestAnEntryVanishingMidWalkIsNoError(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "gone", "deeper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeStamp(filepath.Join(home, workspaceUsedStamp)); err != nil {
		t.Fatal(err)
	}
	withSeam(t, &afterWorkspaceList, func(home string) {
		if err := os.RemoveAll(filepath.Join(home, "gone")); err != nil {
			t.Fatal(err)
		}
	})
	if err := freshenWorkspace(home); err != nil {
		t.Fatalf("an entry gone before the walk reached it: %v", err)
	}
}

// TestNoTestReachesTheRealTmp: TestMain's guard is in force.
func TestNoTestReachesTheRealTmp(t *testing.T) {
	if len(tempWorkspaceFallbacks) != 0 {
		t.Fatalf("tempWorkspaceFallbacks = %v, want none outside a test that names one", tempWorkspaceFallbacks)
	}
	if os.TempDir() == "/tmp" {
		t.Fatal("TMPDIR is the real /tmp")
	}
}
