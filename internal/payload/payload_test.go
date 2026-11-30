package payload

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Mavergreen/packer-plugin-macosx"
	"github.com/Mavergreen/packer-plugin-macosx/internal/proc"
	"golang.org/x/crypto/ssh"
)

// --- test helpers ----------------------------------------------------

func rsaPubKey(t *testing.T) []byte {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return ssh.MarshalAuthorizedKey(pub)
}

func ed25519PubKey(t *testing.T) []byte {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return ssh.MarshalAuthorizedKey(sshPub)
}

// fakePkg writes a fake flat package -- "xar!" plus filler, never Apple's
// bytes -- at dir/name, and returns its path.
func fakePkg(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("xar!not a real package, just filler for the tests"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// extractPostinstall reads the one file a flatPackage's Scripts member
// carries.
func extractPostinstall(t *testing.T, pkg []byte) []byte {
	t.Helper()
	_, members, err := readXar(pkg)
	if err != nil {
		t.Fatal(err)
	}
	scripts, ok := members["Scripts"]
	if !ok {
		t.Fatal("package has no Scripts member")
	}
	raw := gunzip(t, scripts)
	entries, err := readODC(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name == "./postinstall" {
			return e.Data
		}
	}
	t.Fatal("Scripts has no ./postinstall entry")
	return nil
}

// golden reads testdata/golden/<name> (testdata/golden/README.md says
// what each file is).
func golden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(repoRoot(), "internal", "payload", "testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// updateGoldens is how the postinstall goldens change: when a guest
// asset under assets/guest/ or the conf's text changes on purpose,
// `go test ./internal/payload -run PostinstallGolden -update` rewrites
// them from what the code now produces, and the diff is reviewed and
// committed with the change (testdata/golden/README.md).
var updateGoldens = flag.Bool("update", false, "rewrite testdata/golden/postinstall-*.golden from the code's output (see testdata/golden/README.md)")

// postinstallGolden is golden for the postinstall goldens, or,
// under -update, writes got over the golden and returns it.
func postinstallGolden(t *testing.T, name string, got []byte) []byte {
	t.Helper()
	if *updateGoldens {
		p := filepath.Join(repoRoot(), "internal", "payload", "testdata", "golden", name)
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("rewrote %s: review the diff before committing it", p)
	}
	return golden(t, name)
}

// fixedRSAKey and fixedEd25519Key are the keys the postinstall goldens
// were made with: a golden comparison needs the same bytes every run, so
// the postinstall golden tests use these fixed keys
// (testdata/golden/README.md). rsaPubKey and ed25519PubKey (below)
// generate a fresh key for every other test.
func fixedRSAKey(t *testing.T) []byte     { return golden(t, "fixed-rsa.pub") }
func fixedEd25519Key(t *testing.T) []byte { return golden(t, "fixed-ed25519.pub") }

// requireBash5 skips unless the bash on PATH is version 5 or later.
// bashQuote is bash 5's printf %q; macOS's /bin/bash is 3.2 (the go-macos CI job's), whose %q quotes
// differently, so comparing against it would fail for no reason
// connected to this code.
func requireBash5(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	out, err := exec.Command("bash", "-c", `echo "${BASH_VERSINFO[0]}"`).Output()
	if err != nil {
		t.Skipf("cannot ask bash its version: %v", err)
	}
	if major, err := strconv.Atoi(strings.TrimSpace(string(out))); err != nil || major < 5 {
		t.Skipf("bash major version %q: printf %%q before bash 5 is not what bashQuote reproduces", strings.TrimSpace(string(out)))
	}
}

func TestBashQuoteMatchesBash(t *testing.T) {
	requireBash5(t)
	corpus := []string{
		"mavsuser", "Mavericks User", "/bin/bash", "a.pkg b.pkg ", "it's",
		"$HOME", "~root", "a=~b", "#x", "x#", "100%", "a,b", "semi;colon",
		`""`, `back\slash`,
	}
	for _, s := range corpus {
		got, err := bashQuote(s)
		if err != nil {
			t.Errorf("bashQuote(%q): %v", s, err)
			continue
		}
		out, err := exec.Command("bash", "-c", `printf %q "$1"`, "_", s).Output()
		if err != nil {
			t.Fatalf("bash printf %%q: %v", err)
		}
		if got != string(out) {
			t.Errorf("bashQuote(%q) = %q, bash printf %%q gives %q", s, got, out)
		}
	}
	for _, c := range []byte{0x00, 0x01, 0x09, 0x0a, 0x7f, 0x80, 0xff} {
		if _, err := bashQuote(string([]byte{c})); err == nil {
			t.Errorf("bashQuote(0x%02x): want an error, got none", c)
		}
	}
}

// TestConfDefaultsMatchThePostinstallGoldenByteForByte: the postinstall
// assembled from the default Config and fixedRSAKey.
func TestConfDefaultsMatchThePostinstallGoldenByteForByte(t *testing.T) {
	key := fixedRSAKey(t)

	c := DefaultConfig()
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Postinstall(conf, key)
	if err != nil {
		t.Fatal(err)
	}

	want := postinstallGolden(t, "postinstall-defaults.golden", got)
	if !bytes.Equal(got, want) {
		t.Fatalf("postinstall differs from its golden:\n--- got ---\n%s\n--- golden ---\n%s", got, want)
	}
}

// TestConfWithOpenSSHAndUpdatesMatchesThePostinstallGolden: the
// postinstall assembled from fixedEd25519Key and these fixed-content
// packages.
func TestConfWithOpenSSHAndUpdatesMatchesThePostinstallGolden(t *testing.T) {
	dir := t.TempDir()
	key := fixedEd25519Key(t)

	base := fakePkg(t, dir, "openssh-6.9p1-mavericks.2-base.pkg")
	replace := fakePkg(t, dir, "openssh-6.9p1-mavericks.2-replace.pkg")
	upd := fakePkg(t, dir, "guest-macosx-update-01-SecUpd2016-004Mavericks.pkg")

	c := DefaultConfig()
	c.OpenSSHPkgs = []string{base, replace}
	c.OpenSSHTag = "10.5p1-mavericks.2"
	// The staged path: its base IS the media's name.
	c.UpdatePkgs = []MediaFile{{Path: upd, Name: filepath.Base(upd)}}
	c.Updates = "security"

	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Postinstall(conf, key)
	if err != nil {
		t.Fatal(err)
	}

	want := postinstallGolden(t, "postinstall-openssh-updates.golden", got)
	if !bytes.Equal(got, want) {
		t.Fatalf("postinstall differs from its golden:\n--- got ---\n%s\n--- golden ---\n%s", got, want)
	}
}

// TestConfWithPasswordMatchesThePostinstallGolden: the postinstall
// assembled from fixedRSAKey with the password hunter2.
func TestConfWithPasswordMatchesThePostinstallGolden(t *testing.T) {
	key := fixedRSAKey(t)

	c := DefaultConfig()
	c.Password = "hunter2"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Postinstall(conf, key)
	if err != nil {
		t.Fatal(err)
	}

	want := postinstallGolden(t, "postinstall-password.golden", got)
	if !bytes.Equal(got, want) {
		t.Fatalf("postinstall with a password differs from its golden:\n--- got ---\n%s\n--- golden ---\n%s", got, want)
	}
}

// TestConfPlacesThePasswordLineLast checks the conf's line order
// directly: header; account fields; GUEST_MACOSX_FB_ADMIN_GID; OpenSSH block;
// updates block; password last. TestConfWithPasswordMatchesThePostinstallGolden
// above already holds this byte for byte; this test pins the same fact
// at the Conf level.
func TestConfPlacesThePasswordLineLast(t *testing.T) {
	c := DefaultConfig()
	c.Password = "hunter2"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(conf), "\n"), "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "GUEST_MACOSX_FB_PASSWORD=") {
		t.Fatalf("GUEST_MACOSX_FB_PASSWORD is not the last line:\n%s", conf)
	}
}

// TestConfCarriesSudo: a build that asks for Sudo gets GUEST_MACOSX_FB_SUDO=1;
// DefaultConfig's own build (Sudo unset) gets GUEST_MACOSX_FB_SUDO=0 -- unlike
// the OpenSSH and updates blocks, Sudo is always written, the same way
// GUEST_MACOSX_FB_AUTOLOGIN always is, so a default conf still says explicitly
// that sudo was not asked for.
func TestConfCarriesSudo(t *testing.T) {
	c := DefaultConfig()
	c.Sudo = true
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(conf, []byte("GUEST_MACOSX_FB_SUDO=1")) {
		t.Fatalf("conf does not carry GUEST_MACOSX_FB_SUDO=1:\n%s", conf)
	}
}

func TestDefaultConfigConfCarriesNoSudo(t *testing.T) {
	conf, err := Conf(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(conf, []byte("GUEST_MACOSX_FB_SUDO=0")) {
		t.Fatalf("conf does not carry GUEST_MACOSX_FB_SUDO=0:\n%s", conf)
	}
}

func TestANoneConfSaysNothingAboutUpdates(t *testing.T) {
	conf, err := Conf(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(conf, []byte("GUEST_MACOSX_FB_UPDATES")) {
		t.Fatalf("a conf built with updates none mentions updates:\n%s", conf)
	}
}

// TestConfErrorsNameTheOffendingField: a value Conf cannot quote must say which Config field it came from, not just
// bashQuote's own bare complaint about the byte it choked on.
func TestConfErrorsNameTheOffendingField(t *testing.T) {
	c := DefaultConfig()
	c.RealName = "bad\x01name"
	_, err := Conf(c)
	if err == nil || !strings.Contains(err.Error(), "RealName") {
		t.Fatalf("want an error naming RealName, got %v", err)
	}
}

func TestKeyRules(t *testing.T) {
	dir := t.TempDir()

	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("ed25519 without OpenSSH is refused", func(t *testing.T) {
		c := DefaultConfig()
		c.SSHKey = write("e1.pub", ed25519PubKey(t))
		_, err := validateConfig(c, t.Logf)
		if err == nil || !strings.Contains(err.Error(), "6.5") {
			t.Fatalf("want an error mentioning 6.5, got %v", err)
		}
	})

	t.Run("ed25519 with OpenSSH is accepted", func(t *testing.T) {
		c := DefaultConfig()
		c.SSHKey = write("e2.pub", ed25519PubKey(t))
		c.OpenSSHPkgs = []string{fakePkg(t, dir, "b1.pkg"), fakePkg(t, dir, "b2.pkg")}
		c.OpenSSHTag = "10.5p1-mavericks.2"
		if _, err := validateConfig(c, t.Logf); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("a private key is refused", func(t *testing.T) {
		c := DefaultConfig()
		c.SSHKey = write("priv", []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY-----\n"))
		_, err := validateConfig(c, t.Logf)
		if err == nil || !strings.Contains(err.Error(), "PRIVATE") {
			t.Fatalf("want an error mentioning PRIVATE, got %v", err)
		}
	})

	t.Run("not a key is refused", func(t *testing.T) {
		c := DefaultConfig()
		c.SSHKey = write("notkey", []byte("not a key\n"))
		if _, err := validateConfig(c, t.Logf); err == nil {
			t.Fatal("want an error")
		}
	})

	t.Run("a missing file is refused", func(t *testing.T) {
		c := DefaultConfig()
		c.SSHKey = filepath.Join(dir, "does-not-exist.pub")
		if _, err := validateConfig(c, t.Logf); err == nil {
			t.Fatal("want an error")
		}
	})

	// A comment above the real key must not hide it: a key file with
	// "# my laptop key" on line 1 and "ssh-ed25519 ..." on line 2 is an
	// Ed25519 key, refused without OpenSSH with the Ed25519/6.5
	// message -- not a key of type "#".
	t.Run("a commented Ed25519 key is refused without OpenSSH", func(t *testing.T) {
		c := DefaultConfig()
		c.SSHKey = write("commented-ed25519.pub", append([]byte("# my laptop key\n"), ed25519PubKey(t)...))
		_, err := validateConfig(c, t.Logf)
		if err == nil || !strings.Contains(err.Error(), "6.5") {
			t.Fatalf("want an error mentioning 6.5, got %v", err)
		}
	})

	t.Run("a commented Ed25519 key is accepted with OpenSSH", func(t *testing.T) {
		c := DefaultConfig()
		c.SSHKey = write("commented-ed25519-ok.pub", append([]byte("# my laptop key\n"), ed25519PubKey(t)...))
		c.OpenSSHPkgs = []string{fakePkg(t, dir, "b3.pkg"), fakePkg(t, dir, "b4.pkg")}
		c.OpenSSHTag = "10.5p1-mavericks.2"
		if _, err := validateConfig(c, t.Logf); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("a blank first line does not hide an Ed25519 key on the second", func(t *testing.T) {
		c := DefaultConfig()
		c.SSHKey = write("blank-first-ed25519.pub", append([]byte("\n"), ed25519PubKey(t)...))
		_, err := validateConfig(c, t.Logf)
		if err == nil || !strings.Contains(err.Error(), "6.5") {
			t.Fatalf("want an error mentioning 6.5, got %v", err)
		}
	})

	t.Run("a comment above an RSA key is accepted with no bogus warning", func(t *testing.T) {
		var logs []string
		capture := func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) }
		c := DefaultConfig()
		c.SSHKey = write("commented-rsa.pub", append([]byte("# my laptop key\n"), rsaPubKey(t)...))
		if _, err := validateConfig(c, capture); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, l := range logs {
			if strings.Contains(l, "a # key") {
				t.Errorf("bogus warning about the comment line, not the real key: %q", l)
			}
		}
	})
}

// TestBuildLogsTheRealKeyType: the "authorized key:" line Build logs
// must name the key's real type, not "#" -- the refusal above's rule, on
// the logging side.
func TestBuildLogsTheRealKeyType(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "commented.pub")
	if err := os.WriteFile(keyPath, append([]byte("# my laptop key\n"), rsaPubKey(t)...), 0o644); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.SSHKey = keyPath

	var logs []string
	capture := func(format string, a ...any) { logs = append(logs, fmt.Sprintf(format, a...)) }
	out := filepath.Join(dir, "guest-macosx-firstboot.pkg")
	if _, err := Build(context.Background(), proc.Exec{}, c, out, capture); err != nil {
		t.Fatal(err)
	}

	var found bool
	for _, l := range logs {
		if !strings.HasPrefix(l, "authorized key: ") {
			continue
		}
		found = true
		if strings.Contains(l, "authorized key: #") {
			t.Errorf("logged the comment marker as the key type: %q", l)
		}
		if !strings.Contains(l, "ssh-rsa") {
			t.Errorf("did not log the real key type: %q", l)
		}
	}
	if !found {
		t.Fatal(`no "authorized key:" log line`)
	}
}

func TestPackageRules(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "k.pub")
	if err := os.WriteFile(keyPath, rsaPubKey(t), 0o644); err != nil {
		t.Fatal(err)
	}
	base := func() Config {
		c := DefaultConfig()
		c.SSHKey = keyPath
		return c
	}

	t.Run("a whitespace basename is refused", func(t *testing.T) {
		c := base()
		c.UpdatePkgs = []MediaFile{{Path: fakePkg(t, dir, "has space.pkg"), Name: "fine.pkg"}}
		c.Updates = "security"
		_, err := validateConfig(c, t.Logf)
		if err == nil || !strings.Contains(err.Error(), "whitespace") {
			t.Fatalf("want an error mentioning whitespace, got %v", err)
		}
	})

	t.Run("a non-xar file is refused", func(t *testing.T) {
		p := filepath.Join(dir, "notpkg.pkg")
		if err := os.WriteFile(p, []byte("not a package"), 0o644); err != nil {
			t.Fatal(err)
		}
		c := base()
		c.UpdatePkgs = []MediaFile{{Path: p, Name: "notpkg.pkg"}}
		c.Updates = "security"
		_, err := validateConfig(c, t.Logf)
		if err == nil || !strings.Contains(err.Error(), "xar") {
			t.Fatalf("want an error mentioning xar magic, got %v", err)
		}
	})

	for _, name := range []string{"", ".", "..", "staged/u1.pkg", "has space.pkg"} {
		t.Run(fmt.Sprintf("a media name of %q is refused", name), func(t *testing.T) {
			c := base()
			c.UpdatePkgs = []MediaFile{{Path: fakePkg(t, dir, "u1.pkg"), Name: name}}
			c.Updates = "security"
			_, err := validateConfig(c, t.Logf)
			if err == nil || !strings.Contains(err.Error(), "UpdatePkgs") {
				t.Fatalf("want an UpdatePkgs error, got %v", err)
			}
		})
	}

	t.Run("OpenSSH packages without a tag are refused", func(t *testing.T) {
		c := base()
		c.OpenSSHPkgs = []string{fakePkg(t, dir, "b1.pkg"), fakePkg(t, dir, "b2.pkg")}
		_, err := validateConfig(c, t.Logf)
		if err == nil || !strings.Contains(err.Error(), "OpenSSHTag") {
			t.Fatalf("want an error mentioning OpenSSHTag, got %v", err)
		}
	})

	t.Run("updates none with packages is refused", func(t *testing.T) {
		c := base()
		c.UpdatePkgs = []MediaFile{{Path: fakePkg(t, dir, "u1.pkg"), Name: "u1.pkg"}}
		c.Updates = "none"
		if _, err := validateConfig(c, t.Logf); err == nil {
			t.Fatal("want an error")
		}
	})

	t.Run("security without packages is refused", func(t *testing.T) {
		c := base()
		c.Updates = "security"
		if _, err := validateConfig(c, t.Logf); err == nil {
			t.Fatal("want an error")
		}
	})

	t.Run("sometimes is refused", func(t *testing.T) {
		c := base()
		c.Updates = "sometimes"
		if _, err := validateConfig(c, t.Logf); err == nil {
			t.Fatal("want an error")
		}
	})
}

func TestAMissingTrailingNewlineStillTerminatesTheHeredoc(t *testing.T) {
	conf, err := Conf(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC comment-with-no-trailing-newline")
	post, err := Postinstall(conf, key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(post, append(append([]byte{}, key...), "\nGUEST_MACOSX_EOF_AUTHORIZED_KEYS\n"...)) {
		t.Fatalf("GUEST_MACOSX_EOF_AUTHORIZED_KEYS is not on its own line after the key:\n%s", post)
	}
}

func TestBuildWritesThePackageAndSidecarDeterministically(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_rsa.pub")
	if err := os.WriteFile(keyPath, rsaPubKey(t), 0o644); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.SSHKey = keyPath

	r := proc.Exec{}
	ctx := context.Background()

	out1 := filepath.Join(dir, "guest-macosx-firstboot.pkg")
	sha1, err := Build(ctx, r, c, out1, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	pkg1, err := os.ReadFile(out1)
	if err != nil {
		t.Fatal(err)
	}
	if string(pkg1[:4]) != "xar!" {
		t.Fatalf("package does not start with xar!: %q", pkg1[:4])
	}

	out2 := filepath.Join(dir, "second", "guest-macosx-firstboot.pkg")
	sha2, err := Build(ctx, r, c, out2, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if sha1 != sha2 {
		t.Fatalf("sha256 differs between two builds of the same inputs: %s vs %s", sha1, sha2)
	}

	sidecar, err := os.ReadFile(out1 + ".sha256")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%s  %s\n", sha1, filepath.Base(out1))
	if string(sidecar) != want {
		t.Fatalf("sidecar = %q, want %q", sidecar, want)
	}

	// The sidecar is written the same temp-then-rename way as the package
	// itself, and no temp of either is left behind.
	entries, err := os.ReadDir(filepath.Dir(out2))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"guest-macosx-firstboot.pkg", "guest-macosx-firstboot.pkg.sha256"}; !slices.Equal(names, want) {
		t.Fatalf("%s holds %v, want exactly %v", filepath.Dir(out2), names, want)
	}
	for _, f := range []string{out1, out1 + ".sha256"} {
		if fi, err := os.Stat(f); err != nil || fi.Mode().Perm() != 0o644 {
			t.Fatalf("%s: mode %v (%v), want 0644", f, fi.Mode().Perm(), err)
		}
	}
}

// TestBuildNeverWritesThroughAFixedTempName: a fixed out+".tmp" temp
// would be opened, truncated and written through if something already
// sat at that name -- here a hard link to a file that is not Build's to
// touch. Every temp is a fresh, uniquely named file.
func TestBuildNeverWritesThroughAFixedTempName(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_rsa.pub")
	if err := os.WriteFile(keyPath, rsaPubKey(t), 0o644); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.SSHKey = keyPath
	out := filepath.Join(dir, "guest-macosx-firstboot.pkg")
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("not yours"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, fixed := range []string{out + ".tmp", out + ".sha256.tmp"} {
		if err := os.Link(victim, fixed); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Build(context.Background(), proc.Exec{}, c, out, t.Logf); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(victim); err != nil || string(b) != "not yours" {
		t.Fatalf("Build wrote through a pre-existing temp name: victim = %q, %v", b, err)
	}
}

func TestTheBuiltPostinstallInstallsThePayloadOnATargetOffline(t *testing.T) {
	dir := t.TempDir()
	key := rsaPubKey(t)
	target := filepath.Join(dir, "target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	// chown failing (not root) is expected and the script ignores it;
	// runPostinstallOn fails the test on anything else.
	runPostinstallOn(t, target, key)

	confDir := filepath.Join(target, "private", "var", "db", ".guest-macosx-firstboot")

	gotSh, err := os.ReadFile(filepath.Join(confDir, "firstboot.sh"))
	if err != nil {
		t.Fatal(err)
	}
	wantSh, err := fs.ReadFile(macosx.Files, "assets/guest/firstboot.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotSh, wantSh) {
		t.Error("firstboot.sh on the target differs from the embedded copy")
	}

	gotKey, err := os.ReadFile(filepath.Join(confDir, "authorized_keys"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotKey, key) {
		t.Error("authorized_keys on the target differs from the key that was asked for")
	}

	conf, err := os.ReadFile(filepath.Join(confDir, "firstboot.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(conf, []byte("GUEST_MACOSX_FB_USER=mavsuser")) {
		t.Error("firstboot.conf does not carry GUEST_MACOSX_FB_USER=mavsuser")
	}
	if bytes.Contains(conf, []byte("GUEST_MACOSX_FB_PASSWORD")) {
		t.Error("firstboot.conf mentions a password that was never asked for")
	}

	gotPlist, err := os.ReadFile(filepath.Join(target, "Library", "LaunchDaemons", "guest-macosx.firstboot.plist"))
	if err != nil {
		t.Fatal(err)
	}
	wantPlist, err := fs.ReadFile(macosx.Files, "assets/guest/guest-macosx.firstboot.plist")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotPlist, wantPlist) {
		t.Error("the LaunchDaemon plist on the target differs from the embedded copy")
	}

	if _, err := os.Stat(filepath.Join(target, "private", "var", "db", ".AppleSetupDone")); err != nil {
		t.Errorf(".AppleSetupDone was not created: %v", err)
	}

	checkMode := func(path string, want os.FileMode) {
		t.Helper()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s: mode %o, want %o", path, info.Mode().Perm(), want)
		}
	}
	checkMode(filepath.Join(confDir, "firstboot.sh"), 0o755)
	checkMode(filepath.Join(confDir, "firstboot.conf"), 0o600)
	checkMode(filepath.Join(confDir, "authorized_keys"), 0o644)
	checkMode(filepath.Join(target, "Library", "LaunchDaemons", "guest-macosx.firstboot.plist"), 0o644)
}

func TestBuildRefusesAnInvalidPostinstall(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_rsa.pub")
	if err := os.WriteFile(keyPath, rsaPubKey(t), 0o644); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.SSHKey = keyPath

	out := filepath.Join(dir, "guest-macosx-firstboot.pkg")
	fake := &proc.Fake{Handle: func(cmd proc.Cmd) error {
		return &proc.ExitError{Cmd: cmd.String(), Code: 1}
	}}

	_, err := Build(context.Background(), fake, c, out, t.Logf)
	if err == nil || !strings.Contains(err.Error(), "not valid shell") {
		t.Fatalf("want an error mentioning \"not valid shell\", got %v", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatal("Build wrote a package despite the invalid postinstall")
	}

	// Build must check the assembled postinstall with exactly one
	// `sh -n <file>` call, not run anything else.
	if len(fake.Calls) != 1 {
		t.Fatalf("want exactly one command run, got %d: %+v", len(fake.Calls), fake.Calls)
	}
	if fake.Calls[0].Name != "sh" {
		t.Fatalf("want sh run, got %q", fake.Calls[0].Name)
	}
	if len(fake.Calls[0].Args) == 0 || fake.Calls[0].Args[0] != "-n" {
		t.Fatalf("want sh's first argument to be -n, got %v", fake.Calls[0].Args)
	}
}

// TestBuildIncludesShStderrInTheError: sh -n's own complaint (e.g. "line 42: syntax error") is what actually says
// what is wrong with the assembled postinstall, and Build's error must
// carry it, not just report that sh exited non-zero.
func TestBuildIncludesShStderrInTheError(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_rsa.pub")
	if err := os.WriteFile(keyPath, rsaPubKey(t), 0o644); err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.SSHKey = keyPath

	out := filepath.Join(dir, "guest-macosx-firstboot.pkg")
	fake := &proc.Fake{Handle: func(cmd proc.Cmd) error {
		if cmd.Stderr != nil {
			cmd.Stderr.Write([]byte("sh: line 42: syntax error near unexpected token\n"))
		}
		return &proc.ExitError{Cmd: cmd.String(), Code: 2}
	}}

	_, err := Build(context.Background(), fake, c, out, t.Logf)
	if err == nil || !strings.Contains(err.Error(), "syntax error near unexpected token") {
		t.Fatalf("want sh -n's stderr in the error, got %v", err)
	}
}

// TestTheConfNamesUpdatesAsTheMediaPresentsThem: fetch caches an update
// under Apple's own name (cache/<sha>/SecUpd2016-004Mavericks.pkg), but
// the media presents it as guest-macosx-update-01-..., and the guest's carry_pkgs
// copies exactly the names firstboot.conf gives it off the media. A conf
// naming the cache file's base would leave the guest without its
// security update, silently ("NOT FOUND on the media" in a log nobody
// reads).
func TestTheConfNamesUpdatesAsTheMediaPresentsThem(t *testing.T) {
	dir := t.TempDir()
	cached := fakePkg(t, dir, "SecUpd2016-004Mavericks.pkg")
	c := DefaultConfig()
	c.UpdatePkgs = []MediaFile{{Path: cached, Name: "guest-macosx-update-01-SecUpd2016-004Mavericks.pkg"}}
	c.Updates = "security"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	if want := "GUEST_MACOSX_FB_UPDATE_PKGS=guest-macosx-update-01-SecUpd2016-004Mavericks.pkg\\ \n"; !strings.Contains(string(conf), want) {
		t.Fatalf("conf = %s, want the line %q", conf, want)
	}
	if strings.Contains(string(conf), "=SecUpd2016") {
		t.Fatalf("conf = %s names the cache file, not the media's name", conf)
	}
}

// --- the guest-side assets themselves ---------------------------------
//
// assets/guest/firstboot.sh, postinstall and guest-macosx.firstboot.plist run
// inside the guest. The tests below are static content checks of those
// three files -- the ones no execution-based test above already covers --
// as regexp checks of the embedded bytes. The package builder's rules
// are covered by TestKeyRules, TestPackageRules and the tests above, and
// by internal/media's build tests.

// firstbootSh is assets/guest/firstboot.sh, read fresh per test, like its
// siblings above and below read their own embedded files.
func firstbootSh(t *testing.T) []byte {
	t.Helper()
	b, err := fs.ReadFile(macosx.Files, "assets/guest/firstboot.sh")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// "firstboot.sh skips Setup Assistant"
func TestFirstbootShSkipsSetupAssistant(t *testing.T) {
	if !bytes.Contains(firstbootSh(t), []byte("AppleSetupDone")) {
		t.Fatal("firstboot.sh never mentions AppleSetupDone")
	}
}

// "firstboot.sh creates the account the click-log recorded"
func TestFirstbootShCreatesTheRecordedAccount(t *testing.T) {
	b := firstbootSh(t)
	if !bytes.Contains(b, []byte("mavsuser")) {
		t.Error("firstboot.sh never mentions mavsuser")
	}
	if !bytes.Contains(b, []byte("dscl")) {
		t.Error("firstboot.sh never calls dscl")
	}
}

// TestThePostinstallNeverLogsThePassword: a configured password is a
// secret. The postinstall sources the conf that carries it, and it must
// reach neither the postinstall's output (the OS X Installer's install.log)
// nor postinstall.log, which stays in the image. It does reach the conf,
// root's only, which firstboot.sh reads and then rewrites without it
// (tests/firstboot_autologin.bats).
func TestThePostinstallNeverLogsThePassword(t *testing.T) {
	const pw = "s3cret-Pw.never-logged"
	target := t.TempDir()
	out := runPostinstallWith(t, target, rsaPubKey(t), func(c *Config) { c.Password = pw })
	if bytes.Contains(out, []byte(pw)) {
		t.Errorf("the postinstall's output shows the password:\n%s", out)
	}
	confDir := filepath.Join(target, "private", "var", "db", ".guest-macosx-firstboot")
	log, err := os.ReadFile(filepath.Join(confDir, "postinstall.log"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(log, []byte(pw)) {
		t.Errorf("postinstall.log shows the password:\n%s", log)
	}
	conf, err := os.ReadFile(filepath.Join(confDir, "firstboot.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(conf, []byte("GUEST_MACOSX_FB_PASSWORD="+pw+"\n")) {
		t.Errorf("firstboot.conf does not carry the password firstboot.sh needs:\n%s", conf)
	}
}

// "firstboot.sh never contains an embedded private key or password"
func TestFirstbootShNeverEmbedsASecret(t *testing.T) {
	b := firstbootSh(t)
	if privateKeyRe.Match(b) {
		t.Error("firstboot.sh contains what looks like an embedded private key")
	}
	if hardcodedPasswordRe.Match(b) {
		t.Error("firstboot.sh contains what looks like a hardcoded password")
	}
}

var (
	privateKeyRe         = regexp.MustCompile(`(?i)BEGIN (RSA|OPENSSH|DSA|EC) PRIVATE KEY`)
	hardcodedPasswordRe  = regexp.MustCompile(`(?im)^[^#]*password=[^$"]`)
	publicKeyBlobRe      = regexp.MustCompile(`(?i)(ssh-(rsa|dss|ed25519)|ecdsa-sha2-[a-z0-9-]+) +AAAA`)
	networkOrInstallerRe = regexp.MustCompile(`^\s*(softwareupdate|installer)\s`)
	timeoutInvocationRe  = regexp.MustCompile(`run_with_timeout (?:--checked )?[0-9]+ (softwareupdate|installer)`)
)

// "every network-touching or long-running step has a timeout": 10.9 has no
// timeout(1) and softwareupdate against Apple's 2026 servers, or a wedged
// installer run, can hang the first boot forever with nothing saying
// which step stopped. Comment lines about softwareupdate/installer are not
// invocations -- excluding only lines that also mention run_with_timeout
// would go red the moment firstboot.sh explains itself in prose, so this
// checks whole lines against both patterns instead.
func TestFirstbootShWrapsNetworkOrLongRunningStepsInATimeout(t *testing.T) {
	var unwrapped []string
	timeouts := 0
	for _, line := range strings.Split(string(firstbootSh(t)), "\n") {
		if networkOrInstallerRe.MatchString(line) && !strings.Contains(line, "run_with_timeout") {
			unwrapped = append(unwrapped, line)
		}
		if timeoutInvocationRe.MatchString(line) {
			timeouts++
		}
	}
	if len(unwrapped) > 0 {
		t.Errorf("firstboot.sh runs softwareupdate/installer with no timeout:\n%s", strings.Join(unwrapped, "\n"))
	}
	if timeouts < 3 {
		t.Errorf("firstboot.sh has %d run_with_timeout softwareupdate/installer invocations, want at least 3", timeouts)
	}
}

// "firstboot.sh removes its own LaunchDaemon so it runs exactly once": a
// grep for the path alone can match a comment instead of the code, so
// this checks the actual $DAEMON variable is both the LaunchDaemon's
// path and what gets removed.
func TestFirstbootShRemovesItsOwnLaunchDaemon(t *testing.T) {
	b := firstbootSh(t)
	if !regexp.MustCompile(`(?m)^DAEMON=.*guest-macosx\.firstboot`).Match(b) {
		t.Error("firstboot.sh does not set DAEMON to its own LaunchDaemon's path")
	}
	if !regexp.MustCompile(`rm\s+-f\s+"?\$DAEMON"?`).Match(b) {
		t.Error("firstboot.sh never removes $DAEMON")
	}
}

var (
	sudoersGuardRe  = regexp.MustCompile(`^\s*(el)?if \[ "\$GUEST_MACOSX_FB_SUDO" = "1" \]; then\s*$`)
	sudoersVisudoRe = regexp.MustCompile(`visudo -cf "\$SUDOERS_CANDIDATE"`)
	sudoersWriteRe  = regexp.MustCompile(`^\s*install -m 0440 -o root -g wheel "\$SUDOERS_CANDIDATE" "\$SUDOERS_FILE"\s*$`)

	sudoersMainCopyRe    = regexp.MustCompile(`^\s*cp "\$SUDOERS_MAIN" "\$SUDOERS_MAIN_CANDIDATE"\s*$`)
	sudoersMainAppendRe  = regexp.MustCompile(`^\s*echo "\$SUDOERS_(INCLUDE|RULE)" >> "\$SUDOERS_MAIN_CANDIDATE"\s*$`)
	sudoersMainVisudoRe  = regexp.MustCompile(`visudo -cf "\$SUDOERS_MAIN_CANDIDATE"`)
	sudoersMainInstallRe = regexp.MustCompile(`^\s*install -m 0440 -o root -g wheel "\$SUDOERS_MAIN_CANDIDATE" "\$SUDOERS_MAIN"\s*$`)
)

// "firstboot writes /etc/sudoers.d/<user> only when the build asked for
// passwordless sudo, and only after visudo accepts the candidate": the
// same three-part shape (presence, then order) as the other invariants
// in this section. A build that never sets Sudo getting no such write is
// already covered at the Conf level by TestDefaultConfigConfCarriesNoSudo
// and structurally by GUEST_MACOSX_FB_SUDO defaulting to 0 in this very file. The
// install line also pins mode and owner: TestFirstbootShInstallsSudoersFilesInOneStep
// below is the test that a chmod/chown pair never crept back in.
func TestFirstbootShWritesSudoersOnlyWhenRequested(t *testing.T) {
	b := firstbootSh(t)
	guard, visudo, write := lineOf(b, sudoersGuardRe), lineOf(b, sudoersVisudoRe), lineOf(b, sudoersWriteRe)
	if guard < 0 || visudo < 0 || write < 0 {
		t.Fatalf("guard at line %d, visudo check at line %d, sudoers write at line %d; want all three", guard+1, visudo+1, write+1)
	}
	if !(guard < visudo && visudo < write) {
		t.Fatalf("want the GUEST_MACOSX_FB_SUDO guard (line %d) before visudo -cf (line %d) before the write (line %d)", guard+1, visudo+1, write+1)
	}
}

// "firstboot never installs a sudoers file (main or fragment) with a
// separate chmod/chown after the copy": both installs above use `install
// -m 0440 -o root -g wheel` in one step, never followed by chmod/chown
// of that same path, which would leave a window with the wrong
// permissions in place.
func TestFirstbootShInstallsSudoersFilesInOneStep(t *testing.T) {
	b := firstbootSh(t)
	for _, bad := range []string{
		`chmod 440 "$SUDOERS_FILE"`, `chown root:wheel "$SUDOERS_FILE"`,
		`chmod 440 "$SUDOERS_MAIN"`, `chown root:wheel "$SUDOERS_MAIN"`,
	} {
		if bytes.Contains(b, []byte(bad)) {
			t.Errorf("firstboot.sh still contains a separate %q; the mode/owner belong in the install line", bad)
		}
	}
}

// "firstboot checks the WHOLE candidate /etc/sudoers -- not just the
// line it added -- before ever installing it": for each line it appends
// -- the include line where sudo reads sudoers.d, the rule itself where
// it does not (10.6) -- copy the live file aside, append to the copy,
// run visudo -cf over the copy in full, and only then install it back
// over /etc/sudoers, in that order.
func TestFirstbootShChecksTheWholeSudoersFileBeforeInstallingIt(t *testing.T) {
	b := firstbootSh(t)
	appends := linesOf(b, sudoersMainAppendRe)
	if len(appends) != 2 {
		t.Fatalf("%d appends to the /etc/sudoers candidate; want two, the include line and the rule", len(appends))
	}
	for _, a := range appends {
		// Each append's own block runs up to the next copy, if any.
		cp, visudo, install, end := -1, -1, -1, len(strings.Split(string(b), "\n"))
		for _, l := range linesOf(b, sudoersMainCopyRe) {
			if l < a {
				cp = l
			} else if l < end {
				end = l
			}
		}
		for _, l := range linesOf(b, sudoersMainVisudoRe) {
			if l > a && l < end && visudo < 0 {
				visudo = l
			}
		}
		for _, l := range linesOf(b, sudoersMainInstallRe) {
			if visudo >= 0 && l > visudo && l < end && install < 0 {
				install = l
			}
		}
		if cp < 0 || visudo < 0 || install < 0 {
			t.Fatalf("for the append at line %d: copy at line %d, visudo -cf at line %d, install at line %d; want copy before, then visudo -cf, then install", a+1, cp+1, visudo+1, install+1)
		}
	}
}

// linesOf is every line of b that re matches, by index.
func linesOf(b []byte, re *regexp.Regexp) []int {
	var out []int
	for i, line := range strings.Split(string(b), "\n") {
		if re.MatchString(line) {
			out = append(out, i)
		}
	}
	return out
}

// "the fragment is only ever written to a directory /etc/sudoers is
// confirmed to include": a fragment sudo never reads is a fragment that
// does nothing, silently, so the write is gated on the same include-line
// check that decided whether to add it.
func TestFirstbootShWritesTheFragmentOnlyIfSudoersIncludesTheDirectory(t *testing.T) {
	b := firstbootSh(t)
	includeCheck := lineOf(b, regexp.MustCompile(`^\s*if \[ -f "\$SUDOERS_MAIN" \] && grep -qF "\$SUDOERS_INCLUDE" "\$SUDOERS_MAIN"`))
	write := lineOf(b, sudoersWriteRe)
	if includeCheck < 0 || write < 0 {
		t.Fatalf("include check at line %d, fragment write at line %d; want both", includeCheck+1, write+1)
	}
	if includeCheck >= write {
		t.Fatalf("want the include check (line %d) before the fragment write (line %d)", includeCheck+1, write+1)
	}
}

// "no file under assets/guest/ carries a public key either": the key is a
// build-time parameter, and one committed by accident would grant its
// holder every guest this plugin ever builds. Checked over everything
// embedded, not just assets/guest/, since that is the guarantee that
// matters and it costs nothing extra.
//
// assets/vagrant/ is the deliberate exception: it exists to carry
// Vagrant's own published, public-by-design keypair (its README.md), and
// VagrantPublicKey/VagrantPrivateKey are what the rest of this file's
// guarantee is protecting everything else from becoming.
func TestNoEmbeddedAssetCarriesAPublicKey(t *testing.T) {
	err := fs.WalkDir(macosx.Files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if strings.HasPrefix(path, "assets/vagrant/") {
			return nil
		}
		b, err := fs.ReadFile(macosx.Files, path)
		if err != nil {
			return err
		}
		if publicKeyBlobRe.Match(b) {
			t.Errorf("%s contains what looks like a public key", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// And the guard itself works: it must actually recognise a key, not
	// merely the words that describe one.
	if !publicKeyBlobRe.Match([]byte("ssh-rsa AAAAB3NzaC1yc2EAAAA notarealkey\n")) {
		t.Fatal("the public-key guard does not recognise a planted key")
	}
}

// "the postinstall script installs the daemon and the script on the
// target": TestTheBuiltPostinstallInstallsThePayloadOnATargetOffline
// already runs it end to end; this is the one static assertion that is
// not implied by that -- postinstall reads $3, the target volume, which a
// test driving it with a fixed argument list would not catch regressing.
func TestPostinstallReadsTheTargetVolumeArgument(t *testing.T) {
	b, err := fs.ReadFile(macosx.Files, "assets/guest/postinstall")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte("LaunchDaemons")) {
		t.Error("postinstall never mentions LaunchDaemons")
	}
	if !bytes.Contains(b, []byte("$3")) {
		t.Error("postinstall never reads $3, the target volume")
	}
}

// "the firstboot LaunchDaemon plist is valid and runs at load"
func TestTheFirstbootLaunchDaemonPlistRunsAtLoad(t *testing.T) {
	b, err := fs.ReadFile(macosx.Files, "assets/guest/guest-macosx.firstboot.plist")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte("firstboot.sh")) {
		t.Error("guest-macosx.firstboot.plist's ProgramArguments never names firstboot.sh")
	}
	if !regexp.MustCompile(`(?s)<key>RunAtLoad</key>\s*<true/>`).Match(b) {
		t.Error("guest-macosx.firstboot.plist does not set RunAtLoad true")
	}
}

// --- the guest's OpenSSH and Apple's updates, as the guest runs them ------
//
// What assets/guest/firstboot.sh and assets/guest/postinstall say about
// the guest's OpenSSH and Apple's updates, as line-order and regexp
// checks of the embedded bytes. The fetchers and the package builder are
// tested by internal/fetch's openssh/updates tests, TestPackageRules and
// the golden postinstall tests above; the Renovate test is
// TestRenovateTracksTheOpenSSHPin at the repository root.

// postinstallSh is assets/guest/postinstall, as the binary carries it.
func postinstallSh(t *testing.T) []byte {
	t.Helper()
	b, err := fs.ReadFile(macosx.Files, "assets/guest/postinstall")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// lineOf is the 0-based index of the first line of b matching re, or -1.
func lineOf(b []byte, re *regexp.Regexp) int {
	for i, line := range strings.Split(string(b), "\n") {
		if re.MatchString(line) {
			return i
		}
	}
	return -1
}

// lineOfLast is the 0-based index of the last line of b matching re, or -1.
// firstboot.sh's main line writes its marker last; finish_snow_leopard,
// defined near the top, writes 10.6's.
func lineOfLast(b []byte, re *regexp.Regexp) int {
	last := -1
	for i, line := range strings.Split(string(b), "\n") {
		if re.MatchString(line) {
			last = i
		}
	}
	return last
}

// funcBody is the text of firstboot.sh's function name, from its "name() {"
// line to the "}" that closes it at the start of a line, or "".
func funcBody(b []byte, name string) string {
	m := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + `\(\) \{\n.*?^\}`).Find(b)
	return string(m)
}

var (
	installBaseRe    = regexp.MustCompile(`installer -verbose -pkg "\$fb_base"`)
	installReplaceRe = regexp.MustCompile(`installer -verbose -pkg "\$fb_replace"`)
	keygenCallRe     = regexp.MustCompile(`^\s*write_sshd_keygen_wrapper\s*$`)
	restoreCallRe    = regexp.MustCompile(`^\s*restore_vanilla_openssh\s*$`)
	installUpdateRe  = regexp.MustCompile(`-pkg "\$CONF_DIR/updates/\$_u"`)
	// The verbs that reach Apple's servers: list, install, download, all,
	// recommended. `softwareupdate --schedule off` is the opposite act (it
	// stops the installed system phoning home on a timer), so this forbids
	// the verbs, not the word.
	softwareupdateVerbRe = regexp.MustCompile(`softwareupdate\s+(-[ildar]|--install|--list|--download|--all|--recommended)`)
	softwareupdateWordRe = regexp.MustCompile(`\bsoftwareupdate\b`)
	scheduleOffRe        = regexp.MustCompile(`^\s*run_with_timeout [0-9]+ softwareupdate --schedule off\s*$`)
)

// "firstboot installs the base package before the replacement": the
// replacement symlinks the system paths at files the base package lays
// down, so the other order leaves them dangling.
func TestFirstbootShInstallsTheBasePackageBeforeTheReplacement(t *testing.T) {
	b := firstbootSh(t)
	base, replace := lineOf(b, installBaseRe), lineOf(b, installReplaceRe)
	if base < 0 || replace < 0 {
		t.Fatalf("firstboot.sh installs base at line %d, replacement at line %d; want both", base+1, replace+1)
	}
	if base >= replace {
		t.Fatalf("firstboot.sh installs the replacement (line %d) before the base package (line %d)", replace+1, base+1)
	}
}

// "firstboot writes the sshd-keygen-wrapper the replacement package
// lacks": 10.9's ssh.plist execs /usr/libexec/sshd-keygen-wrapper, which
// the replacement symlinks into /usr/local but does not ship. Written
// BEFORE the replacement runs, so the symlink lands on a real file.
func TestFirstbootShWritesTheKeygenWrapperBeforeTheReplacement(t *testing.T) {
	b := firstbootSh(t)
	if n := bytes.Count(b, []byte("write_sshd_keygen_wrapper")); n < 2 {
		t.Fatalf("write_sshd_keygen_wrapper appears %d time(s); want it defined and called", n)
	}
	call, replace := lineOf(b, keygenCallRe), lineOf(b, installReplaceRe)
	if call < 0 || replace < 0 {
		t.Fatalf("wrapper call at line %d, replacement install at line %d; want both", call+1, replace+1)
	}
	if call >= replace {
		t.Fatalf("the wrapper is written (line %d) after the replacement installs (line %d)", call+1, replace+1)
	}
	if base := lineOf(b, installBaseRe); call <= base {
		t.Fatalf("the wrapper is written (line %d) before the base package installs (line %d)", call+1, base+1)
	}
}

// "firstboot generates a modern host key set, not just Apple's three":
// Apple's wrapper makes only rsa1/rsa/dsa in /etc, every one of which a
// 2026 client refuses.
func TestFirstbootShGeneratesAModernHostKeySet(t *testing.T) {
	b := firstbootSh(t)
	if !bytes.Contains(b, []byte("ed25519")) {
		t.Error("firstboot.sh never mentions ed25519")
	}
	if n := bytes.Count(b, []byte("ssh_host_${_t}_key")); n < 2 {
		t.Errorf("ssh_host_${_t}_key appears %d time(s); want the wrapper's loop and firstboot's own", n)
	}
}

// "a broken OpenSSH replacement rolls back instead of stranding the
// guest": the replacement's preinstall backs the vanilla binaries up, so
// the rollback is a copy -- and it must be called, not just defined.
func TestFirstbootShRollsBackABrokenReplacement(t *testing.T) {
	b := firstbootSh(t)
	if n := bytes.Count(b, []byte("restore_vanilla_openssh")); n < 2 {
		t.Errorf("restore_vanilla_openssh appears %d time(s); want it defined and called", n)
	}
	if lineOf(b, restoreCallRe) < 0 {
		t.Error("firstboot.sh never calls restore_vanilla_openssh")
	}
	if !bytes.Contains(b, []byte("/var/backups/vanilla-openssh")) {
		t.Error("firstboot.sh never names /var/backups/vanilla-openssh")
	}
}

// "firstboot.sh installs the updates BEFORE the family's OpenSSH":
// Security Update 2016-004 carries ./usr/bin/ssh and ./usr/sbin/sshd, and
// installed after the System-Replace package it would overwrite that
// package's symlinks.
func TestFirstbootShInstallsUpdatesBeforeTheFamilysOpenSSH(t *testing.T) {
	b := firstbootSh(t)
	upd, base := lineOf(b, installUpdateRe), lineOf(b, installBaseRe)
	if upd < 0 || base < 0 {
		t.Fatalf("update install at line %d, OpenSSH base install at line %d; want both", upd+1, base+1)
	}
	if upd >= base {
		t.Fatalf("firstboot.sh installs the updates (line %d) after the OpenSSH base package (line %d)", upd+1, base+1)
	}
}

// "the update packages land in their own directory, not among the
// OpenSSH ones": firstboot.sh classifies pkgs/*.pkg by name, and an
// update package there would be handed to installer as the base OpenSSH.
func TestPostinstallCarriesUpdatesToTheirOwnDirectory(t *testing.T) {
	b := postinstallSh(t)
	if !bytes.Contains(b, []byte(`carry_pkgs "$CONF_DIR/updates" "$GUEST_MACOSX_FB_UPDATE_PKGS`)) {
		t.Error(`postinstall does not carry $GUEST_MACOSX_FB_UPDATE_PKGS into "$CONF_DIR/updates"`)
	}
	if n := bytes.Count(b, []byte(`carry_pkgs "$CONF_DIR/pkgs"`)); n != 1 {
		t.Errorf(`carry_pkgs "$CONF_DIR/pkgs" appears %d time(s); want exactly 1 (the OpenSSH pair only)`, n)
	}
}

// "firstboot.sh records a receipt and a build number, not an installer
// exit code": sw_vers still says 10.9.5 after 2016-004; pkgutil's receipt
// list and ProductBuildVersion are the witnesses that move.
func TestFirstbootShRecordsAReceiptAndABuildNumber(t *testing.T) {
	b := firstbootSh(t)
	if !bytes.Contains(b, []byte("pkgutil --pkgs")) {
		t.Error("firstboot.sh never records pkgutil --pkgs")
	}
	if n := bytes.Count(b, []byte("sw_vers -buildVersion")); n < 2 {
		t.Errorf("sw_vers -buildVersion appears %d time(s); want a before and an after", n)
	}
}

// "nothing anywhere asks softwareupdate to list, download or install":
// that would reach Apple's servers during the build, and a 2013 OS
// talking to 2026 servers may hang. Every script the binary carries, and
// every line -- a run_with_timeout in front does not make it allowed. The
// one invocation there is, `softwareupdate --schedule off`, is checked
// to be exactly that. The rest of the tree is
// TestNothingInTheTreeRunsSoftwareupdate at the repository root.
func TestNoGuestScriptAsksSoftwareupdateForAnything(t *testing.T) {
	scripts := 0
	err := fs.WalkDir(macosx.Files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !strings.HasSuffix(path, ".sh") && filepath.Base(path) != "postinstall" {
			return nil
		}
		scripts++
		b, err := fs.ReadFile(macosx.Files, path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if softwareupdateVerbRe.MatchString(line) {
				t.Errorf("%s:%d asks softwareupdate for something: %s", path, i+1, line)
			}
			code := strings.TrimSpace(line)
			if strings.HasPrefix(code, "#") || !softwareupdateWordRe.MatchString(code) {
				continue
			}
			if !scheduleOffRe.MatchString(line) {
				t.Errorf("%s:%d runs softwareupdate as something other than --schedule off: %s", path, i+1, line)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scripts < 3 {
		t.Fatalf("checked %d embedded scripts; the walk is not finding them", scripts)
	}
	// The guard recognises the thing it forbids, wrapped or not.
	for _, bad := range []string{"softwareupdate -i -a", "run_with_timeout 600 softwareupdate --install --all"} {
		if !softwareupdateVerbRe.MatchString(bad) {
			t.Fatalf("the softwareupdate guard misses %q", bad)
		}
	}
}

// "the payload records the update packages in install order": firstboot.sh
// installs them in the order GUEST_MACOSX_FB_UPDATE_PKGS names them, and
// 2016-004 must go on first.
func TestTheConfRecordsUpdatePackagesInInstallOrder(t *testing.T) {
	dir := t.TempDir()
	c := DefaultConfig()
	c.UpdatePkgs = []MediaFile{
		{Path: fakePkg(t, dir, "a.pkg"), Name: "guest-macosx-update-01-a.pkg"},
		{Path: fakePkg(t, dir, "b.pkg"), Name: "guest-macosx-update-02-b.pkg"},
	}
	c.Updates = "all"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^GUEST_MACOSX_FB_UPDATE_PKGS=.*guest-macosx-update-01-a\.pkg.*guest-macosx-update-02-b\.pkg`).Match(conf) {
		t.Fatalf("conf does not name the update packages in install order:\n%s", conf)
	}
}

// --- Vagrant defaults ---------------------------------------------------
//
// VagrantDefaults, VagrantPublicKey and VagrantPrivateKey read Vagrant's
// own insecure keypair from assets/vagrant/ (README.md there says why
// they exist and why TestNoEmbeddedAssetCarriesAPublicKey above is
// scoped away from that directory).

// TestVagrantDefaultsLeavesSSHKeyEmpty: VagrantDefaults must be a
// pure function of no arguments, the same shape as DefaultConfig, so it
// cannot itself set SSHKey to a path (there is no path to give it
// without writing a file, which is exactly what it must not do). A
// caller that means to Build with VagrantDefaults writes
// VagrantPublicKey() to a path of its own and sets SSHKey there, the
// same as it would for any other authorized key.
func TestVagrantDefaultsLeavesSSHKeyEmpty(t *testing.T) {
	c := VagrantDefaults()
	if c.SSHKey != "" {
		t.Fatalf("VagrantDefaults().SSHKey = %q, want empty", c.SSHKey)
	}
}

// TestVagrantDefaultsCreatesNoFile: the other half -- calling
// VagrantDefaults, repeatedly, must leave os.TempDir() exactly as it
// found it: a temp file per call would have no owner to remove it.
//
// os.TempDir() is pointed at a directory of this test's own first: the
// shared one gains and loses entries whenever another package's tests
// run beside this one (`go test ./...`), which made the count flaky.
func TestVagrantDefaultsCreatesNoFile(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	before, err := os.ReadDir(os.TempDir())
	if err != nil {
		t.Skipf("cannot read os.TempDir(): %v", err)
	}
	for i := 0; i < 5; i++ {
		_ = VagrantDefaults()
	}
	after, err := os.ReadDir(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("os.TempDir() held %d entries before VagrantDefaults(), %d after 5 calls: it must create no file", len(before), len(after))
	}
}

func TestVagrantDefaultsSetsTheVagrantAccountAndSudo(t *testing.T) {
	c := VagrantDefaults()
	if c.User != "vagrant" {
		t.Errorf("User = %q, want vagrant", c.User)
	}
	if c.UID != 501 {
		t.Errorf("UID = %d, want 501", c.UID)
	}
	if c.RealName != "Vagrant" {
		t.Errorf("RealName = %q, want Vagrant", c.RealName)
	}
	if !c.Sudo {
		t.Error("Sudo is false, want true")
	}
}

// TestVagrantAccountNamesACustomUserAfterItself: a custom user's full
// name is the user name, not "Vagrant"; Vagrant's own user keeps
// "Vagrant", and VagrantAccount("vagrant") is VagrantDefaults exactly.
func TestVagrantAccountNamesACustomUserAfterItself(t *testing.T) {
	c := VagrantAccount("alice")
	if c.User != "alice" || c.RealName != "alice" {
		t.Errorf("VagrantAccount(alice): User %q, RealName %q, want alice, alice", c.User, c.RealName)
	}
	want := VagrantDefaults()
	want.User, want.RealName = "alice", "alice"
	if !reflect.DeepEqual(c, want) {
		t.Errorf("VagrantAccount(alice) = %+v, want VagrantDefaults but for the account: %+v", c, want)
	}
	if got := VagrantAccount("vagrant"); !reflect.DeepEqual(got, VagrantDefaults()) {
		t.Errorf("VagrantAccount(vagrant) = %+v, want VagrantDefaults() %+v", got, VagrantDefaults())
	}
}

// TestVagrantDefaultsValidatesWithVagrantPublicKey: VagrantDefaults' own
// fields -- Sudo true, no OpenSSH packages -- plus VagrantPublicKey
// written to a path of the test's own choosing, must pass validateConfig
// as a whole: a caller wiring the two together (as the media data
// source does) gets a config that just works.
func TestVagrantDefaultsValidatesWithVagrantPublicKey(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "vagrant.pub")
	if err := os.WriteFile(keyPath, VagrantPublicKey(), 0o644); err != nil {
		t.Fatal(err)
	}
	c := VagrantDefaults()
	c.SSHKey = keyPath
	if _, err := validateConfig(c, t.Logf); err != nil {
		t.Fatalf("VagrantDefaults() + VagrantPublicKey() does not validate: %v", err)
	}
}

// TestVagrantPublicKeyIsRSAOnly: validateKey refuses an Ed25519
// authorized-key line outright when the guest has no replacement OpenSSH
// (VagrantDefaults' own OpenSSHPkgs is empty), so this must never carry
// the Ed25519 half of Vagrant's published pair -- only carrying both
// would silently break TestVagrantDefaultsValidatesWithVagrantPublicKey's
// own guarantee the moment someone "helpfully" widened it.
func TestVagrantPublicKeyIsRSAOnly(t *testing.T) {
	key := VagrantPublicKey()
	if !bytes.HasPrefix(key, []byte("ssh-rsa ")) {
		head := key
		if len(head) > 32 {
			head = head[:32]
		}
		t.Fatalf("VagrantPublicKey() does not start with ssh-rsa: %q", head)
	}
	if bytes.Contains(key, []byte("ssh-ed25519")) {
		t.Fatal("VagrantPublicKey() also carries an Ed25519 line, which stock OpenSSH 6.2 cannot use")
	}
}

// TestVagrantPrivateKeyMatchesVagrantPublicKey: the private key
// VagrantPrivateKey returns must actually be the private half of
// VagrantPublicKey -- proven by parsing both and comparing the derived
// public key, not just by two files being copied from the same place.
func TestVagrantPrivateKeyMatchesVagrantPublicKey(t *testing.T) {
	priv := VagrantPrivateKey()
	if !bytes.Contains(priv, []byte("PRIVATE KEY")) {
		t.Fatalf("VagrantPrivateKey() does not look like a private key: %q", priv)
	}
	signer, err := ssh.ParsePrivateKey(priv)
	if err != nil {
		t.Fatalf("ssh.ParsePrivateKey: %v", err)
	}

	pub, _, _, _, err := ssh.ParseAuthorizedKey(VagrantPublicKey())
	if err != nil {
		t.Fatalf("ssh.ParseAuthorizedKey: %v", err)
	}

	if !bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) {
		t.Fatal("VagrantPrivateKey() is not the private half of VagrantPublicKey()")
	}
}

// --- Snow Leopard ---------------------------------------------------------

func TestASnowLeopardConfNamesItsRelease(t *testing.T) {
	c := DefaultConfig()
	c.Release = "snowleopard"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf), "\nGUEST_MACOSX_FB_RELEASE=snowleopard\n") {
		t.Fatalf("conf does not name its release:\n%s", conf)
	}
}

// TestAMavericksConfNamesNoRelease: a conf for 10.9 says nothing about a
// release, so the three Mavericks goldens stay byte for byte.
func TestAMavericksConfNamesNoRelease(t *testing.T) {
	for _, rel := range []string{"", "mavericks"} {
		c := DefaultConfig()
		c.Release = rel
		conf, err := Conf(c)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(conf), "GUEST_MACOSX_FB_RELEASE") {
			t.Fatalf("release %q: conf names a release:\n%s", rel, conf)
		}
	}
}

func TestASnowLeopardConfRefusesOpenSSH(t *testing.T) {
	dir := t.TempDir()
	c := DefaultConfig()
	c.Release = "snowleopard"
	c.OpenSSHPkgs = []string{fakePkg(t, dir, "openssh-10.5p1.pkg")}
	c.OpenSSHTag = "10.5p1-mavericks.2"
	if _, err := Conf(c); err == nil || !strings.Contains(err.Error(), "OpenSSH") {
		t.Fatalf("err = %v; want OpenSSH refused for 10.6", err)
	}
}

func TestAnUnknownReleaseIsRefused(t *testing.T) {
	c := DefaultConfig()
	c.Release = "tiger"
	if _, err := Conf(c); err == nil || !strings.Contains(err.Error(), "tiger") {
		t.Fatalf("err = %v; want the release named", err)
	}
}

// fakeDist writes a fake installer distribution -- a stub
// installer-gui-script, never Apple's -- at dir/name, and returns its path.
func fakeDist(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("<?xml version=\"1.0\"?>\n<installer-gui-script minSpecVersion=\"1\"/>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestTheConfCarriesAProductsMembersApart: 10.6.8's combo is a
// distribution and the 18 packages it installs; the guest runs installer
// on the distribution alone, so the members are carried but never named
// as updates to install.
func TestTheConfCarriesAProductsMembersApart(t *testing.T) {
	dir := t.TempDir()
	c := DefaultConfig()
	c.UpdatePkgs = []MediaFile{
		{Path: fakePkg(t, dir, "Part0.pkg"), Name: "Part0.pkg", Member: true},
		{Path: fakePkg(t, dir, "Part1.pkg"), Name: "Part1.pkg", Member: true},
		{Path: fakeDist(t, dir, "combo.dist"), Name: "guest-macosx-update-01-combo.dist"},
		{Path: fakePkg(t, dir, "secupd.pkg"), Name: "guest-macosx-update-02-secupd.pkg"},
	}
	c.Updates = "security"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf), "\nGUEST_MACOSX_FB_UPDATE_PKGS=guest-macosx-update-01-combo.dist\\ guest-macosx-update-02-secupd.pkg\\ \n") {
		t.Fatalf("conf does not name exactly the two installables:\n%s", conf)
	}
	if !strings.Contains(string(conf), "\nGUEST_MACOSX_FB_UPDATE_MEMBERS=Part0.pkg\\ Part1.pkg\\ \n") {
		t.Fatalf("conf does not name the members to carry:\n%s", conf)
	}
}

// TestAConfWithNoMembersSaysNothingAboutThem: 10.9's updates are plain
// packages, and their conf is what it always was.
func TestAConfWithNoMembersSaysNothingAboutThem(t *testing.T) {
	dir := t.TempDir()
	c := DefaultConfig()
	c.UpdatePkgs = []MediaFile{{Path: fakePkg(t, dir, "a.pkg"), Name: "guest-macosx-update-01-a.pkg"}}
	c.Updates = "security"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(conf), "GUEST_MACOSX_FB_UPDATE_MEMBERS") {
		t.Fatalf("conf mentions members it has none of:\n%s", conf)
	}
}

// TestADistributionIsAnUpdateTheMediaCarries: a .dist is not a flat
// package and is accepted anyway, when it is an installer distribution.
func TestADistributionIsAnUpdateTheMediaCarries(t *testing.T) {
	dir := t.TempDir()
	files := []MediaFile{{Path: fakeDist(t, dir, "combo.dist"), Name: "guest-macosx-update-01-combo.dist"}}
	if err := validateMediaFiles("UpdatePkgs", files); err != nil {
		t.Fatalf("a distribution was refused: %v", err)
	}
}

// TestAFakeDistributionIsRefused: the .dist suffix alone vouches for
// nothing.
func TestAFakeDistributionIsRefused(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "combo.dist")
	if err := os.WriteFile(p, []byte("not a distribution"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := []MediaFile{{Path: p, Name: "guest-macosx-update-01-combo.dist"}}
	if err := validateMediaFiles("UpdatePkgs", files); err == nil || !strings.Contains(err.Error(), "distribution") {
		t.Fatalf("err = %v; want a fake distribution refused", err)
	}
}

// TestADistributionIsNeverAMember: a member is a package the distribution
// installs; a distribution among them would never run.
func TestADistributionIsNeverAMember(t *testing.T) {
	dir := t.TempDir()
	files := []MediaFile{{Path: fakeDist(t, dir, "combo.dist"), Name: "combo.dist", Member: true}}
	if err := validateMediaFiles("UpdatePkgs", files); err == nil {
		t.Fatal("a distribution carried as a member was accepted")
	}
}

func TestPostinstallCarriesAProductsMembersBesideIt(t *testing.T) {
	b := postinstallSh(t)
	if !bytes.Contains(b, []byte(`carry_pkgs "$CONF_DIR/updates" "$GUEST_MACOSX_FB_UPDATE_PKGS ${GUEST_MACOSX_FB_UPDATE_MEMBERS:-}"`)) {
		t.Error(`postinstall does not carry $GUEST_MACOSX_FB_UPDATE_MEMBERS into "$CONF_DIR/updates" beside the updates`)
	}
}

func TestFirstbootShNeverInstallsAMemberByItself(t *testing.T) {
	sh := firstbootSh(t)
	if strings.Contains(string(sh), "GUEST_MACOSX_FB_UPDATE_MEMBERS") {
		t.Error("firstboot.sh reads GUEST_MACOSX_FB_UPDATE_MEMBERS: a member is installed only by its distribution")
	}
	if strings.Contains(string(sh), "GUEST_MACOSX_FB_UPDATE_IF_") {
		t.Error("firstboot.sh still checks per-update conditions; the distribution makes them")
	}
}

// 10.6's updates replace the running system, and until a restart a new
// process can find a new library under an old dyld: MEASURED 2026-10-04,
// with 10.6.8 and 2013-004 installed and no restart, sshd answered and
// every session hung. So on 10.6 firstboot.sh does everything else first,
// installs the updates last, each on a boot of its own where it needs one
// (docs/decisions/0023), and restarts; sshd first runs after that.
// tests/firstboot_updates.bats runs those steps; these hold their places.

var (
	installUpdatesCallRe = regexp.MustCompile(`^\s*install_updates\s*$`)
	verdictRe            = regexp.MustCompile(`^say "account: `)
	doneMarkerRe         = regexp.MustCompile(`> "\$DONE_MARKER"`)
	restartRe            = regexp.MustCompile(`shutdown -r now`)
	sshdLoadRe           = regexp.MustCompile(`launchctl load -w "\$SSH_PLIST"`)
)

var (
	slUpdatesCallRe = regexp.MustCompile(`^\s*snow_leopard_updates\s*$`)
	accountRe       = regexp.MustCompile(`^set_account_secret$`)
)

func TestFirstbootShInstallsSnowLeopardsUpdatesLast(t *testing.T) {
	b := firstbootSh(t)
	verdict, done, account := lineOf(b, verdictRe), lineOfLast(b, doneMarkerRe), lineOf(b, accountRe)
	var calls, slCalls []int
	for i, line := range strings.Split(string(b), "\n") {
		if installUpdatesCallRe.MatchString(line) {
			calls = append(calls, i)
		}
		if slUpdatesCallRe.MatchString(line) {
			slCalls = append(slCalls, i)
		}
	}
	if len(calls) != 1 {
		t.Fatalf("install_updates is called on %d line(s); want 1, 10.9's place", len(calls))
	}
	// 10.6's: the resume, before the account (a boot between its updates
	// does nothing else), and the first boot's, after the verdict and
	// before the main line's marker.
	if len(slCalls) != 2 {
		t.Fatalf("snow_leopard_updates is called on %d line(s); want 2, the resume and the first boot's", len(slCalls))
	}
	if slCalls[0] > account {
		t.Fatalf("the resume's snow_leopard_updates at line %d; want before the account (line %d)", slCalls[0]+1, account+1)
	}
	if slCalls[1] < verdict || slCalls[1] > done {
		t.Fatalf("10.6's snow_leopard_updates at line %d; want after the verdict (line %d) and before the marker (line %d)", slCalls[1]+1, verdict+1, done+1)
	}
}

func TestFirstbootShRestartsAfterSnowLeopardsUpdates(t *testing.T) {
	b := firstbootSh(t)
	fin := funcBody(b, "finish_snow_leopard")
	if fin == "" {
		t.Fatal("firstboot.sh has no finish_snow_leopard")
	}
	fb := []byte(fin)
	r, done := lineOfLast(fb, restartRe), lineOf(fb, doneMarkerRe)
	if r < 0 || done < 0 || r < done {
		t.Fatalf("finish_snow_leopard restarts at its line %d; want one, after its marker (its line %d)", r+1, done+1)
	}
	if !strings.Contains(string(b), `GUEST_MACOSX_FB_RELEASE`) {
		t.Fatal("firstboot.sh never reads GUEST_MACOSX_FB_RELEASE")
	}
}

// TestFirstbootShLeavesSSHDForTheRestart: on the restart path, Remote
// Login is turned on for the next boot -- launchd's override -- without
// starting sshd on this one, and the load that starts it is the other
// path's alone.
func TestFirstbootShLeavesSSHDForTheRestart(t *testing.T) {
	b := string(firstbootSh(t))
	if !strings.Contains(b, `com.openssh.sshd -dict Disabled -bool false`) {
		t.Fatal("firstboot.sh never enables sshd for the next boot alone")
	}
	if n := len(sshdLoadRe.FindAllString(b, -1)); n != 1 {
		t.Fatalf("%d sshd loads; want 1", n)
	}
	if !strings.Contains(b, "\nSSH_PLIST=/System/Library/LaunchDaemons/ssh.plist\n") {
		t.Fatal("firstboot.sh's SSH_PLIST is not /System/Library/LaunchDaemons/ssh.plist")
	}
}

// TestTheBuiltPostinstallCarriesUpdatesOnATargetOffline runs postinstall
// with updates, as each release's media has them: 10.9's, with no
// members (its conf never mentions GUEST_MACOSX_FB_UPDATE_MEMBERS, and the script
// runs under set -u), and 10.6's, a distribution beside its members.
// Every update must land in the target's updates/.
func TestTheBuiltPostinstallCarriesUpdatesOnATargetOffline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files func(t *testing.T, media string) []MediaFile
	}{
		{"10.9, no members", func(t *testing.T, media string) []MediaFile {
			return []MediaFile{{Path: fakePkg(t, media, "guest-macosx-update-01-SecUpd.pkg"), Name: "guest-macosx-update-01-SecUpd.pkg"}}
		}},
		{"10.6, a distribution and its members", func(t *testing.T, media string) []MediaFile {
			return []MediaFile{
				{Path: fakePkg(t, media, "Part0.pkg"), Name: "Part0.pkg", Member: true},
				{Path: fakeDist(t, media, "guest-macosx-update-01-combo.dist"), Name: "guest-macosx-update-01-combo.dist"},
				{Path: fakePkg(t, media, "guest-macosx-update-02-SecUpd.pkg"), Name: "guest-macosx-update-02-SecUpd.pkg"},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			keyPath := filepath.Join(dir, "id_rsa.pub")
			if err := os.WriteFile(keyPath, rsaPubKey(t), 0o644); err != nil {
				t.Fatal(err)
			}
			// The media: the payload package and the updates beside it,
			// where carry_pkgs looks (the directory of $1).
			media := filepath.Join(dir, "media")
			if err := os.MkdirAll(media, 0o755); err != nil {
				t.Fatal(err)
			}
			c := DefaultConfig()
			c.SSHKey = keyPath
			c.Updates = "security"
			c.UpdatePkgs = tc.files(t, media)

			out := filepath.Join(media, "guest-macosx-firstboot.pkg")
			if _, err := Build(context.Background(), proc.Exec{}, c, out, t.Logf); err != nil {
				t.Fatal(err)
			}
			pkg, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			postPath := filepath.Join(dir, "postinstall")
			if err := os.WriteFile(postPath, extractPostinstall(t, pkg), 0o755); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(dir, "target")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", postPath, out, "/dest", target, "/")
			if combined, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("postinstall: %v: %s", err, combined)
			}
			updates := filepath.Join(target, "private", "var", "db", ".guest-macosx-firstboot", "updates")
			for _, f := range c.UpdatePkgs {
				if _, err := os.Stat(filepath.Join(updates, f.Name)); err != nil {
					t.Errorf("%s not carried to the target: %v", f.Name, err)
				}
			}
			if _, err := os.Stat(filepath.Join(target, "private", "var", "db", ".AppleSetupDone")); err != nil {
				t.Errorf("postinstall did not reach its end: %v", err)
			}
		})
	}
}

// --- the shutdown helper ---------------------------------------------------
//
// A bare `shutdown` over SSH can hold 10.9's userspace shutdown for a
// launchd job's 20 s exit timeout, and the shutdown monitor then files a
// .shutdownStall report (docs/decisions/0019). Two causes, both MEASURED
// 2026-10-13/14: loginwindow's `ManagedClient -s` holds a DiskArbitration
// session that only loginwindow would close; and UserEventAgent (System),
// for the seconds after its XPC activity scheduler records an activity in
// root's com.apple.xpc.activity preferences, cannot exit on a shutdown's
// SIGTERM, because launchd has already killed cfprefsd and the write never
// lands. firstboot.sh writes /usr/local/sbin/guest-macosx-shutdown, which stops both
// (UserEventAgent while cfprefsd still runs), and every shutdown the build,
// the gate and the box issue goes through it.

var (
	shutdownHelperCallRe = regexp.MustCompile(`^\s*write_shutdown_helper\s*$`)
	shutdownHelperBodyRe = regexp.MustCompile(`(?s)cat > /usr/local/sbin/guest-macosx-shutdown <<'GUEST_MACOSX_SHUTDOWN_EOF'\n(.*?)\nGUEST_MACOSX_SHUTDOWN_EOF\n`)
	shutdownHelperPyRe   = regexp.MustCompile(`(?s)/usr/bin/python - <<'GUEST_MACOSX_PY_EOF'\n(.*?)\nGUEST_MACOSX_PY_EOF\n`)
)

// shutdownHelper is the helper's text, as firstboot.sh writes it.
func shutdownHelper(t *testing.T) string {
	t.Helper()
	m := shutdownHelperBodyRe.FindSubmatch(firstbootSh(t))
	if m == nil {
		t.Fatal("firstboot.sh never writes /usr/local/sbin/guest-macosx-shutdown from a quoted heredoc")
	}
	return string(m[1]) + "\n"
}

func TestFirstbootShWritesTheShutdownHelperBeforeItsMarker(t *testing.T) {
	b := firstbootSh(t)
	call, done := lineOf(b, shutdownHelperCallRe), lineOfLast(b, doneMarkerRe)
	if call < 0 {
		t.Fatal("firstboot.sh never calls write_shutdown_helper")
	}
	if call > done {
		t.Fatalf("write_shutdown_helper at line %d; want before the marker (line %d)", call+1, done+1)
	}
	// 10.9's and 10.14's: 10.6 has neither cause (MEASURED 2026-10-14,
	// docs/decisions/0019); 10.14 restarts into its update through it.
	if lines := strings.Split(string(b), "\n"); call < 1 || strings.TrimSpace(lines[call-1]) != `if [ -z "$GUEST_MACOSX_FB_RELEASE" ] || [ "$GUEST_MACOSX_FB_RELEASE" = mojave ]; then` {
		t.Errorf("write_shutdown_helper is not 10.9's and 10.14's alone; the line before it is %q", strings.TrimSpace(lines[call-1]))
	}
	for _, want := range []string{
		"mkdir -p /usr/local/sbin",
		"chown root:wheel /usr/local/sbin/guest-macosx-shutdown",
		"chmod 755 /usr/local/sbin/guest-macosx-shutdown",
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("firstboot.sh never runs %q", want)
		}
	}
}

// TestTheShutdownHelperStopsUserEventAgentThenManagedClientThenShutsDown:
// the order is the mechanism.
//   - It runs as root, or it changes nothing.
//   - It waits until no job launchd started is still starting (ADR 0021),
//     before it stops anything.
//   - UserEventAgent (System) is unloaded while cfprefsd still runs: a dirty
//     one saves its pending preferences on that SIGTERM and exits, which it
//     cannot do once a shutdown has killed cfprefsd. The helper waits until
//     it is gone.
//   - Any other UserEventAgent (the LoginWindow one), and AppleIDAuthAgent,
//     are waited out until clean.
//   - ManagedClient goes last, right before the shutdown, so loginwindow has
//     no time to start another; its DiskArbitration session closes with it.
//   - The shutdown is the last thing, with the caller's -h or -r.
func TestTheShutdownHelperStopsUserEventAgentThenManagedClientThenShutsDown(t *testing.T) {
	h := shutdownHelper(t)
	if first, _, _ := strings.Cut(h, "\n"); !strings.HasPrefix(first, "#!") || strings.TrimSpace(first[2:]) != "/bin/sh" {
		t.Errorf("the helper's interpreter is not /bin/sh:\n%s", h)
	}
	steps := []string{
		`case ${1:-} in -h|-r) ;;`,
		`[ "$(id -u)" = 0 ] ||`,
		`/usr/bin/python - <<'GUEST_MACOSX_PY_EOF'`,
		`SYSTEM = '/System/Library/LaunchDaemons/com.apple.UserEventAgent-System.plist'`,
		`jobs, checked, bad, why = starting()`,
		`subprocess.Popen(['/bin/launchctl', 'unload', SYSTEM], stderr=subprocess.PIPE)`,
		`while not kept and running('UserEventAgent (System)'):`,
		`now = [a for a in agents() if dirty(a[0])]`,
		`if cmd.strip() == MC + ' -s':`,
		`subprocess.call(['/bin/kill'] + mc)`,
		"\nGUEST_MACOSX_PY_EOF\nexec /sbin/shutdown \"$1\" now",
	}
	at := 0
	for _, s := range steps {
		i := strings.Index(h[at:], s)
		if i < 0 {
			t.Fatalf("the helper has no %q after the steps before it:\n%s", s, h)
		}
		at += i + len(s)
	}
	if rest := strings.TrimSpace(h[at:]); rest != "" {
		t.Errorf("the helper does something after the shutdown: %q", rest)
	}
	if n := strings.Count(h, "shutdown \""); n != 1 {
		t.Errorf("the helper runs shutdown %d times; want once", n)
	}
}

// TestTheShutdownHelperNeverUnloadsForGood: no -w in the launchctl call,
// in whatever form it is written, or the next boot would not load
// UserEventAgent (System) again.
func TestTheShutdownHelperNeverUnloadsForGood(t *testing.T) {
	h := shutdownHelper(t)
	calls := regexp.MustCompile(`\[[^\]]*'/bin/launchctl'[^\]]*\]`).FindAllString(h, -1)
	if len(calls) == 0 {
		t.Fatal("the helper has no launchctl call as a Python list")
	}
	for _, c := range calls {
		if regexp.MustCompile(`['"]-\w*w\w*['"]`).MatchString(c) || strings.Contains(c, "-w") {
			t.Errorf("the helper unloads UserEventAgent for good (-w): %s", c)
		}
	}
}

// TestTheShutdownHelperWaitsABoundedTime: each wait ends when its condition
// holds, and in any case after LIMIT seconds, saying so in system.log, so a
// guest that never settles still shuts down and the stall is seen.
func TestTheShutdownHelperWaitsABoundedTime(t *testing.T) {
	h := shutdownHelper(t)
	for _, want := range []string{
		"LIMIT = 30.0",
		"if 0 < x <= 30:",
		"/usr/bin/logger",
		"shutting down anyway",
		"hasattr(libc, 'proc_get_dirty')",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("the helper has no %q", want)
		}
	}
	// UserEventAgent (System) gone, any other UserEventAgent clean (ADR 0019),
	// and jobs still starting (ADR 0021): each bounded by a clock that does
	// not step (mach_absolute_time), and by its number of looks should that
	// clock not move.
	if n := strings.Count(h, "if clock() - start >= LIMIT:"); n != 0 {
		t.Errorf("the helper has %d waits bounded by the clock alone; want none", n)
	}
	if strings.Contains(h, "time.time() - start") {
		t.Error("the helper times a wait by the wall clock; want clock()")
	}
	for _, want := range []string{
		"if polls >= int(LIMIT / POLL) or clock() - start >= LIMIT:",
		"if polls >= int(LIMIT / 0.05) or clock() - start >= LIMIT:",
		"if polls >= int(LIMIT / 0.1) or clock() - start >= LIMIT:",
	} {
		if !strings.Contains(h, want) {
			t.Errorf("the helper has no %q", want)
		}
	}
}

// TestTheShutdownHelperParses: its sh under this host's /bin/sh -n, and its
// Python (10.9's is 2.7, written to read the same under 3) under python3's
// compiler, when there is one. Nothing here runs it: it would shut a host
// down.
func TestTheShutdownHelperParses(t *testing.T) {
	h := shutdownHelper(t)
	dir := t.TempDir()
	sh := filepath.Join(dir, "guest-macosx-shutdown")
	if err := os.WriteFile(sh, []byte(h), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/sh", "-n", sh).CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v\n%s", err, out)
	}
	m := shutdownHelperPyRe.FindStringSubmatch(h)
	if m == nil {
		t.Fatal("the helper has no Python heredoc")
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3 to compile the helper's Python with")
	}
	src := filepath.Join(dir, "wait.py")
	if err := os.WriteFile(src, []byte(m[1]+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(py, "-I", "-m", "py_compile", src).CombinedOutput(); err != nil {
		t.Fatalf("python3 -m py_compile: %v\n%s", err, out)
	}
}

// --- Mojave -----------------------------------------------------------------

func TestAMojaveConfNamesItsRelease(t *testing.T) {
	c := DefaultConfig()
	c.Release = "mojave"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(conf), "\nGUEST_MACOSX_FB_RELEASE=mojave\n") {
		t.Fatalf("conf does not name its release:\n%s", conf)
	}
}

func TestAMojaveConfRefusesOpenSSH(t *testing.T) {
	dir := t.TempDir()
	c := DefaultConfig()
	c.Release = "mojave"
	c.OpenSSHPkgs = []string{fakePkg(t, dir, "openssh-10.5p1.pkg")}
	c.OpenSSHTag = "10.5p1-mavericks.2"
	if _, err := Conf(c); err == nil || !strings.Contains(err.Error(), "10.14") {
		t.Fatalf("err = %v; want OpenSSH refused, naming 10.14", err)
	}
}

// TestAMojaveGuestTakesAnEd25519Key: 10.14 ships OpenSSH 7.9, which reads
// Ed25519 keys (6.5 and later) but not security keys (8.2 and later).
func TestAMojaveGuestTakesAnEd25519Key(t *testing.T) {
	dir := t.TempDir()
	c := DefaultConfig()
	c.Release = "mojave"
	c.SSHKey = filepath.Join(dir, "k.pub")
	os.WriteFile(c.SSHKey, ed25519PubKey(t), 0o644)
	if _, err := validateConfig(c, nil); err != nil {
		t.Fatalf("10.14 refused an Ed25519 key: %v", err)
	}
	var logged []string
	os.WriteFile(c.SSHKey, append(ed25519PubKey(t), "sk-ssh-ed25519@openssh.com AAAAGnNrLXNzaC1lZDI1NTE5QG9wZW5zc2guY29tAAAAIH1 x\n"...), 0o644)
	if _, err := validateConfig(c, func(f string, a ...any) { logged = append(logged, fmt.Sprintf(f, a...)) }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(logged, "\n"), "7.9") {
		t.Fatalf("a security key for 10.14 drew no warning naming OpenSSH 7.9: %q", logged)
	}
}

// TestAMojavePostinstallCarriesUpdatesFromTheMountedMedia: 10.14's
// postinstall runs at the installed system's first boot, from wherever
// installd put the package, so the updates are not beside it: they are on
// the media, mounted at /Volumes/macOS Base System, under guest-macosx
// (GUEST_MACOSX_MEDIA_FILES stands in for that path here).
func TestAMojavePostinstallCarriesUpdatesFromTheMountedMedia(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_rsa.pub")
	os.WriteFile(keyPath, rsaPubKey(t), 0o644)
	media, staged := filepath.Join(dir, "media"), filepath.Join(dir, "installd")
	os.MkdirAll(media, 0o755)
	os.MkdirAll(staged, 0o755)
	c := DefaultConfig()
	c.Release = "mojave"
	c.SSHKey = keyPath
	c.Updates = "security"
	c.UpdatePkgs = []MediaFile{{Path: fakePkg(t, media, "guest-macosx-update-01-SecUpd2021-005Mojave.pkg"), Name: "guest-macosx-update-01-SecUpd2021-005Mojave.pkg"}}
	out := filepath.Join(staged, "guest-macosx-firstboot.pkg")
	if _, err := Build(context.Background(), proc.Exec{}, c, out, t.Logf); err != nil {
		t.Fatal(err)
	}
	pkg, _ := os.ReadFile(out)
	postPath := filepath.Join(dir, "postinstall")
	os.WriteFile(postPath, extractPostinstall(t, pkg), 0o755)
	target := filepath.Join(dir, "target")
	os.MkdirAll(target, 0o755)
	cmd := exec.Command("sh", postPath, out, "/dest", target, "/")
	cmd.Env = append(os.Environ(), "GUEST_MACOSX_MEDIA_FILES="+media)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("postinstall: %v: %s", err, combined)
	}
	if _, err := os.Stat(filepath.Join(target, "private", "var", "db", ".guest-macosx-firstboot", "updates", c.UpdatePkgs[0].Name)); err != nil {
		t.Fatalf("the update was not carried from the media: %v", err)
	}
	if !bytes.Contains(postinstallSh(t), []byte(`"${GUEST_MACOSX_MEDIA_FILES:-/Volumes/macOS Base System/guest-macosx}"`)) {
		t.Fatal("postinstall does not look on 10.14's mounted media by default")
	}
}

// TestAMojaveConfMatchesThePostinstallGolden: the postinstall a 10.14
// build assembles, named for its release, from fixedRSAKey.
func TestAMojaveConfMatchesThePostinstallGolden(t *testing.T) {
	c := DefaultConfig()
	c.Release, c.Hostname = "mojave", "mojave"
	conf, err := Conf(c)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Postinstall(conf, fixedRSAKey(t))
	if err != nil {
		t.Fatal(err)
	}
	if want := postinstallGolden(t, "postinstall-mojave.golden", got); !bytes.Equal(got, want) {
		t.Fatalf("postinstall differs from its golden:\n--- got ---\n%s\n--- golden ---\n%s", got, want)
	}
}

// runMojavePostinstall builds a 10.14 payload, runs its postinstall
// against a fake target holding 10.9's telemetry plugin and systemstats
// jobs, with a launchctl stub first on PATH, and returns the target and
// what the stub was asked. live runs it as on the booted system.
func runMojavePostinstall(t *testing.T, live bool) (target, calls, log string) {
	t.Helper()
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "id_rsa.pub")
	os.WriteFile(keyPath, rsaPubKey(t), 0o644)
	c := DefaultConfig()
	c.Release = "mojave"
	c.SSHKey = keyPath
	out := filepath.Join(dir, "guest-macosx-firstboot.pkg")
	if _, err := Build(context.Background(), proc.Exec{}, c, out, t.Logf); err != nil {
		t.Fatal(err)
	}
	pkg, _ := os.ReadFile(out)
	postPath := filepath.Join(dir, "postinstall")
	os.WriteFile(postPath, extractPostinstall(t, pkg), 0o755)
	target = filepath.Join(dir, "target")
	for _, d := range []string{"System/Library/UserEventPlugins/com.apple.telemetry.plugin", "System/Library/LaunchDaemons"} {
		os.MkdirAll(filepath.Join(target, d), 0o755)
	}
	os.WriteFile(filepath.Join(target, "System/Library/LaunchDaemons/com.apple.systemstatsd.plist"), []byte("<plist/>"), 0o644)
	stub := filepath.Join(dir, "stub")
	os.MkdirAll(stub, 0o755)
	callf := filepath.Join(dir, "calls")
	b, err := os.ReadFile(filepath.Join("testdata", "launchctl-stub.sh"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(stub, "launchctl"), b, 0o755)
	cmd := exec.Command("sh", postPath, out, "/dest", target, "/")
	cmd.Env = append(os.Environ(), "PATH="+stub+":"+os.Getenv("PATH"), "STUB_CALLS="+callf)
	if live {
		// The target stands in for the running system's root.
		cmd.Env = append(cmd.Env, "GUEST_MACOSX_ROOT="+target)
	}
	combined, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("postinstall: %v: %s", err, combined)
	}
	cb, _ := os.ReadFile(callf)
	return target, string(cb), string(combined)
}

// TestAMojavePostinstallLeaves109sWorkaroundsAlone: the telemetry plugin
// and the systemstats jobs are set aside for 10.9's defects
// (docs/decisions/0020, 0022); 10.14 is not known to have them, and its
// /System is SIP's.
func TestAMojavePostinstallLeaves109sWorkaroundsAlone(t *testing.T) {
	target, _, log := runMojavePostinstall(t, false)
	for _, p := range []string{"System/Library/UserEventPlugins/com.apple.telemetry.plugin", "System/Library/LaunchDaemons/com.apple.systemstatsd.plist"} {
		if _, err := os.Stat(filepath.Join(target, p)); err != nil {
			t.Errorf("10.14's postinstall moved %s: %v", p, err)
		}
	}
	if !strings.Contains(log, "telemetry plugin: left in place on 10.14") {
		t.Errorf("the log does not say why the plugin stayed:\n%s", log)
	}
}

// TestAPostinstallOnTheRunningSystemLoadsTheDaemon: 10.14 runs the
// postinstall on its booted system, after launchd has read
// /Library/LaunchDaemons, so the postinstall loads the first-boot job
// itself; on an install target (10.9's, 10.6's) it never does.
func TestAPostinstallOnTheRunningSystemLoadsTheDaemon(t *testing.T) {
	_, calls, _ := runMojavePostinstall(t, false)
	if calls != "" {
		t.Fatalf("launchctl asked %q for a target that is not the running system", calls)
	}
	_, calls, log := runMojavePostinstall(t, true)
	if !strings.HasPrefix(calls, "launchctl load -w ") || !strings.HasSuffix(strings.TrimSpace(calls), "/Library/LaunchDaemons/guest-macosx.firstboot.plist") {
		t.Fatalf("launchctl asked %q; want the first-boot job loaded\n%s", calls, log)
	}
}
