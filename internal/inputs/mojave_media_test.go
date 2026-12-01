package inputs

import (
	"testing"

	"github.com/Mavergreen/packer-plugin-macosx/internal/media"
)

// TestMojaveMediaKeysEveryHookItCarries: the 10.14 media carries its own
// hook and 10.9's (as autoinstall-common.sh), so a change to either must
// move media-mojave's cache key, or a cached 10.14 image runs a stale hook.
func TestMojaveMediaKeysEveryHookItCarries(t *testing.T) {
	rows, err := RepoRows(nil, "media-mojave", "")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, r := range rows {
		have[r.Value] = true
	}
	for _, f := range media.AutoinstallFilesFor("mojave") {
		sum, err := embeddedSHA256("assets/guest/autoinstall/" + f.Source)
		if err != nil {
			t.Fatal(err)
		}
		if !have[sum] {
			t.Errorf("media-mojave's inputs leave out %s, which its media carries as %s", f.Source, f.Dest)
		}
	}
}
