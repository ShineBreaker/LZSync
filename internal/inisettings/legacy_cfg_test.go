package inisettings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lzsync/internal/forks"
	"lzsync/internal/guard"
)

func TestResolveIniPathForDeltaAndEz2Lazer(t *testing.T) {
	deltaProf, ok := forks.Profile("delta")
	if !ok {
		t.Fatal("delta profile missing")
	}
	deltaDir := t.TempDir()
	devPath := filepath.Join(deltaDir, "game.dev.ini")
	if err := os.WriteFile(devPath, []byte("ShowFpsDisplay = True\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok := ResolveIniPath(deltaDir, deltaProf)
	if !ok || got != devPath {
		t.Fatalf("delta ResolveIniPath = (%q, %v)，期望 (%q, true)", got, ok, devPath)
	}
	// game.ini 优先于 game.dev.ini。
	relPath := filepath.Join(deltaDir, "game.ini")
	if err := os.WriteFile(relPath, []byte("ShowFpsDisplay = False\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok = ResolveIniPath(deltaDir, deltaProf)
	if !ok || got != relPath {
		t.Fatalf("delta game.ini 应优先于 game.dev.ini: got (%q, %v)", got, ok)
	}

	ezProf, ok := forks.Profile("ez2lazer")
	if !ok {
		t.Fatal("ez2lazer profile missing")
	}
	ezDir := t.TempDir()
	ezIni := filepath.Join(ezDir, "Ez2game.ini")
	if err := os.WriteFile(ezIni, []byte("ShowFpsDisplay = True\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, ok = ResolveIniPath(ezDir, ezProf)
	if !ok || got != ezIni {
		t.Fatalf("ez2lazer ResolveIniPath = (%q, %v)，期望 (%q, true)", got, ok, ezIni)
	}
}

func TestLegacyCfgCollectAndSyncRoundTrip(t *testing.T) {
	stableProf, ok := forks.Profile("stable")
	if !ok {
		t.Fatal("stable profile missing")
	}
	lazerProf, _ := forks.Profile("lazer")
	dir := t.TempDir()
	// osu!.cfg 是安装校验文件，绝不应被选中。
	if err := os.WriteFile(filepath.Join(dir, "osu!.cfg"), []byte("_ReleaseStream = Stable40\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "osu!.tester.cfg")
	raw := strings.Join([]string{
		"# tester's osu! config",
		"Username = tester",
		"Password = super-secret-password",
		"DimLevel = 80",
		"Offset = 6",
		"CursorSize = 1.25",
		"FpsCounter = 1",
		"IgnoreBeatmapSamples = 0",
		"IgnoreBeatmapSkins = 1",
		"DiscordRichPresence = 1",
		"ConfineMouse = Always",
		"LastPlayMode = OsuMania",
		"TreeSortMode2 = Date",
		"DisplayStarsMaximum = 10",
		"ManiaSpeed = 24",
		"CursorRipple = 0",
		"SnakingSliders = 1",
	}, "\r\n") + "\r\n"
	if err := os.WriteFile(cfgPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	vals, found, err := CollectFork(dir, stableProf)
	if err != nil || !found {
		t.Fatalf("CollectFork(stable) = found:%v err:%v", found, err)
	}
	// 红灯凭据绝不进入快照。
	for _, secret := range []string{"Username", "Password", "Token"} {
		if _, hit := vals[secret]; hit {
			t.Errorf("红灯键 %q 不应被收集", secret)
		}
	}
	checks := map[string]string{
		"DimLevel":              "0.8",
		"AudioOffset":           "6.0",
		"GameplayCursorSize":    "1.25",
		"ShowFpsDisplay":        "True",
		"BeatmapHitsounds":      "True",
		"BeatmapSkins":          "False",
		"DiscordRichPresence":   "Full",
		"ConfineMouseMode":      "Always",
		"Ruleset":               "mania",
		"SongSelectSortingMode": "DateAdded",
		"DisplayStarsMaximum":   "10.1",
	}
	for k, want := range checks {
		if vals[k] != want {
			t.Errorf("CollectFork[%s] = %q，期望 %q", k, vals[k], want)
		}
	}

	// 同步写回：测试值转换、保留注释/CRLF/密码、跳过 stable 不支持的取值（DuringGameplay）。
	backups, err := guard.OpenBackups(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res, err := SyncFork(lazerProf, stableProf, dir, map[string]string{
		"DimLevel":              "0.9",
		"AudioOffset":           "-4.0",
		"BeatmapSkins":          "True",           // IgnoreBeatmapSkins 1 → 0
		"ShowFpsDisplay":        "False",          // FpsCounter 1 → 0
		"ConfineMouseMode":      "DuringGameplay", // stable 不支持，应跳过不写
		"BlurLevel":             "0.5",            // lazer 独有，应跳过
		"SongSelectSortingMode": "Difficulty",
	}, backups)
	if err != nil {
		t.Fatalf("SyncFork(stable): %v", err)
	}
	if res.BackupPath == "" {
		t.Fatal("写回前应生成备份（S12）")
	}
	if res.Applied["DimLevel"] != "0.9" || res.Applied["BeatmapSkins"] != "True" || res.Applied["ShowFpsDisplay"] != "False" {
		t.Fatalf("Applied = %+v", res.Applied)
	}
	if _, bad := res.Applied["ConfineMouseMode"]; bad {
		t.Error("stable 不支持的 ConfineMouseMode=DuringGameplay 不应写入")
	}
	afterBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	after := string(afterBytes)
	if !strings.Contains(after, "# tester's osu! config\r\n") {
		t.Error("# 注释与 CRLF 应原样保留")
	}
	if !strings.Contains(after, "Password = super-secret-password\r\n") {
		t.Error("Password 红灯行应原样保留")
	}
	doc := Parse(afterBytes)
	wantAfter := map[string]string{
		"DimLevel":           "90",
		"Offset":             "-4",
		"IgnoreBeatmapSkins": "0",
		"FpsCounter":         "0",
		"ConfineMouse":       "Always",
		"TreeSortMode2":      "Difficulty",
	}
	for k, want := range wantAfter {
		if got, ok := doc.Value(k); !ok || got != want {
			t.Errorf("写回后 %s = (%q, %v)，期望 %q", k, got, ok, want)
		}
	}

	// 规则集设置收集与写回（ManiaSpeed ↔ mania ScrollSpeed 等）。
	rs, ok, err := CollectLegacyRulesetSettings(dir)
	if err != nil || !ok || len(rs) != 3 {
		t.Fatalf("CollectLegacyRulesetSettings = (%+v, %v, %v)", rs, ok, err)
	}
	appliedRS, _, bp2, err := SyncLegacyRulesetSettings(dir, []LegacyRulesetSetting{
		{RulesetName: "mania", Variant: 0, Key: "ScrollSpeed", Value: "22.0"},
		{RulesetName: "osu", Variant: 0, Key: "ShowCursorRipples", Value: "True"},
	}, backups)
	if err != nil || len(appliedRS) != 2 || bp2 == "" {
		t.Fatalf("SyncLegacyRulesetSettings = (%+v, bp=%q, err=%v)", appliedRS, bp2, err)
	}
	doc2 := Parse(mustReadFile(t, cfgPath))
	if v, _ := doc2.Value("ManiaSpeed"); v != "22" {
		t.Errorf("ManiaSpeed = %q，期望 22", v)
	}
	if v, _ := doc2.Value("CursorRipple"); v != "1" {
		t.Errorf("CursorRipple = %q，期望 1", v)
	}
}

func mustReadFile(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
