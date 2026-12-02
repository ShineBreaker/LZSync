package appsvc

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"testing"

	"lzsync/internal/fixture"
	"lzsync/internal/hub"
)

// Two populated Realm clients sharing one difficulty and one cover per set.
// Timings exclude fixture creation and the initial import into the hub.
func BenchmarkPopulatedLibrary(b *testing.B) {
	const sets = 3072
	cover, err := os.ReadFile("../../resources/icon.png")
	if err != nil {
		b.Fatal(err)
	}
	expectedCover := "data:image/png;base64," + base64.StdEncoding.EncodeToString(cover)
	coverHash := fmt.Sprintf("%x", sha256.Sum256(cover))
	seed := fixture.Seed{Files: map[string][]byte{coverHash: cover}}
	for i := 1; i <= sets; i++ {
		title := fmt.Sprintf("Track %04d", i)
		set, err := fixture.MaterializeSet(int64(i), "Artist", title, "Mapper",
			[]fixture.DiffMaterial{{Name: "Hard", OsuBytes: []byte(title)}}, nil, seed.Files)
		if err != nil {
			b.Fatal(err)
		}
		set.Files = append(set.Files, hub.NamedFile{Filename: "bg.png", Hash: coverHash})
		seed.BeatmapSets = append(seed.BeatmapSets, set)
	}
	backend, _, _, _ := newRunBackend(b, seed, seed)
	for _, fork := range []string{"lazer", "delta"} {
		if _, err := backend.Sync.Collect(fork); err != nil {
			b.Fatal(err)
		}
	}
	b.Run("Cover", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			url, err := backend.Compare.CoverImage(seed.BeatmapSets[i%sets].Hash)
			if err != nil || url != expectedCover {
				b.Fatalf("incorrect cover (%d bytes), err = %v", len(url), err)
			}
		}
	})
	b.Run("BeatmapPage", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			items, err := backend.Compare.Library(hub.KindBeatmapSet)
			if err != nil || len(items) != sets {
				b.Fatalf("rows = %d, err = %v", len(items), err)
			}
		}
	})
	b.Run("SyncRound", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			p, err := backend.Sync.PrepareRun()
			if err != nil || len(p.Targets) != 2 || len(p.Skipped) != 0 {
				b.Fatalf("prepare = %+v, err = %v", p, err)
			}
			for _, target := range p.Targets {
				if target.Items != 0 {
					b.Fatalf("unexpected writes: %+v", target)
				}
			}
			report, err := backend.Sync.CommitRun(p.RunID)
			if err != nil || report.BaselineError != "" || len(report.Forks) != 2 {
				b.Fatalf("commit = %+v, err = %v", report, err)
			}
			for _, fork := range report.Forks {
				if fork.Skipped || fork.Error != "" || fork.Collect == nil {
					b.Fatalf("incomplete sync: %+v", fork)
				}
			}
		}
	})
}
