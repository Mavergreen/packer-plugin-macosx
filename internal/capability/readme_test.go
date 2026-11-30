package capability_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mavergreen/packer-plugin-macosx/internal/capability"
	"github.com/Mavergreen/packer-plugin-macosx/internal/templatetest"
	"github.com/zclconf/go-cty/cty"
)

// TestTheREADMEsCapabilityTableMatchesTheTemplates: the README's table of
// what each box can do is what each template's box Vagrantfile declares,
// rendered with its defaults, and names every capability with its promise
// as lib/capabilities.tsv spells it (docs/decisions/0050).
func TestTheREADMEsCapabilityTableMatchesTheTemplates(t *testing.T) {
	root := templatetest.RepoRoot(t)
	caps, err := capability.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	declared := func(text string) map[string]bool {
		t.Helper()
		names, err := templatetest.BoxCapabilities(root, text)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	// The layer's box: the Mavericks base's Vagrantfile through box-vagrantfile.sh.
	base := templatetest.RenderBoxVagrantfile(t, "mavericks", nil)
	dir := t.TempDir()
	in, out := filepath.Join(dir, "base"), filepath.Join(dir, "layer")
	if err := os.WriteFile(in, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, err := exec.Command("sh", filepath.Join(root, "templates", "mavericks-aquatransport", "box-vagrantfile.sh"), in, out).CombinedOutput(); err != nil {
		t.Fatalf("box-vagrantfile.sh: %v\n%s", err, b)
	}
	layer, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	boxes := []map[string]bool{
		declared(base),
		declared(string(layer)),
		declared(templatetest.RenderBoxVagrantfile(t, "snowleopard", map[string]cty.Value{"installer": cty.StringVal("/path/to/disc.iso")})),
		declared(templatetest.RenderBoxVagrantfile(t, "mojave", nil)),
	}

	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string][]string{}
	var order []string
	for _, line := range strings.Split(string(readme), "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		name := strings.Trim(cells[0], "`")
		if !capability.Known(caps, name) {
			continue
		}
		rows[name] = cells[1:]
		order = append(order, name)
	}
	if len(order) != len(caps) {
		t.Fatalf("the README's table has %d capability rows, lib/capabilities.tsv %d", len(order), len(caps))
	}
	for i, c := range caps {
		if order[i] != c.Name {
			t.Errorf("README row %d is %s, want %s (lib/capabilities.tsv's order)", i+1, order[i], c.Name)
		}
		r := rows[c.Name]
		if len(r) != 1+len(boxes) {
			t.Fatalf("README row %s has %d cells, want %d", c.Name, len(r), 1+len(boxes))
		}
		if r[0] != c.Promise {
			t.Errorf("README row %s promises %q, lib/capabilities.tsv %q", c.Name, r[0], c.Promise)
		}
		for j, box := range boxes {
			want := "—"
			if box[c.Name] {
				want = "✓"
			}
			if r[1+j] != want {
				t.Errorf("README row %s, column %d says %q; the box declares it: %v", c.Name, j+3, r[1+j], box[c.Name])
			}
		}
	}
}
