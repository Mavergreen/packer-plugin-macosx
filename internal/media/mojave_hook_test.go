package media

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// mojaveHook runs assets/guest/autoinstall/mojave/autoinstall.sh in the
// foreground against a fake stage volume and stub diskutil, installer and
// startosinstall, each of which only appends its arguments to calls. The
// stubs are named by path, never put on PATH: nothing here can reach this
// host's own disks. disks is diskutil's view: whole disk -> "gpt" or
// "blank:<bytes>".
func mojaveHook(t *testing.T, disks map[string]string, assembled bool, env ...string) (calls string, log string, err error) {
	t.Helper()
	dir := t.TempDir()
	stage, files := filepath.Join(dir, "stage"), filepath.Join(dir, "files")
	callf := filepath.Join(dir, "calls")
	os.MkdirAll(stage, 0o755)
	app := filepath.Join(stage, "Applications", "Install macOS Mojave.app", "Contents")
	for _, d := range []string{filepath.Join(files, "installer"), filepath.Join(app, "Resources")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if assembled {
		os.MkdirAll(filepath.Join(app, "SharedSupport"), 0o755)
	}
	for _, f := range []string{filepath.Join(files, "installer", "061-26589.English.dist"), filepath.Join(files, "guest-macosx-firstboot.pkg")} {
		os.WriteFile(f, nil, 0o644)
	}
	stub := func(src, dst string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "mojave-hook", src))
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, dst)
		if err := os.WriteFile(p, b, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var list strings.Builder
	for d, kind := range disks {
		list.WriteString("/dev/" + d + " (internal, physical):\n")
		info := "   Content (IOContent):       None\n   Disk Size: 64.4 GB (" + strings.TrimPrefix(kind, "blank:") + " Bytes)\n"
		if kind == "gpt" {
			list.WriteString("   1: EFI EFI " + d + "s1\n")
			info = "   Content (IOContent):       GUID_partition_scheme\n   Disk Size: 1.0 GB (1000000000 Bytes)\n"
		}
		os.WriteFile(filepath.Join(dir, "info."+d), []byte(info), 0o644)
	}
	os.WriteFile(filepath.Join(dir, "list"), []byte(list.String()), 0o644)
	diskutil := stub("diskutil.sh", "diskutil")
	installer := stub("installer.sh", "installer")
	common := stub("common.sh", "common")
	stub("startosinstall.sh", filepath.Join("stage", "Applications", "Install macOS Mojave.app", "Contents", "Resources", "startosinstall"))
	logf := filepath.Join(dir, "hook.log")
	cmd := exec.Command("/bin/sh", "../../assets/guest/autoinstall/mojave/autoinstall.sh")
	cmd.Env = append(os.Environ(),
		"GUEST_MACOSX_AUTOINSTALL_FOREGROUND=1", "GUEST_MACOSX_STAGE="+stage, "GUEST_MACOSX_FILES="+files,
		"GUEST_MACOSX_DISKUTIL="+diskutil, "GUEST_MACOSX_INSTALLER="+installer,
		"GUEST_MACOSX_AUTOINSTALL_LOG="+logf, "GUEST_MACOSX_LOGGER=/bin/true", "STUB_DIR="+dir, "GUEST_MACOSX_COMMON="+common,
		"GUEST_MACOSX_TARGET_WAIT=0", "GUEST_MACOSX_GIVE_UP_SLEEP=0")
	for _, e := range env {
		if e == "STAGE_LATE" {
			// The stage volume mounts only after the hook starts, as
			// 10.14.6's does (MEASURED 2026-11-30): it is moved into
			// place by diskutil's first `list`.
			os.Rename(stage, stage+".late")
			e = "STUB_STAGE_LATE=" + stage + ".late"
		}
		cmd.Env = append(cmd.Env, e)
	}
	err = cmd.Run()
	c, _ := os.ReadFile(callf)
	// The follower runs in the background: give its stub a moment to
	// write its line before the log is read.
	var l []byte
	for i := 0; i < 40; i++ {
		l, _ = os.ReadFile(logf)
		if bytes.Contains(l, []byte("common-stub: only=stream_logs")) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	return string(c), string(l), err
}

func TestMojaveHookAssemblesErasesAndInstalls(t *testing.T) {
	calls, log, err := mojaveHook(t, map[string]string{"disk0": "blank:64424509440", "disk1": "gpt", "disk2": "gpt"}, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	lines := strings.Split(strings.TrimSpace(calls), "\n")
	if len(lines) != 3 {
		t.Fatalf("calls:\n%s\nlog:\n%s", calls, log)
	}
	for i, want := range []string{
		"installer CM_BUILD=CM_BUILD -pkg ", "diskutil eraseDisk APFS Mojave GPT disk0",
		"startosinstall --volume /Volumes/Mojave --agreetolicense --nointeraction --installpackage ",
	} {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("call %d = %q; want it to start %q", i+1, lines[i], want)
		}
	}
	if !strings.HasSuffix(lines[0], "/files/installer/061-26589.English.dist -target "+filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(strings.Fields(lines[0])[3]))), "stage")) {
		t.Errorf("assembly does not read the media's files onto the stage volume: %q", lines[0])
	}
	if !strings.HasSuffix(lines[2], "/files/guest-macosx-firstboot.pkg --rebootdelay 10") {
		t.Errorf("startosinstall is not handed the media's package: %q", lines[2])
	}
}

func TestMojaveHookSkipsAssemblyAlreadyDone(t *testing.T) {
	calls, log, err := mojaveHook(t, map[string]string{"disk0": "blank:64424509440", "disk1": "gpt"}, true)
	if err != nil || strings.Contains(calls, "installer ") || !strings.Contains(calls, "startosinstall ") {
		t.Fatalf("err %v; calls:\n%s\nlog:\n%s", err, calls, log)
	}
}

func TestMojaveHookErasesNothingWithoutOneTarget(t *testing.T) {
	for name, disks := range map[string]map[string]string{
		"none":      {"disk0": "gpt", "disk1": "gpt"},
		"two":       {"disk0": "blank:64424509440", "disk3": "blank:64424509440", "disk1": "gpt"},
		"too small": {"disk0": "blank:8589934592", "disk1": "gpt"},
	} {
		calls, log, err := mojaveHook(t, disks, false)
		if err == nil || strings.Contains(calls, "diskutil ") || strings.Contains(calls, "startosinstall") || !strings.Contains(log, "GIVING UP") {
			t.Errorf("%s: err %v; calls:\n%s\nlog:\n%s", name, err, calls, log)
		}
	}
}

func TestTargetVolumeMojave(t *testing.T) {
	if got := TargetVolume("mojave"); got != "Mojave" {
		t.Fatalf("TargetVolume(mojave) = %q", got)
	}
}

// TestAutoinstallFilesForMojave: 10.14's media carries its own hook, the
// rc.cdrom.local that runs startosinstall, and 10.9's beside it in the
// media's files for its follower and refusal; no minstallconfig.xml or
// OSInstall.collection, which only the 10.9 and 10.6 installers read.
func TestAutoinstallFilesForMojave(t *testing.T) {
	got := AutoinstallFilesFor("mojave")
	want := []AutoinstallFile{
		{"mojave/autoinstall.sh", "private/etc/rc.cdrom.local", 0o755},
		{"autoinstall.sh", "guest-macosx/autoinstall-common.sh", 0o755},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("AutoinstallFilesFor(mojave) = %v; want %v", got, want)
	}
	data, err := os.ReadFile("../../assets/guest/autoinstall/" + got[0].Source)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\nVOLNAME=${GUEST_MACOSX_TARGET_VOLUME:-Mojave}\n"); n != 1 {
		t.Fatalf("the hook names its volume %d times; want once", n)
	}
	if n := strings.Count(string(data), "\nFILES=${GUEST_MACOSX_FILES:-/"+MojaveFilesDir+"}\n"); n != 1 {
		t.Fatalf("the hook looks for its files outside /%s", MojaveFilesDir)
	}
}

// TestTheMojaveInjectablesTar: the hook in /etc, and the installer's
// files, the first-boot package and the updates under /guest-macosx,
// streamed byte for byte.
func TestTheMojaveInjectablesTar(t *testing.T) {
	dir := t.TempDir()
	inst := filepath.Join(dir, "installer")
	os.MkdirAll(inst, 0o755)
	for _, n := range []string{"InstallESDDmg.pkg", "061-26589.English.dist"} {
		os.WriteFile(filepath.Join(inst, n), []byte("apple:"+n), 0o644)
	}
	// The store's own markers, which every cache directory holds
	// (internal/store): never Apple's files, never carried.
	os.WriteFile(filepath.Join(inst, "complete"), nil, 0o644)
	os.WriteFile(filepath.Join(inst, "inputs"), []byte("x\n"), 0o644)
	fb := filepath.Join(dir, "archive.pkg")
	os.WriteFile(fb, []byte("xar!archive"), 0o644)
	up := filepath.Join(dir, "SecUpd2021-005Mojave.pkg")
	os.WriteFile(up, []byte("xar!update"), 0o644)
	var buf bytes.Buffer
	in := Injectables{Release: "mojave", Autoinstall: true, FirstbootPkg: fb, ExtraPkgs: []string{up}, InstallerDir: inst, InstallerFiles: []string{"InstallESDDmg.pkg", "061-26589.English.dist"}}
	if err := in.WriteTar(&buf, nil); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		got[h.Name] = fmt.Sprintf("%o:%s", h.Mode, b)
	}
	hook, _ := os.ReadFile("../../assets/guest/autoinstall/mojave/autoinstall.sh")
	common, _ := os.ReadFile("../../assets/guest/autoinstall/autoinstall.sh")
	common = bytes.Replace(common, []byte("\nVOLNAME=${GUEST_MACOSX_TARGET_VOLUME:-Mavericks}\n"), []byte("\nVOLNAME=${GUEST_MACOSX_TARGET_VOLUME:-Mojave}\n"), 1)
	want := map[string]string{
		"private/etc/rc.cdrom.local":                    "755:" + string(hook),
		"guest-macosx/autoinstall-common.sh":            "755:" + string(common),
		"guest-macosx/guest-macosx-firstboot.pkg":       "644:xar!archive",
		"guest-macosx/SecUpd2021-005Mojave.pkg":         "644:xar!update",
		"guest-macosx/installer/InstallESDDmg.pkg":      "644:apple:InstallESDDmg.pkg",
		"guest-macosx/installer/061-26589.English.dist": "644:apple:061-26589.English.dist",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("tar:\n%v\nwant:\n%v", got, want)
	}
}

func TestInstallerDirIsMojavesAlone(t *testing.T) {
	in := Injectables{Release: "snowleopard", Autoinstall: true, InstallerDir: t.TempDir()}
	if err := in.WriteTar(io.Discard, nil); err == nil {
		t.Fatal("a 10.6 build carried an installer directory")
	}
}

// TestAMissingInstallerFileIsRefused: a pinned name the directory lacks is
// an error naming it, not a medium without it.
func TestAMissingInstallerFileIsRefused(t *testing.T) {
	in := Injectables{Release: "mojave", Autoinstall: true, InstallerDir: t.TempDir(), InstallerFiles: []string{"InstallESDDmg.pkg"}}
	if err := in.WriteTar(io.Discard, nil); err == nil || !strings.Contains(err.Error(), "InstallESDDmg.pkg") {
		t.Fatalf("WriteTar = %v, want an error naming InstallESDDmg.pkg", err)
	}
}

// TestMojaveHookWaitsForTheStage: rc.install sources the hook before
// DiskArbitration has mounted the stage volume (MEASURED 2026-11-30: the
// hook gave up at once on a stage mounted moments later), so it waits for
// it as it waits for the target, and gives up only after the wait,
// saying how long it waited.
func TestMojaveHookWaitsForTheStage(t *testing.T) {
	disks := map[string]string{"disk0": "blank:64424509440", "disk1": "gpt"}
	calls, log, err := mojaveHook(t, disks, false, "STAGE_LATE", "GUEST_MACOSX_TARGET_WAIT=4")
	if err != nil || !strings.Contains(calls, "startosinstall") {
		t.Fatalf("a stage that mounts late: err %v, calls %q\n%s", err, calls, log)
	}
	calls, log, err = mojaveHook(t, disks, false, "STAGE_LATE", "STUB_STAGE_NEVER=1", "GUEST_MACOSX_TARGET_WAIT=2")
	if err == nil || strings.Contains(calls, "diskutil ") || !strings.Contains(log, "GIVING UP: no ") || !strings.Contains(log, "after 2s") {
		t.Fatalf("a stage that never mounts: err %v, calls %q\n%s", err, calls, log)
	}
}

// TestMojaveHookFollowsItsLogWith109sFollower: the hook never opens the
// serial port itself -- a write to 10.14's /dev/cu.serial1 blocked the
// hook for good (MEASURED 2026-11-30) -- but starts 10.9's log follower
// once, at the start, which holds the port open at 115200 baud with
// clocal -crtscts; and when it gives up, 10.9's refusal ends the build
// on SSH, naming why.
func TestMojaveHookFollowsItsLogWith109sFollower(t *testing.T) {
	_, log, err := mojaveHook(t, map[string]string{"disk0": "blank:64424509440", "disk1": "gpt"}, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if n := strings.Count(log, "common-stub: only=stream_logs "); n != 1 {
		t.Errorf("the follower started %d times, want once:\n%s", n, log)
	}
	if strings.Contains(log, "only=refuse_logins") {
		t.Errorf("a good install refused logins:\n%s", log)
	}
	_, log, err = mojaveHook(t, map[string]string{"disk0": "gpt"}, false)
	if err == nil {
		t.Fatalf("no target, and the hook did not give up:\n%s", log)
	}
	if !strings.Contains(log, "common-stub: only=refuse_logins perl=/usr/bin/perl port=22 volume=Mojave args=the autoinstall hook gave up: no unpartitioned disk") {
		t.Errorf("giving up did not start the refusal on port 22:\n%s", log)
	}
}

// TestTheMojaveHookWritesNoSerialPort: the hook's own code names no
// serial device; only the follower does.
func TestTheMojaveHookWritesNoSerialPort(t *testing.T) {
	b, err := os.ReadFile("../../assets/guest/autoinstall/mojave/autoinstall.sh")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if strings.Contains(line, "/dev/cu.") || strings.Contains(line, "SERIAL_PORTS") {
			t.Errorf("line %d writes or names a serial port: %s", i+1, line)
		}
	}
}
