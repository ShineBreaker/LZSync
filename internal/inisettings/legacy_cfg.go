package inisettings

// 多端配置文件解析（delta 的 game.dev.ini / ez2lazer 的 Ez2game.ini）与
// osu!stable（osu!.<user>.cfg）双向设置映射：
//   - ResolveIniPath 按 ForkProfile.IniFileNames 依次寻找首个存在的配置文件，
//     StorageLegacy 端自动发现 osu!.<user>.cfg（排除安装哈希文件 osu!.cfg）；
//   - CollectFork / SyncFork 统一分派 realm 端（直读直写）与 legacy 端（经无损
//     双向编解码映射到规范 OsuSetting 键/值）；
//   - 红灯凭据（Password / Username / Credential / Token）绝不进入映射表，S12
//     原子写（写前备份 → 临时文件 → rename）保留所有非映射行、# 注释与 CRLF。

import (
	"errors"
	"fmt"
	"math"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"lzsync/internal/forks"
	"lzsync/internal/guard"
)

// ResolveIniPath 按 Profile 解析端配置文件路径；找不到返回 ("", false)。
func ResolveIniPath(dataDir string, prof forks.ForkProfile) (string, bool) {
	if dataDir == "" {
		return "", false
	}
	if prof.Storage == forks.StorageLegacy {
		return ResolveLegacyCfgPath(dataDir)
	}
	names := prof.IniFileNames
	if len(names) == 0 {
		names = []string{GameIniName}
	}
	for _, name := range names {
		p := filepath.Join(dataDir, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
	}
	return "", false
}

// ResolveLegacyCfgPath 定位 stable 的用户配置文件 osu!.<user>.cfg（排除 osu!.cfg）。
// 优先匹配当前系统用户名，其次取目录内最新修改的 osu!.*.cfg。
func ResolveLegacyCfgPath(dataDir string) (string, bool) {
	if dataDir == "" {
		return "", false
	}
	if u, err := user.Current(); err == nil && u.Username != "" {
		cand := filepath.Join(dataDir, "osu!."+u.Username+".cfg")
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return cand, true
		}
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return "", false
	}
	var bestPath string
	var bestMod int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		if !strings.HasPrefix(lower, "osu!.") || !strings.HasSuffix(lower, ".cfg") || lower == "osu!.cfg" {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		mod := info.ModTime().UnixNano()
		p := filepath.Join(dataDir, name)
		if bestPath == "" || mod > bestMod || (mod == bestMod && p < bestPath) {
			bestPath = p
			bestMod = mod
		}
	}
	return bestPath, bestPath != ""
}

// legacyMapping 定义单个 OsuSetting 规范键与 stable osu!.<user>.cfg 键之间的
// 双向转换。fromLegacy 把 stable 值转为规范 lazer 串；toLegacy 做逆转换，
// 返回 false 表示该取值在 stable 侧无等价枚举（跳过不写，不破坏 stable 配置）。
type legacyMapping struct {
	lazerKey   string
	legacyKey  string
	fromLegacy func(string) (string, bool)
	toLegacy   func(string) (string, bool)
}

func boolFromLegacy(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true":
		return "True", true
	case "0", "false":
		return "False", true
	default:
		return "", false
	}
}

func boolToLegacy(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1":
		return "1", true
	case "false", "0":
		return "0", true
	default:
		return "", false
	}
}

func invertedBoolFromLegacy(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true":
		return "False", true
	case "0", "false":
		return "True", true
	default:
		return "", false
	}
}

func invertedBoolToLegacy(v string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1":
		return "0", true
	case "false", "0":
		return "1", true
	default:
		return "", false
	}
}

func formatLazerFloat(f float64) string {
	// 与 osu-framework IniConfigManager 常见输出对齐（如 0.0 / 6.0 / 0.8 / 0.75）。
	if math.Abs(f-math.Round(f)) < 1e-6 {
		return fmt.Sprintf("%.1f", math.Round(f))
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func formatLegacyFloat(f float64) string {
	if math.Abs(f-math.Round(f)) < 1e-6 {
		return strconv.FormatInt(int64(math.Round(f)), 10)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func enumMapper(legacyToLazer map[string]string) (func(string) (string, bool), func(string) (string, bool)) {
	lazerToLegacy := make(map[string]string, len(legacyToLazer))
	for lk, lz := range legacyToLazer {
		lazerToLegacy[lz] = lk
	}
	return func(v string) (string, bool) {
			out, ok := legacyToLazer[strings.TrimSpace(v)]
			return out, ok
		}, func(v string) (string, bool) {
			out, ok := lazerToLegacy[strings.TrimSpace(v)]
			return out, ok
		}
}

func directBoolMap(lazerKey, legacyKey string) legacyMapping {
	return legacyMapping{
		lazerKey:   lazerKey,
		legacyKey:  legacyKey,
		fromLegacy: boolFromLegacy,
		toLegacy:   boolToLegacy,
	}
}

var legacyMappings = func() []legacyMapping {
	confineFrom, confineTo := enumMapper(map[string]string{
		"Never":      "Never",
		"Fullscreen": "Fullscreen",
		"Always":     "Always",
	})
	shotFrom, shotTo := enumMapper(map[string]string{
		"Jpg": "Jpg",
		"Png": "Png",
	})
	seasonalFrom, seasonalTo := enumMapper(map[string]string{
		"Never":     "Never",
		"Sometimes": "Sometimes",
		"Always":    "Always",
	})
	rulesetFrom, rulesetTo := enumMapper(map[string]string{
		"Osu":          "osu",
		"Taiko":        "taiko",
		"CatchTheBeat": "fruits",
		"OsuMania":     "mania",
	})
	sortFrom, sortTo := enumMapper(map[string]string{
		"Artist":     "Artist",
		"BPM":        "BPM",
		"Creator":    "Author",
		"Date":       "DateAdded",
		"Difficulty": "Difficulty",
		"Length":     "Length",
		"Title":      "Title",
	})
	discordFrom, discordTo := enumMapper(map[string]string{
		"1": "Full",
		"0": "Off",
	})
	return []legacyMapping{
		directBoolMap("AutoCursorSize", "AutomaticCursorSizing"),
		directBoolMap("AutomaticallyDownloadMissingBeatmaps", "AutomaticDownload"),
		directBoolMap("GameplayLeaderboard", "ScoreboardVisible"),
		directBoolMap("HitLighting", "HitLighting"),
		directBoolMap("IncreaseFirstObjectVisibility", "HiddenShowFirstApproach"),
		directBoolMap("KeyOverlay", "KeyOverlay"),
		directBoolMap("MenuMusic", "MenuMusic"),
		directBoolMap("MenuParallax", "MenuParallax"),
		directBoolMap("MenuTips", "ShowMenuTips"),
		directBoolMap("MenuVoice", "MenuVoice"),
		directBoolMap("MouseDisableButtons", "MouseDisableButtons"),
		directBoolMap("MouseDisableWheel", "MouseDisableWheel"),
		directBoolMap("NotifyOnFriendPresenceChange", "NotifyFriends"),
		directBoolMap("NotifyOnPrivateMessage", "ChatMessageNotification"),
		directBoolMap("PreferNoVideo", "AutomaticDownloadNoVideo"),
		directBoolMap("SavePassword", "SavePassword"),
		directBoolMap("SaveUsername", "SaveUsername"),
		directBoolMap("ShowFpsDisplay", "FpsCounter"),
		directBoolMap("ShowStoryboard", "ShowStoryboard"),
		{
			lazerKey: "BeatmapHitsounds", legacyKey: "IgnoreBeatmapSamples",
			fromLegacy: invertedBoolFromLegacy, toLegacy: invertedBoolToLegacy,
		},
		{
			lazerKey: "BeatmapSkins", legacyKey: "IgnoreBeatmapSkins",
			fromLegacy: invertedBoolFromLegacy, toLegacy: invertedBoolToLegacy,
		},
		{
			lazerKey: "DimLevel", legacyKey: "DimLevel",
			fromLegacy: func(v string) (string, bool) {
				n, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || n < 0 || n > 100 {
					return "", false
				}
				return formatLazerFloat(math.Round(n) / 100.0), true
			},
			toLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || f < 0 || f > 1 {
					return "", false
				}
				return strconv.Itoa(int(math.Round(f * 100.0))), true
			},
		},
		{
			lazerKey: "AudioOffset", legacyKey: "Offset",
			fromLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil {
					return "", false
				}
				return formatLazerFloat(f), true
			},
			toLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil {
					return "", false
				}
				return strconv.Itoa(int(math.Round(f))), true
			},
		},
		{
			lazerKey: "GameplayCursorSize", legacyKey: "CursorSize",
			fromLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || f <= 0 {
					return "", false
				}
				return formatLazerFloat(f), true
			},
			toLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || f <= 0 {
					return "", false
				}
				return formatLegacyFloat(f), true
			},
		},
		{
			lazerKey: "DisplayStarsMinimum", legacyKey: "DisplayStarsMinimum",
			fromLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || f < 0 {
					return "", false
				}
				return formatLazerFloat(f), true
			},
			toLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || f < 0 {
					return "", false
				}
				return formatLegacyFloat(f), true
			},
		},
		{
			lazerKey: "DisplayStarsMaximum", legacyKey: "DisplayStarsMaximum",
			fromLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || f < 0 {
					return "", false
				}
				if math.Abs(f-10) < 1e-6 {
					return "10.1", true // stable 的 10 表示不设上限，对齐 lazer 10.1
				}
				return formatLazerFloat(f), true
			},
			toLegacy: func(v string) (string, bool) {
				f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil || f < 0 {
					return "", false
				}
				if f >= 10 {
					return "10", true
				}
				return formatLegacyFloat(f), true
			},
		},
		{lazerKey: "DiscordRichPresence", legacyKey: "DiscordRichPresence", fromLegacy: discordFrom, toLegacy: discordTo},
		{lazerKey: "ConfineMouseMode", legacyKey: "ConfineMouse", fromLegacy: confineFrom, toLegacy: confineTo},
		{lazerKey: "ScreenshotFormat", legacyKey: "ScreenshotFormat", fromLegacy: shotFrom, toLegacy: shotTo},
		{lazerKey: "SeasonalBackgroundMode", legacyKey: "SeasonalBackgrounds", fromLegacy: seasonalFrom, toLegacy: seasonalTo},
		{lazerKey: "Ruleset", legacyKey: "LastPlayMode", fromLegacy: rulesetFrom, toLegacy: rulesetTo},
		{lazerKey: "SongSelectSortingMode", legacyKey: "TreeSortMode2", fromLegacy: sortFrom, toLegacy: sortTo},
	}
}()

var legacyByLazer = func() map[string]legacyMapping {
	m := make(map[string]legacyMapping, len(legacyMappings))
	for _, item := range legacyMappings {
		m[item.lazerKey] = item
	}
	return m
}()

var legacyByCfg = func() map[string]legacyMapping {
	m := make(map[string]legacyMapping, len(legacyMappings))
	for _, item := range legacyMappings {
		m[item.legacyKey] = item
	}
	return m
}()

// LegacyIniSupports 报告规范 OsuSetting 键是否在 stable 的 osu!.<user>.cfg 中存在双向映射。
func LegacyIniSupports(lazerKey string) bool {
	_, ok := legacyByLazer[lazerKey]
	return ok
}

// LegacyIniSupportsValue 报告 (键, 规范值) 是否可无损写入 stable 的 osu!.<user>.cfg。
func LegacyIniSupportsValue(lazerKey, lazerVal string) bool {
	m, ok := legacyByLazer[lazerKey]
	if !ok {
		return false
	}
	_, ok = m.toLegacy(lazerVal)
	return ok
}

// CollectFork 按端 Profile 定位并收集该端配置文件的白名单键值。
func CollectFork(dataDir string, source forks.ForkProfile) (map[string]string, bool, error) {
	path, ok := ResolveIniPath(dataDir, source)
	if !ok {
		return nil, false, nil
	}
	if source.Storage == forks.StorageLegacy {
		return CollectLegacyFile(path, source)
	}
	return CollectFile(path, source)
}

// SyncFork 按端 Profile 定位并原子写入白名单键值（S12）。
func SyncFork(source, target forks.ForkProfile, dataDir string, values map[string]string, backups *guard.Backups) (SyncResult, error) {
	path, ok := ResolveIniPath(dataDir, target)
	if !ok {
		return SyncResult{
			Applied: map[string]string{},
			Skipped: []SkipStat{{Reason: "目标端无 game.ini（从未启动过客户端）", Count: 1}},
		}, nil
	}
	if target.Storage == forks.StorageLegacy {
		return SyncLegacyFile(source, target, path, values, backups)
	}
	return SyncFile(source, target, path, values, backups)
}

// CollectLegacyFile 从 stable 的 osu!.<user>.cfg 读取可映射的白名单键并转为规范 OsuSetting 值。
func CollectLegacyFile(path string, source forks.ForkProfile) (map[string]string, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("inisettings: 读 %s: %w", path, err)
	}
	allowed := CollectableKeys(source)
	doc := Parse(data)
	out := map[string]string{}
	for _, l := range doc.Lines() {
		if l.Key == "" {
			continue
		}
		m, ok := legacyByCfg[l.Key]
		if !ok || !allowed[m.lazerKey] {
			continue
		}
		if norm, ok := m.fromLegacy(l.Raw[l.valueStart:l.valueEnd]); ok {
			out[m.lazerKey] = norm
		}
	}
	return out, true, nil
}

// SyncLegacyFile 把规范 OsuSetting 键值翻译并原子写回 stable 的 osu!.<user>.cfg（S12）。
func SyncLegacyFile(source, target forks.ForkProfile, path string, values map[string]string, backups *guard.Backups) (SyncResult, error) {
	res := SyncResult{Applied: map[string]string{}}
	skips := map[string]int{}
	skip := func(reason string) { skips[reason]++ }

	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		res.Skipped = []SkipStat{{Reason: "目标端无 osu!.<user>.cfg（从未启动过客户端）", Count: 1}}
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("inisettings: 读 %s: %w", path, err)
	}

	names := make([]string, 0, len(values))
	for k := range values {
		names = append(names, k)
	}
	sort.Strings(names)
	doc := Parse(data)
	for _, k := range names {
		v := values[k]
		switch {
		case !IsShared(k):
			skip("白名单外键 " + k + "（不同步）")
		case IsUserDisabled(k):
			skip("用户已关闭同步的键 " + k + "（设置页高级项）")
		case IsRedLight(source, k) || IsRedLight(target, k):
			skip("红灯键 " + k + "（S10 硬锁，绝不同步）")
		case isOwn(source, k) || isOwn(target, k):
			skip("端专有键 " + k + "（不同步）")
		default:
			m, ok := legacyByLazer[k]
			if !ok {
				skip("stable 端不支持设置键 " + k)
				continue
			}
			legacyVal, ok := m.toLegacy(v)
			if !ok {
				skip("stable 端不支持该取值: " + k + "=" + v)
				continue
			}
			if cur, exists := doc.Value(m.legacyKey); exists {
				if normCur, ok := m.fromLegacy(cur); ok && normCur == v {
					skip("值一致（幂等跳过）: " + k)
					continue
				}
				doc.SetValue(m.legacyKey, legacyVal)
			} else {
				doc.Append(m.legacyKey, legacyVal)
			}
			res.Applied[k] = v
		}
	}
	if len(res.Applied) == 0 {
		res.Skipped = sortedSkips(skips)
		return res, nil
	}
	backupPath, err := backupBeforeWrite(backups, path)
	if err != nil {
		return res, err
	}
	res.BackupPath = backupPath
	if err := writeFileAtomic(path, doc.Bytes(), 0o644); err != nil {
		return res, fmt.Errorf("inisettings: 原子写 %s: %w", path, err)
	}
	res.Skipped = sortedSkips(skips)
	return res, nil
}

// LegacyRulesetSetting 是 stable osu!.<user>.cfg 与 lazer RealmRulesetSetting 之间
// 可无损互转的规则集设置项（如 mania ScrollSpeed ↔ ManiaSpeed）。
type LegacyRulesetSetting struct {
	RulesetName string
	Variant     int
	Key         string
	Value       string
}

type legacyRulesetMapping struct {
	ruleset    string
	variant    int
	key        string
	legacyKey  string
	fromLegacy func(string) (string, bool)
	toLegacy   func(string) (string, bool)
}

var legacyRulesetMappings = []legacyRulesetMapping{
	{
		ruleset: "mania", variant: 0, key: "ScrollSpeed", legacyKey: "ManiaSpeed",
		fromLegacy: func(v string) (string, bool) {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || f <= 0 {
				return "", false
			}
			return formatLazerFloat(f), true
		},
		toLegacy: func(v string) (string, bool) {
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || f <= 0 {
				return "", false
			}
			return strconv.Itoa(int(math.Round(f))), true
		},
	},
	{
		ruleset: "osu", variant: 0, key: "ShowCursorRipples", legacyKey: "CursorRipple",
		fromLegacy: boolFromLegacy, toLegacy: boolToLegacy,
	},
	{
		ruleset: "osu", variant: 0, key: "SnakingInSliders", legacyKey: "SnakingSliders",
		fromLegacy: boolFromLegacy, toLegacy: boolToLegacy,
	},
}

// LegacyRulesetSettingSupported 报告规则集设置键是否在 stable 侧存在映射。
func LegacyRulesetSettingSupported(ruleset string, variant int, key string) bool {
	for _, m := range legacyRulesetMappings {
		if m.ruleset == ruleset && m.variant == variant && m.key == key {
			return true
		}
	}
	return false
}

// CollectLegacyRulesetSettings 从 stable osu!.<user>.cfg 读取可映射的规则集设置。
func CollectLegacyRulesetSettings(dataDir string) ([]LegacyRulesetSetting, bool, error) {
	path, ok := ResolveLegacyCfgPath(dataDir)
	if !ok {
		return nil, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("inisettings: 读 %s: %w", path, err)
	}
	doc := Parse(data)
	var out []LegacyRulesetSetting
	for _, m := range legacyRulesetMappings {
		raw, exists := doc.Value(m.legacyKey)
		if !exists {
			continue
		}
		if norm, ok := m.fromLegacy(raw); ok {
			out = append(out, LegacyRulesetSetting{
				RulesetName: m.ruleset, Variant: m.variant, Key: m.key, Value: norm,
			})
		}
	}
	return out, true, nil
}

// SyncLegacyRulesetSettings 将规则集设置原子写回 stable osu!.<user>.cfg（S12）。
func SyncLegacyRulesetSettings(dataDir string, items []LegacyRulesetSetting, backups *guard.Backups) (applied []LegacyRulesetSetting, skipped int, backupPath string, err error) {
	if len(items) == 0 {
		return nil, 0, "", nil
	}
	path, ok := ResolveLegacyCfgPath(dataDir)
	if !ok {
		return nil, len(items), "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, "", fmt.Errorf("inisettings: 读 %s: %w", path, err)
	}
	doc := Parse(data)
	for _, it := range items {
		var matched *legacyRulesetMapping
		for i := range legacyRulesetMappings {
			m := &legacyRulesetMappings[i]
			if m.ruleset == it.RulesetName && m.variant == it.Variant && m.key == it.Key {
				matched = m
				break
			}
		}
		if matched == nil {
			skipped++
			continue
		}
		legacyVal, ok := matched.toLegacy(it.Value)
		if !ok {
			skipped++
			continue
		}
		if cur, exists := doc.Value(matched.legacyKey); exists {
			if normCur, ok := matched.fromLegacy(cur); ok && normCur == it.Value {
				skipped++
				continue
			}
			doc.SetValue(matched.legacyKey, legacyVal)
		} else {
			doc.Append(matched.legacyKey, legacyVal)
		}
		applied = append(applied, it)
	}
	if len(applied) == 0 {
		return nil, skipped, "", nil
	}
	backupPath, err = backupBeforeWrite(backups, path)
	if err != nil {
		return nil, skipped, "", err
	}
	if err := writeFileAtomic(path, doc.Bytes(), 0o644); err != nil {
		return nil, skipped, "", fmt.Errorf("inisettings: 原子写 %s: %w", path, err)
	}
	return applied, skipped, backupPath, nil
}
