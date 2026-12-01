package mojaveinstaller

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mavergreen/packer-plugin-macosx/internal/fetch"
	"github.com/Mavergreen/packer-plugin-macosx/internal/pins"
)

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// appleNames is each installer row's file name, as Apple's catalogue names it.
var appleNames = map[string]string{
	"apple-mojave-installassistantauto":       "InstallAssistantAuto.pkg",
	"apple-mojave-installesddmg":              "InstallESDDmg.pkg",
	"apple-mojave-installesddmg-chunklist":    "InstallESDDmg.chunklist",
	"apple-mojave-recoveryhdmetadmg":          "RecoveryHDMetaDmg.pkg",
	"apple-mojave-basesystem-dmg":             "BaseSystem.dmg",
	"apple-mojave-basesystem-chunklist":       "BaseSystem.chunklist",
	"apple-mojave-applediagnostics-dmg":       "AppleDiagnostics.dmg",
	"apple-mojave-applediagnostics-chunklist": "AppleDiagnostics.chunklist",
	"apple-mojave-installinfo":                "InstallInfo.plist",
	"apple-mojave-osinstall-mpkg":             "OSInstall.mpkg",
	"apple-mojave-majorosinfo":                "MajorOSInfo.pkg",
	"apple-mojave-dist":                       "061-26589.English.dist",
}

// fakeCDN serves each file's name as its content, and counts requests.
func fakeCDN(t *testing.T, corrupt string) (*httptest.Server, *int32) {
	t.Helper()
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		name := path.Base(r.URL.Path)
		body := "content of " + name
		if name == corrupt {
			body = "tampered"
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

func useRegistry(t *testing.T, base string) {
	t.Helper()
	var b strings.Builder
	for _, name := range fetch.MojaveInstallerNames() {
		f := appleNames[name]
		fmt.Fprintf(&b, "%s\t%s/content/downloads/17/32/%s\t%s\n", name, base, f, sum([]byte("content of "+f)))
	}
	reg, err := pins.Parse(strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	saved, savedCheck := loadRegistry, hostCheck
	loadRegistry = func() (*pins.Registry, error) { return reg, nil }
	hostCheck = func(string) error { return nil }
	t.Cleanup(func() { loadRegistry, hostCheck = saved, savedCheck })
}

// TestRefusesAHostWithoutWhat10_14NeedsBeforeDownloading: a host without
// SSE4.2 or POPCNT is refused before 6.5 GB of Apple's files come down,
// not after (the media data source, which needs them, runs only later).
func TestRefusesAHostWithoutWhat10_14NeedsBeforeDownloading(t *testing.T) {
	srv, n := fakeCDN(t, "")
	useRegistry(t, srv.URL)
	var asked string
	hostCheck = func(r string) error { asked = r; return errors.New("this host's CPU lacks popcnt") }
	_, err := execute(t, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "popcnt") {
		t.Fatalf("got %v, want the host check's refusal", err)
	}
	if asked != "mojave" {
		t.Errorf("asked the host check for %q, want mojave", asked)
	}
	if got := atomic.LoadInt32(n); got != 0 {
		t.Errorf("fetched %d files before refusing", got)
	}
}

// TestLinkOrCopyStreamsAcrossFilesystems: where no hard link can be made,
// the copy is streamed and lands whole, never half-written under dst.
func TestLinkOrCopyStreamsAcrossFilesystems(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	if err := os.WriteFile(src, []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved := link
	link = func(string, string) error { return errors.New("cross-device link") }
	t.Cleanup(func() { link = saved })
	dst := filepath.Join(t.TempDir(), "dst")
	if err := linkOrCopy(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); string(b) != "content" {
		t.Errorf("dst holds %q", b)
	}
	if m, _ := filepath.Glob(dst + ".*"); len(m) != 0 {
		t.Errorf("left %v beside dst", m)
	}
}

func execute(t *testing.T, cache string) (map[string]string, error) {
	t.Helper()
	var d Datasource
	if err := d.Configure(map[string]interface{}{"cache_dir": cache}); err != nil {
		t.Fatal(err)
	}
	v, err := d.Execute()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for k, x := range v.AsValueMap() {
		out[k] = x.AsString()
	}
	return out, nil
}

func TestFetchesEveryPinnedFile(t *testing.T) {
	srv, _ := fakeCDN(t, "")
	useRegistry(t, srv.URL)
	out, err := execute(t, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out["build"] != "18G103" {
		t.Fatalf("build = %q, want 18G103", out["build"])
	}
	for _, f := range appleNames {
		got, err := os.ReadFile(filepath.Join(out["path"], f))
		if err != nil || string(got) != "content of "+f {
			t.Errorf("%s: %q, %v", f, got, err)
		}
	}
}

func TestRefusesWrongChecksum(t *testing.T) {
	srv, _ := fakeCDN(t, "BaseSystem.dmg")
	useRegistry(t, srv.URL)
	_, err := execute(t, t.TempDir())
	want := sum([]byte("content of BaseSystem.dmg"))
	if err == nil || !strings.Contains(err.Error(), "BaseSystem.dmg") || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), sum([]byte("tampered"))) {
		t.Fatalf("err = %v; want one naming BaseSystem.dmg, %s and the tampered sum", err, want)
	}
}

func TestReusesStore(t *testing.T) {
	srv, n := fakeCDN(t, "")
	useRegistry(t, srv.URL)
	cache := t.TempDir()
	first, err := execute(t, cache)
	if err != nil {
		t.Fatal(err)
	}
	before := atomic.LoadInt32(n)
	second, err := execute(t, cache)
	if err != nil {
		t.Fatal(err)
	}
	if atomic.LoadInt32(n) != before {
		t.Fatalf("%d requests on the second Execute, want 0", atomic.LoadInt32(n)-before)
	}
	if first["path"] != second["path"] {
		t.Fatalf("paths %q and %q differ", first["path"], second["path"])
	}
}
