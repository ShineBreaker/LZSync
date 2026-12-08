// Package nativeui 是 LZSync 的原生 UI（MyGo 1.0）：SQLite 中枢同步台、四类
// 资料库与设置页。页面只消费 Backend 接口与 AppState 共享态；后端调用一律经
// Go/GoErr 上 goroutine、结果经 c.Post 回主线程（signal 只属于主线程）。
package nativeui

// 双语文案（ui-spec.md §7）：页面只放允许词表内的短词，无解释句。
// 移植 src/i18n.ts：键表一一对应；T 支持 {0}{1} 占位；TrBackend 直译后端返回词。

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Lang 界面语言；默认中文。
type Lang string

const (
	LangZH Lang = "zh"
	LangEN Lang = "en"
)

var zh = map[string]string{
	"nav.sync":        "同步",
	"nav.beatmap_set": "谱面集",
	"nav.collection":  "收藏",
	"nav.skin":        "皮肤",
	"nav.score":       "成绩",
	"nav.settings":    "设置",

	"btn.sync":     "同步",
	"btn.pulling":  "拉取中…",
	"btn.writeN":   "写入 {0} 项",
	"btn.writing":  "写入中…",
	"btn.uptodate": "已是最新",
	"btn.cancel":   "取消",
	"btn.close":    "关闭",

	"lane.pull":  "拉取",
	"lane.write": "写入",

	"client.running":   "运行中",
	"client.health":    "健康",
	"client.scan":      "扫描",
	"client.pickDir":   "选择文件夹…",
	"client.restore":   "还原…",
	"client.remove":    "移除",
	"client.restoreAt": "还原 {0}",

	"decide.update":   "更新为新版本",
	"decide.restore":  "恢复",
	"decide.keep":     "保留差异",
	"decide.reject":   "不是同一谱面",
	"decide.rejected": "已标记为不同谱面，此后各自同步",

	"bar.staged": "已选 {0}",

	"result.created":   "新增 {0}",
	"result.updated":   "更新 {0}",
	"result.skipped":   "跳过 {0}",
	"result.backup":    "备份 {0}",
	"result.failed":    "{0} 批回滚",
	"result.resume":    "重续",
	"pend.unsupported": "不支持 {0}",

	"run.added":          "新增 {0}",
	"run.updated":        "更新 {0}",
	"run.skipped":        "跳过 {0}",
	"run.pending":        "待处理 {0}",
	"run.unsupported":    "不支持 {0}",
	"run.runningSkipped": "运行中跳过 {0}",
	"run.skippedFork":    "跳过",
	"run.done":           "完成",
	"run.failed":         "出错",

	"cov.has":         "✓",
	"cov.incoming":    "将写入",
	"cov.fillable":    "可补齐",
	"cov.conflict":    "冲突",
	"cov.confirm":     "待确认",
	"cov.deleted":     "已删除",
	"cov.unsupported": "不支持",
	"cov.noWrite":     "不写入",
	"cov.none":        "—",

	"inbox.baseline":    "基准",
	"inbox.selectAll":   "全选",
	"inbox.deselectAll": "取消全选",

	"lib.search":    "搜索",
	"lib.all":       "全部",
	"lib.pending":   "待处理",
	"lib.deleted":   "已删除",
	"lib.deletedAt": "删除于 {0}",
	"lib.stageItem": "暂存 {0}",

	"set.title":           "设置",
	"set.lang":            "语言",
	"set.baseline":        "基准端",
	"set.baselineSaved":   "基准端已保存",
	"set.storage":         "存储",
	"set.dataDir":         "数据目录",
	"set.hubDb":           "库数据库",
	"set.backups":         "备份目录",
	"set.backupsCount":    "{0} 个",
	"set.engine":          "引擎",
	"set.engine.real":     "正常",
	"set.engine.mock":     "演示",
	"set.engine.fallback": "降级",
	"set.links":           "链接支持",
	"set.sym":             "符号链接",
	"set.hard":            "硬链接",
	"set.guard":           "游戏进程守卫",
	"set.advanced":        "高级",
	"set.backupKeep":      "备份保留",
	"set.backupKeep.unit": "{0} 份",
	"set.backupKeep.none": "全部保留",
	"set.linkMode":        "链接策略",
	"set.linkMode.auto":   "自动",
	"set.linkMode.copy":   "复制",
	"set.linkMode.link":   "仅链接",
	"set.batch":           "每批上限",
	"set.guardExtra":      "补充进程名",
	"set.guardExtra.hint": "按端补充，逗号分隔",
	"set.iniKeys":         "game.ini 键",
	"set.iniKeys.off":     "关闭 {0} 个",
	"set.iniKeys.locked":  "凭据键",
	"set.saved":           "已保存",
	"set.logs":            "日志",
	"set.logs.refresh":    "刷新",
	"set.logs.copy":       "复制",
	"set.logs.copied":     "日志已复制",
	"set.logs.debug":      "调试日志",
	"set.logs.file":       "日志文件",
	"set.logs.empty":      "暂无日志",
	"set.guardHint":       "运行中不写",

	"kind.beatmap_set":     "谱面集",
	"kind.collection":      "收藏",
	"kind.skin":            "皮肤",
	"kind.score":           "成绩",
	"kind.beatmap":         "谱面",
	"kind.key_binding":     "键位",
	"kind.ruleset_setting": "规则集设置",
	"kind.mod_preset":      "Mod 预设",
	"kind.game_ini":        "game.ini",

	"toast.saved":      "已保存",
	"toast.removed":    "已移除",
	"toast.restored":   "已还原",
	"toast.assigned":   "已识别",
	"toast.scanDone":   "扫描完成",
	"toast.scanNone":         "未发现客户端，可 + → 选择文件夹… 手动添加",
	"toast.scanFound":        "发现 {0} 个客户端",
	"toast.registered":       "已注册 {0}",
	"toast.syncDone":         "同步完成：写入 {0} 项",
	"toast.syncDoneEmpty":    "同步完成",
	"toast.syncDoneSkipped":  "同步完成：写入 {0} 项（跳过 {1} 端）",
	"toast.syncPartialErr":   "同步部分失败（写入 {0} 项，{1} 端出错）",
	"toast.syncErr":          "同步失败（{0} 端出错）",
	"toast.uptodate":         "已是最新，无需写入",
	"toast.zeroSkippedForks": "无可写入项（{0} 端被跳过）",
	"toast.zeroSkippedItems": "无可写入项（跳过 {0} 项）",
	"toast.prepareSkipped":   "预演已跳过 {0} 个端",
	"toast.cancelled":        "已取消同步",
}

var en = map[string]string{
	"nav.sync":        "Sync",
	"nav.beatmap_set": "Beatmap Sets",
	"nav.collection":  "Collections",
	"nav.skin":        "Skins",
	"nav.score":       "Scores",
	"nav.settings":    "Settings",

	"btn.sync":     "Sync",
	"btn.pulling":  "Pulling…",
	"btn.writeN":   "Write {0} items",
	"btn.writing":  "Writing…",
	"btn.uptodate": "Up to date",
	"btn.cancel":   "Cancel",
	"btn.close":    "Close",

	"lane.pull":  "Pull",
	"lane.write": "Write",

	"client.running":   "Running",
	"client.health":    "Health",
	"client.scan":      "Scan",
	"client.pickDir":   "Choose folder…",
	"client.restore":   "Restore…",
	"client.remove":    "Remove",
	"client.restoreAt": "Restore {0}",

	"decide.update":   "Update to new version",
	"decide.restore":  "Restore",
	"decide.keep":     "Keep difference",
	"decide.reject":   "Not the same beatmap",
	"decide.rejected": "Marked as different beatmaps; they sync separately from now on",

	"bar.staged": "{0} selected",

	"result.created":   "{0} created",
	"result.updated":   "{0} updated",
	"result.skipped":   "{0} skipped",
	"result.backup":    "Backup {0}",
	"result.failed":    "{0} batches rolled back",
	"result.resume":    "Resume",
	"pend.unsupported": "{0} unsupported",

	"run.added":          "{0} added",
	"run.updated":        "{0} updated",
	"run.skipped":        "{0} skipped",
	"run.pending":        "{0} pending",
	"run.unsupported":    "{0} unsupported",
	"run.runningSkipped": "{0} skipped while running",
	"run.skippedFork":    "Skipped",
	"run.done":           "Done",
	"run.failed":         "Failed",

	"cov.has":         "✓",
	"cov.incoming":    "Will write",
	"cov.fillable":    "Can fill",
	"cov.conflict":    "Conflict",
	"cov.confirm":     "Needs confirm",
	"cov.deleted":     "Deleted",
	"cov.unsupported": "Unsupported",
	"cov.noWrite":     "Not writing",
	"cov.none":        "—",

	"inbox.baseline":    "Baseline",
	"inbox.selectAll":   "Select all",
	"inbox.deselectAll": "Deselect all",

	"lib.search":    "Search",
	"lib.all":       "All",
	"lib.pending":   "Pending",
	"lib.deleted":   "Deleted",
	"lib.deletedAt": "Deleted {0}",
	"lib.stageItem": "Stage {0}",

	"set.title":           "Settings",
	"set.lang":            "Language",
	"set.baseline":        "Baseline fork",
	"set.baselineSaved":   "Baseline saved",
	"set.storage":         "Storage",
	"set.dataDir":         "Data directory",
	"set.hubDb":           "Hub database",
	"set.backups":         "Backups directory",
	"set.backupsCount":    "{0} backups",
	"set.engine":          "Engine",
	"set.engine.real":     "Normal",
	"set.engine.mock":     "Demo",
	"set.engine.fallback": "Degraded",
	"set.links":           "Link support",
	"set.sym":             "Symlink",
	"set.hard":            "Hardlink",
	"set.guard":           "Game process guard",
	"set.advanced":        "Advanced",
	"set.backupKeep":      "Backups kept",
	"set.backupKeep.unit": "{0} copies",
	"set.backupKeep.none": "Keep all",
	"set.linkMode":        "Link mode",
	"set.linkMode.auto":   "Auto",
	"set.linkMode.copy":   "Copy",
	"set.linkMode.link":   "Link only",
	"set.batch":           "Batch limit",
	"set.guardExtra":      "Extra process names",
	"set.guardExtra.hint": "Per fork, comma separated",
	"set.iniKeys":         "game.ini keys",
	"set.iniKeys.off":     "{0} off",
	"set.iniKeys.locked":  "Credential key",
	"set.saved":           "Saved",
	"set.logs":            "Logs",
	"set.logs.refresh":    "Refresh",
	"set.logs.copy":       "Copy",
	"set.logs.copied":     "Logs copied",
	"set.logs.debug":      "Debug log",
	"set.logs.file":       "Log file",
	"set.logs.empty":      "No log lines yet",
	"set.guardHint":       "never writes while running",

	"kind.beatmap_set":     "beatmap set",
	"kind.collection":      "collection",
	"kind.skin":            "skin",
	"kind.score":           "score",
	"kind.beatmap":         "beatmap",
	"kind.key_binding":     "key binding",
	"kind.ruleset_setting": "ruleset setting",
	"kind.mod_preset":      "Mod Presets",
	"kind.game_ini":        "game.ini",

	"toast.saved":      "Saved",
	"toast.removed":    "Removed",
	"toast.restored":   "Restored",
	"toast.assigned":   "Assigned",
	"toast.scanDone":   "Scan done",
	"toast.scanNone":         "No clients found — add one via + → Choose folder…",
	"toast.scanFound":        "Found {0} clients",
	"toast.registered":       "Registered {0}",
	"toast.syncDone":         "Sync done: wrote {0} items",
	"toast.syncDoneEmpty":    "Sync done",
	"toast.syncDoneSkipped":  "Sync done: wrote {0} ({1} forks skipped)",
	"toast.syncPartialErr":   "Sync partially failed ({0} written, {1} forks failed)",
	"toast.syncErr":          "Sync failed ({0} forks failed)",
	"toast.uptodate":         "Already up to date",
	"toast.zeroSkippedForks": "Nothing to write ({0} forks skipped)",
	"toast.zeroSkippedItems": "Nothing to write ({0} items skipped)",
	"toast.prepareSkipped":   "{0} forks skipped during pull",
	"toast.cancelled":        "Sync cancelled",
}

func table(l Lang) map[string]string {
	if l == LangEN {
		return en
	}
	return zh
}

// T 文案查表 + {0} 占位替换（每个占位只替换第一次出现）。查找顺序：
// 当前语言表 → 中文表 → key 本身。
func T(l Lang, key string, args ...any) string {
	s, ok := table(l)[key]
	if !ok {
		s, ok = zh[key]
		if !ok {
			return key
		}
	}
	for i, a := range args {
		s = strings.Replace(s, "{"+strconv.Itoa(i)+"}", fmt.Sprint(a), 1)
	}
	return s
}

// TrBackend 后端返回文本直译：后端已输出本地化文案时透传。
func TrBackend(s string) string {
	return s
}

// KindLabel 实体类短词（收件箱/行内标签）：`kind.<kind>`，当前语言 → 中文 → 原 kind。
func KindLabel(l Lang, kind string) string {
	s, ok := table(l)["kind."+kind]
	if !ok {
		s, ok = zh["kind."+kind]
		if !ok {
			return kind
		}
	}
	return s
}

// CoverageWord 覆盖态词表（ui-spec.md §4.2 悬浮层词表）。
func CoverageWord(l Lang, state, reason string, hasPreparedRun bool) string {
	switch state {
	case "has":
		return T(l, "cov.has")
	case "incoming":
		if hasPreparedRun {
			return T(l, "cov.incoming")
		}
		return T(l, "cov.fillable")
	case "conflict":
		return T(l, "cov.conflict")
	case "confirm":
		return T(l, "cov.confirm")
	case "deleted":
		return T(l, "cov.deleted")
	default:
		if reason == "不写入" {
			return T(l, "cov.noWrite")
		}
		if reason != "" {
			return T(l, "cov.unsupported")
		}
		return T(l, "cov.none")
	}
}

// FormatBytes 字节数 → GiB/MiB/KiB/B（ui.ts fmtBytes）。
func FormatBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1fGiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.0fMiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0fKiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

// FormatDate Unix 毫秒 → `YYYY/MM/DD`（本地时区）。
func FormatDate(ms int64) string {
	return time.UnixMilli(ms).Format("2006/01/02")
}

// backupStamp 匹配备份目录名尾部的时间戳 `.<YYYYMMDD>T<HHMMSS>.<ms>Z`。
var backupStamp = regexp.MustCompile(`\.(\d{8})T(\d{6})\.(\d{3})Z$`)

// FormatBackupTime 备份路径 → 展示标签：带时间戳的目录名显示为本地 `MM-DD HH:MM`
// （ui.ts fmtMonthDay），否则显示文件名。
func FormatBackupTime(path string) string {
	name := path[strings.LastIndexByte(path, '/')+1:]
	m := backupStamp.FindStringSubmatch(name)
	if m == nil {
		return name
	}
	stamp, err := time.Parse("20060102T150405.000Z", m[1]+"T"+m[2]+"."+m[3]+"Z")
	if err != nil {
		return name
	}
	return stamp.Local().Format("01-02 15:04")
}

// SplitSummary 摘要拆行：`Artist - Title` → (title, artist)；第一个 `" - "` 处拆，
// 索引 <= 0 不拆（artist 为空）。
func SplitSummary(summary string) (title, sub string) {
	i := strings.Index(summary, " - ")
	if i <= 0 {
		return summary, ""
	}
	return summary[i+3:], summary[:i]
}
