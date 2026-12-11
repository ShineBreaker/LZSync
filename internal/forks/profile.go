// Package forks 承载各端（四个 lazer 系 fork + stable 旧版端）的静态元数据
// 注册表（ForkProfile）、库身份识别与结构档案仓库（design.md §3.1、§4.3）。
// 内核不内置任何具体 fork 知识——全部「Ez 怎样、g0v0 怎样、stable 怎样」
// 的差异只存在于本包的 Profile 数据与运行时结构档案中：新增端 = 新增
// 一份 Profile，不改内核。
//
// 全部静态数据固化自 docs/research/ 的字段级摘录（C-1 自包含纪律）：
// fork-comparison §0/§1（四端速览与总览矩阵）、fork-delta §1–§4、
// fork-ez2lazer §1–§2/§5.2、fork-g0v0 §1–§3。
package forks

// SkinFingerprint 标识 fork 专有皮肤（读取投影跳过，§4.1）。
// 判定通道二选一命中即专有：Guid（hex 32 字符，与 hub.Skin.ID 同形，
// EZRealmSync IsEzOnlySkin 的 GUID 手法，ezrealmsync-design §6.2）或
// Name+Creator 双等值。空字段不参与判定。
type SkinFingerprint struct {
	Name    string
	Creator string
	Guid    string // 行 Guid 的 hex（无连字符小写），固定常量类专有皮肤用
}

// StorageKind 端存储载体类型：realm 库端（四端）或 legacy 文件系统端
// （stable——osu!.db 二进制索引 + Songs/Skins 解包目录，无 realm 库，
// stable-legacy §0）。collect 按 StorageRealm 投影 realm、按 StorageLegacy
// 扫描目录与 db；deploy 同理分派写入后端。
type StorageKind int

const (
	// StorageRealm 是 client.realm 库端（默认零值，四端）。
	StorageRealm StorageKind = iota
	// StorageLegacy 是 stable 的文件系统端。
	StorageLegacy
)

// IniKeyPolicy 是 game.ini 键策略（S10 红灯排除 + M3 白名单同步）。
type IniKeyPolicy struct {
	Shared []string // 四端共有白名单键
	Own    []string // 本端专有键（只在本端管理）
	Locked []string // 红灯硬锁定键（Token/Username 等，永不同步、UI 不可勾选）
}

// EmbeddedDefault describes fork-local embedded state that must exist on a
// newly projected row. Values are kept as data so the deploy core does not
// encode a fork's model types or defaults.
type EmbeddedDefault struct {
	ParentClass string
	Property    string
	Class       string
	Float64     map[string]float64
}

// ForkProfile 是单个 fork 的静态差异声明（design.md §4.3）。
type ForkProfile struct {
	ID           string // "lazer" | "delta" | "ez2lazer" | "g0v0" | "stable"
	Storage      StorageKind
	DataDirName  string // osu / deltalazer / osu-Ez2Lazer / g0v0；stable 空（不参与数据根发现）
	RealmFilePat string // client.realm；Ez 为 client_<diskVersion>.realm + 前驱链
	ProcessNames []string
	// DecodeVersion 解码磁盘 schema 版本：Ez 为 v>=1000 ? v/1000, v%1000 : v, 0。
	DecodeVersion func(uint64) (upstream int, forkRev int)
	// DiskVersion 当前已知的磁盘 schema 版本（fork-comparison §1.1：
	// 52 / 51 / 52011 / 52），版本探测降级链的身份判定数据落点。
	DiskVersion uint64
	// ServerRealm 账号与成绩的服务器命名空间（"ppy" vs "g0v0.top"）。
	// Score.OnlineID / LegacyOnlineID / RealmUser.OnlineID 只在两端
	// ServerRealm 相同时携带（S8）。
	ServerRealm string
	// BeatmapServerRealm 谱面 OnlineID 的命名空间。空 = 与 ServerRealm 相同。
	// g0v0 的账号和成绩 id 属于 g0v0.top，但谱面 id 直接沿用 osu! 官方 id：
	// g0v0-server 的 Beatmap.get_or_fetch 请求
	// https://osu.ppy.sh/api/v2/beatmaps/lookup，并把返回的 id 当作主键。
	// 客户端排行榜（LeaderboardManager）在 Beatmap.OnlineID <= 0 或
	// Status <= Pending 时直接失败；SoloPlayer 在 OnlineID <= 0 时不提交
	// 成绩。把官方谱面 id 清成 -1 会让私服排行榜和后续提交一起失效。
	BeatmapServerRealm string
	// ExtColumns 本 fork 在官方基线之外追加的列（表名 → 列名；Ez 的 10 列）。
	ExtColumns map[string][]string
	// EmbeddedDefaults 是投放时需要创建的 fork-local embedded 记录及其默认值。
	EmbeddedDefaults []EmbeddedDefault
	// ExtTables 本 fork 专有表（Ez 7 张技能表）。
	ExtTables []string
	// OwnRulesets 专有规则集 ShortName（Ez: bms；g0v0 市场规则集 ShortName
	// 动态不可枚举，走 MarketRulesetMinOnlineID 判定）。
	OwnRulesets []string
	// OwnSkins 专有皮肤指纹。
	OwnSkins []SkinFingerprint
	// ExtSetHashPrefix 外部托管谱面集的内容键前缀（Ez 的 "ext:set:"——
	// 该形态 Hash 是路径编码而非内容哈希，files/ 无字节，fork-ez2lazer
	// §5.1；收集侧跳过 + 投放侧对 hub 已收行的防线判定，D5）。空 = 无
	// 此机制。
	ExtSetHashPrefix string
	// GimmickSectionHeaders 本 fork 编辑保存写入的 .osu 专有 section 头
	//（delta 的 [BeatmapSectionGimmicks]/[BeatmapHitObjectGimmicks]，
	// fork-delta §5.1）。非空 = 含该头的谱面集流出本端生态时逐集告警
	//（R6：官方编辑器重新保存会静默丢弃该节）。空 = 无此机制。
	GimmickSectionHeaders []string
	// KeyBindingAction 键位 ActionInt 枚举的逐值成员名（D20：各端枚举随
	// 版本演进，成员总数相同也不保证编号对应——投放只在两端同值同名时
	// 放行，compat.keyBindingActionAllowed 消费）。
	KeyBindingAction KeyBindingActionDomain
	// MarketRulesetMinOnlineID 规则集市场的 OnlineID 下界（g0v0：服务端
	// 市场第三方规则集 OnlineID >= 10 落库，fork-g0v0 §2.1）。指向该域
	// 规则集的成绩照常入 hub（B1 收全），出口按 D8 拦截。0 = 无市场机制。
	MarketRulesetMinOnlineID int64
	// ScoreJudgeColumns 成绩行的判定语义列（Ez 的 JudgeMode/HealthMode：
	// 非 0 = 非 Lazer 判定档成绩，官方端重算会错，R7）。列缺省自然 0。
	// 投影时读进 DTO（hub.Score.JudgeMode/HealthMode），出口按 R7 拦截。
	ScoreJudgeColumns []string
	// ModAcronyms 本端可解析的 mod acronym 名录（Ordinal 区分大小写，
	// fork-comparison D7 的 shared 集先例）。投放成绩时 acronym 不在
	// 名录 → 整条跳过（白名单制宁拒勿杀，§5.4）。
	ModAcronyms []string
	// StatisticsKeys 本端 HitResult 枚举的 StatisticsJson 键名录
	//（snake_case 键形；四端同值，fork-comparison C11）。投放时目标端
	// 名录外的键过滤后写（D7）。
	StatisticsKeys []string
	// IniFileNames 本 fork 的 game.ini 候选文件名（按优先级序，首个存在者生效；
	// 空时 StorageRealm 退回 "game.ini"，StorageLegacy 走 osu!.<user>.cfg 发现）。
	IniFileNames []string
	// IniKeys game.ini 键策略。
	IniKeys IniKeyPolicy
	// NoDeploy 本端没有投放载体的实体类（取值 = hub.EntityKind 字面量；
	// 空 = 全部支持）。判定面据此在装配时裁掉这些板块的计划项——否则
	// 文件系统端在这些单位上恒缺席，每轮都被 gap 补齐出计划项、执行期又
	// 整批跳过，预览永远虚高且不收敛。执行期的「不支持该板块」计数只作兜底。
	NoDeploy []string
}

// DeploysKind 端是否能承载某实体类的投放。
func (p ForkProfile) DeploysKind(kind string) bool {
	for _, k := range p.NoDeploy {
		if k == kind {
			return false
		}
	}
	return true
}

// G0v0MarketRulesetMinOnlineID 是 g0v0 规则集市场行的 OnlineID 下界：
// OnlineID >= 该值即市场第三方规则集（g0v0-server 从 10 起编号，
// fork-g0v0 §2.1 IsBuiltinRuleset 的 < 10 判据）。这些行 ShortName 随
// 服务器市场动态变化、无法静态枚举进 OwnRulesets，adapter 按本常量过滤
// （design §5.4-D8：行与指向它的成绩一并丢弃并计数）。
const G0v0MarketRulesetMinOnlineID = 10

// BeatmapRealm 返回谱面 OnlineID 的命名空间。未单独声明时与账号域相同。
func (p ForkProfile) BeatmapRealm() string {
	if p.BeatmapServerRealm != "" {
		return p.BeatmapServerRealm
	}
	return p.ServerRealm
}

// decodePlain 非 Ez 端解码：磁盘版本即裸上游版本，无 fork 修订
// （fork-comparison §1.1「裸上游版本号」）。
func decodePlain(v uint64) (int, int) { return int(v), 0 }

// decodeEz Ez 版本编码解码（fork-ez2lazer §2.1 RealmAccess：
// 磁盘 = schema_version*1000 + EZ_REALM_SCHEMA_VERSION；decodeDiskSchemaVersion：
// v>=1000 时 upstream=v/1000、ez=v%1000，<1000 视为纯上游版本 ez=0）。
func decodeEz(v uint64) (int, int) {
	if v >= 1000 {
		return int(v / 1000), int(v % 1000)
	}
	return int(v), 0
}

// EncodeEzVersion 是 decodeEz 的逆（官方基线×1000 + Ez 修订），
// 供 fixture 构造 Ez 版本号库使用（§8.2）。
func EncodeEzVersion(upstream, forkRev int) uint64 {
	return uint64(upstream)*1000 + uint64(forkRev)
}

// lockedIniKeys 四端一致的红灯键（S10）：Token/Username 是 OAuth 凭据
// （D15），ReleaseStream 是每端身份配置、枚举域四端互不相同（D14）。
var lockedIniKeys = []string{"Token", "Username", "ReleaseStream"}

// officialModAcronyms 官方（ppy 系四端共同基线）mod acronym 名录
// （Ordinal 区分大小写，fork-comparison D7）。三个来源：
//   - shared 集 29 项：EZRealmSync OfficialModList.json 原文（由 osu
//     @ eb271d3776 生成）；
//   - 规则集专属集：同一摘录列出的 mania（10K/1K–9K/CO/CS/DS/FI/HO/IN/
//     NR）、taiko（CS/SG/SR/SW）、catch（FF/MF）——此前只取 shared 集，
//     官方端自己产生的 mania 键数 mod 成绩会被整条误拒；
//   - 2026-12-01 真机取样（design §8.3 T5 的「真实库取样」）：lazer /
//     delta 库成绩里出现、而 shared 集没有的官方 osu! 专属 mod——TC
//     （Traceable）、TR、GR（Grow；Ez mania 同名 mod 亦合法）。osu!
//     专属集摘录未展开的其余成员（如 SO/TP/WG/DF）无证据，暂不列入。
// 名录外 = 整条拒绝（宁拒勿杀，§5.4）：Ez 专有 mod（LAsMods 等）由此
// 拦在官方端之外。Ez 独有 acronym 集合仍未取样（Ez 真机库成绩为 0 行）。
var officialModAcronyms = []string{
	// shared（29）
	"AC", "AS", "AT", "BR", "CL", "CN", "DA", "DC", "DT", "EZ", "FL", "HD",
	"HR", "HT", "MR", "MU", "NC", "NF", "NM", "NS", "PF", "RD", "RX", "SD",
	"SV2", "SY", "TD", "WD", "WU",
	// 规则集专属（摘录列出者；CS 同时属 mania/taiko，去重）
	"10K", "1K", "2K", "3K", "4K", "5K", "6K", "7K", "8K", "9K",
	"CO", "CS", "DS", "FI", "HO", "IN", "NR",
	"SG", "SR", "SW",
	"FF", "MF",
	// 真机取样：官方端自己产生的 osu! 专属 mod
	"TC", "TR", "GR",
}

// officialStatisticsKeys 官方 HitResult 枚举的 StatisticsJson 键名录
// （snake_case 键形，lazer API 序列化约定；四端同值——delta 明确不引入
// 新 HitResult 枚举值（fork-delta §5.3），Ez/g0v0 未改该枚举，
// fork-comparison C11）。**以 2026-12-01 真机取样为准**（design §8.3 T5
// 的「真实库取样」）：lazer 库 1074 条成绩的键集合全集 18 键——官方
// 2026 客户端把旧 `ignore` 拆成了 `ignore_hit`/`ignore_miss`，并有 taiko
// 的 `good`/`perfect`；此前按旧枚举转写的 15 键名录（含 `ignore`、缺
// 上述四键）会让 998/1074 条真实成绩在同步时被静默滤掉 4 个键。
var officialStatisticsKeys = []string{
	"none", "miss", "meh", "ok", "good", "great", "perfect",
	"small_bonus", "large_bonus",
	"small_tick_miss", "small_tick_hit", "large_tick_miss", "large_tick_hit",
	"slider_tail_hit", "combo_break", "legacy_combo_increase",
	"ignore_hit", "ignore_miss",
}

// officialGlobalActions 官方 GlobalAction 成员名（lazer master c752ffb，
// 下标即枚举值，0..120）。
var officialGlobalActions = []string{
	"ToggleChat", "ToggleSocial", "ResetInputSettings", "ToggleToolbar", "ToggleSettings", "ToggleBeatmapListing",
	"IncreaseVolume", "DecreaseVolume", "ToggleMute", "SkipCutscene", "QuickRetry", "TakeScreenshot",
	"ToggleGameplayMouseButtons", "Back", "IncreaseScrollSpeed", "DecreaseScrollSpeed", "Select", "QuickExit",
	"MusicNext", "MusicPrev", "MusicPlay", "ToggleNowPlaying", "SelectPrevious", "SelectNext",
	"Home", "ToggleNotifications", "PauseGameplay", "EditorSetupMode", "EditorComposeMode", "EditorDesignMode",
	"EditorTimingMode", "HoldForHUD", "RandomSkin", "TogglePauseReplay", "ToggleInGameInterface", "ToggleModSelection",
	"SelectNextRandom", "SelectPreviousRandom", "ToggleBeatmapOptions", "EditorVerifyMode", "EditorNudgeLeft", "EditorNudgeRight",
	"ToggleSkinEditor", "PreviousVolumeMeter", "NextVolumeMeter", "SeekReplayForward", "SeekReplayBackward", "ToggleChatFocus",
	"EditorCycleGridSpacing", "EditorTestGameplay", "EditorFlipHorizontally", "EditorFlipVertically", "EditorIncreaseDistanceSpacing", "EditorDecreaseDistanceSpacing",
	"ActivatePreviousSet", "ActivateNextSet", "DeselectAllMods", "EditorTapForBPM", "ToggleFPSDisplay", "ToggleProfile",
	"EditorCloneSelection", "EditorCyclePreviousBeatSnapDivisor", "EditorCycleNextBeatSnapDivisor", "SaveReplay", "ExportReplay", "ToggleReplaySettings",
	"ToggleInGameLeaderboard", "EditorToggleRotateControl", "IncreaseOffset", "DecreaseOffset", "StepReplayForward", "StepReplayBackward",
	"IncreaseModSpeed", "DecreaseModSpeed", "EditorToggleScaleControl", "EditorTestPlayToggleAutoplay", "EditorTestPlayToggleQuickPause", "EditorTestPlayQuickExitToInitialTime",
	"EditorTestPlayQuickExitToCurrentTime", "EditorSeekToPreviousHitObject", "EditorSeekToNextHitObject", "EditorSeekToPreviousSamplePoint", "EditorSeekToNextSamplePoint", "EditorCycleGridType",
	"EditorAddBookmark", "EditorRemoveClosestBookmark", "EditorSeekToPreviousBookmark", "EditorSeekToNextBookmark", "AbsoluteScrollSongList", "EditorToggleMoveControl",
	"EditorDiscardUnsavedChanges", "ExpandPreviousGroup", "ExpandNextGroup", "ToggleCurrentGroup", "PreviousSkin", "NextSkin",
	"EditorSubmitBeatmap", "EditorEditExternally", "FastForwardReplay", "EditorSelectTool", "EditorToggleNewCombo", "EditorToggleWhistleSound",
	"EditorToggleFinishSound", "EditorToggleClapSound", "EditorToggleNormalAutoBank", "EditorToggleNormalNormalBank", "EditorToggleNormalSoftBank", "EditorToggleNormalDrumBank",
	"EditorToggleAdditionAutoBank", "EditorToggleAdditionNormalBank", "EditorToggleAdditionSoftBank", "EditorToggleAdditionDrumBank", "EditorSeekBackwards", "EditorSeekForwards",
	"EditorSeekToPreviousTimingPoint", "EditorSeekToNextTimingPoint", "EditorSeekToStart", "EditorPlayFromStart", "EditorTogglePause", "EditorSeekToEnd",
	"TakeAndUploadScreeshot",
}

// officialRulesetActions 官方各规则集 Action 枚举成员名（键 = 枚举值）。外层
// 键即 realm KeyBinding.RulesetName 列的值。官方 2026 编辑器重构给四个规则
// 集加了 Editor*=10000 起的显式段，其前的空隙没有成员。
var officialRulesetActions = map[string]map[int]string{
	"osu": {
		0: "LeftButton", 1: "RightButton", 2: "Smoke", 10000: "EditorHitCircleTool",
		10001: "EditorSliderTool", 10002: "EditorSpinnerTool", 10003: "EditorGridFromPointsTool", 10004: "EditorToggleGridSnap",
		10005: "EditorToggleDistanceSnap",
	},
	"taiko": {
		0: "LeftRim", 1: "LeftCentre", 2: "RightCentre", 3: "RightRim",
		10000: "EditorHitTool", 10001: "EditorDrumRollTool", 10002: "EditorSwellTool",
	},
	"fruits": {
		0: "MoveLeft", 1: "MoveRight", 2: "Dash", 10000: "EditorFruitTool",
		10001: "EditorJuiceStreamTool", 10002: "EditorBananaShowerTool", 10003: "EditorToggleDistanceSnap",
	},
	"mania": {
		0: "Key1", 1: "Key2", 2: "Key3", 3: "Key4",
		4: "Key5", 5: "Key6", 6: "Key7", 7: "Key8",
		8: "Key9", 9: "Key10", 10: "Key11", 11: "Key12",
		12: "Key13", 13: "Key14", 14: "Key15", 15: "Key16",
		16: "Key17", 17: "Key18", 18: "Key19", 19: "Key20",
		10000: "EditorNoteTool", 10001: "EditorHoldNoteTool",
	},
}

// g0v0GlobalActions g0v0 的 GlobalAction：TakeAndUploadScreeshot 插在
// TakeScreenshot 之后（值 12），官方的 12..119 因此顺延到 13..120（官方把
// 它放在末尾 120）。末尾另有 g0v0 独有的 ToggleVideoRecording 与
// ToggleLiveStreaming。
var g0v0GlobalActions = func() []string {
	out := append(append([]string(nil), officialGlobalActions[:12]...), "TakeAndUploadScreeshot")
	out = append(out, officialGlobalActions[12:120]...)
	return append(out, "ToggleVideoRecording", "ToggleLiveStreaming")
}()

// deltaRulesetActions delta 的规则集 Action 枚举：官方去掉 Editor* 显式段。
var deltaRulesetActions = func() map[string]map[int]string {
	out := make(map[string]map[int]string, len(officialRulesetActions))
	for name, actions := range officialRulesetActions {
		sub := make(map[int]string, len(actions))
		for v, n := range actions {
			if v < 10000 {
				sub[v] = n
			}
		}
		out[name] = sub
	}
	return out
}()

// KeyBindingActionDomain 键位 ActionInt 枚举的逐值成员名（D20 数据面，
// deploy 侧 compat.keyBindingActionAllowed 消费）。跨端同步只放行两端同值
// 同名的动作——成员总数相同不代表编号对应：g0v0 的 GlobalAction 在值 12 处
// 多一个成员，13 起整体比官方大 1。此前按「成员计数」登记值域上界并认定
// 三端一致，2026-12-08 因此把 lazer 的全局键位按编号原样写进 g0v0，93 个
// 全局动作挂到了相邻的功能上。
//
// 各端数值 2026-12-11 逐成员核对（上游源码 GlobalActionContainer.cs 与各
// 规则集 *InputManager.cs，摘录见 fork-comparison D20）。枚举表是静态数据：
// 上游在枚举中间增删成员后须按同样的方法重新对照，否则同值异名会重新放行。
//   - lazer master c752ffb（2026-10-24，与 2026-12-11 master 一致）与
//     ez2lazer 2026.1023.0-ez2lazer@9190e03（与 2026-12-11 master 一致）：
//     全局与四个规则集逐值同名。
//   - g0v0 v2@500a0cf（2026-12-11；调研基线 691c28e 的前 121 个成员与之相同）：
//     规则集与官方逐值同名，全局见 g0v0GlobalActions。
//   - delta master b50ac1d（2026-10-03，基线 Framework 2026.731.0）：全局是
//     官方前缀 0..98（尾部 22 个新增全缺，fork-delta §5.5），规则集无
//     Editor* 段——都是真前缀子集，域内同值同名。
type KeyBindingActionDomain struct {
	Global   []string                  // GlobalAction 成员名，下标即枚举值（RulesetName 为空的全局键位）
	Rulesets map[string]map[int]string // 规则集名 → Action 枚举成员名（键 = 枚举值）
}

// KeyBindingActionName 该端 ActionInt 对应的枚举成员名。全局键位的
// RulesetName 是 null，空串同样按全局查表（不当作未取样放行）。sampled =
// false 表示该端这类键位未取样（表为空，或规则集名不在表里——如 fork 专有
// 规则集），交集不可判定；sampled = true 而 name 为空表示该值在枚举里没有
// 成员（越域，或显式段之间的空隙）。
func (p ForkProfile) KeyBindingActionName(rulesetName *string, actionInt int) (name string, sampled bool) {
	if rulesetName == nil || *rulesetName == "" {
		if len(p.KeyBindingAction.Global) == 0 {
			return "", false
		}
		if actionInt < 0 || actionInt >= len(p.KeyBindingAction.Global) {
			return "", true
		}
		return p.KeyBindingAction.Global[actionInt], true
	}
	actions := p.KeyBindingAction.Rulesets[*rulesetName]
	if len(actions) == 0 {
		return "", false
	}
	return actions[actionInt], true
}

var profiles = []ForkProfile{
	{
		// 官方 lazer：一切对比的基线（fork-comparison §0）。
		ID:            "lazer",
		DataDirName:   "osu",                   // fork-comparison §1.1（debug 为 osu-development）
		RealmFilePat:  "client.realm",          // release；DEBUG 构建为 client_52.realm（§1.1）
		ProcessNames:  []string{"osu!", "osu"}, // 程序集名 "osu!"（fork-g0v0 §1.1 对照）+ EZRealmSync 守卫名单先例（ezrealmsync-design §5.5）
		DecodeVersion: decodePlain,
		DiskVersion:   52,    // fork-comparison §1.1
		ServerRealm:   "ppy", // osu.ppy.sh
		// 目标端兼容基线（§5.4 adapter 输入）：官方 mod/HitResult 名录。
		ModAcronyms:    officialModAcronyms,
		StatisticsKeys: officialStatisticsKeys,
		// 键位动作枚举（D20，2026-12-11 逐成员核对，见 KeyBindingActionDomain）：
		// 与官方基线逐值同名。
		KeyBindingAction: KeyBindingActionDomain{Global: officialGlobalActions, Rulesets: officialRulesetActions},
		IniFileNames:     []string{"game.ini"},
		IniKeys:          IniKeyPolicy{Locked: lockedIniKeys},
	},
	{
		// DeltaLazer：Realm 与官方完全同构、schema 停在 51、连官方服务器但
		// 禁用登录（成绩全落本地、无 OnlineID，fork-delta §0/§4.2-4.3）。
		ID:            "delta",
		DataDirName:   "deltalazer",   // fork-delta §1.1（debug 为 deltalazer-development）
		RealmFilePat:  "client.realm", // fork-delta §1.2
		ProcessNames:  nil,            // 可执行名未记录（fork-comparison U13/T2），守卫名单用户可扩展（§6.4）
		DecodeVersion: decodePlain,
		DiskVersion:   51,    // fork-delta §2.1（唯一缺官方 v52 的 RealmOnlineAsset）
		ServerRealm:   "ppy", // 未改任何端点（fork-delta §1.3）
		// Realm 与官方同构（fork-delta §2）：mod/HitResult 名录随官方基线。
		ModAcronyms:    officialModAcronyms,
		StatisticsKeys: officialStatisticsKeys,
		// 专有 .osu section 头（fork-delta §5.1）：R6 告警的数据锚。
		GimmickSectionHeaders: []string{"[BeatmapSectionGimmicks]", "[BeatmapHitObjectGimmicks]"},
		// 键位动作枚举（D20，2026-12-11 逐成员核对，见 KeyBindingActionDomain）：
		// 基线 Framework 2026.731.0——全局是官方前缀 0..98（尾部 22 个新增
		// 全缺，§5.5），规则集无 Editor* 段。
		KeyBindingAction: KeyBindingActionDomain{Global: officialGlobalActions[:99], Rulesets: deltaRulesetActions},
		IniFileNames:     []string{"game.ini", "game.dev.ini"},
		IniKeys: IniKeyPolicy{
			Own: []string{ // fork 新增 6 键（fork-delta §3.1，官方不识别）
				"MenuCursorFromSkin", "MenuCursorFromSkinConfirmed", "MenuCursorFromSkinSize",
				"MenuCursorTrail", "MenuCursorScaleX", "MenuCursorScaleY",
			},
			Locked: lockedIniKeys,
		},
	},
	{
		// Ez2Lazer：磁盘 schema 52012 = 52×1000+12（ez 12，2026.1115 真机
		// 结构快照 2026-11-27），主库 client_52012.realm（任何构建，含
		// release），官方列全保留 + 7 规范列 + 4 张专有表 + EzRatingData
		// embedded（fork-ez2lazer §0–§2、§2.9）。
		ID:            "ez2lazer",
		DataDirName:   "osu-Ez2Lazer",                  // fork-ez2lazer §1.1（debug 为 osu-Ez2Lazer-development）
		RealmFilePat:  "client_<diskVersion>.realm",    // §2.2：#if DEBUG 被注释掉，release 也带版本后缀
		ProcessNames:  []string{"Ez2Lazer", "Ez2osu!"}, // release 实际进程名 + EZRealmSync 守卫名单（ezrealmsync-design §5.5）
		DecodeVersion: decodeEz,
		DiskVersion:   52012, // 52×1000+12（fork-ez2lazer §2.9）
		// 默认连官方服，谱面 id 与账号 id 都在 ppy。ServerPreset 可在本机
		// 改成 Manual 或 g0v0（EzSkinSettings.ini，不同步）。那是安装期
		// 配置而不是另一个 fork：默认档不会把谱面 id 清成 -1。指到 g0v0
		// 时谱面 id 仍是官方 id；Manual 的谱面域无法从静态 Profile 判定，
		// 修复路径只补本库已有的 id，不另造一套命名空间。
		ServerRealm: "ppy",
		// 7 个追加规范列（ez 12 真机结构，fork-ez2lazer §2.9；表名用 Realm
		// 侧表名，与 fork-comparison §2-C2 白名单键同风格；HostingKindInt 的
		// [MapTo] 列名为 HostingKind，§7A / ezrealmsync-design §2.5 静态名单
		// 同款）。ez ≤11 另有 Beatmap.XxyStarRating 与 Ruleset 的
		// LastAppliedXxySrVersion/LastAppliedManiaSkillVersion，ez 12 已移除
		//（Ruleset 改用官方 LastAppliedDifficultyVersion）；旧库仍经其余
		// 列/表指纹命中身份。
		ExtColumns: map[string][]string{
			"Beatmap":    {"PerformancePoints", "HasVideo", "HasStoryboard"},
			"Score":      {"JudgeMode", "HealthMode"},
			"BeatmapSet": {"ExternalContentRoot", "HostingKind"},
		},
		EmbeddedDefaults: []EmbeddedDefault{{
			ParentClass: "Beatmap",
			Property:    "EzRatingData",
			Class:       "EzRatingData",
			Float64: map[string]float64{
				"OfficialSR": -1, "OfficialPP": -1,
				"SunnySR": -1, "SunnyPP": -1,
				"PppSR": -1, "PppPP": -1,
				"MinaSR": -1, "MinaPP": -1,
			},
		}},
		// 专有表（ez 12）：EzAnalysisState（分析算法已应用版本）+ 3 张谱面侧
		// 技能表，全部是派生分析缓存、可由 Ez 重算（fork-ez2lazer §2.5/§2.9）。
		// ez ≤11 的 4 张玩家侧技能表（EzPlayerSkillValue/EzDanEstimate/
		// EzPlayerSkillHistoryPoint/EzPlayerDanSkillsetValue）与
		// EzBeatmapChartDan（更名 EzChartDan）在 ez 12 已不存在。
		ExtTables: []string{
			"EzAnalysisState", "EzBeatmapSkillValue", "EzBeatmapChartSkillInfo", "EzChartDan",
		},
		// BMS 规则集在仓库内（ShortName="bms"）；diva 不在仓库、未确认
		//（fork-ez2lazer §5.2/§9），不列入。
		OwnRulesets: []string{"bms"},
		// 外部托管集 Hash 前缀（fork-ez2lazer §5.1 HASH_PREFIX）。
		ExtSetHashPrefix: "ext:set:",
		// Ez 专有皮肤指纹：三个 Ez 内置 Protected 皮肤的固定 Guid（EZRealmSync
		// IsEzOnlySkin 写死的 fc372386…（fork-comparison D21 / ezrealmsync-
		// design §6.2）；另两个取自 ez 12 真机库 Skin 表（fork-ez2lazer §2.9）。
		OwnSkins: []SkinFingerprint{
			{Guid: "fc372386381d4f8e897ac1d89ef39f9c"}, // [Ez] "Ez2Circle" (2025)
			{Guid: "1e70839cc0d84dbfb7470c08c89d412b"}, // [Ez] "Pro Style" (2026)
			{Guid: "fc372386381d4f8e897ac1d89ef39f2c"}, // [SBI] "Strength Bond Intensity" (2026)
		},
		// JudgeMode/HealthMode 非 0 = 非 Lazer 判定档成绩（fork-ez2lazer
		// §2.4/§2.7 取值域；R7：官方重算会错，收集侧跳过）。
		ScoreJudgeColumns: []string{"JudgeMode", "HealthMode"},
		// Ez 继承官方 mod 体系（专有 mod acronym 未取得调研数据）。
		ModAcronyms:    officialModAcronyms,
		StatisticsKeys: officialStatisticsKeys,
		// 键位动作枚举（D20，2026-12-11 逐成员核对）：与官方逐值同名。
		KeyBindingAction: KeyBindingActionDomain{Global: officialGlobalActions, Rulesets: officialRulesetActions},
		IniFileNames:     []string{"Ez2game.ini", "game.ini"},
		IniKeys:          IniKeyPolicy{Locked: lockedIniKeys}, // OsuSetting 枚举与官方一致（fork-ez2lazer §3.1）
	},
	{
		// stable（旧版 osu!，wine 运行）：legacy 文件系统端——数据形态为
		// osu!.db 二进制索引 + Songs//Skins/ 解包目录 + collection.db
		//（stable-legacy §0），无任何 realm 文件。realm 族字段全零值：
		// RealmFilePat 空、DiskVersion 0、无专有表列/规则集/皮肤指纹。
		// 不参与数据根发现（安装目录任意，如 ~/Games/osu!，用户手动
		// 注册）；DataDirName 留空使 profileByDirName 天然不命中。
		// 版本分叉知识在 internal/legacydb（osu!.db 头部自带版本）。
		ID:      "stable",
		Storage: StorageLegacy,
		// wine 下进程名带 .exe 后缀；guard 的 Unix 精确匹配使其与 lazer
		// 的 "osu!" 天然消歧（Windows 上两端镜像同名 osu!.exe，守卫层
		// 需按可执行路径消歧，平台固有项，stable-legacy §5）。
		ProcessNames: []string{"osu!.exe"},
		ServerRealm:  "ppy", // 连官方服，S8 同域可携 OnlineID（stable-legacy §4）
		// 同步板块（谱面/收藏/皮肤）全部官方基线语义，无 fork 专有面。
		// 成绩/键位/Mod 预设在文件系统端没有载体（stable-legacy §5）。
		ModAcronyms:    officialModAcronyms,
		StatisticsKeys: officialStatisticsKeys,
		IniKeys:        IniKeyPolicy{Locked: lockedIniKeys},
		NoDeploy:       []string{"score", "key_binding", "mod_preset"},
	},
	{
		// g0v0!：Realm schema 与官方 52 完全一致（零结构改动），差异全在
		// 在线链路与规则集管理（fork-g0v0 §0–§2）。
		ID:                 "g0v0",
		DataDirName:        "g0v0",            // fork-g0v0 §1.1（debug 为 g0v0-development）
		RealmFilePat:       "client.realm",    // fork-g0v0 §1.1 CLIENT_DATABASE_FILENAME 同官方
		ProcessNames:       []string{"g0v0!"}, // 程序集名带感叹号（fork-g0v0 §1.1 <AssemblyName>g0v0!</AssemblyName>，匹配时不可去掉 !）
		DecodeVersion:      decodePlain,
		DiskVersion:        52,         // fork-g0v0 §2
		ServerRealm:        "g0v0.top", // 账号与成绩 id：*.g0v0.top，与官方互不相通（fork-g0v0 §1.3、§7.5）
		BeatmapServerRealm: "ppy",      // 谱面 id 镜像 osu.ppy.sh（g0v0-server get_or_fetch），排行榜靠它
		// 市场规则集（OnlineID>=10）ShortName 动态，走常量判定；RX/AP 特殊
		// 规则集（osurx 等 OnlineID 4–7）是内存概念不落库（fork-g0v0 §2.1、§5.3）。
		OwnRulesets: nil,
		// g0v0-server 规则集市场：第三方规则集 OnlineID >= 10 落库
		//（fork-g0v0 §2.1 IsBuiltinRuleset 的 < 10 判据，D8）。
		MarketRulesetMinOnlineID: G0v0MarketRulesetMinOnlineID,
		// Realm schema 与官方全等（fork-g0v0 §2）：mod/HitResult 名录随基线
		//（RX/AP 是内存概念不落库——APIMods 为 [Ignored] 属性，D9）。
		ModAcronyms:    officialModAcronyms,
		StatisticsKeys: officialStatisticsKeys,
		// 键位动作枚举（D20，2026-12-11 逐成员核对，见 g0v0GlobalActions）：
		// 规则集与官方逐值同名；GlobalAction 自值 12 起与官方编号错位一格。
		KeyBindingAction: KeyBindingActionDomain{Global: g0v0GlobalActions, Rulesets: officialRulesetActions},
		IniFileNames:     []string{"game.ini"},
		IniKeys: IniKeyPolicy{
			Own: []string{ // fork 新增 11 键（fork-g0v0 §3）
				"UseRulesetSkins", "RulesetSkins", "UseV2ResultsScreen",
				"ToriiLegacyFooterUseSkin", "ToriiLegacySongSelectFooter", "ToriiStableResults",
				"ToriiLegacyFont", "UnslantedSongSelectUI", "CustomApiUrl",
				"DisableAutomaticUpdates",
				// HitsoundVolume 归属两份调研冲突（fork-delta §3.2 记为官方
				// 新增 delta 无；fork-g0v0 §3 记为 g0v0 新增官方无；U16 未确认）
				// ——至少 delta 端没有，保守不进任何端 Shared，归 g0v0.Own。
				"HitsoundVolume",
			},
			Locked: lockedIniKeys,
		},
	},
}

// All 返回全部已注册 Profile（四个 lazer fork + stable 旧版端）。
// 返回切片是注册表的拷贝，调用方改写不影响注册表。
func All() []ForkProfile {
	out := make([]ForkProfile, len(profiles))
	copy(out, profiles)
	return out
}

// Profile 按 ID 取 Profile；不存在返回 false。
func Profile(id string) (ForkProfile, bool) {
	for _, p := range profiles {
		if p.ID == id {
			return p, true
		}
	}
	return ForkProfile{}, false
}

// ownsDir 判断目录名是否属于本 profile（release 名或 debug 变体
// <name>-development，fork-comparison §1.1 的 debug 构建目录）。
func (p ForkProfile) ownsDir(dirName string) bool {
	return dirName == p.DataDirName || dirName == p.DataDirName+"-development"
}

// matchesFingerprint 判断结构视图是否命中本 profile 的专有表/列指纹
// （fork 身份 = 版本编码 + 结构指纹，§3.2；ezrealmsync-design §6.2-2
// HasEzFingerprint 思路的泛化：任意 fork 声明的专有结构命中即认定）。
func (p ForkProfile) matchesFingerprint(v structureView) bool {
	for _, t := range p.ExtTables {
		if v.classes[t] {
			return true
		}
	}
	for cls, cols := range p.ExtColumns {
		for _, c := range cols {
			if v.props[cls][c] {
				return true
			}
		}
	}
	return false
}
