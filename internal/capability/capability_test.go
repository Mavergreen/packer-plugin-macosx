package capability

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const repoRoot = "../.."

func TestTheVocabularyLoadsEveryRowWhole(t *testing.T) {
	caps, err := Load(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ssh", "modern-ssh", "sudo", "security-updates", "quiet-diagnostics", "prompt-shutdown", "distinct-identity", "outbound-tls"}
	if len(caps) != len(want) {
		t.Fatalf("got %d capabilities, want %d", len(caps), len(want))
	}
	for i, c := range caps {
		if c.Name != want[i] {
			t.Errorf("row %d is %q, want %q", i, c.Name, want[i])
		}
		if c.Group == "" || c.Promise == "" || c.Check == "" {
			t.Errorf("%s has an empty field: %+v", c.Name, c)
		}
		switch c.Group {
		case "access", "lifecycle", "software":
		default:
			t.Errorf("%s is in group %q", c.Name, c.Group)
		}
	}
}

func TestARowWithMissingFieldsIsRefusedByLine(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "# header\n\nssh\taccess\tlog in\treach\nsudo\taccess\troot\n"
	if err := os.WriteFile(filepath.Join(dir, "lib", "capabilities.tsv"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil || !strings.Contains(err.Error(), "line 4") {
		t.Fatalf("got %v, want an error naming line 4", err)
	}
}

func TestParseLine(t *testing.T) {
	caps, err := Load(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseLine(caps, "ssh sudo")
	if err != nil || strings.Join(got, " ") != "ssh sudo" {
		t.Errorf("ParseLine(ssh sudo) = %v, %v", got, err)
	}
	for in, needle := range map[string]string{
		"":             "no capabilities",
		"ssh ssh":      "ssh",
		"ssh teleport": "teleport",
	} {
		if _, err := ParseLine(caps, in); err == nil || !strings.Contains(err.Error(), needle) {
			t.Errorf("ParseLine(%q) = %v, want an error naming %q", in, err, needle)
		}
	}
	if !Known(caps, "outbound-tls") || Known(caps, "teleport") {
		t.Error("Known is wrong")
	}
}
