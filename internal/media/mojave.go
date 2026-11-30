package media

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Mavergreen/packer-plugin-macosx/internal/config"
	"github.com/Mavergreen/packer-plugin-macosx/internal/fetch"
	"github.com/Mavergreen/packer-plugin-macosx/internal/privops"
	"github.com/Mavergreen/packer-plugin-macosx/internal/proc"
)

// MojaveVolumeName is 10.14's media's volume name, BaseSystem's own.
const MojaveVolumeName = "macOS Base System"

// StageVolumeName is the stage disk's volume, where 10.14's hook
// assembles "Install macOS Mojave.app", and StageMiB its size: the app is
// about 6.1 GiB (MEASURED 2026-11-29), and the file is sparse.
const (
	StageVolumeName = "guest-macosx-stage"
	StageMiB        = 10240
)

// CreateStage makes path the stage disk: an empty HFS+ volume on GPT,
// which 10.14 mounts at /Volumes/StageVolumeName. Nothing is written to
// it here, so no microVM is needed.
func CreateStage(ctx context.Context, r proc.Runner, path string) error {
	return CreateHFSGPT(ctx, r, path, StageMiB, StageVolumeName)
}

// CreateStage is CreateStage with the builder's Runner.
func (b *Builder) CreateStage(ctx context.Context, path string) error {
	return CreateStage(ctx, b.Runner, path)
}

// BuildMojave builds 10.14's media from mojave-installer's directory:
// BaseSystem.dmg converted and copied onto a fresh volume, the hook and
// the installer's files (o's Injectables, with InstallerDir set to dir)
// unpacked over it, root ownership restored, and the installer's files
// read back in a microVM of its own against want, each file's pinned
// sha256 by its name. BaseSystem is only ever attached read-only.
func (b *Builder) BuildMojave(ctx context.Context, dir string, want map[string]string, o Options) (string, error) {
	o.Release = "mojave"
	o.InstallerDir = dir
	o.InstallerFiles = o.InstallerFiles[:0]
	for name := range want {
		o.InstallerFiles = append(o.InstallerFiles, name)
	}
	bs := filepath.Join(dir, "BaseSystem.dmg")
	return b.buildWith(o, func() error {
		if !config.RegularFile(bs) {
			return fmt.Errorf("no BaseSystem.dmg in %s -- is it mojave-installer's directory?", dir)
		}
		return nil
	}, func(work, building string) (string, error) {
		return b.buildMojave(ctx, bs, want, o, work, building)
	})
}

func (b *Builder) buildMojave(ctx context.Context, bs string, want map[string]string, o Options, work, building string) (string, error) {
	bsImg, tarPath := filepath.Join(work, workBSImg), filepath.Join(work, workTar)
	b.logf("converting BaseSystem.dmg to raw")
	if err := b.dmg2img(ctx, bs, bsImg); err != nil {
		return "", fmt.Errorf("dmg2img failed on %s: %w", bs, err)
	}
	if err := b.stageInjectables(o.Injectables, tarPath); err != nil {
		return "", err
	}
	var total int64
	for _, p := range []string{bsImg, tarPath} {
		n, err := fileSize(p)
		if err != nil {
			return "", err
		}
		total += n
	}
	part := int((total+1<<20-1)>>20) + MarginMiB + o.ExtraSpaceMiB
	b.logf("creating %s: GPT, one AF00 partition, %d MiB, %q", building, part, MojaveVolumeName)
	if err := CreateHFSGPT(ctx, b.Runner, building, part, MojaveVolumeName); err != nil {
		return "", err
	}
	b.logf("assembling 10.14's media inside the microVM (pass 1 of 3)")
	if _, err := b.pass(ctx, 1, "mojave/assemble-installer", building, work,
		privops.Disk{Role: "ro", Path: bsImg}, privops.Disk{Role: "raw", Path: tarPath}); err != nil {
		return "", err
	}
	if err := syncFile(building); err != nil {
		return "", err
	}
	b.logf("restoring root ownership (microVM pass 2 of 3)")
	if _, err := b.pass(ctx, 2, "fix-ownership", building, work); err != nil {
		return "", err
	}
	b.logf("reading the installer's files back in a microVM of its own (pass 3 of 3)")
	console, err := b.pass(ctx, 3, "mojave/verify-installer", building, work)
	if err != nil {
		return "", err
	}
	if problems := mojaveSumProblems(privops.Markers(console, "GUEST-MACOSX-SUM-MOJAVE"), want); len(problems) > 0 {
		for _, p := range problems {
			b.logf("    %s", p)
		}
		return "", fmt.Errorf("the media does not carry Apple's installer files as pinned: %s. Build it again", strings.Join(problems, "; "))
	}
	b.logf("checksumming %s", building)
	return fetch.SHA256File(building)
}

// mojaveSumProblems holds the verify pass's "<sha256>  <name>" lines
// against want: each file missing, wrong, or not pinned at all.
func mojaveSumProblems(lines []string, want map[string]string) []string {
	got := map[string]string{}
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) == 2 {
			got[f[1]] = f[0]
		}
	}
	var problems []string
	for n, w := range want {
		switch g, ok := got[n]; {
		case !ok:
			problems = append(problems, n+" is missing")
		case g != w:
			problems = append(problems, fmt.Sprintf("%s reads %s, not %s", n, g, w))
		}
	}
	for n := range got {
		if _, ok := want[n]; !ok {
			problems = append(problems, n+" is not pinned")
		}
	}
	sort.Strings(problems)
	return problems
}
