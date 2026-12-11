// Package deploy 是投放方向编排（hub → fork，design.md §3.1 的 publish
// 模块、§3.2/§3.3）：计划 → 守卫 → 备份 → 建链接先行 → 批事务写 realm 行
// → DriftGuard → 结果报告。批 = 原子单位（S1 回滚承诺按批兑现）+ 进度
// 单位 + 取消单位。
package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"lzsync/internal/filestore"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// Action 计划项动作。
type Action string

const (
	ActionCreate         Action = "create"          // 目标缺行 → 以 origin_guid 新建（§4.2）
	ActionUpdate         Action = "update"          // 内容键命中 → 就地更新白名单列（保目标 Guid）
	ActionVersionReplace Action = "version-replace" // 版本更新 → 整集原子替换三步（§5.4）
	ActionDelete         Action = "delete"          // 按内容键定位并删行（键位集合判定的副键移除等，§0.3）
	ActionSkip           Action = "skip"            // 跳过（必须携带原因）
)

// PlanItem 单个计划项 = 动作 + 跳过原因预演（§6.2：adapter 规则在预览期即跑）。
type PlanItem struct {
	Kind         hub.EntityKind
	ContentKey   string
	Action       Action
	Summary      string // 人类可读摘要（收藏名/曲名/难度名/分数）
	SkipReason   string // Action == ActionSkip 时必填
	NeedsConfirm bool   // 元数据弱键「疑似」等需用户拍板项（默认不勾选，§6.2）
	// Restore 标记「恢复（已删除）」组的显式勾选项（目标 tombstone 命中，
	// HB2/§6.2）：默认不进计划；用户勾选投放成功后同时清除该 tombstone
	//（§5.4 删除不复活——确认动作即清除）。
	Restore bool
	// OldContentKey 版本替换专用（Action == ActionVersionReplace 时必填）：
	// 目标现场旧版本集的内容键——由对账按谱面身份键/版本链定位
	//（beatmap_identity / superseded_by 链，§4.4），执行期在现场按此键
	// 重寻址旧行（§3.3 现场复核）。ContentKey 则是 hub 链尾新版本键
	//（写入面 canonical payload 的读取键）。
	OldContentKey string
	// Warning 非空 = 告警标记（动作照常执行，§5.4 R6：delta gimmick 谱面
	// 流出告警）。预演、执行报告与 UI 一致呈现；默认动作不变。
	Warning string
	// PayloadJSON 非空 = 裁决层给定的变体载荷（投影 DTO JSON，§0.3 三
	// 方判定决定值可以不是 canonical 首见值）：执行期以它替代 hub
	// canonical 行。空 = 按 ContentKey 读 canonical（旧行为）。
	PayloadJSON string
	// SourceFork 非空 = 决定值的来源端（§0.3 胜者端）：执行期 S8/D20
	// 等源端判定优先于 canonical origin_fork。空 = 用 origin_fork。
	SourceFork string
}

// Plan 投放计划：预览页勾选结果的快照（计划项按内容键幂等，§3.3——重跑
// 已提交项自然判为「已存在 → 跳过」，重续安全）。Target 是计划的目标库
// 解析结果（投放执行需要 RealmPath 落盘位置；骨架期的字符串 forkID 不足以
// 定位库文件）。
type Plan struct {
	TargetFork string
	Target     forks.LibraryRef
	Items      []PlanItem
	// Intersection 全局交集面（§0-B3/G6）：本计划写入的数据必须满足的全部
	// 目标端（含 TargetFork 自身，含一轮同步中因运行中被跳过的端）。执行期
	// 对 Intersection 中每端做静态兼容性判定——任一端拒绝，所有端都不写。
	// 空 = 仅 TargetFork（BuildPlan/手工计划的旧行为）。
	Intersection []string
	// ColumnIntersection 写入列的全局交集面（§0-B3）：类名 → 仍可写的列
	// 名集（全部目标端列面的交集），所有目标拿到同一写入形态。空 = 不
	// 限制（各端按自身实际列，BuildPlan/手工计划的旧行为）。写入器寻址
	// 时按此集过滤，缺列报告亦按此口径。
	ColumnIntersection map[string]map[string]bool
}

// IntersectionRejectPrefix 全局交集排除的 skip 原因前缀（§0-B3/G6）：
// 目标端自身的拒绝保持原有原因文本；只有「因其他 peer 端不支持」被拒的
// 项以本前缀开头（appsvc 据此把该项计入「不支持」待处理计数）。
// 完整原因形态：「全局交集排除：<fork> 不支持 — <原规则原因>」。
const IntersectionRejectPrefix = "全局交集排除："

// NewPlan 构造并校验计划：targetFork 非空；skip 项必须带原因；同一
// (Kind, ContentKey) 不得重复；Restore 项必须为 create 动作（恢复语义 =
// 重建整行）；version-replace 项必须携带旧版本键且与新键不同。NeedsConfirm
// 项必须已经用户拍板方可进入（由调用方 appsvc 保证）。
func NewPlan(targetFork string, items []PlanItem) (Plan, error) {
	if targetFork == "" {
		return Plan{}, errors.New("deploy: 计划缺少目标 fork")
	}
	seen := make(map[hub.EntityKind]map[string]bool, len(items))
	for _, it := range items {
		if it.ContentKey == "" {
			return Plan{}, fmt.Errorf("deploy: 计划项 %s 缺内容键", it.Kind)
		}
		if seen[it.Kind] == nil {
			seen[it.Kind] = map[string]bool{}
		}
		if seen[it.Kind][it.ContentKey] {
			return Plan{}, fmt.Errorf("deploy: 计划项重复 (%s, %s)", it.Kind, it.ContentKey)
		}
		seen[it.Kind][it.ContentKey] = true
		if it.Action == ActionSkip && it.SkipReason == "" {
			return Plan{}, fmt.Errorf("deploy: skip 项 (%s, %s) 必须携带原因", it.Kind, it.ContentKey)
		}
		if it.Restore && it.Action != ActionCreate {
			return Plan{}, fmt.Errorf("deploy: 恢复项 (%s, %s) 必须是 create 动作，got %s",
				it.Kind, it.ContentKey, it.Action)
		}
		if it.Action == ActionVersionReplace && (it.OldContentKey == "" || it.OldContentKey == it.ContentKey) {
			return Plan{}, fmt.Errorf("deploy: version-replace 项 (%s, %s) 缺旧版本键或新旧键相同",
				it.Kind, it.ContentKey)
		}
		if it.Action == ActionDelete && (it.OldContentKey != "" || it.Restore) {
			return Plan{}, fmt.Errorf("deploy: delete 项 (%s, %s) 不得携带旧版本键/恢复标记",
				it.Kind, it.ContentKey)
		}
	}
	return Plan{TargetFork: targetFork, Items: sortedItems(items)}, nil
}

// kindBatchOrder 是 §3.3 的批切分顺序（splitKindBatches 同序），计划项
// 按此再按内容键稳定排序：批的组成对同一计划恒定，「从失败处重续」
// 才可复现（装配层遍历 map 出项，不排序则每轮批成员随机）。
var kindBatchOrder = map[hub.EntityKind]int{
	hub.KindCollection:     0,
	hub.KindBeatmapSet:     1,
	hub.KindSkin:           2,
	hub.KindScore:          3,
	hub.KindKeyBinding:     4,
	hub.KindRulesetSetting: 5,
	hub.KindModPreset:      6,
}

// sortedItems 返回按 (批切分顺序, 内容键) 稳定排序的副本；入参切片不动。
func sortedItems(items []PlanItem) []PlanItem {
	out := make([]PlanItem, len(items))
	copy(out, items)
	sort.SliceStable(out, func(i, j int) bool {
		ki, kj := kindBatchOrder[out[i].Kind], kindBatchOrder[out[j].Kind]
		if ki != kj {
			return ki < kj
		}
		return out[i].ContentKey < out[j].ContentKey
	})
	return out
}

// BuildOptions BuildPlan 的勾选输入（§6.2 默认勾选规则的用户侧自由度）。
type BuildOptions struct {
	// RestoreKeys 用户在「恢复（已删除）」组显式勾选的内容键：命中
	// tombstone 的 create 项默认不进计划（§5.4 删除不复活），出现在本名单
	// 才进入，且投放成功后同时清除对应 tombstone。
	RestoreKeys []string
	// ConfirmVersionReplaceKeys 元数据弱键「疑似」版本更新经用户拍板
	// 「替换」的 hub 链尾键（ReconcileItem.CurrentKey）：弱键项默认不进
	// 计划（NeedsConfirm 语义——§5.4 三选一：替换/并存/忽略），出现在本
	// 名单才以 version-replace 进入（「并存」走普通 create 链路，不经本名单）。
	ConfirmVersionReplaceKeys []string
	// Files 内容寻址仓（gimmick 头扫描的只读依赖，R6）：计划含谱面集
	// 动作项时必填——缺仓 = 告警面缺失，BuildPlan 如实报错而非静默
	// 跳过检测（§1.5-4 不静默吞）。
	Files *filestore.Store
}

// BuildPlan 从 hub 对账结果构建默认投放计划（§3.2 计划 / §6.2 默认勾选）：
// hub diff（ReconcileAgainst，当前版本差集）− 目标 tombstone 命中（恢复组
// 默认排除，仅 RestoreKeys 显式勾选者进入）− 需确认项。conflict → skip
// （§0-B4 判不准不动：各端取值不同、无三方基线裁决时默认保留差异不
// 落地——数据页显式勾选的冲突行走 appsvc planItemFrom 的手动处置路径，
// 主页面一轮同步则由 §0.3 三方判定裁决）。
//
// 施工面：收藏夹（M1，§5.1）+ 谱面集（M2 create/update + 版本更新整集
// 原子替换，§5.4 三步）+ 皮肤 / 成绩（M2）+ 键位 / 规则集设置 / ModPreset
// （M3）——与 deploy 执行面的七类写入器一一对应。计划面预演的出口闸与
// 三方判定路径同一套规则：legacy 来源谱面集载荷（SetLegacyOriginReject）、
// Protected / 专有 / 缺 Guid 皮肤（SkinIntersectionReject）以 skip 项呈现。
func BuildPlan(ctx context.Context, h *hub.Store, target forks.LibraryRef, opts BuildOptions) (Plan, error) {
	if target.ForkID == "" {
		return Plan{}, errors.New("deploy: BuildPlan 缺目标 fork 身份")
	}
	if target.RealmPath == "" {
		return Plan{}, errors.New("deploy: BuildPlan 缺目标库路径（LibraryRef 未解析）")
	}
	items, err := h.ReconcileAgainst(ctx, target.ForkID, []hub.EntityKind{
		hub.KindCollection, hub.KindBeatmapSet, hub.KindSkin, hub.KindScore,
		hub.KindKeyBinding, hub.KindRulesetSetting, hub.KindModPreset,
	})
	if err != nil {
		return Plan{}, err
	}
	restore := make(map[string]bool, len(opts.RestoreKeys))
	for _, k := range opts.RestoreKeys {
		restore[k] = true
	}
	confirmVersion := make(map[string]bool, len(opts.ConfirmVersionReplaceKeys))
	for _, k := range opts.ConfirmVersionReplaceKeys {
		confirmVersion[k] = true
	}
	// 谱面集来源索引（惰性一次装载）：legacy 来源载荷在计划面即拦。
	var setOrigin map[string]string
	loadSetOrigin := func() error {
		rows, err := h.DB().QueryContext(ctx, `SELECT content_hash, origin_fork FROM beatmap_set`)
		if err != nil {
			return fmt.Errorf("deploy: 读谱面集来源: %w", err)
		}
		defer rows.Close()
		setOrigin = map[string]string{}
		for rows.Next() {
			var k, of string
			if err := rows.Scan(&k, &of); err != nil {
				return fmt.Errorf("deploy: 扫谱面集来源: %w", err)
			}
			setOrigin[k] = of
		}
		return rows.Err()
	}
	// 皮肤 canonical 载荷（出口闸需要 Protected/ID/Name/Creator）。
	loadSkin := func(contentKey string) (hub.Skin, bool, error) {
		var p string
		err := h.DB().QueryRowContext(ctx, `SELECT payload FROM skin WHERE content_hash=?`, contentKey).Scan(&p)
		if errors.Is(err, sql.ErrNoRows) {
			return hub.Skin{}, false, nil
		}
		if err != nil {
			return hub.Skin{}, false, fmt.Errorf("deploy: 读皮肤 %q canonical: %w", contentKey, err)
		}
		var sk hub.Skin
		if err := json.Unmarshal([]byte(p), &sk); err != nil {
			return hub.Skin{}, false, fmt.Errorf("deploy: 解码皮肤 %q payload: %w", contentKey, err)
		}
		return sk, true, nil
	}

	var planItems []PlanItem
	for _, ri := range items {
		switch ri.Kind {
		case hub.KindCollection:
			switch ri.Category {
			case hub.ReconcileCreate:
				if ri.Restorable && !restore[ri.ContentKey] {
					continue // 恢复组默认排除（HB2：需用户显式勾选）
				}
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionCreate,
					Summary:    collectionSummary(ri.ContentKey),
					Restore:    ri.Restorable,
				})
			case hub.ReconcileConflict:
				// §0-B4 判不准不动：冲突项默认不落地；用户在数据页显式
				// 勾选的冲突行走 appsvc 手动处置。
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionSkip,
					Summary:    collectionSummary(ri.ContentKey),
					SkipReason: skipReasonConflict,
				})
			case hub.ReconcileVersionUpdate:
				// 收藏夹无版本链 / 谱面身份键，hub 对 collection 不产此分类；
				// 防御性拒绝而非静默吞（§1.5-4）。
				return Plan{}, fmt.Errorf("deploy: 收藏夹对账出现 version-update 分类（键 %s），属工具缺陷请报告", ri.ContentKey)
			default:
				return Plan{}, fmt.Errorf("deploy: 未知对账分类 %q（键 %s）", ri.Category, ri.ContentKey)
			}
		case hub.KindBeatmapSet:
			// §5.4-D5 预演：外部托管集 Hash（路径编码）不进默认计划——
			// 与执行期 writer 防线共用 externalSetHash（§3.3 两处一致）。
			if externalSetHash(ri.ContentKey) {
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionSkip,
					Summary:    beatmapSetSummary(ri.ContentKey),
					SkipReason: "外部托管集（Hash 为路径编码而非内容哈希，files/ 无字节），不投放（D5）",
				})
				continue
			}
			// 全局交集预演（§0-B3 / G15）：决定落地的版本键若来自 legacy
			// 端，realm 目标不可接受——计划面即 skip，不让它进批。
			deployKey := ri.ContentKey
			if ri.Category == hub.ReconcileVersionUpdate {
				deployKey = ri.CurrentKey
			}
			if setOrigin == nil {
				if err := loadSetOrigin(); err != nil {
					return Plan{}, err
				}
			}
			if r := SetLegacyOriginReject(setOrigin[deployKey]); r != "" {
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: deployKey,
					Action:     ActionSkip,
					Summary:    beatmapSetSummary(deployKey),
					SkipReason: r,
				})
				continue
			}
			switch ri.Category {
			case hub.ReconcileCreate:
				if ri.Restorable && !restore[ri.ContentKey] {
					continue // 恢复组默认排除（HB2：需用户显式勾选）
				}
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionCreate,
					Summary:    beatmapSetSummary(ri.ContentKey),
					Restore:    ri.Restorable,
				})
			case hub.ReconcileConflict:
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionSkip,
					Summary:    beatmapSetSummary(ri.ContentKey),
					SkipReason: skipReasonConflict,
				})
			case hub.ReconcileVersionUpdate:
				// 版本更新 = 整集原子替换（§5.4 三步）。OnlineID 强键默认
				// 执行；元数据弱键「疑似」默认不进计划——配对建议需用户
				// 三选一拍板（替换/并存/忽略，§5.4），显式确认（以 hub
				// 链尾键为锚）后按替换执行。
				switch ri.Evidence {
				case hub.EvidenceStrong:
				case hub.EvidenceWeak:
					if !confirmVersion[ri.CurrentKey] {
						continue
					}
				default:
					return Plan{}, fmt.Errorf("deploy: 未知证据强度 %q（键 %s），属工具缺陷请报告", ri.Evidence, ri.ContentKey)
				}
				planItems = append(planItems, PlanItem{
					Kind:          ri.Kind,
					ContentKey:    ri.CurrentKey,
					OldContentKey: ri.ContentKey,
					Action:        ActionVersionReplace,
					Summary:       versionReplaceSummary(ri.ContentKey, ri.CurrentKey),
				})
			default:
				return Plan{}, fmt.Errorf("deploy: 未知对账分类 %q（键 %s）", ri.Category, ri.ContentKey)
			}
		case hub.KindSkin:
			// 出口闸（与三方判定路径共用 SkinIntersectionReject）：Protected
			// 内置 / fork 专有指纹 / 缺 Guid（legacy 投影）皮肤以 skip 项呈现。
			sk, ok, err := loadSkin(ri.ContentKey)
			if err != nil {
				return Plan{}, err
			}
			if !ok {
				planItems = append(planItems, PlanItem{
					Kind: ri.Kind, ContentKey: ri.ContentKey, Action: ActionSkip,
					Summary: ri.Summary, SkipReason: "hub 实体表中无此皮肤（计划与真相源不符，跳过）",
				})
				continue
			}
			if r := SkinIntersectionReject(sk, []string{target.ForkID}); r != "" {
				planItems = append(planItems, PlanItem{
					Kind: ri.Kind, ContentKey: ri.ContentKey, Action: ActionSkip,
					Summary: hub.SkinSummary(sk), SkipReason: r,
				})
				continue
			}
			switch ri.Category {
			case hub.ReconcileCreate:
				if ri.Restorable && !restore[ri.ContentKey] {
					continue // 恢复组默认排除（HB2：需用户显式勾选）
				}
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionCreate,
					Summary:    hub.SkinSummary(sk),
					Restore:    ri.Restorable,
				})
			case hub.ReconcileConflict:
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionSkip,
					Summary:    hub.SkinSummary(sk),
					SkipReason: skipReasonConflict,
				})
			default:
				return Plan{}, fmt.Errorf("deploy: 皮肤对账出现 %q 分类（键 %s），属工具缺陷请报告", ri.Category, ri.ContentKey)
			}
		case hub.KindScore, hub.KindKeyBinding, hub.KindRulesetSetting, hub.KindModPreset:
			// 无版本链实体：create（恢复组勾选即拍板）/ conflict（skip，§0-B4）。
			// D20/D7/规则集可解析性不在这里预演——appsvc 预检与装配已复核
			// （D20/D7 与执行期共用 compat 的实现），执行期现场复核再兜底
			// （市场规则集名录动态，只有目标库现场才能判定）。
			summary := ri.Summary
			if summary == "" {
				summary = hashPrefix(ri.ContentKey) + "…"
			}
			switch ri.Category {
			case hub.ReconcileCreate:
				if ri.Restorable && !restore[ri.ContentKey] {
					continue // 恢复组默认排除（HB2：需用户显式勾选）
				}
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionCreate,
					Summary:    summary,
					Restore:    ri.Restorable,
				})
			case hub.ReconcileConflict:
				planItems = append(planItems, PlanItem{
					Kind:       ri.Kind,
					ContentKey: ri.ContentKey,
					Action:     ActionSkip,
					Summary:    summary,
					SkipReason: skipReasonConflict,
				})
			default:
				return Plan{}, fmt.Errorf("deploy: %s 对账出现 %q 分类（键 %s），属工具缺陷请报告", ri.Kind, ri.Category, ri.ContentKey)
			}
		default:
			return Plan{}, fmt.Errorf("deploy: BuildPlan 不支持实体类型 %q（难度随父集整集管理，§4.2）", ri.Kind)
		}
	}
	// §5.4 R6 预演：delta gimmick 谱面流出告警——计划含谱面集动作项时
	// 扫描仓内 .osu section 头并标记 Warning（skip 项不投放不检测）；
	// 仓未注入 = 告警面缺失，如实报错（不静默吞，§1.5-4）。
	if planHasSetAction(planItems) {
		if opts.Files == nil {
			return Plan{}, errors.New("deploy: BuildOptions.Files 未配置（谱面集计划需要仓做 gimmick 头扫描，R6）")
		}
		if err := MarkGimmickWarnings(ctx, h, opts.Files, planItems); err != nil {
			return Plan{}, err
		}
	}
	plan, err := NewPlan(target.ForkID, planItems)
	if err != nil {
		return Plan{}, err
	}
	plan.Target = target
	return plan, nil
}

// skipReasonConflict 冲突项的默认跳过原因（§0-B4 判不准不动：各端取值
// 不同、无三方基线裁决时保留差异）。
const skipReasonConflict = "冲突：各端取值不同，保留差异（§0 B4）"

// intersectionPeers 计划的全局交集端清单（§0-B3/G6）：Intersection 为空
// 时仅 TargetFork（旧行为）。
func intersectionPeers(plan Plan) []string {
	if len(plan.Intersection) == 0 {
		return []string{plan.TargetFork}
	}
	return plan.Intersection
}

// planHasSetAction 计划是否含谱面集动作项（gimmick 检测的触发条件）。
func planHasSetAction(items []PlanItem) bool {
	for _, it := range items {
		if it.Kind == hub.KindBeatmapSet && it.Action != ActionSkip {
			return true
		}
	}
	return false
}

func collectionSummary(name string) string {
	return "收藏夹 " + strconv.Quote(name)
}

// beatmapSetSummary 谱面集摘要：对账面只携带内容键（hash），摘要取其
// 前缀（预览页的人类可读锚点；曲名等由 payload 查询面补充，§6.2）。
func beatmapSetSummary(contentHash string) string {
	return "谱面集 " + hashPrefix(contentHash) + "…"
}

// versionReplaceSummary 版本替换摘要：新旧内容键前缀对照（预览页锚点）。
func versionReplaceSummary(oldHash, newHash string) string {
	return "谱面集版本替换 " + hashPrefix(oldHash) + "… → " + hashPrefix(newHash) + "…"
}

func hashPrefix(contentHash string) string {
	prefix := contentHash
	if len(prefix) > 12 {
		prefix = prefix[:12]
	}
	return prefix
}
