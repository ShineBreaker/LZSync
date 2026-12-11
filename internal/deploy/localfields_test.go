package deploy

// §0.2-B7：异域新建时本地字段取同 ServerRealm 来源端的值，无同域端
// 持有时清零（默认）；同域随行不动。后处理面（apply*LocalFields）纯
// 函数级回归——hub presence 投影即取数面。

import (
	"context"
	"testing"
	"time"

	"lzsync/internal/fixture"
	"lzsync/internal/hub"
)

func TestApplyLocalFieldsCrossRealm(t *testing.T) {
	ctx := context.Background()
	h := openMemHub(t)
	r := NewRunner(Deps{Hub: h})
	t1 := time.Date(2026, 2, 2, 2, 40, 0, 0, time.UTC)
	t2 := time.Date(2026, 3, 3, 3, 40, 0, 0, time.UTC)

	peerBm := hub.Beatmap{Hash: "d1", StatusInt: 1, StarRating: 3.5, Hidden: true,
		UserSettingsOffset: -12.5, LastPlayed: &t1, LastLocalUpdate: &t1, LastOnlineUpdate: &t2}
	peer := hub.BeatmapSet{Hash: "set1", DateAdded: t1, StatusInt: 2, Protected: true,
		Beatmaps: []hub.Beatmap{peerBm}}
	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkLazer, CollectedAt: t1, BeatmapSets: []hub.BeatmapSet{peer}})
	// g0v0 侧只登记同 Hash 集（canonical 首见端），presence 归 g0v0。
	g0Bm := peerBm
	g0Bm.StatusInt, g0Bm.StarRating, g0Bm.UserSettingsOffset = 4, 9.25, 99
	g0s := hub.BeatmapSet{Hash: "set1", DateAdded: t2, StatusInt: 4, Beatmaps: []hub.Beatmap{g0Bm}}
	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkG0v0, CollectedAt: t2, BeatmapSets: []hub.BeatmapSet{g0s}})

	// 异域新建（来源 g0v0 → 目标 lazer"ppy"）：本地字段取 lazer presence 值。
	dst := g0s
	if err := r.applySetLocalFields(ctx, &dst, fixture.ForkG0v0, fixture.ForkLazer); err != nil {
		t.Fatalf("applySetLocalFields: %v", err)
	}
	if !dst.DateAdded.Equal(t1) || dst.StatusInt != 2 || !dst.Protected {
		t.Errorf("集本地字段 = DateAdded %v StatusInt %d Protected %v，期望取 lazer 值 %v/2/true",
			dst.DateAdded, dst.StatusInt, dst.Protected, t1)
	}
	b := dst.Beatmaps[0]
	if b.StatusInt != 1 || b.StarRating != 3.5 || !b.Hidden || b.UserSettingsOffset != -12.5 {
		t.Errorf("难度本地字段未取同域值: %+v", b)
	}
	if b.LastPlayed == nil || !b.LastPlayed.Equal(t1) || b.LastLocalUpdate == nil || !b.LastLocalUpdate.Equal(t1) {
		t.Errorf("难度时间本地字段未取同域值: %+v", b)
	}

	// 同域（来源 lazer → 目标 lazer）不动。
	dst2 := g0s
	if err := r.applySetLocalFields(ctx, &dst2, fixture.ForkLazer, fixture.ForkLazer); err != nil {
		t.Fatalf("同域 applySetLocalFields: %v", err)
	}
	if !dst2.DateAdded.Equal(t2) || dst2.StatusInt != 4 {
		t.Errorf("同域不应改动本地字段: DateAdded=%v StatusInt=%d", dst2.DateAdded, dst2.StatusInt)
	}

	// 无同域端持有该集（换 Hash）→ 清零默认。
	dst3 := hub.BeatmapSet{Hash: "set-x", DateAdded: t2, StatusInt: 4,
		Beatmaps: []hub.Beatmap{{Hash: "dx", StatusInt: 4, StarRating: 9}}}
	if err := r.applySetLocalFields(ctx, &dst3, fixture.ForkG0v0, fixture.ForkLazer); err != nil {
		t.Fatalf("无同域 applySetLocalFields: %v", err)
	}
	if !dst3.DateAdded.IsZero() || dst3.StatusInt != 0 || dst3.Beatmaps[0].StatusInt != 0 || dst3.Beatmaps[0].StarRating != 0 {
		t.Errorf("无同域端时本地字段应清零: %+v", dst3)
	}
}

func TestApplyScoreCollectionLocalFieldsCrossRealm(t *testing.T) {
	ctx := context.Background()
	h := openMemHub(t)
	r := NewRunner(Deps{Hub: h})
	t1 := time.Date(2026, 2, 2, 2, 40, 0, 0, time.UTC)
	t2 := time.Date(2026, 3, 3, 3, 40, 0, 0, time.UTC)
	ppPeer, ppG0 := 321.5, 999.0

	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkLazer, CollectedAt: t1,
		Scores:      []hub.Score{{BeatmapHash: "bh", Hash: "rh", PP: &ppPeer}},
		Collections: []hub.Collection{{Name: "夹", LastModified: t1}},
	})
	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkG0v0, CollectedAt: t2,
		Scores:      []hub.Score{{BeatmapHash: "bh", Hash: "rh", PP: &ppG0}},
		Collections: []hub.Collection{{Name: "夹", LastModified: t2}},
	})

	sc := hub.Score{BeatmapHash: "bh", Hash: "rh", PP: &ppG0}
	if err := r.applyScoreLocalFields(ctx, &sc, fixture.ForkG0v0, fixture.ForkLazer); err != nil {
		t.Fatalf("applyScoreLocalFields: %v", err)
	}
	if sc.PP == nil || *sc.PP != ppPeer {
		t.Errorf("PP = %v，期望取同域值 %v", sc.PP, ppPeer)
	}
	c := hub.Collection{Name: "夹", LastModified: t2}
	if err := r.applyCollectionLocalFields(ctx, &c, fixture.ForkG0v0, fixture.ForkLazer); err != nil {
		t.Fatalf("applyCollectionLocalFields: %v", err)
	}
	if !c.LastModified.Equal(t1) {
		t.Errorf("LastModified = %v，期望取同域值 %v", c.LastModified, t1)
	}
	// 无同域持有（新键）→ 清零。
	sc2 := hub.Score{BeatmapHash: "bh2", Hash: "rh2", PP: &ppG0}
	if err := r.applyScoreLocalFields(ctx, &sc2, fixture.ForkG0v0, fixture.ForkLazer); err != nil {
		t.Fatalf("无同域 applyScoreLocalFields: %v", err)
	}
	if sc2.PP != nil {
		t.Errorf("无同域端时 PP 应清零，得 %v", *sc2.PP)
	}
}
