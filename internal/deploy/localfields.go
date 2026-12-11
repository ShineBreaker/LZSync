package deploy

// §0.2-B7：端本地字段新建行取同 ServerRealm 来源端的值。
//
// 写入器在新建行时落载荷的本地字段值（各端导入时刻、本地游玩史等）。
// 来源端与目标端不同 ServerRealm 时，载荷的本地字段来自异域端投影——
// 按设计应改取目标域内来源端 presence 投影的值，无同域端持有时清零
//（默认）。就地更新路径不经此处（写入器本就不覆写本地字段）。
//
// 同域判定与 S8 同口径：ServerRealm 相等为同域（forks.Profile.ServerRealm）；
// 任一 fork 未注册时保守不动（交集不可判定，与 keyBindingActionAllowed
// 的 fail-open 口径一致）。

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// sameRealmPayload 查同目标域端的 presence 投影载荷（按 fork 序取首个
// 持有该键的同域端）。无同域端持有返回 ""。来源与目标同域时调用方不必
// 调用本函数。
func (r *Runner) sameRealmPayload(ctx context.Context, kind hub.EntityKind, contentKey, targetFork string) (string, error) {
	tp, ok := forks.Profile(targetFork)
	if !ok {
		return "", nil
	}
	rows, err := r.deps.Hub.PresencePayloads(ctx, kind, contentKey)
	if err != nil {
		return "", err
	}
	forksList := make([]string, 0, len(rows))
	for f := range rows {
		forksList = append(forksList, f)
	}
	slices.Sort(forksList)
	for _, f := range forksList {
		p, ok := forks.Profile(f)
		if ok && p.ServerRealm == tp.ServerRealm {
			return rows[f], nil
		}
	}
	return "", nil
}

// crossRealm reports whether src and tgt are in different ServerRealms
// (both registered). Either unregistered => false (fail-open, same as
// keyBindingActionAllowed).
func crossRealm(srcFork, tgtFork string) bool {
	sp, sok := forks.Profile(srcFork)
	tp, tok := forks.Profile(tgtFork)
	if !sok || !tok {
		return false
	}
	return sp.ServerRealm != tp.ServerRealm
}

// applySetLocalFields 异域新建谱面集：集级与逐难度本地字段取同域值。
func (r *Runner) applySetLocalFields(ctx context.Context, bs *hub.BeatmapSet, srcFork, targetFork string) error {
	if !crossRealm(srcFork, targetFork) {
		return nil
	}
	raw, err := r.sameRealmPayload(ctx, hub.KindBeatmapSet, bs.Hash, targetFork)
	if err != nil {
		return fmt.Errorf("deploy: B7 同域值查询: %w", err)
	}
	if raw == "" {
		bs.DateAdded = time.Time{}
		bs.StatusInt = 0
		bs.Protected = false
		for i := range bs.Beatmaps {
			clearBeatmapLocal(&bs.Beatmaps[i])
		}
		return nil
	}
	var peer hub.BeatmapSet
	if err := json.Unmarshal([]byte(raw), &peer); err != nil {
		return fmt.Errorf("deploy: B7 同域载荷解码: %w", err)
	}
	bs.DateAdded = peer.DateAdded
	bs.StatusInt = peer.StatusInt
	bs.Protected = peer.Protected
	byHash := map[string]hub.Beatmap{}
	for _, b := range peer.Beatmaps {
		byHash[b.Hash] = b
	}
	for i := range bs.Beatmaps {
		if pb, ok := byHash[bs.Beatmaps[i].Hash]; ok {
			copyBeatmapLocal(&bs.Beatmaps[i], pb)
		} else {
			clearBeatmapLocal(&bs.Beatmaps[i])
		}
	}
	return nil
}

func clearBeatmapLocal(b *hub.Beatmap) {
	b.StatusInt = 0
	b.StarRating = 0
	b.LastPlayed = nil
	b.Hidden = false
	b.EditorTimestamp = nil
	b.LastLocalUpdate = nil
	b.LastOnlineUpdate = nil
	b.UserSettingsOffset = 0
}

func copyBeatmapLocal(dst *hub.Beatmap, src hub.Beatmap) {
	dst.StatusInt = src.StatusInt
	dst.StarRating = src.StarRating
	dst.LastPlayed = src.LastPlayed
	dst.Hidden = src.Hidden
	dst.EditorTimestamp = src.EditorTimestamp
	dst.LastLocalUpdate = src.LastLocalUpdate
	dst.LastOnlineUpdate = src.LastOnlineUpdate
	dst.UserSettingsOffset = src.UserSettingsOffset
}

// applyScoreLocalFields 异域新建成绩：PP 取同域值，无同域端时清零。
func (r *Runner) applyScoreLocalFields(ctx context.Context, sc *hub.Score, srcFork, targetFork string) error {
	if !crossRealm(srcFork, targetFork) {
		return nil
	}
	raw, err := r.sameRealmPayload(ctx, hub.KindScore, hub.ScoreContentKey(sc.BeatmapHash, sc.Hash), targetFork)
	if err != nil {
		return fmt.Errorf("deploy: B7 同域值查询: %w", err)
	}
	if raw == "" {
		sc.PP = nil
		return nil
	}
	var peer hub.Score
	if err := json.Unmarshal([]byte(raw), &peer); err != nil {
		return fmt.Errorf("deploy: B7 同域载荷解码: %w", err)
	}
	sc.PP = peer.PP
	return nil
}

// applyCollectionLocalFields 异域新建收藏：LastModified 取同域值。
func (r *Runner) applyCollectionLocalFields(ctx context.Context, c *hub.Collection, srcFork, targetFork string) error {
	if !crossRealm(srcFork, targetFork) {
		return nil
	}
	raw, err := r.sameRealmPayload(ctx, hub.KindCollection, c.Name, targetFork)
	if err != nil {
		return fmt.Errorf("deploy: B7 同域值查询: %w", err)
	}
	if raw == "" {
		c.LastModified = time.Time{}
		return nil
	}
	var peer hub.Collection
	if err := json.Unmarshal([]byte(raw), &peer); err != nil {
		return fmt.Errorf("deploy: B7 同域载荷解码: %w", err)
	}
	c.LastModified = peer.LastModified
	return nil
}
