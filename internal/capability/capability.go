// Package capability reads lib/capabilities.tsv, the one list of the
// capabilities a box can declare on its '# guest-macosx-capabilities: '
// line (docs/decisions/0050). bin/gate-vm.sh reads the same file through
// lib/common.sh.
package capability

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Capability is one row: a promise a box can keep, and what proves it.
type Capability struct {
	Name, Group, Promise, Check string
}

// Load reads <repoRoot>/lib/capabilities.tsv, in its order.
func Load(repoRoot string) ([]Capability, error) {
	path := filepath.Join(repoRoot, "lib", "capabilities.tsv")
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var caps []Capability
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			return nil, fmt.Errorf("%s line %d has %d tab-separated fields, want 4", path, n, len(fields))
		}
		for _, v := range fields {
			if v == "" {
				return nil, fmt.Errorf("%s line %d has an empty field", path, n)
			}
		}
		caps = append(caps, Capability{fields[0], fields[1], fields[2], fields[3]})
	}
	return caps, sc.Err()
}

// Known reports whether name is one of caps.
func Known(caps []Capability, name string) bool {
	for _, c := range caps {
		if c.Name == name {
			return true
		}
	}
	return false
}

// ParseLine splits a capabilities line's value into names, refusing an
// empty line, an unknown name and a name given twice.
func ParseLine(caps []Capability, s string) ([]string, error) {
	names := strings.Fields(s)
	if len(names) == 0 {
		return nil, fmt.Errorf("the line names no capabilities")
	}
	seen := map[string]bool{}
	for _, n := range names {
		if !Known(caps, n) {
			return nil, fmt.Errorf("unknown capability %q", n)
		}
		if seen[n] {
			return nil, fmt.Errorf("capability %q named twice", n)
		}
		seen[n] = true
	}
	return names, nil
}
