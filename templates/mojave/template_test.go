// Package template holds the Mojave template's own tests: real packer
// against mojave.pkr.hcl, as templates/mavericks' and templates/snowleopard's
// tests do for theirs (internal/templatetest has the shared machinery).
package template

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zclconf/go-cty/cty"

	macosx "github.com/Mavergreen/packer-plugin-macosx"
	"github.com/Mavergreen/packer-plugin-macosx/internal/templatetest"
)

const osName = "mojave"

// The SMC device 10.14 needs (mojave.pkr.hcl, THE SMC), and the CPU lines
// the plan fixes: the build's default and the box's none level carry
// POPCNT, which 10.14 needs; avx and avx2 are 10.9's lines unchanged.
const (
	smcDevice = "isa-applesmc,osk=ourhardworkbythesewordsguardedpleasedontsteal(c)AppleComputerInc"
	cpuNone   = "Penryn,vendor=GenuineIntel,+ssse3,+sse4.1,+sse4.2,+popcnt"
	cpuAVX    = "SandyBridge,vendor=GenuineIntel,-x2apic,-tsc-deadline,enforce"
	cpuAVX2   = "IvyBridge,vendor=GenuineIntel,-x2apic,-tsc-deadline,+avx2,+fma,+bmi1,+bmi2,+movbe,+abm,enforce"
)

func TestValidate(t *testing.T) {
	root := templatetest.RepoRoot(t)
	packer := templatetest.PackerBinary(t)
	seed := templatetest.SeedPluginDir(t)

	tmp := t.TempDir()
	pluginDir := filepath.Join(tmp, "plugins")
	if err := templatetest.CopyTree(seed, pluginDir); err != nil {
		t.Fatalf("seeding plugin dir: %v", err)
	}
	templatetest.DevInstall(t, root, packer, pluginDir)
	cacheDir := filepath.Join(tmp, "cache")
	tmpl := templatetest.ShippedCopy(t, root, osName)
	elsewhere := filepath.Join(tmp, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		cmd := exec.Command(packer, append(args, tmpl)...)
		cmd.Dir = elsewhere
		cmd.Env = append(os.Environ(), "PACKER_PLUGIN_PATH="+pluginDir, "PACKER_CACHE_DIR="+cacheDir, "CHECKPOINT_DISABLE=1")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	t.Run("valid template", func(t *testing.T) {
		if out, err := run("validate"); err != nil {
			t.Fatalf("packer validate: %v\n%s", err, out)
		}
		if empty, err := templatetest.DirEmpty(cacheDir); err != nil || !empty {
			t.Errorf("packer validate ran a data source: %s is not empty (%v)", cacheDir, err)
		}
	})

	t.Run("updates=all is not 10.14's", func(t *testing.T) {
		out, err := run("validate", "-var", "updates=all")
		if err == nil {
			t.Fatalf("packer validate accepted updates=all:\n%s", out)
		}
		if !strings.Contains(out, "none, security") {
			t.Errorf("validate's error doesn't name the choices (none, security):\n%s", out)
		}
	})

	t.Run("openssh is not 10.14's", func(t *testing.T) {
		out, err := run("validate", "-var", "openssh=true")
		if err == nil {
			t.Fatalf("packer validate accepted an openssh variable:\n%s", out)
		}
	})

	t.Run("cpus=0 is refused", func(t *testing.T) {
		out, err := run("validate", "-var", "cpus=0")
		if err == nil {
			t.Fatalf("packer validate accepted cpus=0:\n%s", out)
		}
	})

	templatetest.ValidateDisplay(t, run)
}

func TestTheBuilderGetsTheDisplay(t *testing.T) {
	templatetest.QemuSourceTakesDisplay(t, osName, osName+".pkr.hcl")
}

func TestVagrantKeyMatchesEmbedded(t *testing.T) {
	got, err := os.ReadFile(filepath.Join(templatetest.RepoRoot(t), "templates", osName, "vagrant-standard-insecure-first-boot-only.key.rsa"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := fs.ReadFile(macosx.Files, "assets/vagrant/vagrant-standard-insecure-first-boot-only.key.rsa")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("templates/mojave's Vagrant key is not the embedded one")
	}
}

// TestTheVariablesNameNoMavericksPath: what `packer inspect` shows of
// this template's variables is about 10.14 and this directory.
func TestTheVariablesNameNoMavericksPath(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(templatetest.RepoRoot(t), "templates", osName, "variables.pkr.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(b), "\n") {
		l := strings.ToLower(line)
		if strings.Contains(l, "mavericks") || strings.Contains(l, "10.9") || strings.Contains(l, "openssh") {
			t.Errorf("variables.pkr.hcl line %d is about 10.9: %s", i+1, strings.TrimSpace(line))
		}
	}
	const key = "templates/mojave/vagrant-standard-insecure-first-boot-only.key.rsa"
	if !bytes.Contains(b, []byte(key)) {
		t.Errorf("ssh_private_key_file's description never names %s", key)
	}
}

func TestTheBuildsMachineIsTheOneShape(t *testing.T) {
	templatetest.CheckBuildMachine(t, osName, osName+".pkr.hcl")
}

func TestTheBoxsMachineIsTheOneShape(t *testing.T) {
	templatetest.CheckBoxMachine(t, osName, boxOverrides)
}

// TestTheBuildAndTheBoxHave1014sSMC: the build's qemuargs and the box's
// extra args each carry the SMC device once, exactly.
func TestTheBuildAndTheBoxHave1014sSMC(t *testing.T) {
	_, argv := templatetest.BuildMachine(t, osName, osName+".pkr.hcl")
	if n := countArg(argv, "-device", smcDevice); n != 1 {
		t.Errorf("the build has %d -device %s, want 1", n, smcDevice)
	}
	_, argv = templatetest.BoxMachine(t, osName, boxOverrides)
	if n := countArg(argv, "-device", smcDevice); n != 1 {
		t.Errorf("the box has %d -device %s, want 1", n, smcDevice)
	}
}

func countArg(argv []string, flag, value string) int {
	n := 0
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == flag && argv[i+1] == value {
			n++
		}
	}
	return n
}

// TestTheBuildAttachesTheStageWithSnapshot: the media's hook assembles the
// installer onto the stage disk, whose cached image must stay empty, so
// the build attaches it snapshot=on, from the media data source's
// stage_path.
func TestTheBuildAttachesTheStageWithSnapshot(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(templatetest.RepoRoot(t), "templates", osName, osName+".pkr.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	const want = `["-drive", "id=stage,if=none,format=raw,snapshot=on,file=${data.macosx-mojave-media.media.stage_path}"],`
	if !bytes.Contains(b, []byte(want)) {
		t.Errorf("mojave.pkr.hcl does not attach the stage as %s", want)
	}
	if !bytes.Contains(b, []byte(`["-device", "ide-hd,bus=ide.2,drive=stage"],`)) {
		t.Error("mojave.pkr.hcl does not put the stage on its own AHCI port")
	}
}

// TestTheCPULinesCarryPOPCNT: 10.14 needs SSE4.2 and POPCNT; the build's
// default and the box's none level carry them, and avx and avx2 are
// 10.9's lines (which do).
func TestTheCPULinesCarryPOPCNT(t *testing.T) {
	vars := templatetest.TemplateVars(t, osName, boxOverrides)
	if got := vars["cpu"].AsString(); got != cpuNone {
		t.Errorf("cpu defaults to %q, want %q", got, cpuNone)
	}
	text := templatetest.RenderBoxVagrantfile(t, osName, boxOverrides)
	for isa, want := range map[string]string{"": cpuNone, "none": cpuNone, "avx": cpuAVX, "avx2": cpuAVX2} {
		r := templatetest.RunBoxVagrantfile(t, text, "linux", map[string]string{"GUEST_MACOSX_CPU_ISA": isa})
		if r.Err != nil {
			t.Errorf("CPU_ISA=%q: the Vagrantfile raised: %v\n%s", isa, r.Err, r.Stderr)
			continue
		}
		if got := r.Provider("qemu")["cpu"]; got != want {
			t.Errorf("CPU_ISA=%q: cpu = %v, want %q", isa, got, want)
		}
	}
}

func TestTheLastProvisionerZeroFillsFreeSpace(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(templatetest.RepoRoot(t), "templates", osName, osName+".pkr.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	last := strings.LastIndex(s, "\n  provisioner \"")
	if last < 0 {
		t.Fatal("no provisioner")
	}
	block := s[last:]
	block = block[:strings.Index(block, "\n  }\n")]
	if !strings.Contains(block, "sudo dd if=/dev/zero of=/private/var/tmp/guest-macosx-zeros bs=1m") ||
		!strings.Contains(block, "sudo rm -f /private/var/tmp/guest-macosx-zeros") {
		t.Fatalf("the last provisioner does not zero free space and remove its file:\n%s", block)
	}
	if collect := strings.LastIndex(s[:last], "local.box_vagrantfile"); collect < 0 {
		t.Fatal("the zero-fill does not come after the box's Vagrantfile is collected")
	}
}

func TestTheTargetDriveStoresZerosAsHoles(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(templatetest.RepoRoot(t), "templates", osName, osName+".pkr.hcl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.Contains(line, `"id=target,`) {
			if !strings.Contains(line, "detect-zeroes=unmap") || !strings.Contains(line, "discard=unmap") {
				t.Fatalf("the target drive does not store zeros as holes:\n%s", line)
			}
			return
		}
	}
	t.Fatal("no target drive")
}

// boxOverrides is what the box Vagrantfile's rendering needs beyond the
// template's defaults: nothing, for 10.14 (the installer is fetched).
var boxOverrides = map[string]cty.Value{}

func TestBoxVagrantfileReadsTheGuestEnvironment(t *testing.T) {
	templatetest.CheckGuestEnvironment(t, osName, boxOverrides)
}

func TestTheGateReadsTheBoxsCPUCount(t *testing.T) {
	templatetest.CheckGateReadsTheCPUCount(t, osName, boxOverrides)
}

func TestTheBuildGivesQEMUAUUIDOfItsOwn(t *testing.T) {
	templatetest.CheckBuildUUID(t, osName, osName+".pkr.hcl")
}

func TestEachVagrantMachineHasItsOwnHostUUID(t *testing.T) {
	templatetest.CheckMachineIdentity(t, osName, boxOverrides)
}

func TestTheBuildGivesItsNICAnAddressOfItsOwn(t *testing.T) {
	templatetest.CheckBuildMAC(t, osName, osName+".pkr.hcl")
}

func TestTheInstallLogIsOutsideTheOutputDirectory(t *testing.T) {
	templatetest.CheckInstallLog(t, osName, osName+".pkr.hcl")
}

func TestAFailedInstallEndsTheBuild(t *testing.T) {
	templatetest.CheckHandshakeAttempts(t, osName, osName+".pkr.hcl")
}

func TestTheBuildsGuestReachesNothingOffLink(t *testing.T) {
	templatetest.CheckGuestNetwork(t, osName, osName+".pkr.hcl")
}

// TestBoxVagrantfileDeclaresItsCapabilities: the promises this box keeps,
// on the one line bin/gate-vm.sh reads (docs/decisions/0050); without
// updates, no security-updates.
func TestBoxVagrantfileDeclaresItsCapabilities(t *testing.T) {
	templatetest.CheckBoxCapabilities(t, osName, boxOverrides, []string{"ssh", "modern-ssh", "sudo", "security-updates"})
	none := map[string]cty.Value{"updates": cty.StringVal("none")}
	for k, v := range boxOverrides {
		none[k] = v
	}
	templatetest.CheckBoxCapabilities(t, osName, none, []string{"ssh", "modern-ssh", "sudo"})
}

func TestBoxVagrantfileNamesItsRelease(t *testing.T) {
	templatetest.CheckBoxRelease(t, osName, boxOverrides, "10.14")
}

func TestTheBuildOpensAQMPSocket(t *testing.T) {
	templatetest.CheckQMPSocket(t, osName, osName+".pkr.hcl")
}
