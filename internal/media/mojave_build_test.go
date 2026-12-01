package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Mavergreen/packer-plugin-macosx/internal/privops"
)

// mojaveVM answers the 10.14 build's passes as the real guest would: the
// media's installer files are the ones the test wrote, with bad's sum
// wrong.
type mojaveVM struct {
	t     *testing.T
	calls []vmCall
	sums  map[string]string
	bad   string
}

func (v *mojaveVM) Missing() []string { return nil }

func (v *mojaveVM) Run(_ context.Context, target string, payload []byte, disks []privops.Disk) ([]byte, error) {
	name := ""
	for _, n := range []string{"mojave/assemble-installer", "fix-ownership", "mojave/verify-installer"} {
		if bytes.Equal(payload, embedded(v.t, "assets/privops/"+n+".sh")) {
			name = n
		}
	}
	if name == "" {
		return nil, errors.New("an unknown payload")
	}
	v.calls = append(v.calls, vmCall{name: name, target: target, disks: append([]privops.Disk(nil), disks...)})
	var con strings.Builder
	if name == "mojave/verify-installer" {
		for n, s := range v.sums {
			if n == v.bad {
				s = strings.Repeat("0", 64)
			}
			con.WriteString("GUEST-MACOSX-SUM-MOJAVE " + s + "  " + n + "\r\n")
		}
	}
	con.WriteString("GUEST-MACOSX-PRIVOPS-OK rc=0\r\n")
	return []byte(con.String()), nil
}

// mojaveInstaller is a fake mojave-installer directory, and each file's
// sha256 by name.
func mojaveInstaller(t *testing.T) (string, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	sums := map[string]string{}
	for _, n := range []string{"BaseSystem.dmg", "InstallESDDmg.pkg", "061-26589.English.dist"} {
		b := bytes.Repeat([]byte(n), 4096)
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o644); err != nil {
			t.Fatal(err)
		}
		s := sha256.Sum256(b)
		sums[n] = hex.EncodeToString(s[:])
	}
	// The store's own markers, as in every real cache directory.
	os.WriteFile(filepath.Join(dir, "complete"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "inputs"), []byte("x\n"), 0o644)
	return dir, sums
}

func mojaveRig(t *testing.T) (*rig, *mojaveVM, string) {
	t.Helper()
	g := newRig(t)
	dir, sums := mojaveInstaller(t)
	vm := &mojaveVM{t: t, sums: sums}
	g.b.VM = vm
	return g, vm, dir
}

func mojaveOptions(t *testing.T, dir string) Options {
	fb := filepath.Join(t.TempDir(), "archive.pkg")
	os.WriteFile(fb, []byte("xar!archive"), 0o644)
	return Options{Force: true, Injectables: Injectables{Autoinstall: true, FirstbootPkg: fb, InstallerDir: dir}}
}

// TestBuildMojaveRunsItsPasses: BaseSystem converted, copied and made
// unattended, ownership restored, and the installer's files read back in
// a fresh microVM; BaseSystem only ever read.
func TestBuildMojaveRunsItsPasses(t *testing.T) {
	g, vm, dir := mojaveRig(t)
	out, err := g.b.BuildMojave(context.Background(), dir, vm.sums, mojaveOptions(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range vm.calls {
		names = append(names, c.name)
		if c.target != out && !strings.HasSuffix(c.target, ".building") && filepath.Base(c.target) != filepath.Base(out) {
			t.Errorf("pass %s writes to %s", c.name, c.target)
		}
	}
	if want := []string{"mojave/assemble-installer", "fix-ownership", "mojave/verify-installer"}; !slices.Equal(names, want) {
		t.Fatalf("passes %v; want %v", names, want)
	}
	roles := []string{}
	for _, d := range vm.calls[0].disks {
		roles = append(roles, d.Role)
	}
	if !slices.Equal(roles, []string{"ro", "raw"}) {
		t.Fatalf("assembly's disks are %v; want BaseSystem read-only and the injectables' tar", roles)
	}
	if _, err := os.Stat(out + ".sha256"); err != nil {
		t.Fatal(err)
	}
}

func TestBuildMojaveRefusesAFileThatDidNotSurvive(t *testing.T) {
	g, vm, dir := mojaveRig(t)
	vm.bad = "InstallESDDmg.pkg"
	_, err := g.b.BuildMojave(context.Background(), dir, vm.sums, mojaveOptions(t, dir))
	if err == nil || !strings.Contains(err.Error(), "InstallESDDmg.pkg") {
		t.Fatalf("err = %v; want the damaged file named", err)
	}
}

func TestBuildMojaveRefusesAMissingFile(t *testing.T) {
	g, vm, dir := mojaveRig(t)
	want := map[string]string{"AppleDiagnostics.dmg": strings.Repeat("a", 64)}
	for k, v := range vm.sums {
		want[k] = v
	}
	_, err := g.b.BuildMojave(context.Background(), dir, want, mojaveOptions(t, dir))
	if err == nil || !strings.Contains(err.Error(), "AppleDiagnostics.dmg") {
		t.Fatalf("err = %v; want the missing file named", err)
	}
}

// TestCreateStage: an empty HFS+ volume the hook assembles the installer
// onto, named as the hook looks for it.
func TestCreateStage(t *testing.T) {
	g := newRig(t)
	p := filepath.Join(t.TempDir(), "stage.img")
	if err := CreateStage(context.Background(), g.r, p); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(StageMiB+2) << 20; fi.Size() != want {
		t.Fatalf("stage is %d bytes; want %d", fi.Size(), want)
	}
	hook := string(embedded(t, "assets/guest/autoinstall/mojave/autoinstall.sh"))
	if !strings.Contains(hook, "\nSTAGE=${GUEST_MACOSX_STAGE:-/Volumes/"+StageVolumeName+"}\n") {
		t.Fatalf("the hook does not look for the stage at /Volumes/%s", StageVolumeName)
	}
}
