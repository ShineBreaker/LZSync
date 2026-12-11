package deploy

// EzRatingData 回归（真实 Ez2Lazer 2026.1115 / ez 12 现场）：LZSync 投放
// 新建的 Beatmap 行缺 EzRatingData embedded，客户端启动回填
// （populateMissingSunnyStarRatings）与选歌筛选（EzRulesetReadout.StoredStar）
// 无条件解引用 → NullReference。两道断言：① writer 只在声明了
// EmbeddedDefaults 的 fork 上绑定默认 embedded；② 既有缺失行经
// RepairBeatmapLeaderboards 补齐为客户端默认值 -1，二次修复幂等。
// 新建行路径由 itests 全链（TestEzDeployCreatesEzRatingDataOnNewRows）覆盖。

import (
	"context"
	"testing"

	"lzsync/internal/fixture"
	"lzsync/internal/hub"
	"lzsync/internal/realmc"
)

// ezRatingColumns 是 Ez 客户端 EzRatingData 的八个 double 列
// （forks.Profile("ez2lazer").EmbeddedDefaults 的对照面）。
var ezRatingColumns = []string{
	"OfficialSR", "OfficialPP", "SunnySR", "SunnyPP", "PppSR", "PppPP", "MinaSR", "MinaPP",
}

func TestPrepareBeatmapSetWriterBindsOnlyForkEmbeddedDefaults(t *testing.T) {
	lib := mustLib(t)
	files := map[string][]byte{}
	set, err := fixture.MaterializeSet(3001, "Ez Rating Artist", "Ez Rating Title", "mapper",
		[]fixture.DiffMaterial{{Name: "Only", OsuBytes: []byte("osu file format v14\n")}}, nil, files)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		fork string
		ver  uint64
		want int
	}{
		{fixture.ForkEz2Lazer, fixture.VersionEzDisk, 1},
		{fixture.ForkLazer, fixture.VersionLazer, 0},
		{fixture.ForkDelta, fixture.VersionDelta, 0},
		{fixture.ForkG0v0, fixture.VersionG0v0, 0},
	} {
		ref, err := fixture.Build(context.Background(), fixture.Spec{
			ForkID: tc.fork, SchemaVersion: tc.ver, DataDir: t.TempDir(),
			Seed: fixture.Seed{BeatmapSets: []hub.BeatmapSet{set}, Files: files},
		})
		if err != nil {
			t.Fatalf("fixture.Build(%s): %v", tc.fork, err)
		}
		withSetReader(t, lib, ref.RealmPath, func(sr *setReader) {
			w, err := prepareBeatmapSetWriter(sr.r, tc.fork, nil)
			if err != nil || w == nil || w.absent {
				t.Fatalf("%s: prepareBeatmapSetWriter err=%v absent=%v", tc.fork, err, w != nil && w.absent)
			}
			if len(w.embeddedDefaults) != tc.want {
				t.Errorf("%s: embeddedDefaults = %d，期望 %d", tc.fork, len(w.embeddedDefaults), tc.want)
			}
		})
	}
}

func TestRepairBeatmapLeaderboardsCreatesMissingEzRatingData(t *testing.T) {
	lib := mustLib(t)
	ctx := context.Background()
	files := map[string][]byte{}
	set, err := fixture.MaterializeSet(3002, "Ez Repair Artist", "Ez Repair Title", "mapper",
		[]fixture.DiffMaterial{{Name: "Only", OsuBytes: []byte("osu file format v14\n")}}, nil, files)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := fixture.Build(ctx, fixture.Spec{
		ForkID: fixture.ForkEz2Lazer, SchemaVersion: fixture.VersionEzDisk, DataDir: t.TempDir(),
		Seed: fixture.Seed{BeatmapSets: []hub.BeatmapSet{set}, Files: files},
	})
	if err != nil {
		t.Fatal(err)
	}
	bmHash := set.Beatmaps[0].Hash
	assertEzRatingData(t, lib, ref.RealmPath, bmHash, true, "fixture 播种行应带 EzRatingData")

	// 复现修复前 LZSync 投放的行：EzRatingData 置空。
	nullEzRatingData(t, lib, ref.RealmPath, bmHash)
	assertEzRatingData(t, lib, ref.RealmPath, bmHash, false, "置空后应为空")

	n, err := NewRunner(Deps{Hub: openMemHub(t)}).RepairBeatmapLeaderboards(ctx, ref)
	if err != nil {
		t.Fatalf("Repair: %v", err)
	}
	if n != 1 {
		t.Fatalf("修复行数 = %d，期望 1（补齐缺失的 EzRatingData）", n)
	}
	assertEzRatingData(t, lib, ref.RealmPath, bmHash, true, "修复后应带 EzRatingData 且八列为客户端默认 -1")

	n2, err := NewRunner(Deps{Hub: openMemHub(t)}).RepairBeatmapLeaderboards(ctx, ref)
	if err != nil || n2 != 0 {
		t.Fatalf("第二次修复 = %d err=%v，期望 0（已补齐就不动）", n2, err)
	}
}

// nullEzRatingData 把指定难度行的 EzRatingData 链接置空（模拟修复前投放）。
func nullEzRatingData(t *testing.T, lib *realmc.Library, path, bmHash string) {
	t.Helper()
	r, err := lib.OpenDynamicReadWrite(path)
	if err != nil {
		t.Fatalf("写会话打开 %s: %v", path, err)
	}
	defer r.Close()
	if err := r.BeginWrite(); err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	bmCk, err := r.FindClass("Beatmap")
	if err != nil {
		t.Fatal(err)
	}
	hashKey, err := r.FindProperty(bmCk, "Hash")
	if err != nil {
		t.Fatal(err)
	}
	ezKey, err := r.FindProperty(bmCk, "EzRatingData")
	if err != nil {
		t.Fatal(err)
	}
	bm, err := r.FindFirstByString(bmCk, hashKey, bmHash)
	if err != nil || bm == nil {
		t.Fatalf("找不到难度行 %s: %v", bmHash, err)
	}
	defer r.ReleaseObject(bm)
	if err := r.SetNull(bm, ezKey); err != nil {
		t.Fatalf("置空 EzRatingData: %v", err)
	}
	if err := r.Commit(); err != nil {
		t.Fatalf("提交: %v", err)
	}
}

// assertEzRatingData 断言难度行的 EzRatingData 存在性；存在时八列必须
// 全为客户端默认值 -1（任何其他值都是工具凭空发明的评级）。
func assertEzRatingData(t *testing.T, lib *realmc.Library, path, bmHash string, wantPresent bool, msg string) {
	t.Helper()
	r, err := lib.OpenDynamicReadOnly(path)
	if err != nil {
		t.Fatalf("只读打开 %s: %v", path, err)
	}
	defer r.Close()
	if err := r.BeginRead(); err != nil {
		t.Fatalf("BeginRead: %v", err)
	}
	bmCk, err := r.FindClass("Beatmap")
	if err != nil {
		t.Fatal(err)
	}
	hashKey, err := r.FindProperty(bmCk, "Hash")
	if err != nil {
		t.Fatal(err)
	}
	ezKey, err := r.FindProperty(bmCk, "EzRatingData")
	if err != nil {
		t.Fatal(err)
	}
	bm, err := r.FindFirstByString(bmCk, hashKey, bmHash)
	if err != nil || bm == nil {
		t.Fatalf("找不到难度行 %s: %v", bmHash, err)
	}
	defer r.ReleaseObject(bm)
	ez, err := r.GetLinkedObject(bm, ezKey)
	if err != nil {
		t.Fatalf("读取 EzRatingData: %v", err)
	}
	if !wantPresent {
		if ez != nil {
			r.ReleaseObject(ez)
			t.Fatalf("%s：EzRatingData 应为空", msg)
		}
		return
	}
	if ez == nil {
		t.Fatalf("%s：EzRatingData 为空", msg)
	}
	defer r.ReleaseObject(ez)
	ezCk, err := r.FindClass("EzRatingData")
	if err != nil {
		t.Fatal(err)
	}
	for _, col := range ezRatingColumns {
		key, err := r.FindProperty(ezCk, col)
		if err != nil {
			t.Fatalf("EzRatingData 缺列 %s: %v", col, err)
		}
		got, err := r.GetFloat64(ez, key)
		if err != nil {
			t.Fatalf("读取 EzRatingData.%s: %v", col, err)
		}
		if got != -1 {
			t.Errorf("%s：EzRatingData.%s = %v，期望客户端默认 -1", msg, col, got)
		}
	}
}
