package payload

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// repoRoot is two levels above the directory go test runs this package's
// tests in, its own: not the path it was compiled at, so a test binary
// built on Linux finds its testdata in a 10.9 guest (ci.yml payload-guest).
func repoRoot() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Join(wd, "..", "..")
}

func gunzip(t *testing.T, b []byte) []byte {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCPIOEntriesCarryFileTypeBits(t *testing.T) {
	// Without them PackageKit's cpio reader fails "copier error 21 ... bad
	// file format" (MEASURED in a guest install): 040755 and 100755,
	// never 000755.
	b := makeODC([]cpioEntry{{Name: ".", Mode: 0o755, Dir: true}, {Name: "./postinstall", Mode: 0o755, Data: []byte("exit 0\n")}})
	es, err := readODC(b)
	if err != nil || len(es) != 2 {
		t.Fatalf("%+v %v", es, err)
	}
	if !bytes.Contains(b, []byte("070707000000000001040755")) || !bytes.Contains(b, []byte("000002100755")) || !bytes.Contains(b, []byte("TRAILER!!!")) {
		t.Fatalf("headers: %q", b[:160])
	}
}

func TestTheXarHeaderAndTOCChecksum(t *testing.T) {
	blob, err := flatPackage([]byte("exit 0\n"), "guest-macosx.firstboot", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	if string(blob[:4]) != "xar!" || binary.BigEndian.Uint16(blob[4:]) != 28 || binary.BigEndian.Uint16(blob[6:]) != 1 || binary.BigEndian.Uint32(blob[24:]) != 1 {
		t.Fatalf("header % x", blob[:28])
	}
	toc, members, err := readXar(blob)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 || members["PackageInfo"] == nil || members["Scripts"] == nil {
		t.Fatalf("members %v", members)
	}
	if !regexp.MustCompile(`<creation-time>1970-01-01T00:00:00</creation-time>`).MatchString(toc) {
		t.Fatal("creation-time is not the fixed epoch")
	}
}

func TestTheSameInputsGiveAByteIdenticalPackage(t *testing.T) {
	a, _ := flatPackage([]byte("x\n"), "guest-macosx.firstboot", "1.0")
	b, _ := flatPackage([]byte("x\n"), "guest-macosx.firstboot", "1.0")
	if !bytes.Equal(a, b) {
		t.Fatal("two builds differ")
	}
}

// Structural agreement with a flat package written independently of
// flatPackage (testdata/golden/reference.pkg.gz), built from the
// reference's own postinstall:
// the same TOC (bar the Scripts member's compressed length and
// checksums), the same PackageInfo, the same decompressed cpio. It is
// gzip'd so the tracked blob does not start with a flat package's own
// "xar!" magic (bin/no-apple-bytes.sh's byte check, which does not know a
// fixture from the real thing).
func TestSameContentsAsTheReferencePackage(t *testing.T) {
	gzipped, err := os.ReadFile(filepath.Join(repoRoot(), "internal", "payload", "testdata", "golden", "reference.pkg.gz"))
	if err != nil {
		t.Fatal(err)
	}
	ref := gunzip(t, gzipped)
	post := referencePostinstall(t, ref)
	gob, err := flatPackage(post, "guest-macosx.firstboot", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	refTOC, refM, err := readXar(ref)
	if err != nil {
		t.Fatal(err)
	}
	goTOC, goM, _ := readXar(gob)
	if !bytes.Equal(refM["PackageInfo"], goM["PackageInfo"]) {
		t.Fatalf("PackageInfo differs:\n%s\n%s", refM["PackageInfo"], goM["PackageInfo"])
	}
	if !bytes.Equal(gunzip(t, refM["Scripts"]), gunzip(t, goM["Scripts"])) {
		t.Fatal("decompressed Scripts differ")
	}
	norm := regexp.MustCompile(`(<(length|size|extracted-checksum|archived-checksum)[^>]*>)[^<]*`)
	if norm.ReplaceAllString(refTOC, "$1*") != norm.ReplaceAllString(goTOC, "$1*") {
		t.Fatalf("TOCs differ beyond lengths and checksums:\n%s\n---\n%s", refTOC, goTOC)
	}
	t.Logf("compressed sizes: reference %d bytes, go %d bytes (deflate implementations differ)", len(ref), len(gob))
}

// referencePostinstall is the postinstall inside the reference package:
// its Scripts member, gunzipped, is a cpio holding ./postinstall.
func referencePostinstall(t *testing.T, ref []byte) []byte {
	t.Helper()
	_, members, err := readXar(ref)
	if err != nil {
		t.Fatal(err)
	}
	es, err := readODC(gunzip(t, members["Scripts"]))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if e.Name == "./postinstall" {
			return e.Data
		}
	}
	t.Fatal("the reference package holds no ./postinstall")
	return nil
}
