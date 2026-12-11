package collect

// 集成测试（design §8.2-5 全链往返的收集半边 + M1 验收 5）：internal/fixture
// 造官方 lazer 库 → Runner.Collect → 临时 hub.db 断言 presence / 版本链
//（HB1）/ 收仓产物（HB4）与幂等；守卫拦截（S5）；Ez 外部托管跳过。
// librealm 缺失时显式 SKIP（§8.1「不得静默绿」）。

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"lzsync/internal/filestore"
	"lzsync/internal/fixture"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/realmc"
)

// harness 聚合一次收集集成测试的全部依赖（临时 hub.db + 仓 + 守卫）。
type harness struct {
	t      *testing.T
	hubDir string
	hub    *hub.Store
	engine *filestore.Engine
	runner *Runner
}

// newHarness 聚合一次收集集成测试的全部依赖（临时 hub.db + 仓 + 守卫）。
// processNames 为 nil 时守卫不扫描进程（hermetic：业务用例不吃宿主机进程
// 现场——开着对应 fork 的游戏时不该被拦）；拦截用例自带名单。
func newHarness(t *testing.T, processNames []string) *harness {
	t.Helper()
	if _, err := realmc.Load(); err != nil {
		t.Skipf("realm-core 库不可用，跳过收集集成测试（§8.1 显式 SKIP）: %v", err)
	}
	g := guard.NewNoScanGuard()
	if processNames != nil {
		g = guard.NewGuard(processNames)
	}
	dir := t.TempDir()
	h, err := hub.Open(filepath.Join(dir, "hub.db"))
	if err != nil {
		t.Fatalf("hub.Open: %v", err)
	}
	t.Cleanup(func() { h.Close() })
	store, err := filestore.Open(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatalf("filestore.Open: %v", err)
	}
	snaps, err := forks.OpenSnapshotStore(filepath.Join(dir, "snapshots"))
	if err != nil {
		t.Fatalf("forks.OpenSnapshotStore: %v", err)
	}
	engine := filestore.NewEngine(store)
	return &harness{
		t:      t,
		hubDir: dir,
		hub:    h,
		engine: engine,
		runner: NewRunner(Deps{Hub: h, Files: engine, Snapshots: snaps, Guard: g}),
	}
}

// presenceCount 直查 hub presence 行数（快照断言的最小口径）。
func (h *harness) presenceCount(forkID string, kind hub.EntityKind) int {
	h.t.Helper()
	var n int
	if err := h.hub.DB().QueryRow(
		`SELECT count(*) FROM presence WHERE fork_id=? AND kind=?`, forkID, kind).Scan(&n); err != nil {
		h.t.Fatalf("presence 计数: %v", err)
	}
	return n
}

// supersededOf 读谱面集行的版本链指针（NULL 返回空串）。
func (h *harness) supersededOf(hash string) string {
	h.t.Helper()
	var next sql.NullString
	if err := h.hub.DB().QueryRow(
		`SELECT superseded_by FROM beatmap_set WHERE content_hash=?`, hash).Scan(&next); err != nil {
		h.t.Fatalf("读 %s 的 superseded_by: %v", hash, err)
	}
	return next.String
}

// officialSeed 构造官方 lazer 种子：2 收藏夹 + 2 个同 OnlineID 不同 Hash
// 的谱面集（版本链夹具，HB1）+ 3 个实体文件（含 1 个跨集共享哈希）。
func officialSeed(hashes map[string]string) fixture.Seed {
	return fixture.Seed{
		Collections: []hub.Collection{
			{Name: "favorites"},
			{Name: "tech maps"},
		},
		BeatmapSets: []hub.BeatmapSet{
			{
				Hash:      hashes["set1"],
				OnlineID:  5,
				StatusInt: 4,
				Files:     []hub.NamedFile{{Hash: hashes["audio1"], Filename: "audio.mp3"}},
			},
			{
				Hash:      hashes["set2"],
				OnlineID:  5, // 同谱面新版本（§4.2 强键配对夹具）
				StatusInt: 4,
				Files: []hub.NamedFile{
					{Hash: hashes["audio1"], Filename: "audio.mp3"}, // 跨集共享 blob
					{Hash: hashes["audio2"], Filename: "audio2.mp3"},
				},
			},
		},
		Files: map[string][]byte{
			hashes["audio1"]: []byte("shared-audio-bytes"),
			hashes["audio2"]: []byte("second-audio-bytes"),
		},
	}
}

func sha256Fixture(t *testing.T, content string) string {
	t.Helper()
	// fixture 要求 Files 键 = SHA-256(值)（§8.2-3 内容寻址自洽）；同款算法现场算。
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func TestCollectOfficialLibraryIntoHub(t *testing.T) {
	hashes := map[string]string{
		"set1":   sha256Fixture(t, "beatmaps-set-v1-concat"),
		"set2":   sha256Fixture(t, "beatmaps-set-v2-concat"),
		"audio1": sha256Fixture(t, "shared-audio-bytes"),
		"audio2": sha256Fixture(t, "second-audio-bytes"),
	}
	dataDir := t.TempDir() // fixture 要求 DataDir 已存在（realm 建伴生 .lock 不建父目录）
	ref, err := fixture.Build(context.Background(), fixture.Spec{
		ForkID:        fixture.ForkLazer,
		SchemaVersion: fixture.VersionLazer,
		DataDir:       dataDir,
		Seed:          officialSeed(hashes),
	})
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}

	h := newHarness(t, nil) // 空名单守卫恒放行
	report, err := h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	// 实体入仓计数。
	if got := report.Entities[hub.KindCollection]; got != 2 {
		t.Errorf("收藏入仓 = %d，期望 2", got)
	}
	if got := report.Entities[hub.KindBeatmapSet]; got != 2 {
		t.Errorf("谱面集入仓 = %d，期望 2", got)
	}

	// presence：fork × 内容键快照完整落库。
	if got := h.presenceCount("lazer", hub.KindCollection); got != 2 {
		t.Errorf("presence(collection) = %d，期望 2", got)
	}
	if got := h.presenceCount("lazer", hub.KindBeatmapSet); got != 2 {
		t.Errorf("presence(beatmap_set) = %d，期望 2", got)
	}

	// canonical：收藏按内容键可读回。
	if _, origin, ok, err := h.hub.LoadCollection(context.Background(), "favorites"); err != nil || !ok {
		t.Errorf("LoadCollection(favorites) = ok=%v err=%v，期望命中", ok, err)
	} else if origin.Fork != "lazer" {
		t.Errorf("收藏 origin_fork = %q，期望 lazer（HB3）", origin.Fork)
	}

	// 版本链（HB1）：同 OnlineID 两版本 → 恰一向另一的链指针，链尾唯一。
	l1, l2 := h.supersededOf(hashes["set1"]), h.supersededOf(hashes["set2"])
	switch {
	case l1 == hashes["set2"] && l2 == "":
	case l2 == hashes["set1"] && l1 == "":
	default:
		t.Fatalf("版本链失配：set1→%q set2→%q，期望恰一向另一", l1, l2)
	}
	current, err := h.hub.CurrentBeatmapSets(context.Background())
	if err != nil {
		t.Fatalf("CurrentBeatmapSets: %v", err)
	}
	if len(current) != 1 {
		t.Errorf("当前版本集合 = %d 个，期望 1（HB1：只认链尾）", len(current))
	}

	// 收仓产物（HB4）：files/ 下全部实体 → 仓内副本 + 原位链接。
	if got := report.FilesAdopted; got != 2 {
		t.Errorf("收仓成功数 = %d，期望 2", got)
	}
	for _, hash := range []string{hashes["audio1"], hashes["audio2"]} {
		gameFile := filepath.Join(dataDir, "files", hash[:1], hash[:2], hash)
		info, err := os.Lstat(gameFile)
		if err != nil {
			t.Fatalf("Lstat 游戏侧文件 %s: %v", gameFile, err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("游戏侧 %s 收仓后应呈符号链接形态，实际 mode=%v", hash, info.Mode())
			continue
		}
		target, err := os.Readlink(gameFile)
		if err != nil {
			t.Fatalf("Readlink %s: %v", gameFile, err)
		}
		if want := h.engine.Store.Path(hash); target != want {
			t.Errorf("链接目标 = %q，期望仓内路径 %q", target, want)
		}
		if err := h.engine.Store.Verify(hash); err != nil {
			t.Errorf("仓副本校验 %s: %v", hash, err)
		}
	}
	if got := report.AdoptModeCounts[filestore.LinkSymlink]; got != 2 {
		t.Errorf("符号链接形态计数 = %d，期望 2（Linux 无特权）", got)
	}

	// 结构档案顺手采集（同版本只留首份，§4.3）。
	if _, err := os.Stat(filepath.Join(h.hubDir, "snapshots", "lazer-52.json")); err != nil {
		t.Errorf("结构档案未落盘: %v", err)
	}

	// 幂等重跑：快照重写一致、链接文件不再被收仓（§3.3）。
	report2, err := h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("二次 Collect: %v", err)
	}
	if got := h.presenceCount("lazer", hub.KindBeatmapSet); got != 2 {
		t.Errorf("二次收集后 presence(beatmap_set) = %d，期望仍 2", got)
	}
	if got := report2.FilesAdopted; got != 0 {
		t.Errorf("二次收仓成功数 = %d，期望 0（链接跳过）", got)
	}
	if got := report2.FilesSkipped; got != 2 {
		t.Errorf("二次收仓跳过数 = %d，期望 2（既有链接）", got)
	}
	// 无消失键 → 无 tombstone（HB2 前置）。
	var tombs int
	if err := h.hub.DB().QueryRow(`SELECT count(*) FROM tombstone`).Scan(&tombs); err != nil {
		t.Fatalf("tombstone 计数: %v", err)
	}
	if tombs != 0 {
		t.Errorf("无删除场景 tombstone = %d，期望 0", tombs)
	}
}

func TestCollectBlockedByGuard(t *testing.T) {
	// 逐端守卫（§0-B1/G3）无注入点用例：名单内进程 = 测试进程自身
	//（S5 最小可复现占用夹具），经未注册 fork 回落全名单的路径拦截。
	// 已知 fork 的逐端名单命中（伪造 argv[0] 进程）会与并行跑的其他包
	// 的真实收集互相污染，不可在测试里造——profile 名单命中路径由
	// guard 包单测（TestEnsureClearForkPerForkNames 的回落分支）覆盖。
	self := filepath.Base(os.Args[0])
	h := newHarness(t, []string{self})
	ref := forks.LibraryRef{ForkID: "unlisted-fork", RealmPath: "whatever.realm", DataDir: t.TempDir()}
	_, err := h.runner.Collect(context.Background(), ref, nil)
	if !errors.Is(err, guard.ErrGameRunning) {
		t.Fatalf("Collect(未注册 fork) = %v，期望 guard.ErrGameRunning", err)
	}
	// 守卫在投影前拦截：hub 无任何该 fork 快照（HB2：部分收集不落库）。
	if got := h.presenceCount("unlisted-fork", hub.KindCollection); got != 0 {
		t.Errorf("拦截后 presence = %d，期望 0", got)
	}
	// 逐端语义（§0-B1）：同一个运行中的测试进程不拦别的端——delta 的
	// ProcessNames 未记录（nil 名单恒放行）。RealmPath 给目录路径使开库
	// 必然失败，断言失败不是守卫拦截。
	_, err = h.runner.Collect(context.Background(),
		forks.LibraryRef{ForkID: "delta", RealmPath: t.TempDir(), DataDir: t.TempDir()}, nil)
	if errors.Is(err, guard.ErrGameRunning) {
		t.Fatalf("Collect(delta) = %v，期望非守卫错误（名单外进程不拦 delta）", err)
	}
	if err == nil {
		t.Fatal("Collect(delta 目录路径) 应失败")
	}
}

func TestCollectSkipsEzExternalSets(t *testing.T) {
	root := filepath.Join(t.TempDir(), "extroot")
	hashes := map[string]string{
		"set1":  sha256Fixture(t, "ez-local-set-concat"),
		"file1": sha256Fixture(t, "ez-local-bytes"),
	}
	seed := fixture.Seed{
		BeatmapSets: []hub.BeatmapSet{
			{Hash: hashes["set1"], OnlineID: 7, StatusInt: 1,
				Files: []hub.NamedFile{{Hash: hashes["file1"], Filename: "a.mp3"}}},
		},
		Files: map[string][]byte{hashes["file1"]: []byte("ez-local-bytes")},
		// 外部托管集（fork-ez2lazer §5.1：ext:set: 编码 Hash，投放/收集双向排除）。
		ExternalSets: []fixture.ExternalSetSpec{{OnlineID: 9, ContentRoot: root}},
	}
	ref, err := fixture.Build(context.Background(), fixture.Spec{
		ForkID:        fixture.ForkEz2Lazer,
		SchemaVersion: fixture.VersionEzDisk,
		DataDir:       t.TempDir(),
		Seed:          seed,
	})
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}

	h := newHarness(t, nil)
	report, err := h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	found := false
	for _, s := range report.Skips {
		if s.Reason == skipExternalSet {
			if s.Count != 1 {
				t.Errorf("外部托管跳过计数 = %d，期望 1", s.Count)
			}
			found = true
		}
	}
	if !found {
		t.Errorf("Skips = %+v，期望含「Ez 外部托管谱面集」", report.Skips)
	}
	if got := report.Entities[hub.KindBeatmapSet]; got != 1 {
		t.Errorf("谱面集入仓 = %d，期望 1（外部集被跳过）", got)
	}
	if got := h.presenceCount("ez2lazer", hub.KindBeatmapSet); got != 1 {
		t.Errorf("presence(beatmap_set) = %d，期望 1", got)
	}
}

// guidNorm 归一化 Guid 比较（播种夹具带连字符、投影读回 32 位 hex）。
func guidNorm(s string) string {
	return strings.ToLower(strings.ReplaceAll(s, "-", ""))
}

// skipCount 从报告取某原因的跳过计数（不存在返回 -1，便于区分「零次」与
// 「未出现」）。
func skipCount(report Report, reason string) int {
	for _, s := range report.Skips {
		if s.Reason == reason {
			return s.Count
		}
	}
	return -1
}

// TestCollectM3SettingsEntities M3 设置类投影验收（§5.1-M3）：键位
// （null 键段保真 + mania 多变体）、规则集设置（含 fork 专有键——全收，
// hub 保留原文）、ModPreset（Ruleset 关系投影为 ShortName；软删行跳过
// 计数）逐字段断言；bms 行装配进 Ez 库（ExtraRulesets 先例）。
func TestCollectM3SettingsEntities(t *testing.T) {
	seed, err := fixture.SettingsSeed()
	if err != nil {
		t.Fatalf("SettingsSeed: %v", err)
	}
	// bms Ruleset 行（bms 预设/设置/键位行随 SettingsSeed 装配）。
	seed.ExtraRulesets = []fixture.SeedRuleset{{
		ShortName:         "bms",
		OnlineID:          -1,
		Name:              "Beatmap Spectrum",
		InstantiationInfo: "osu.Game.Rulesets.BMS.BMSRuleset, osu.Game.Rulesets.BMS",
	}}
	dataDir := t.TempDir()
	ref, err := fixture.Build(context.Background(), fixture.Spec{
		ForkID: fixture.ForkEz2Lazer, SchemaVersion: fixture.VersionEzDisk,
		DataDir: dataDir, Seed: seed,
	})
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}

	h := newHarness(t, nil)
	report, err := h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	for kind, want := range map[hub.EntityKind]int{
		hub.KindKeyBinding: 5, hub.KindRulesetSetting: 3, hub.KindModPreset: 4,
	} {
		if got := report.Entities[kind]; got != want {
			t.Errorf("Entities[%s] = %d，期望 %d", kind, got, want)
		}
	}
	// 软删预设跳过：计数 + 人话原因（S4：软删行当作不存在）。
	if got := skipCount(report, skipPresetSoftDel); got != 1 {
		t.Errorf("跳过[%s] = %d，期望 1（Skips=%+v）", skipPresetSoftDel, got, report.Skips)
	}

	ctx := context.Background()
	// 键位逐字段断言（nil 键段保真 = 全局/无变体；Guid 落 origin_guid）。
	// kb2 是规则集级键位（osu、无变体）；kb3/kb4 是 mania 4K/7K 双变体。
	osuName, maniaName := "osu", "mania"
	mania4, mania7 := 4, 7
	wantKB := map[string]hub.KeyBinding{
		hub.KeyBindingContentKey(nil, nil, 100, "Ctrl,Shift+Z"): {
			ID: guidNorm(seed.KeyBindings[0].Guid), ActionInt: 100, KeyCombination: "Ctrl,Shift+Z"},
		hub.KeyBindingContentKey(&osuName, nil, 2, "Z"): {
			ID: guidNorm(seed.KeyBindings[1].Guid), RulesetName: &osuName, ActionInt: 2, KeyCombination: "Z"},
		hub.KeyBindingContentKey(&maniaName, &mania4, 12, "F"): {
			ID: guidNorm(seed.KeyBindings[2].Guid), RulesetName: &maniaName, Variant: &mania4,
			ActionInt: 12, KeyCombination: "F"},
		hub.KeyBindingContentKey(&maniaName, &mania7, 12, "D,F,J,K"): {
			ID: guidNorm(seed.KeyBindings[3].Guid), RulesetName: &maniaName, Variant: &mania7,
			ActionInt: 12, KeyCombination: "D,F,J,K"},
	}
	for key, want := range wantKB {
		got, origin, ok, err := h.hub.LoadKeyBinding(ctx, key)
		if err != nil || !ok {
			t.Fatalf("LoadKeyBinding(%s) = ok=%v err=%v", key, ok, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("hub 键位 payload = %+v，期望 %+v", got, want)
		}
		if origin.Fork != "ez2lazer" || origin.GUID != want.ID {
			t.Errorf("键位 origin = %+v，期望 {ez2lazer, %s}", origin, want.ID)
		}
	}
	// bms 键位（字符串列不解析）：照收。
	got, _, ok, err := h.hub.LoadKeyBinding(ctx, hub.KeyBindingContentKey(strPtrC("bms"), nil, 3, "Space"))
	if err != nil || !ok || got.KeyCombination != "Space" || got.RulesetName == nil || *got.RulesetName != "bms" {
		t.Errorf("bms 键位入仓 = (%+v,%v)，期望随行保留（D20 过滤在投放侧）", got, err)
	}

	// 规则集设置逐字段断言（fork 专有键照收）。
	for _, want := range []hub.RulesetSetting{
		{RulesetName: "osu", Variant: 0, Key: "hud_position", Value: `"bottomleft"`},
		{RulesetName: "mania", Variant: 4, Key: "speed_change_style", Value: "1"},
		{RulesetName: "bms", Variant: 0, Key: "bms_scroll_speed", Value: "25"},
	} {
		got, origin, ok, err := h.hub.LoadRulesetSetting(ctx,
			hub.RulesetSettingContentKey(want.RulesetName, want.Variant, want.Key))
		if err != nil || !ok {
			t.Fatalf("LoadRulesetSetting(%+v) = ok=%v err=%v", want, ok, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("hub 规则集设置 payload = %+v，期望 %+v", got, want)
		}
		if origin.Fork != "ez2lazer" {
			t.Errorf("规则集设置 origin = %+v，期望 ez2lazer", origin)
		}
	}

	// ModPreset 逐字段断言（Ruleset 关系 → ShortName；软删行不入仓）。
	for _, want := range []hub.ModPreset{
		{ID: guidNorm(seed.ModPresets[0].Guid), RulesetShortName: "osu", Name: "Score Preset",
			Description: "for score runs", ModsJson: `[{"acronym":"HD","settings":{}}]`},
		{ID: guidNorm(seed.ModPresets[2].Guid), RulesetShortName: "bms", Name: "BMS Preset",
			ModsJson: `[{"acronym":"NM","settings":{}}]`},
	} {
		got, origin, ok, err := h.hub.LoadModPreset(ctx, hub.ModPresetContentKey(want.RulesetShortName, want.Name))
		if err != nil || !ok {
			t.Fatalf("LoadModPreset(%+v) = ok=%v err=%v", want, ok, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("hub 模组预设 payload = %+v，期望 %+v", got, want)
		}
		if origin.Fork != "ez2lazer" || origin.GUID != want.ID {
			t.Errorf("模组预设 origin = %+v，期望 {ez2lazer, %s}", origin, want.ID)
		}
	}
	if _, _, ok, err := h.hub.LoadModPreset(ctx, hub.ModPresetContentKey("osu", "Deleted Preset")); err != nil || ok {
		t.Errorf("软删预设入仓 = ok=%v（期望 false，S4 跳过）", ok)
	}

	// presence：三类快照完整（软删预设不在）。
	for kind, want := range map[hub.EntityKind]int{
		hub.KindKeyBinding: 5, hub.KindRulesetSetting: 3, hub.KindModPreset: 4,
	} {
		if got := h.presenceCount("ez2lazer", kind); got != want {
			t.Errorf("presence(%s) = %d，期望 %d", kind, got, want)
		}
	}

	// 幂等重跑：无 tombstone、payload 一致。
	if _, err := h.runner.Collect(context.Background(), ref, nil); err != nil {
		t.Fatalf("二次 Collect: %v", err)
	}
	var tombs int
	if err := h.hub.DB().QueryRow(`SELECT count(*) FROM tombstone`).Scan(&tombs); err != nil {
		t.Fatalf("tombstone 计数: %v", err)
	}
	if tombs != 0 {
		t.Errorf("无删除场景 tombstone = %d，期望 0", tombs)
	}
}

// strPtrC 测试内 *string 构造（键位内容键参数形态）。
func strPtrC(s string) *string { return &s }

// TestSkinIsOwnFingerprint fork 专有皮肤指纹规则单测（Name+Creator 双等值
// 或 Guid 等值二通道；注册表数据属 forks 包，越界不补——规则语义在此
// 独立验证——G11 后指纹判定移到投放侧（deploy.forkOwnSkinHit /
// SkinIntersectionReject），覆盖在 deploy_skin_test.go）。

// TestCollectM2EntitiesFullColumns M2 收集验收（design §7-M2 / §8.2-5）：
// 全列谱面/皮肤/成绩入 hub 逐字段断言；跳过规则逐条断言计数与原因；
// collect_log 计数含新实体；幂等重跑一致。
func TestCollectM2EntitiesFullColumns(t *testing.T) {
	files := map[string][]byte{}
	fullSet, err := fixture.MaterializeSet(7001, "M2 Artist", "M2 Title", "m2mapper",
		[]fixture.DiffMaterial{
			{Name: "Easy", OsuBytes: []byte("m2 easy osu bytes")},
			{Name: "Tough", OsuBytes: []byte("m2 tough osu bytes")},
		}, []byte("m2-audio-bytes"), files)
	if err != nil {
		t.Fatalf("MaterializeSet: %v", err)
	}
	fullSet.ID = "77777777-7777-7777-7777-777777777777"
	fullSet.Beatmaps[0].ID = "88888888-8888-8888-8888-888888888888"
	fullSet.Beatmaps[1].ID = "99999999-9999-9999-9999-999999999999"
	fullSet.Beatmaps[1].Hidden = true // Hidden 难度夹具（G11 后照常入 hub）

	// 谱面集跳过夹具：软删集（难度随集消失不重复计数）与 Protected 集
	//（G11 后照常入 hub）。
	softDelSet := hub.BeatmapSet{
		ID: "aaaaaaa1-0000-0000-0000-000000000001", Hash: sha256Fixture(t, "m2-softdel-set-concat"),
		OnlineID: 7002, DeletePending: true,
	}
	protectedSet := hub.BeatmapSet{
		ID: "aaaaaaa2-0000-0000-0000-000000000002", Hash: sha256Fixture(t, "m2-protected-set-concat"),
		OnlineID: 7003, Protected: true,
	}

	// 成绩：全列正常行 + 软删行 + 空 BeatmapHash 行。
	score, err := fixture.MaterializeScore(fullSet.Beatmaps[0], "lazer 2026.1002.0", []byte("m2 replay bytes"), files)
	if err != nil {
		t.Fatalf("MaterializeScore: %v", err)
	}
	score.Guid = "bbbbbbbb-0000-0000-0000-000000000001"
	score.TotalScore = 1234567
	score.TotalScoreWithoutMods = 1200000
	score.MaxCombo = 999
	score.RankInt = 1 // SS
	score.Combo = 42
	score.ModsJson = `[{"acronym":"HD","settings":{}}]`
	score.StatisticsJson = `{"great":1000,"miss":0}`
	score.MaximumStatisticsJson = `{"great":1000}`
	softDelScore := fixture.SeedScore{
		Guid: "bbbbbbbb-0000-0000-0000-000000000002", BeatmapHash: fullSet.Beatmaps[0].Hash,
		Hash: sha256Fixture(t, "m2-softdel-score-replay"), DeletePending: true,
	}
	noAnchorScore := fixture.SeedScore{
		Guid: "bbbbbbbb-0000-0000-0000-000000000003",
		Hash: sha256Fixture(t, "m2-noanchor-score-replay"),
	}

	// 皮肤：全列用户行 + 软删行 + 空 Hash 行（内置六皮肤由 fixture 恒播）。
	skin, err := fixture.MaterializeSkin("M2 Skin", "skinner", []fixture.SkinFileMaterial{
		{Filename: "skin.ini", Bytes: []byte("[General]\nName:M2 Skin\n")},
		{Filename: "layout.json", Bytes: []byte(`{"version":2}`)},
		{Filename: "hit.png", Bytes: []byte("m2-hit-png-bytes")},
	}, files)
	if err != nil {
		t.Fatalf("MaterializeSkin: %v", err)
	}
	skin.Guid = "cccccccc-0000-0000-0000-000000000001"
	softDelSkin := fixture.SeedSkin{
		Name: "Dead Skin", Creator: "dead", Hash: sha256Fixture(t, "m2-dead-skin-concat"),
		DeletePending: true,
	}
	noHashSkin := fixture.SeedSkin{Name: "NoHash Skin", Creator: "nohash"}

	seed := fixture.Seed{
		BeatmapSets: []hub.BeatmapSet{fullSet, softDelSet, protectedSet},
		Scores:      []fixture.SeedScore{score, softDelScore, noAnchorScore},
		Skins:       []fixture.SeedSkin{skin, softDelSkin, noHashSkin},
		Files:       files,
	}
	dataDir := t.TempDir()
	ref, err := fixture.Build(context.Background(), fixture.Spec{
		ForkID: fixture.ForkLazer, SchemaVersion: fixture.VersionLazer,
		DataDir: dataDir, Seed: seed,
	})
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}

	h := newHarness(t, nil)
	report, err := h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	// 实体入仓计数（跳过行不入仓；G11 收全：Protected 集、Hidden 难度
	// 照常入仓；内置皮肤无 Hash 仍走身份不可判定跳过）。
	for kind, want := range map[hub.EntityKind]int{
		hub.KindCollection: 0, hub.KindBeatmapSet: 2, hub.KindBeatmap: 2,
		hub.KindSkin: 1, hub.KindScore: 1,
	} {
		if got := report.Entities[kind]; got != want {
			t.Errorf("Entities[%s] = %d，期望 %d", kind, got, want)
		}
	}

	// 跳过规则逐条：计数与原因（收集侧只剩「语义无法跨端表示」的拦截）。
	for reason, want := range map[string]int{
		skipSoftDeleted:    1, // 软删集（难度随集消失）
		skipSkinSoftDel:    1,
		skipSkinNoHash:     7, // noHash 夹具行 + 六个无 Hash 内置皮肤
		skipScoreSoftDel:   1,
		skipScoreNoBeatmap: 1,
	} {
		if got := skipCount(report, reason); got != want {
			t.Errorf("跳过[%s] = %d，期望 %d（Skips=%+v）", reason, got, want, report.Skips)
		}
	}

	// collect_log：entity_counts 含五类实体、skip_reasons 可解析。
	var countsJSON, skipsJSON string
	if err := h.hub.DB().QueryRow(
		`SELECT entity_counts, skip_reasons FROM collect_log ORDER BY finished_at DESC LIMIT 1`,
	).Scan(&countsJSON, &skipsJSON); err != nil {
		t.Fatalf("读 collect_log: %v", err)
	}
	var counts map[hub.EntityKind]int
	if err := json.Unmarshal([]byte(countsJSON), &counts); err != nil {
		t.Fatalf("解码 entity_counts: %v", err)
	}
	if counts[hub.KindSkin] != 1 || counts[hub.KindScore] != 1 || counts[hub.KindBeatmap] != 2 {
		t.Errorf("collect_log entity_counts = %v，期望含 skin=1/score=1/beatmap=2", counts)
	}
	var logSkips []hub.SkipStat
	if err := json.Unmarshal([]byte(skipsJSON), &logSkips); err != nil {
		t.Fatalf("解码 skip_reasons: %v", err)
	}
	if len(logSkips) != len(report.Skips) {
		t.Errorf("collect_log skip_reasons %d 条，报告 %d 条，应一致", len(logSkips), len(report.Skips))
	}

	// 皮肤逐字段断言（hub canonical ← 投影）。
	wantSkin := hub.Skin{
		ID: guidNorm(skin.Guid), Hash: skin.Hash, Name: skin.Name, Creator: skin.Creator,
		InstantiationInfo: skin.InstantiationInfo, Files: skin.Files,
	}
	gotSkin, originSkin, ok, err := h.hub.LoadSkin(context.Background(), skin.Hash)
	if err != nil || !ok {
		t.Fatalf("LoadSkin(%s) = ok=%v err=%v", skin.Hash, ok, err)
	}
	if !reflect.DeepEqual(gotSkin, wantSkin) {
		t.Errorf("hub 皮肤 payload = %+v，期望 %+v", gotSkin, wantSkin)
	}
	if originSkin.Fork != "lazer" || originSkin.GUID != guidNorm(skin.Guid) {
		t.Errorf("皮肤 origin = %+v，期望 {lazer, 源 Guid}（HB3）", originSkin)
	}

	// 成绩逐字段断言。夹具播种的成绩不建 BeatmapInfo 关系：投影带出的
	// 关系目标是空串（断链形态）。
	unlinked := ""
	wantScore := hub.Score{
		ID:                    guidNorm(score.Guid),
		BeatmapHash:           score.BeatmapHash,
		Hash:                  score.Hash,
		RulesetShortName:      score.RulesetShortName,
		ClientVersion:         score.ClientVersion,
		TotalScore:            score.TotalScore,
		TotalScoreWithoutMods: score.TotalScoreWithoutMods,
		TotalScoreVersion:     int(score.TotalScoreVersion),
		Accuracy:              score.Accuracy,
		Date:                  score.Date,
		PP:                    score.PP,
		OnlineID:              score.OnlineID,
		LegacyOnlineID:        score.LegacyOnlineID,
		User:                  score.User,
		ModsJson:              score.ModsJson,
		StatisticsJson:        score.StatisticsJson,
		MaximumStatisticsJson: score.MaximumStatisticsJson,
		Pauses:                score.Pauses,
		RankInt:               int(score.RankInt),
		Combo:                 int(score.Combo),
		MaxCombo:              int(score.MaxCombo),
		Files:                 []hub.NamedFile{{Hash: score.Hash, Filename: "replay.osr"}},
		BeatmapInfoHash:       &unlinked,
	}
	gotScore, originScore, ok, err := h.hub.LoadScore(context.Background(), score.BeatmapHash, score.Hash)
	if err != nil || !ok {
		t.Fatalf("LoadScore = ok=%v err=%v", ok, err)
	}
	if !reflect.DeepEqual(gotScore, wantScore) {
		t.Errorf("hub 成绩 payload = %+v，期望 %+v", gotScore, wantScore)
	}
	if originScore.Fork != "lazer" || originScore.GUID != guidNorm(score.Guid) {
		t.Errorf("成绩 origin = %+v，期望 {lazer, 源 Guid}（HB3）", originScore)
	}

	// 谱面集逐字段断言（G11：Hidden 难度照常进 Beatmaps；Protected 集
	// 也入 hub——sets 共两行，按 Hash 定位本集）。
	wantSet := fullSet
	wantSet.ID = guidNorm(fullSet.ID)
	for i := range wantSet.Beatmaps {
		wantSet.Beatmaps[i].ID = guidNorm(wantSet.Beatmaps[i].ID)
	}
	sets, err := h.hub.CurrentBeatmapSets(context.Background())
	if err != nil {
		t.Fatalf("CurrentBeatmapSets: %v", err)
	}
	if len(sets) != 2 {
		t.Fatalf("当前版本谱面集 = %d，期望 2（含 Protected 集）", len(sets))
	}
	var gotSet hub.BeatmapSet
	for _, s := range sets {
		if s.Set.Hash == fullSet.Hash {
			gotSet = s.Set
		}
	}
	if gotSet.Hash == "" {
		t.Fatalf("谱面集 %s 不在当前版本集中", fullSet.Hash)
	}
	if !reflect.DeepEqual(gotSet, wantSet) {
		t.Errorf("hub 谱面集 payload = %+v，期望 %+v", gotSet, wantSet)
	}
	if gotSet.Artist != "M2 Artist" || gotSet.Title != "M2 Title" || gotSet.AuthorUsername != "m2mapper" {
		t.Errorf("谱面身份键字段 = %q/%q/%q，期望首难度 Metadata 承载（§4.2）",
			gotSet.Artist, gotSet.Title, gotSet.AuthorUsername)
	}

	// 难度行逐字段断言（beatmap 表 canonical，非集内嵌视图）。
	var bmPayload string
	if err := h.hub.DB().QueryRow(
		`SELECT payload FROM beatmap WHERE content_hash=?`, fullSet.Beatmaps[0].Hash,
	).Scan(&bmPayload); err != nil {
		t.Fatalf("读 beatmap payload: %v", err)
	}
	var gotBM hub.Beatmap
	if err := json.Unmarshal([]byte(bmPayload), &gotBM); err != nil {
		t.Fatalf("解码 beatmap payload: %v", err)
	}
	wantBM := fullSet.Beatmaps[0]
	wantBM.ID = guidNorm(wantBM.ID)
	if !reflect.DeepEqual(gotBM, wantBM) {
		t.Errorf("hub 难度 payload = %+v，期望 %+v", gotBM, wantBM)
	}
	// Hidden 难度照常入仓（G11 收全；Hidden 值随 payload 保留）。
	{
		var hidPayload string
		if err := h.hub.DB().QueryRow(
			`SELECT payload FROM beatmap WHERE content_hash=?`, fullSet.Beatmaps[1].Hash).Scan(&hidPayload); err != nil {
			t.Fatalf("读 Hidden 难度 payload: %v", err)
		}
		var hidBM hub.Beatmap
		if err := json.Unmarshal([]byte(hidPayload), &hidBM); err != nil {
			t.Fatalf("解码 Hidden 难度 payload: %v", err)
		}
		if !hidBM.Hidden {
			t.Error("Hidden 难度入仓但 Hidden 标记丢失")
		}
	}

	// presence：五类实体快照完整（G11 收全后 beatmap_set=2）。
	for kind, want := range map[hub.EntityKind]int{
		hub.KindCollection: 0, hub.KindBeatmapSet: 2, hub.KindSkin: 1, hub.KindScore: 1,
	} {
		if got := h.presenceCount("lazer", kind); got != want {
			t.Errorf("presence(%s) = %d，期望 %d", kind, got, want)
		}
	}

	// 幂等重跑：实体/presence/payload 一致，无 tombstone（HB2 前置）。
	report2, err := h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("二次 Collect: %v", err)
	}
	// §0-B2：二次收集的实体计数为 0（insert-if-absent 只计实际新插入行），
	// canonical 首见即定不重写。
	if got := report2.Entities[hub.KindSkin]; got != 0 {
		t.Errorf("二次收集 skin = %d，期望 0（B2 首见即定）", got)
	}
	if got := report2.Entities[hub.KindScore]; got != 0 {
		t.Errorf("二次收集 score = %d，期望 0（B2 首见即定）", got)
	}
	skin2, _, ok, err := h.hub.LoadSkin(context.Background(), skin.Hash)
	if err != nil || !ok || !reflect.DeepEqual(skin2, wantSkin) {
		t.Errorf("二次收集后皮肤 payload 不一致: ok=%v err=%v", ok, err)
	}
	var tombs int
	if err := h.hub.DB().QueryRow(`SELECT count(*) FROM tombstone`).Scan(&tombs); err != nil {
		t.Fatalf("tombstone 计数: %v", err)
	}
	if tombs != 0 {
		t.Errorf("无删除场景 tombstone = %d，期望 0", tombs)
	}
}

// TestCollectEzCompatFilters §5.4 收集侧兼容过滤（Ez 库，块 2/7 验收）：
// G11 后 bms 规则集成绩/难度（D6）、Ez 专有皮肤（D21）、Protected 内置
// 皮肤照常入 hub（导出面拦截）；§0.2-B1 收全后判定档成绩（R7）同样入
// hub（判定列进 DTO，出口按目标端拦截），收集侧只剩语义不可表示行的
// 拦截——外部托管集（D5）逐条断言计数与人话原因。
func TestCollectEzCompatFilters(t *testing.T) {
	extRoot := filepath.Join(t.TempDir(), "external", "bms-lib")
	seed, err := fixture.EzDiffSeed(extRoot)
	if err != nil {
		t.Fatalf("EzDiffSeed: %v", err)
	}
	ref, err := fixture.Build(context.Background(), fixture.Spec{
		ForkID: fixture.ForkEz2Lazer, SchemaVersion: fixture.VersionEzDisk,
		DataDir: t.TempDir(), Seed: seed,
	})
	if err != nil {
		t.Fatalf("fixture.Build(ez): %v", err)
	}

	h := newHarness(t, nil)
	report, err := h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}

	// 跳过逐条：计数与原因（B1 收全后收集侧只剩 D5 一类语义拦截）。
	for reason, want := range map[string]int{
		skipExternalSet: 1, // ExternalSets（D5）
	} {
		if got := skipCount(report, reason); got != want {
			t.Errorf("跳过[%s] = %d，期望 %d（Skips=%+v）", reason, got, want, report.Skips)
		}
	}
	if got := skipCount(report, "fork 专有判定档成绩"); got > 0 {
		t.Errorf("判定档成绩不应再被收集侧跳过（B1 收全），跳过数 = %d（Skips=%+v）", got, report.Skips)
	}

	// G11/B1 收全：bms 规则集成绩、bms 难度、Ez 专有皮肤（Guid 指纹命中）、
	// 判定档成绩照常入 hub（presence 端侧记录；导出面交集负责拦住它们）；
	// 内置皮肤无 Hash 仍走身份不可判定跳过。成绩 3 = bms + 标准 + 判定档。
	for kind, want := range map[hub.EntityKind]int{
		hub.KindCollection: 1, hub.KindBeatmapSet: 2,
		hub.KindSkin: 1, hub.KindScore: 3,
	} {
		if got := h.presenceCount(fixture.ForkEz2Lazer, kind); got != want {
			t.Errorf("presence(%s) = %d，期望 %d", kind, got, want)
		}
	}
	if got := report.Entities[hub.KindBeatmap]; got != 3 {
		t.Errorf("Entities[beatmap] = %d，期望 3（含 bms 难度）", got)
	}

	// 幂等重跑：收全后判定档不再被跳过，presence 仍为 3。
	_, err = h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("二次 Collect: %v", err)
	}
	if got := h.presenceCount(fixture.ForkEz2Lazer, hub.KindScore); got != 3 {
		t.Errorf("二次收集后 presence(score) = %d，期望 3（判定档已入 hub）", got)
	}
}

// TestCollectG0v0MarketRulesetScore §0.2-B1 收全 + §5.4-D8 出口：指向市场
// 规则集行（OnlineID ≥ 10）的成绩照常入 hub（RulesetOnlineID 进 DTO），
// 不可导出由出口拦截；正常官方规则集成绩照常入 hub。
func TestCollectG0v0MarketRulesetScore(t *testing.T) {
	seed, err := fixture.G0v0DiffSeed()
	if err != nil {
		t.Fatalf("G0v0DiffSeed: %v", err)
	}
	ref, err := fixture.Build(context.Background(), fixture.Spec{
		ForkID: fixture.ForkG0v0, SchemaVersion: fixture.VersionG0v0,
		DataDir: t.TempDir(), Seed: seed,
	})
	if err != nil {
		t.Fatalf("fixture.Build(g0v0): %v", err)
	}

	h := newHarness(t, nil)
	report, err := h.runner.Collect(context.Background(), ref, nil)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := skipCount(report, "规则集市场行成绩"); got > 0 {
		t.Errorf("市场行成绩不应再被收集侧跳过（B1 收全），跳过数 = %d（Skips=%+v）", got, report.Skips)
	}
	// market 成绩（OnlineID=99001）与标准行都进 hub（B1 收全）。
	if got := h.presenceCount(fixture.ForkG0v0, hub.KindScore); got != 2 {
		t.Errorf("presence(score) = %d，期望 2（market 行已入 hub）", got)
	}
	var onlineIDs []int64
	rows, err := h.hub.DB().Query(
		`SELECT json_extract(payload,'$.OnlineID') FROM score ORDER BY 1`)
	if err != nil {
		t.Fatalf("查 score payload: %v", err)
	}
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			t.Fatalf("读 score OnlineID: %v", err)
		}
		onlineIDs = append(onlineIDs, v)
	}
	rows.Close()
	if len(onlineIDs) != 2 {
		t.Errorf("hub score OnlineID = %v，期望标准行 + market 99001 收全（B1）", onlineIDs)
	}
}

// TestDedupeSnapshotFirstWins 真实库实测踩坑回归：源库同键多行（如 lazer
// 重复的全局键位行 [null,null,action]）必须首个生效、其余计数丢弃——
// 否则 presence 整段重写撞 UNIQUE 约束（§4.2 键即身份、§1.5-4 计数告知）。
// 键位身份含 KeyCombination（真库实证：一 action 多键是 lazer 正常形态），
// 不同键组合行必须全部保留。
func TestDedupeSnapshotFirstWins(t *testing.T) {
	global := (*string)(nil)
	noVar := (*int)(nil)
	snap := &hub.Snapshot{
		Collections: []hub.Collection{{Name: "dup"}, {Name: "dup"}, {Name: "ok"}},
		KeyBindings: []hub.KeyBinding{
			{ID: "a", RulesetName: global, Variant: noVar, ActionInt: 9, KeyCombination: "A"},
			{ID: "a2", RulesetName: global, Variant: noVar, ActionInt: 9, KeyCombination: "A"},
			{ID: "b", RulesetName: global, Variant: noVar, ActionInt: 9, KeyCombination: "B"},
			{ID: "c", RulesetName: global, Variant: noVar, ActionInt: 8, KeyCombination: "C"},
		},
		RulesetSettings: []hub.RulesetSetting{
			{RulesetName: "osu", Variant: 0, Key: "k", Value: "1"},
			{RulesetName: "osu", Variant: 0, Key: "k", Value: "2"},
		},
		ModPresets: []hub.ModPreset{
			{ID: "p1", RulesetShortName: "osu", Name: "n"},
			{ID: "p2", RulesetShortName: "osu", Name: "n"},
		},
		Skins:  []hub.Skin{{Hash: "h1"}, {Hash: "h1"}},
		Scores: []hub.Score{{BeatmapHash: "b", Hash: "s"}, {BeatmapHash: "b", Hash: "s"}},
	}
	skips := map[string]int{}
	dedupeSnapshot(snap, skips)

	if got := len(snap.Collections); got != 2 {
		t.Errorf("收藏夹去重后 = %d，期望 2", got)
	}
	// 同 action 不同键组合（"A"/"B"）全部保留；仅全同行（"A","A"）去重。
	if got := len(snap.KeyBindings); got != 3 {
		t.Errorf("键位去重后 = %d，期望 3（多键绑定保留，仅全同行丢弃）", got)
	}
	if snap.KeyBindings[0].ID != "a" || snap.KeyBindings[0].KeyCombination != "A" {
		t.Errorf("键位首个生效断言失败：got ID=%s combo=%s", snap.KeyBindings[0].ID, snap.KeyBindings[0].KeyCombination)
	}
	if got := len(snap.RulesetSettings); got != 1 || snap.RulesetSettings[0].Value != "1" {
		t.Errorf("规则集设置去重后 = %d（值 %q），期望 1（首值 1）", got, snap.RulesetSettings[0].Value)
	}
	if got := len(snap.ModPresets); got != 1 || snap.ModPresets[0].ID != "p1" {
		t.Errorf("模组预设去重后 = %d，期望 1（首行 p1）", got)
	}
	for kind, want := range map[string]int{
		"重复收藏夹名行丢弃（首个生效）":   1,
		"重复键位行丢弃（首个生效）":     1,
		"重复规则集设置行丢弃（首个生效）": 1,
		"重复模组预设行丢弃（首个生效）":  1,
		"重复皮肤行丢弃（首个生效）":     1,
		"重复成绩行丢弃（首个生效）":     1,
	} {
		if got := skips[kind]; got != want {
			t.Errorf("skips[%q] = %d，期望 %d", kind, got, want)
		}
	}
}

// TestCollectModeSourceOnlyLeavesFilesAlone 仅来源端模式（§0 角色模型）：
// fork 的 files/ 保持普通文件且字节不变，对应哈希已入仓（入仓不回链）。
func TestCollectModeSourceOnlyLeavesFilesAlone(t *testing.T) {
	h := newHarness(t, nil)
	hashes := map[string]string{
		"audio": sha256Fixture(t, "src-only-audio"),
	}
	dataDir := t.TempDir()
	ref, err := fixture.Build(context.Background(), fixture.Spec{
		ForkID:        fixture.ForkLazer,
		SchemaVersion: fixture.VersionLazer,
		DataDir:       dataDir,
		Seed: fixture.Seed{
			Collections: []hub.Collection{{Name: "src-only"}},
			BeatmapSets: []hub.BeatmapSet{{
				Hash: sha256Fixture(t, "src-only-set"), OnlineID: 5, StatusInt: 4,
				Files: []hub.NamedFile{{Hash: hashes["audio"], Filename: "a.mp3"}},
			}},
			Files: map[string][]byte{hashes["audio"]: []byte("src-only-audio")},
		},
	})
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}
	// files/ 实体文件路径（两级哈希布局）。
	fpath := filepath.Join(filestore.ResolveFilesDir(ref.RealmPath),
		hashes["audio"][:1], hashes["audio"][:2], hashes["audio"])
	before, err := os.ReadFile(fpath)
	if err != nil {
		t.Fatalf("读 fixture files/: %v", err)
	}
	report, err := h.runner.CollectWith(context.Background(), ref, Options{Mode: ModeSourceOnly}, nil)
	if err != nil {
		t.Fatalf("CollectWith(SourceOnly): %v", err)
	}
	after, err := os.ReadFile(fpath)
	if err != nil {
		t.Fatalf("收集后读 files/: %v", err)
	}
	info, err := os.Lstat(fpath)
	if err != nil {
		t.Fatalf("Lstat: %v", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		t.Errorf("files/ 实体仍为普通文件？mode=%v（期望非链接的常规文件）", info.Mode())
	}
	if !reflect.DeepEqual(before, after) {
		t.Error("files/ 字节被改动（SourceOnly 不得回链）")
	}
	// 仓内已有对应哈希副本。
	if _, err := os.Stat(h.engine.Store.Path(hashes["audio"])); err != nil {
		t.Errorf("仓内缺哈希 %s: %v", hashes["audio"], err)
	}
	if report.Entities[hub.KindCollection] != 1 {
		t.Errorf("实体入仓 = %+v，期望 collection=1", report.Entities)
	}
}

// TestCollectModeSnapshotOnly 仅目标端模式：只写 presence/快照——不入
// canonical 实体、不碰任何文件、不收 game.ini。
func TestCollectModeSnapshotOnly(t *testing.T) {
	h := newHarness(t, nil)
	dataDir := t.TempDir()
	ref, err := fixture.Build(context.Background(), fixture.Spec{
		ForkID:        fixture.ForkLazer,
		SchemaVersion: fixture.VersionLazer,
		DataDir:       dataDir,
		Seed: fixture.Seed{
			Collections: []hub.Collection{{Name: "target-only-col"}},
			KeyBindings: []fixture.SeedKeyBinding{{ActionInt: 7, KeyCombination: "Ctrl+Q"}},
		},
	})
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}
	report, err := h.runner.CollectWith(context.Background(), ref, Options{Mode: ModeSnapshotOnly}, nil)
	if err != nil {
		t.Fatalf("CollectWith(SnapshotOnly): %v", err)
	}
	// hub 无新实体。
	for _, table := range []string{"collection", "key_binding", "beatmap_set"} {
		var n int
		if err := h.hub.DB().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatalf("查 %s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("SnapshotOnly 后 %s 实体行 = %d，期望 0", table, n)
		}
	}
	// presence 有。
	if got := h.presenceCount("lazer", hub.KindCollection); got != 1 {
		t.Errorf("presence(collection) = %d，期望 1", got)
	}
	if got := h.presenceCount("lazer", hub.KindKeyBinding); got != 1 {
		t.Errorf("presence(key_binding) = %d，期望 1", got)
	}
	// 报告实体计数全 0。
	for kind, n := range report.Entities {
		if n != 0 {
			t.Errorf("Entities[%s] = %d，期望 0（PresenceOnly 不插实体）", kind, n)
		}
	}
	if got := report.IniKeysCollected; got != 0 {
		t.Errorf("IniKeysCollected = %d，期望 0（SnapshotOnly 不收 ini）", got)
	}
}

func TestProjectionCacheRestoreAndRoleChange(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	build := func(name string) forks.LibraryRef {
		ref, err := fixture.Build(ctx, fixture.Spec{
			ForkID: fixture.ForkLazer, SchemaVersion: fixture.VersionLazer, DataDir: t.TempDir(),
			Seed: fixture.Seed{Collections: []hub.Collection{{Name: name}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	ref := build("before")
	read := func(mode Mode) Report {
		rep, err := h.runner.CollectWith(ctx, ref, Options{Mode: mode}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	read(ModeSnapshotOnly)
	if len(h.runner.projections[ref.ForkID].data) == 0 {
		t.Fatal("expected reusable projection")
	}
	if read(ModeSourceOnly).Entities[hub.KindCollection] != 1 {
		t.Fatal("new source role must import the collection")
	}
	info, err := os.Stat(ref.RealmPath)
	if err != nil {
		t.Fatal(err)
	}
	other := build("after!")
	data, err := os.ReadFile(other.RealmPath)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(data)) != info.Size() {
		t.Fatal("restore fixture must have the same size")
	}
	if err := os.WriteFile(ref.RealmPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(ref.RealmPath, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	read(ModeSourceOnly)
	values, err := h.hub.Presence(ctx, ref.ForkID, []hub.EntityKind{hub.KindCollection})
	if err != nil || len(values[hub.KindCollection]) != 1 || values[hub.KindCollection]["after!"] == "" {
		t.Fatalf("restore presence = %v, err = %v", values, err)
	}
}

// recordingGate 记录调用的排序闸门（单 goroutine 调用，无需加锁）。
type recordingGate struct{ enter, leave int }

func (g *recordingGate) Enter() { g.enter++ }
func (g *recordingGate) Leave() { g.leave++ }

// TestCollectApplyGateReleasedOnProjectionFailure 排序闸门契约（§0-B2 首见
// 即定的确定性前提）：走到入 hub 之前就失败的端也必须 Leave 放行后续端，
// 且不得 Enter。这里用目录路径使开库必然失败（native 库不可用时更早
// 失败——两条路径同判），用例不依赖 native 库。
func TestCollectApplyGateReleasedOnProjectionFailure(t *testing.T) {
	h, err := hub.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("hub.Open: %v", err)
	}
	t.Cleanup(func() { h.Close() })
	r := NewRunner(Deps{Hub: h, Guard: guard.NewNoScanGuard()})
	gate := &recordingGate{}
	_, err = r.CollectWith(context.Background(),
		forks.LibraryRef{ForkID: "delta", RealmPath: t.TempDir(), DataDir: t.TempDir()},
		Options{Mode: ModeSnapshotOnly, ApplyGate: gate}, nil)
	if err == nil {
		t.Fatal("目录路径开库应失败")
	}
	assertGateCalls(t, gate, 0, 1)
}

// assertGateCalls 断言闸门的 Enter/Leave 调用次数。
func assertGateCalls(t *testing.T, gate *recordingGate, enter, leave int) {
	t.Helper()
	if gate.enter != enter || gate.leave != leave {
		t.Fatalf("闸门调用 = Enter %d 次 / Leave %d 次，期望 %d / %d", gate.enter, gate.leave, enter, leave)
	}
}

// TestCollectApplyGateReleasedOnApplyFailure 投影成功但入 hub 失败：Enter
// 恰好一次（投影后进入），Leave 两次（入 hub 后放行 + 入口 defer 兜底，
// 幂等）——后续端不被卡住。realm 与 legacy 两条分派路径同判。
func TestCollectApplyGateReleasedOnApplyFailure(t *testing.T) {
	ctx := context.Background()
	// realm 路径：造一个真实库，投影之后的入 hub 必然失败（hub 已关）。
	h := newHarness(t, nil)
	ref, err := fixture.Build(ctx, fixture.Spec{
		ForkID:        fixture.ForkLazer,
		SchemaVersion: fixture.VersionLazer,
		DataDir:       t.TempDir(),
		Seed:          fixture.Seed{Collections: []hub.Collection{{Name: "gate-col"}}},
	})
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}
	if err := h.hub.Close(); err != nil {
		t.Fatalf("关 hub: %v", err)
	}
	gate := &recordingGate{}
	if _, err := h.runner.CollectWith(ctx, ref, Options{Mode: ModeSnapshotOnly, ApplyGate: gate}, nil); err == nil || !strings.Contains(err.Error(), "入 hub") {
		t.Fatalf("入 hub 应失败，err = %v", err)
	}
	assertGateCalls(t, gate, 1, 2)

	// legacy 分派路径（不依赖 native 库）：空目录投影成功，入 hub 同样失败。
	h2, err := hub.Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatalf("hub.Open: %v", err)
	}
	r := NewRunner(Deps{Hub: h2, Guard: guard.NewNoScanGuard()})
	if err := h2.Close(); err != nil {
		t.Fatalf("关 hub: %v", err)
	}
	gate = &recordingGate{}
	if _, err := r.CollectWith(ctx, forks.LibraryRef{ForkID: "stable", DataDir: t.TempDir()},
		Options{Mode: ModeSnapshotOnly, ApplyGate: gate}, nil); err == nil || !strings.Contains(err.Error(), "入 hub") {
		t.Fatalf("legacy 入 hub 应失败，err = %v", err)
	}
	assertGateCalls(t, gate, 1, 2)
}
