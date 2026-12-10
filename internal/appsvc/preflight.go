package appsvc

// 预演复核（勾选轮）：无 Winner 勾选项由 planItemFrom 直接按对账类目出项，
// 绕开 assemblePlans 的判定装配——执行期写入器的现场复核规则（无载体、
// 成绩缺难度、皮肤同名弱键、legacy 版本替换、外部托管集、legacy 级载荷、
// 全局交集）在这里补齐，否则该入口的预览「将写入」与执行结果「跳过」
// 对不上。合并胜者处置项后整批复核：forced 项同样受写入器防线约束——
// 防线在写入器的动作分流之前，create/update/version-replace 一视同仁——
// 其复核能让用户拍板后的预览与执行真正一致。
//
// 载荷口径与写入器逐类对齐（决定预演≠执行的关键）：
//   - 谱面集：写入器恒按内容键读 canonical 行；
//   - 其余（皮肤/成绩/键位/规则集设置/模组预设）：写入器 PayloadJSON
//     （拍板轮的决定值——以胜者端为准）优先、回退 canonical，复核同序。
//
// 判定实现复用 deploy 包的共用函数（compat.go）；缺锚、外部托管集、
// legacy 级载荷、stable 键裁剪这几条的文案与写入器/legacy 投放出自同一
// 常量。勾选量级小，逐键 hub 查询可接受；读取失败/缺行记 debug 日志后
// 放行，执行期会如实报「计划与真相源不符」，预演不冒充诊断。

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"lzsync/internal/deploy"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
	"lzsync/internal/inisettings"
	"lzsync/internal/logbuf"
)

// preflightPlanItems 把执行期必然跳过的项就地改判 skip（Action/SkipReason），
// 返回处理后的同一切片。in 为 nil（无判定输入面的调用方）时原样返回。
//
// 分三段落定：①非成绩类目的单项复核；②同批同名皮肤先到先得；③成绩，
// 其难度挂接索引要看同批谱面集项的**最终** skip 态，被前段降级的外部
// 托管集/legacy 级载荷集不能再当锚点。
func preflightPlanItems(ctx context.Context, in *decideInput, target string, items []deploy.PlanItem) []deploy.PlanItem {
	if in == nil {
		return items
	}
	prof, profOK := forks.Profile(target)
	legacy := profOK && prof.Storage == forks.StorageLegacy
	carrier := func(kind string) bool {
		return !profOK || prof.DeploysKind(kind)
	}
	mark := func(it *deploy.PlanItem, reason string) {
		it.Action, it.SkipReason = deploy.ActionSkip, reason
		it.Restore = false // skip 项不落地也不清 tombstone（同 assemblePlans）
	}
	// 载荷读取失败/缺行：记 debug 后放行（跳过本项的载荷级复核，执行期
	// 如实计数）。
	loadNote := func(key string, err error, ok bool) {
		switch {
		case err != nil:
			logbuf.Debugf("sync: 预演复核读 %s 载荷失败（留给执行期复核）: %v", hashPrefixFor(key), err)
		case !ok:
			logbuf.Debugf("sync: 预演复核 hub 无 %s 行（留给执行期复核）", hashPrefixFor(key))
		}
	}
	// 皮肤载荷（写入器同序：决定值载荷优先，回退 canonical），顺带缓存
	// 给同批同名判定复用。
	skinCache := map[*deploy.PlanItem]hub.Skin{}
	skinOf := func(it *deploy.PlanItem) (hub.Skin, bool) {
		if sk, ok := skinCache[it]; ok {
			return sk, true
		}
		var sk hub.Skin
		if it.PayloadJSON != "" {
			if json.Unmarshal([]byte(it.PayloadJSON), &sk) != nil {
				return sk, false // 载荷坏：执行期如实报错，预演不冒充
			}
		} else {
			loaded, _, ok, err := in.hub.LoadSkin(ctx, it.ContentKey)
			if err != nil || !ok {
				loadNote(it.ContentKey, err, ok)
				return sk, false
			}
			sk = loaded
		}
		skinCache[it] = sk
		return sk, true
	}

	// 成绩的难度挂接索引（scoreAnchorIndex，与装配、升级通道同源）。
	// 仅在第三遍构建（谱面集项 skip 态已终态）。
	var index map[string]bool
	haveDifficulty := func(hash string) bool {
		if index == nil {
			index = scoreAnchorIndex(in, target, items)
		}
		return index[hash]
	}

	// check 单项复核（成绩除外）。防线顺序与写入器动作分流前的检查一一
	// 对应；同名防重复/版本替换是写入器 create 路径专属防线，只对 create
	// 项预演（update 项现场必命中同键行，不经过它们）。
	check := func(it *deploy.PlanItem) {
		if it.Action == deploy.ActionSkip || it.Action == deploy.ActionDelete {
			return
		}
		if !carrier(string(it.Kind)) {
			mark(it, deploy.NoCarrierReason(target, string(it.Kind)))
			return
		}
		switch it.Kind {
		case hub.KindBeatmapSet:
			// legacy 端不做版本替换（写入器恒跳过）：create 与 version-replace
			// 两种形态同样判 skip。
			if legacy && it.Action == deploy.ActionVersionReplace {
				mark(it, deploy.LegacyVersionReplaceReason)
				return
			}
			if deploy.ExternalSetHash(it.ContentKey) {
				mark(it, deploy.ExternalSetReason(it.ContentKey))
				return
			}
			if legacy {
				// legacy 端（Songs/ 目录投影）：无 Guid/拦截语义——持同身份
				// 不同版本即替换（恒跳过）；同 setID 异名目录/仓缺字节是
				// 现场与字节面防线，预览不可静态预演。
				if it.Action == deploy.ActionCreate {
					if _, held := in.presence[target][hub.KindBeatmapSet][it.ContentKey]; !held && legacyTargetHasVersion(in, target, it.ContentKey) {
						mark(it, deploy.LegacyVersionReplaceReason)
					}
				}
				return
			}
			// realm 端：legacy 来源/legacy 级载荷无难度 Guid，写入器在动作
			// 分流前恒跳过（版本替换同此）。
			if r := deploy.SetLegacyOriginReject(in.canon.setOrigin[it.ContentKey]); r != "" {
				mark(it, r)
				return
			}
			bs, _, ok, err := in.hub.LoadBeatmapSet(ctx, it.ContentKey)
			if err != nil || !ok {
				loadNote(it.ContentKey, err, ok)
				return
			}
			if deploy.SetLegacyGradePayload(bs) {
				mark(it, deploy.SetLegacyGradeReason(bs.Hash))
			}
		case hub.KindSkin:
			sk, ok := skinOf(it)
			if !ok {
				return
			}
			if legacy {
				// legacy 端写入只看目录名冲突（任何动作都落在同名目录上），
				// 无 Guid/Protected 拦截语义。
				if reason, taken := skinNameTakenIn(in, target, sk); taken {
					mark(it, reason)
				}
				return
			}
			if r := deploy.SkinIntersectionReject(sk, in.targets); r != "" {
				mark(it, r)
				return
			}
			if it.Action == deploy.ActionCreate {
				if reason, taken := skinNameTakenIn(in, target, sk); taken {
					mark(it, reason)
				}
			}
		case hub.KindKeyBinding:
			var kb hub.KeyBinding
			srcFork := it.SourceFork
			if it.PayloadJSON != "" {
				// 决定值载荷（写入器同序优先消费）。
				if err := json.Unmarshal([]byte(it.PayloadJSON), &kb); err != nil {
					return // 载荷坏 → 执行期如实批失败，预演不冒充
				}
			} else {
				loaded, origin, ok, err := in.hub.LoadKeyBinding(ctx, it.ContentKey)
				if err != nil || !ok {
					loadNote(it.ContentKey, err, ok)
					return
				}
				kb = loaded
				if srcFork == "" {
					srcFork = origin.Fork
				}
			}
			if r := deploy.KeyBindingIntersectionReject(srcFork, in.targets, kb); r != "" {
				mark(it, r)
				return
			}
			if kb.RulesetName != nil {
				if r := deploy.RulesetIntersectionReject(*kb.RulesetName, in.targets); r != "" {
					mark(it, r)
				}
			}
		case hub.KindRulesetSetting:
			var rs hub.RulesetSetting
			if it.PayloadJSON != "" {
				if err := json.Unmarshal([]byte(it.PayloadJSON), &rs); err != nil {
					return
				}
			} else {
				loaded, _, ok, err := in.hub.LoadRulesetSetting(ctx, it.ContentKey)
				if err != nil || !ok {
					loadNote(it.ContentKey, err, ok)
					return
				}
				rs = loaded
			}
			if legacy {
				// stable 端只接受可无损映射到 osu!.<user>.cfg 的键子集
				//（legacy 投放逐键裁剪，其余恒跳过计数）。
				if !inisettings.LegacyRulesetSettingSupported(rs.RulesetName, rs.Variant, rs.Key) {
					mark(it, deploy.LegacyRulesetSettingKeyReason)
				}
				return
			}
			if r := deploy.RulesetIntersectionReject(rs.RulesetName, in.targets); r != "" {
				mark(it, r)
			}
		case hub.KindModPreset:
			var mp hub.ModPreset
			if it.PayloadJSON != "" {
				if err := json.Unmarshal([]byte(it.PayloadJSON), &mp); err != nil {
					return
				}
			} else {
				loaded, _, ok, err := in.hub.LoadModPreset(ctx, it.ContentKey)
				if err != nil || !ok {
					loadNote(it.ContentKey, err, ok)
					return
				}
				mp = loaded
			}
			if r := deploy.ModPresetIntersectionReject(mp, in.targets); r != "" {
				mark(it, r)
				return
			}
			if r := deploy.RulesetIntersectionReject(mp.RulesetShortName, in.targets); r != "" {
				mark(it, r)
			}
		}
		// 收藏夹无静态防线（legacy 合并重写/realm 逐成员判定都在计划面
		// 已裁定），无复核项。
	}

	// 第一遍：非成绩类目落定单项 skip 态。
	for i := range items {
		if items[i].Kind != hub.KindScore {
			check(&items[i])
		}
	}

	// 第二遍：同批同名皮肤先到先得。写入器按内容键升序执行：realm 端新建
	// 皮肤撞上同批前序项刚落地的同名行、legacy 端任何动作撞上刚落地的
	// 同名目录，都会被同名防线拦下——这里只看目标端 presence 查不到的
	// 「批内新增同名」。realm 端的同名防线只在新建路径，目标已持有同键的
	// update 项不占名也不受拦。
	batch := make([]*deploy.PlanItem, 0, len(skinCache))
	for it := range skinCache {
		batch = append(batch, it)
	}
	sort.Slice(batch, func(i, j int) bool { return batch[i].ContentKey < batch[j].ContentKey })
	batchNames := map[string]bool{}
	for _, it := range batch {
		if it.Action == deploy.ActionSkip || it.Action == deploy.ActionDelete {
			continue
		}
		if !legacy && it.Action != deploy.ActionCreate {
			continue
		}
		sk := skinCache[it]
		name, reason := sk.Name, deploy.SkinSameNameReason(sk.Name)
		if legacy {
			name, reason = deploy.LegacySkinDirName(sk.Name), deploy.LegacySkinSameNameReason
		}
		if batchNames[name] {
			mark(it, reason)
			continue
		}
		batchNames[name] = true
	}

	// 第三遍：成绩（挂接索引按终态谱面集项构建）。
	for i := range items {
		it := &items[i]
		if it.Kind != hub.KindScore {
			continue
		}
		if it.Action == deploy.ActionSkip || it.Action == deploy.ActionDelete {
			continue
		}
		if !carrier(string(it.Kind)) {
			mark(it, deploy.NoCarrierReason(target, string(it.Kind)))
			continue
		}
		var sc hub.Score
		if it.PayloadJSON != "" {
			if json.Unmarshal([]byte(it.PayloadJSON), &sc) != nil {
				continue // 载荷坏留给执行期如实报错
			}
		} else {
			bh, rh, err := deploy.SplitScoreContentKey(it.ContentKey)
			if err != nil {
				continue // 非法键留给执行期如实报错
			}
			loaded, _, ok, err := in.hub.LoadScore(ctx, bh, rh)
			if err != nil || !ok {
				loadNote(it.ContentKey, err, ok)
				continue
			}
			sc = loaded
		}
		if r := deploy.ScoreIntersectionReject(sc, in.targets); r != "" {
			mark(it, r)
			continue
		}
		// 写入器的锚点防线在身份匹配与动作分流之前：create/update 同判。
		switch {
		case sc.BeatmapHash == "":
			mark(it, deploy.ScoreEmptyBeatmapReason)
		case !haveDifficulty(sc.BeatmapHash):
			mark(it, deploy.ScoreMissingBeatmapReason(sc.BeatmapHash))
		}
	}
	return items
}

// forcedUpdateIsNoop 拍板项对「已持有同键」的目标端就地更新是否空转：
// 写入器更新前比重续判定——目标行与决定值载荷（胜者端投影）在写面上
// 相等即跳过。预演在发出这条 update 前同判：目标端当前投影已在写面上
// 等于决定值时不出空转项（否则「预演更新 1 / 执行跳过 1」）。比较面与
// 写入器逐字段对偶（deploy.SkinWriteFaceEqual / ScoreWriteFaceEqual）；
// 成绩先过与执行期相同的交集适配——目标行里存的就是适配后的形态。
// 读不到任一侧投影或解码失败时按「不空转」处理（交执行期裁定）。
func forcedUpdateIsNoop(in *decideInput, target, winner string, kind hub.EntityKind, identity, payload string) bool {
	cur := in.presenceLocal(target, kind, identity)
	if cur == "" {
		return false
	}
	switch kind {
	case hub.KindSkin:
		var want, have hub.Skin
		if json.Unmarshal([]byte(payload), &want) != nil || json.Unmarshal([]byte(cur), &have) != nil {
			return false
		}
		return deploy.SkinWriteFaceEqual(have, want)
	case hub.KindScore:
		var want, have hub.Score
		if json.Unmarshal([]byte(payload), &want) != nil || json.Unmarshal([]byte(cur), &have) != nil {
			return false
		}
		adapted, reject := deploy.AdaptScoreForIntersection(want, target, in.targets)
		if reject != "" {
			return false
		}
		return deploy.ScoreWriteFaceEqual(have, adapted, deploy.SameRealm(winner, target))
	}
	return false
}

// scoreAnchorIndex 目标端本轮投放后的非隐藏难度集合：成绩挂接预演的
// 索引，装配（assemblePlans）、勾选预演复核与升级通道三处共用同一份
// 构造，口径才不会漂移。与写入器的难度索引（writer_score.ensureBeatmapIndex
// 扫全部非隐藏难度行，不分父集）对偶，按写后状态逐来源汇总：
//   - 目标端已有的集：该端自己的可见难度清单（presence_set_meta.
//     vis_hash_list）——Hidden 是端本地字段（B7）。本批将被「同 Guid 就地
//     刷新」的旧集除外：写入器物理删除它的难度行（writer_set_inplace.
//     replaceContentInPlace），不再贡献锚点；
//   - 本轮新建的谱面集项（create，version-replace 的新版本）：canonical
//     载荷的可见清单（投放按 canonical 写 Hidden）。
//
// 两类项不贡献：update 只写标量、不动难度行，目标端该集的可见清单已在
// 上述 presence 里，再并入 canonical 会把该端本地隐藏的难度当成锚；恢复
// 项（Restore）现场若还有软删行同样只写标量，而该端原有的可见难度没有被
// 收集过、无从预演，按缺席处理——宁可本轮预演 skip（下一轮快照齐全后
// 照常补缺），也不预演 create 而执行期缺锚。
//
// 扣减按来源集进行，不做哈希级覆盖：同一难度哈希仍由别的集或别的落地项
// 持有时，那些来源照常贡献。
func scoreAnchorIndex(in *decideInput, target string, items []deploy.PlanItem) map[string]bool {
	refreshed := map[string]bool{} // 本批就地刷新的旧集：难度行将被删除
	for _, it := range items {
		if it.Kind == hub.KindBeatmapSet && it.Action == deploy.ActionVersionReplace &&
			in.versionReplacesInPlace(target, it) {
			refreshed[it.OldContentKey] = true
		}
	}
	index := map[string]bool{}
	put := func(list string) {
		for _, h := range strings.Split(list, ",") {
			if h != "" {
				index[h] = true
			}
		}
	}
	for setHash := range in.presence[target][hub.KindBeatmapSet] {
		if !refreshed[setHash] {
			put(in.setVis[target][setHash])
		}
	}
	for _, it := range items {
		switch {
		case it.Kind != hub.KindBeatmapSet:
		case it.Action == deploy.ActionVersionReplace, it.Action == deploy.ActionCreate && !it.Restore:
			put(in.canon.setVisHashes[it.ContentKey])
		}
	}
	return index
}

// upgradeAnchoredScoreItems 混合批次修正（勾选轮）：Winner 成绩的挂接预演
// 在 resolveSel 装配时发生，那时计划里只有 Winner 单位的出项——同批勾选
// 的无 Winner 谱面集（planItemFrom 出项）它看不见，会把锚点其实齐活的
// 成绩误判缺锚 skip。预演复核之后按**终态**批次重查：同批存在能补上该
// 难度的非 skip 谱面集项（或目标端已持）→ 升回 create。
//
// 不变式：升级索引必须与 preflightPlanItems 的挂接索引同源（同一个
// scoreAnchorIndex：写后状态）——预演复核自己判的缺锚不会被升回，只有
// 装配期「看不到同批集」的误判才会被升级。
func upgradeAnchoredScoreItems(in *decideInput, target string, items []deploy.PlanItem) {
	if in == nil {
		return
	}
	index := scoreAnchorIndex(in, target, items)
	for i := range items {
		it := &items[i]
		if it.Kind != hub.KindScore || it.Action != deploy.ActionSkip {
			continue
		}
		bh, _, err := deploy.SplitScoreContentKey(it.ContentKey)
		if err != nil || bh == "" {
			continue
		}
		// 只升回「缺锚」误判：其余跳过原因（无载体/交集/空锚）与批次无关，
		// 升级只会制造新的预演≠执行。
		if it.SkipReason != deploy.ScoreMissingBeatmapReason(bh) || !index[bh] {
			continue
		}
		it.Action, it.SkipReason = deploy.ActionCreate, ""
		it.Restore = tombstoneHit(in.tombs[target], hub.KindScore, it.ContentKey)
	}
}

// retractForcedWritable 拍板判定中被判 skip 的端收回可写标记：跳过的项
// 没有落地，该端对这个单位不算「已按拍板写入」。基线推进另有一道落盘
// 对账（baselineRows 只在实际值确已是决定值时才记决定值），这里是在
// 装配期就把这件事说清楚的第一道，两道同向：**目标端缺席**的补缺项
// 被判 skip 后基线仍是「缺席」，下一轮照常重试，不会既无计划也不进
// 待处理。
// skip 项的内容键即判定身份键（键位唯一的 skip 项——无载体——用的是
// 三段身份键，同样无需反查），谱面集为版本哈希需反查。forced 判定
// 与装配/勾选轮共用 unitDecision 指针，这里改的是同一对象。
func retractForcedWritable(in *decideInput, decs map[unitKey]*unitDecision, target string, items []deploy.PlanItem) {
	for _, it := range items {
		if it.Action != deploy.ActionSkip {
			continue
		}
		identity := it.ContentKey
		if it.Kind == hub.KindBeatmapSet {
			identity = in.unitIdentityOf(it.ContentKey, in.hashIdent[it.ContentKey])
		}
		if fd := decs[unitKey{string(it.Kind), identity, ""}]; fd != nil && fd.forced {
			fd.writable[target] = false
		}
	}
}

// skinNameTakenIn 目标端已有同名（legacy 端比皮肤目录名）不同内容键皮肤
// 的判定（assemblePlans 的 skinNameTaken 的独立函数版，供勾选预演复核与
// 判定装配共用）。
func skinNameTakenIn(in *decideInput, target string, sk hub.Skin) (string, bool) {
	names := in.skinNames[target]
	if tp, ok := forks.Profile(target); ok && tp.Storage == forks.StorageLegacy {
		want := deploy.LegacySkinDirName(sk.Name)
		for _, n := range names {
			if n == want {
				return deploy.LegacySkinSameNameReason, true
			}
		}
		return "", false
	}
	for ck, n := range names {
		if ck != sk.Hash && n == sk.Name {
			return deploy.SkinSameNameReason(sk.Name), true
		}
	}
	return "", false
}

// legacyTargetHasVersion 目标 legacy 端是否已持有该谱面集的某个版本
// （同一身份键下的任一集哈希）——投放只做补缺，持不同版本即版本替换，
// legacy 端恒跳过。
func legacyTargetHasVersion(in *decideInput, target, contentHash string) bool {
	identity := in.unitIdentityOf(contentHash, in.hashIdent[contentHash])
	if identity == "" {
		return false
	}
	for otherHash, ik := range in.hashIdent {
		if otherHash == contentHash {
			continue
		}
		if in.unitIdentityOf(otherHash, ik) != identity {
			continue
		}
		if _, held := in.presence[target][hub.KindBeatmapSet][otherHash]; held {
			return true
		}
	}
	return false
}
