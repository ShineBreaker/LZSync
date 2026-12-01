package forks

import "testing"

// 数据断言全部锚定调研摘录：fork-comparison §1.1（目录/文件名/版本矩阵）、
// fork-delta §1–§3、fork-ez2lazer §1–§2、fork-g0v0 §1–§3。

func TestAllRegistersAllForks(t *testing.T) {
	all := All()
	if len(all) != 5 {
		t.Fatalf("All() 返回 %d 份 Profile，期望 5（四端 realm + stable）", len(all))
	}
	seenID := map[string]bool{}
	seenDir := map[string]bool{}
	for _, p := range all {
		if seenID[p.ID] {
			t.Errorf("Profile ID 重复: %s", p.ID)
		}
		if p.DataDirName != "" {
			if seenDir[p.DataDirName] {
				t.Errorf("DataDirName 重复: %s", p.DataDirName)
			}
			seenDir[p.DataDirName] = true
		}
		seenID[p.ID] = true
		// realm 族断言只对 realm 端（stable 无库：DecodeVersion 恒 nil、
		// DataDirName 恒空，stable-legacy §0）。
		if p.Storage == StorageRealm && p.DecodeVersion == nil {
			t.Errorf("%s: DecodeVersion 为 nil", p.ID)
		}
		if p.ServerRealm == "" {
			t.Errorf("%s: ServerRealm 为空", p.ID)
		}
		if len(p.IniKeys.Locked) == 0 {
			t.Errorf("%s: IniKeys.Locked 为空（S10 红灯键缺失）", p.ID)
		}
	}
	for _, id := range []string{"lazer", "delta", "ez2lazer", "g0v0", "stable"} {
		if !seenID[id] {
			t.Errorf("缺少端 Profile: %s", id)
		}
	}
	// 拷贝语义：改写 All() 结果不得影响注册表。
	all[0].DataDirName = "tampered"
	if again := All(); again[0].DataDirName == "tampered" {
		t.Error("All() 返回了注册表本体，改写外泄")
	}
}

// TestStableProfile 是 stable 端（legacy 文件系统载体）的静态差异断言
// （stable-legacy §0/§4/§5）。
func TestStableProfile(t *testing.T) {
	p, ok := Profile("stable")
	if !ok {
		t.Fatal(`Profile("stable") 不存在`)
	}
	if p.Storage != StorageLegacy {
		t.Errorf("Storage = %d，期望 StorageLegacy", p.Storage)
	}
	if p.DataDirName != "" || p.RealmFilePat != "" || p.DiskVersion != 0 {
		t.Errorf("realm 族字段应为零值: DataDirName=%q RealmFilePat=%q DiskVersion=%d",
			p.DataDirName, p.RealmFilePat, p.DiskVersion)
	}
	if p.ServerRealm != "ppy" {
		t.Errorf("ServerRealm = %q，期望 ppy（stable 连官方服，S8 同域）", p.ServerRealm)
	}
	// wine 进程名带 .exe；与 lazer 的 "osu!" 精确匹配消歧（§5）。
	if len(p.ProcessNames) != 1 || p.ProcessNames[0] != "osu!.exe" {
		t.Errorf("ProcessNames = %v，期望 [osu!.exe]", p.ProcessNames)
	}
}

func TestProfileLookup(t *testing.T) {
	for _, id := range []string{"lazer", "delta", "ez2lazer", "g0v0"} {
		if _, ok := Profile(id); !ok {
			t.Errorf("Profile(%q) 不存在", id)
		}
	}
	if _, ok := Profile("nope"); ok {
		t.Error(`Profile("nope") 不应存在`)
	}
}

func TestProfileStaticData(t *testing.T) {
	tests := []struct {
		id            string
		dataDir       string
		realmPat      string
		processes     []string
		serverRealm   string
		diskVersion   uint64
		extTableCount int
		extColCount   int
		ownRulesets   []string
		ownIniKeys    []string
	}{
		{
			id: "lazer", dataDir: "osu", realmPat: "client.realm",
			processes: []string{"osu!", "osu"}, serverRealm: "ppy", diskVersion: 52,
			extTableCount: 0, extColCount: 0,
		},
		{
			id: "delta", dataDir: "deltalazer", realmPat: "client.realm",
			// 进程名未记录（fork-comparison U13），名单留空由用户扩展（§6.4）。
			processes: nil, serverRealm: "ppy", diskVersion: 51,
			extTableCount: 0, extColCount: 0,
			ownIniKeys: []string{
				"MenuCursorFromSkin", "MenuCursorFromSkinConfirmed", "MenuCursorFromSkinSize",
				"MenuCursorTrail", "MenuCursorScaleX", "MenuCursorScaleY",
			},
		},
		{
			id: "ez2lazer", dataDir: "osu-Ez2Lazer", realmPat: "client_<diskVersion>.realm",
			processes: []string{"Ez2Lazer", "Ez2osu!"}, serverRealm: "ppy", diskVersion: 52012,
			extTableCount: 4, extColCount: 7,
			ownRulesets: []string{"bms"},
		},
		{
			id: "g0v0", dataDir: "g0v0", realmPat: "client.realm",
			processes: []string{"g0v0!"}, serverRealm: "g0v0.top", diskVersion: 52,
			extTableCount: 0, extColCount: 0,
			ownIniKeys: []string{
				"UseRulesetSkins", "RulesetSkins", "UseV2ResultsScreen",
				"ToriiLegacyFooterUseSkin", "ToriiLegacySongSelectFooter", "ToriiStableResults",
				"ToriiLegacyFont", "UnslantedSongSelectUI", "CustomApiUrl",
				"DisableAutomaticUpdates", "HitsoundVolume",
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			p, ok := Profile(tc.id)
			if !ok {
				t.Fatalf("Profile(%q) 缺失", tc.id)
			}
			if p.DataDirName != tc.dataDir {
				t.Errorf("DataDirName = %q, 期望 %q", p.DataDirName, tc.dataDir)
			}
			if p.RealmFilePat != tc.realmPat {
				t.Errorf("RealmFilePat = %q, 期望 %q", p.RealmFilePat, tc.realmPat)
			}
			if len(p.ProcessNames) != len(tc.processes) {
				t.Errorf("ProcessNames = %v, 期望 %v", p.ProcessNames, tc.processes)
			} else {
				for i, want := range tc.processes {
					if p.ProcessNames[i] != want {
						t.Errorf("ProcessNames[%d] = %q, 期望 %q", i, p.ProcessNames[i], want)
					}
				}
			}
			if p.ServerRealm != tc.serverRealm {
				t.Errorf("ServerRealm = %q, 期望 %q", p.ServerRealm, tc.serverRealm)
			}
			if p.DiskVersion != tc.diskVersion {
				t.Errorf("DiskVersion = %d, 期望 %d", p.DiskVersion, tc.diskVersion)
			}
			if len(p.ExtTables) != tc.extTableCount {
				t.Errorf("ExtTables 数 = %d, 期望 %d（%v）", len(p.ExtTables), tc.extTableCount, p.ExtTables)
			}
			if got := extColumnCount(p); got != tc.extColCount {
				t.Errorf("ExtColumns 总列数 = %d, 期望 %d", got, tc.extColCount)
			}
			if !equalStrings(p.OwnRulesets, tc.ownRulesets) {
				t.Errorf("OwnRulesets = %v, 期望 %v", p.OwnRulesets, tc.ownRulesets)
			}
			if !equalStrings(p.IniKeys.Own, tc.ownIniKeys) {
				t.Errorf("IniKeys.Own = %v, 期望 %v", p.IniKeys.Own, tc.ownIniKeys)
			}
		})
	}
}

// TestEzStructureData Ez（ez 12）的 4 张专有表与 7 个追加列逐名核对
// （fork-ez2lazer §2.9 真机结构快照）。
func TestEzStructureData(t *testing.T) {
	p, _ := Profile("ez2lazer")
	wantTables := []string{
		"EzAnalysisState", "EzBeatmapSkillValue", "EzBeatmapChartSkillInfo", "EzChartDan",
	}
	if !equalStrings(p.ExtTables, wantTables) {
		t.Errorf("ExtTables = %v, 期望 %v", p.ExtTables, wantTables)
	}
	wantCols := map[string][]string{
		"Beatmap":    {"PerformancePoints", "HasVideo", "HasStoryboard"},
		"Score":      {"JudgeMode", "HealthMode"},
		"BeatmapSet": {"ExternalContentRoot", "HostingKind"},
	}
	if len(p.ExtColumns) != len(wantCols) {
		t.Fatalf("ExtColumns 表数 = %d, 期望 %d", len(p.ExtColumns), len(wantCols))
	}
	for table, cols := range wantCols {
		if !equalStrings(p.ExtColumns[table], cols) {
			t.Errorf("ExtColumns[%s] = %v, 期望 %v", table, p.ExtColumns[table], cols)
		}
	}
}

// TestDecodeVersion Ez 版本编解码（52011 = 52×1000+11）与三端恒等解码，
// 表驱动覆盖四端识别的版本面（fork-ez2lazer §2.1）。
func TestDecodeVersion(t *testing.T) {
	ez, _ := Profile("ez2lazer")
	lazer, _ := Profile("lazer")
	tests := []struct {
		name     string
		decode   func(uint64) (int, int)
		in       uint64
		upstream int
		forkRev  int
	}{
		{"ez/52011", ez.DecodeVersion, 52011, 52, 11},
		{"ez/51011", ez.DecodeVersion, 51011, 51, 11},
		{"ez/52019", ez.DecodeVersion, 52019, 52, 19},
		{"ez/1000边界", ez.DecodeVersion, 1000, 1, 0},
		{"ez/999纯上游", ez.DecodeVersion, 999, 999, 0},
		{"ez/52纯上游", ez.DecodeVersion, 52, 52, 0},
		{"lazer/52", lazer.DecodeVersion, 52, 52, 0},
		{"lazer/51", lazer.DecodeVersion, 51, 51, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			up, rev := tc.decode(tc.in)
			if up != tc.upstream || rev != tc.forkRev {
				t.Errorf("decode(%d) = (%d, %d), 期望 (%d, %d)", tc.in, up, rev, tc.upstream, tc.forkRev)
			}
		})
	}
	if got := EncodeEzVersion(52, 11); got != 52011 {
		t.Errorf("EncodeEzVersion(52, 11) = %d, 期望 52011", got)
	}
	if up, rev := ez.DecodeVersion(EncodeEzVersion(53, 12)); up != 53 || rev != 12 {
		t.Errorf("编解码往返失败: got (%d, %d), 期望 (53, 12)", up, rev)
	}
}

// TestCompatFilterData §5.4 目标端兼容过滤的规则数据逐项核对（§4.3：
// fork 专属知识只进 Profile；内核 collect/deploy 依此判定）。
func TestCompatFilterData(t *testing.T) {
	ez, ok := Profile("ez2lazer")
	if !ok {
		t.Fatal("ez2lazer Profile 缺失")
	}
	// Ez 专有皮肤指纹（D21：EZRealmSync IsEzOnlySkin 的 GUID 之一 +
	// ez 12 真机库另两个内置 Protected 皮肤 Guid，fork-ez2lazer §2.9）。
	wantOwn := []string{"fc372386381d4f8e897ac1d89ef39f9c", "1e70839cc0d84dbfb7470c08c89d412b", "fc372386381d4f8e897ac1d89ef39f2c"}
	if len(ez.OwnSkins) != len(wantOwn) {
		t.Fatalf("ez OwnSkins = %+v，期望 %d 条", ez.OwnSkins, len(wantOwn))
	}
	for i, g := range wantOwn {
		if ez.OwnSkins[i].Guid != g {
			t.Errorf("ez OwnSkins[%d].Guid = %s，期望 %s", i, ez.OwnSkins[i].Guid, g)
		}
	}
	// 外部托管集 Hash 前缀（D5，fork-ez2lazer §5.1）。
	if ez.ExtSetHashPrefix != "ext:set:" {
		t.Errorf("ez ExtSetHashPrefix = %q, 期望 ext:set:", ez.ExtSetHashPrefix)
	}
	// 判定档列（R7：JudgeMode/HealthMode ≠ 0 官方重算会错）。
	if !equalStrings(ez.ScoreJudgeColumns, []string{"JudgeMode", "HealthMode"}) {
		t.Errorf("ez ScoreJudgeColumns = %v", ez.ScoreJudgeColumns)
	}
	// g0v0 市场规则集 OnlineID 下界（D8，fork-g0v0 §2.1）。
	g0, _ := Profile("g0v0")
	if g0.MarketRulesetMinOnlineID != 10 {
		t.Errorf("g0v0 MarketRulesetMinOnlineID = %d, 期望 10", g0.MarketRulesetMinOnlineID)
	}
	if g0.ServerRealm != "g0v0.top" {
		t.Errorf("g0v0 ServerRealm = %q，期望 g0v0.top（账号/成绩 id）", g0.ServerRealm)
	}
	if g0.BeatmapRealm() != "ppy" {
		t.Errorf("g0v0 BeatmapRealm = %q，期望 ppy（谱面 id 镜像官方，排行榜依赖它）", g0.BeatmapRealm())
	}
	lazerProfile, _ := Profile("lazer")
	if lazerProfile.BeatmapRealm() != "ppy" {
		t.Errorf("lazer BeatmapRealm = %q，期望 ppy", lazerProfile.BeatmapRealm())
	}
	// 谱面 id 清零只发生在 BeatmapRealm 不同的两端之间。目前注册的端
	// 谱面域都是 ppy（g0v0 镜像官方谱面 id）；lazer/delta/ez/stable 的
	// 账号域也是 ppy，彼此同步本来就不会清谱面 id。
	for _, id := range []string{"lazer", "delta", "ez2lazer", "stable", "g0v0"} {
		p, _ := Profile(id)
		if p.BeatmapRealm() != "ppy" {
			t.Errorf("%s BeatmapRealm = %q，期望 ppy", id, p.BeatmapRealm())
		}
	}
	for _, id := range []string{"lazer", "delta", "ez2lazer", "stable"} {
		p, _ := Profile(id)
		if p.ServerRealm != p.BeatmapRealm() {
			t.Errorf("%s 账号域 %q 与谱面域 %q 不应分裂（不是独立私服谱面库）", id, p.ServerRealm, p.BeatmapRealm())
		}
	}
	for _, p := range []ForkProfile{ez, g0} {
		if p.MarketRulesetMinOnlineID != 0 && len(p.OwnRulesets) > 0 {
			// 不构成错误（两种机制可并存），仅提示数据面一致性。
			t.Logf("%s 同时声明 OwnRulesets 与 MarketRulesetMinOnlineID", p.ID)
		}
	}
	// 四端 mod/HitResult 名录：四端同基线（fork-comparison C11/D7），非空。
	for _, id := range []string{"lazer", "delta", "ez2lazer", "g0v0"} {
		p, _ := Profile(id)
		if len(p.ModAcronyms) == 0 || len(p.StatisticsKeys) == 0 {
			t.Errorf("%s 的 ModAcronyms/StatisticsKeys 不应为空", id)
		}
	}
	// mod 名录 = shared 29（fork-comparison D7 原文）+ 摘录列出的规则集专属
	// 22 + 真机取样 3（TC/TR/GR，2026-12-01 lazer 库成绩）；Statistics 键 =
	// 真机取样全集 18 键（2026-12-01 lazer 库 1074 条成绩）。
	lazer, _ := Profile("lazer")
	if n := len(lazer.ModAcronyms); n != 54 {
		t.Errorf("官方 mod 名录 %d 项, 期望 54（29 shared + 22 规则集专属 + 3 真机取样）", n)
	}
	if n := len(lazer.StatisticsKeys); n != 18 {
		t.Errorf("官方 Statistics 键名录 %d 项, 期望 18（真机取样全集）", n)
	}
	// 键形抽查：fixture 已用的 snake_case 键 + 真机成绩里 998/1074 条都带的
	// 四键必须在名录内（D7 过滤基准——缺了即静默滤掉真实数据）。
	mustKey := map[string]bool{}
	for _, k := range lazer.StatisticsKeys {
		mustKey[k] = true
	}
	for _, k := range []string{"great", "ok", "miss", "legacy_combo_increase",
		"ignore_hit", "ignore_miss", "good", "perfect"} {
		if !mustKey[k] {
			t.Errorf("StatisticsKeys 缺官方键 %q", k)
		}
	}
	if mustKey["ignore"] {
		t.Error("StatisticsKeys 不应再含旧枚举键 ignore（2026 客户端已拆为 ignore_hit/ignore_miss，真机 0 命中）")
	}
	// 名录无重复。
	seen := map[string]bool{}
	for _, a := range lazer.ModAcronyms {
		if seen[a] {
			t.Errorf("ModAcronyms 重复 %q", a)
		}
		seen[a] = true
	}
	seen = map[string]bool{}
	for _, k := range lazer.StatisticsKeys {
		if seen[k] {
			t.Errorf("StatisticsKeys 重复 %q", k)
		}
		seen[k] = true
	}
}

func extColumnCount(p ForkProfile) int {
	n := 0
	for _, cols := range p.ExtColumns {
		n += len(cols)
	}
	return n
}

func equalStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
