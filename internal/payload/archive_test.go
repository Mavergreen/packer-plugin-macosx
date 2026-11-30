package payload

import (
	"context"
	"os"
	"path/filepath"

	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/xml"
	"github.com/Mavergreen/packer-plugin-macosx/internal/proc"
	"io"
	"strings"
	"testing"
)

// xarEntry is one <file> of a xar TOC, nested as the TOC nests them.
type xarEntry struct {
	Name  string     `xml:"name"`
	Type  string     `xml:"type"`
	Off   int        `xml:"data>offset"`
	Size  int        `xml:"data>size"`
	Files []xarEntry `xml:"file"`
}

// readXarTree reads a xar archive's members by path, directories nested,
// with encoding/xml rather than readXar's flat patterns.
func readXarTree(t *testing.T, blob []byte) (map[string][]byte, map[string]string) {
	t.Helper()
	if string(blob[:4]) != "xar!" {
		t.Fatal("not a xar archive")
	}
	hsize := int(binary.BigEndian.Uint16(blob[4:]))
	clen := int(binary.BigEndian.Uint64(blob[8:]))
	zr, err := zlib.NewReader(bytes.NewReader(blob[hsize : hsize+clen]))
	if err != nil {
		t.Fatal(err)
	}
	tb, _ := io.ReadAll(zr)
	var doc struct {
		Files []xarEntry `xml:"toc>file"`
	}
	if err := xml.Unmarshal(tb, &doc); err != nil {
		t.Fatal(err)
	}
	heap := blob[hsize+clen:]
	data, types := map[string][]byte{}, map[string]string{}
	var walk func(prefix string, es []xarEntry)
	walk = func(prefix string, es []xarEntry) {
		for _, e := range es {
			p := prefix + e.Name
			types[p] = e.Type
			if e.Type == "directory" {
				walk(p+"/", e.Files)
				continue
			}
			data[p] = heap[e.Off : e.Off+e.Size]
		}
	}
	walk("", doc.Files)
	return data, types
}

// TestProductArchive: startosinstall --installpackage refuses a component
// package ("not a valid product archive") and accepts, unsigned, a xar
// holding a Distribution and the component's PackageInfo and Scripts in a
// <name>.pkg directory (MEASURED 2026-11-29 on 10.14.6).
func TestProductArchive(t *testing.T) {
	comp, err := flatPackage([]byte("exit 0\n"), "guest-macosx.firstboot", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	arch, err := ProductArchive(comp, "guest-macosx.firstboot", "1.0")
	if err != nil {
		t.Fatal(err)
	}
	data, types := readXarTree(t, arch)
	if types["guest-macosx-firstboot.pkg"] != "directory" {
		t.Fatalf("types = %v; want a guest-macosx-firstboot.pkg directory", types)
	}
	_, compMembers, _ := readXar(comp)
	for _, m := range []string{"PackageInfo", "Scripts"} {
		if !bytes.Equal(data["guest-macosx-firstboot.pkg/"+m], compMembers[m]) {
			t.Errorf("%s differs from the component's", m)
		}
	}
	d := string(data["Distribution"])
	for _, want := range []string{
		`<installer-gui-script minSpecVersion="2">`,
		`<pkg-ref id="guest-macosx.firstboot" version="1.0"`,
		`>#guest-macosx-firstboot.pkg</pkg-ref>`,
		`<options customize="never" rootVolumeOnly="true"`,
	} {
		if !strings.Contains(d, want) {
			t.Errorf("Distribution lacks %q:\n%s", want, d)
		}
	}
	again, _ := ProductArchive(comp, "guest-macosx.firstboot", "1.0")
	if !bytes.Equal(arch, again) {
		t.Error("two archives of the same component differ")
	}
}

// TestBuildForMojaveWritesAProductArchive: 10.14's payload is the product
// archive startosinstall takes; 10.9's and 10.6's stay component packages.
func TestBuildForMojaveWritesAProductArchive(t *testing.T) {
	for rel, wantDist := range map[string]bool{"mojave": true, "snowleopard": false, "": false} {
		c := DefaultConfig()
		c.Release = rel
		dir := t.TempDir()
		c.SSHKey = filepath.Join(dir, "k.pub")
		os.WriteFile(c.SSHKey, VagrantPublicKey(), 0o644)
		out := filepath.Join(dir, "p.pkg")
		if _, err := Build(context.Background(), proc.Exec{}, c, out, nil); err != nil {
			t.Fatalf("%q: %v", rel, err)
		}
		blob, _ := os.ReadFile(out)
		_, members, err := readXar(blob)
		if err != nil {
			t.Fatal(err)
		}
		if _, got := members["Distribution"]; got != wantDist {
			t.Errorf("%q: has a Distribution = %v; want %v", rel, got, wantDist)
		}
	}
}
