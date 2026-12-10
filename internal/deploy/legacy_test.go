package deploy

// stable 端（StorageLegacy）投放测试：不依赖 realm-core——仓内字节 +
// hub 行 → Deploy → 断言 Songs/ 链接目录、collection.db 原子重写与
// 现场复核三路跳过（同内容/不同版本/仓缺字节）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lzsync/internal/filestore"
	"lzsync/internal/forks"
	"lzsync/internal/guard"
	"lzsync/internal/hub"
	"lzsync/internal/legacydb"
)

// legacyDeps 聚合 stable 投放测试依赖。
type legacyDeps struct {
	hub    *hub.Store
	engine *filestore.Engine
	runner *Runner
}

func newLegacyDeployDeps(t *testing.T) *legacyDeps {
	t.Helper()
	h := openMemHub(t)
	store, err := filestore.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	engine := filestore.NewEngine(store)
	if _, err := engine.Probe(); err != nil {
		t.Fatalf("链接能力探测: %v", err)
	}
	return &legacyDeps{
		hub:    h,
		engine: engine,
		runner: NewRunner(Deps{Hub: h, Files: engine, Guard: guard.NewNoScanGuard()}), // hermetic：不吃宿主机进程现场
	}
}

// seedFile 把字节写入临时源文件后收仓，返回 (hash, NamedFile)。
func seedFile(t *testing.T, d *legacyDeps, name string, content []byte) (string, hub.NamedFile) {
	t.Helper()
	src := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	hash := hex.EncodeToString(sum[:])
	if err := d.engine.Store.Put(src); err != nil {
		t.Fatalf("收仓 %s: %v", name, err)
	}
	return hash, hub.NamedFile{Hash: hash, Filename: name}
}

// seedSet 构造并入库一个双难度谱面集（字节进仓），返回集 DTO。
func seedSet(t *testing.T, d *legacyDeps) hub.BeatmapSet {
	t.Helper()
	osu1 := []byte("osu file format v14\r\n\r\n[Metadata]\r\nTitle:Til Death\r\nArtist:Digital Sexy\r\nVersion:Expert\r\n")
	osu2 := []byte("osu file format v14\r\n\r\n[Metadata]\r\nTitle:Til Death\r\nArtist:Digital Sexy\r\nVersion:Normal\r\n")
	audio := []byte("mp3-bytes")
	h1, f1 := seedFile(t, d, "a (Sotarks) [Expert].osu", osu1)
	h2, f2 := seedFile(t, d, "a (Sotarks) [Normal].osu", osu2)
	_, f3 := seedFile(t, d, "audio.mp3", audio)
	setHasher := sha256.New()
	setHasher.Write(osu1)
	setHasher.Write(osu2)
	bs := hub.BeatmapSet{
		Hash:           hex.EncodeToString(setHasher.Sum(nil)),
		OnlineID:       1002716,
		Artist:         "Digital Sexy",
		Title:          "Til Death (Nightcore Mix)",
		AuthorUsername: "Sotarks",
		Beatmaps: []hub.Beatmap{
			{Hash: h1, DifficultyName: "Expert", RulesetShortName: "osu"},
			{Hash: h2, DifficultyName: "Normal", RulesetShortName: "osu"},
		},
		Files: []hub.NamedFile{f1, f2, f3},
	}
	snap := hub.Snapshot{ForkID: "lazer", CollectedAt: t0, BeatmapSets: []hub.BeatmapSet{bs}}
	if _, err := d.hub.ApplySnapshot(context.Background(), snap); err != nil {
		t.Fatalf("入库: %v", err)
	}
	return bs
}

func TestLegacyDeploySetAndCollection(t *testing.T) {
	d := newLegacyDeployDeps(t)
	bs := seedSet(t, d)
	stableDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stableDir, "Songs"), 0o755); err != nil {
		t.Fatal(err)
	}

	plan := Plan{
		TargetFork: "stable",
		Target:     forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
		Items: []PlanItem{
			{Kind: hub.KindBeatmapSet, ContentKey: bs.Hash, Action: ActionCreate},
			{Kind: hub.KindCollection, ContentKey: "favourites", Action: ActionCreate,
				PayloadJSON: `{"Name":"favourites","BeatmapMD5Hashes":["aa","bb"]}`},
		},
	}
	report, err := d.runner.Deploy(context.Background(), plan, nil)
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if len(report.Applied) != 2 {
		t.Fatalf("applied = %+v（期望集+收藏两项）", report.Applied)
	}

	// 集目录落地：目录名 <setID> <artist> - <title>；三文件全部为链接。
	setDir := filepath.Join(stableDir, "Songs", "1002716 Digital Sexy - Til Death (Nightcore Mix)")
	for _, name := range []string{"a (Sotarks) [Expert].osu", "a (Sotarks) [Normal].osu", "audio.mp3"} {
		info, serr := os.Lstat(filepath.Join(setDir, name))
		if serr != nil {
			t.Fatalf("文件未落地 %s: %v", name, serr)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s 不是链接", name)
		}
	}

	// collection.db 重写：可解析、成员为决定值。
	cdata, err := os.ReadFile(filepath.Join(stableDir, "collection.db"))
	if err != nil {
		t.Fatalf("collection.db: %v", err)
	}
	cdb, err := legacydb.ParseCollectionDB(cdata)
	if err != nil {
		t.Fatalf("解析: %v", err)
	}
	if len(cdb.Collections) != 1 || cdb.Collections[0].Name != "favourites" {
		t.Fatalf("collections = %+v", cdb.Collections)
	}
	if len(cdb.Collections[0].BeatmapMD5s) != 2 || cdb.Collections[0].BeatmapMD5s[0] != "aa" {
		t.Fatalf("成员 = %v", cdb.Collections[0].BeatmapMD5s)
	}

	// 同内容重投：现场复核跳过，不重复落地。
	report2, err := d.runner.Deploy(context.Background(), plan, nil)
	if err != nil {
		t.Fatalf("重投: %v", err)
	}
	if len(report2.Applied) != 0 {
		t.Fatalf("重投 applied = %+v（期望全跳过）", report2.Applied)
	}
	if len(report2.Skipped) == 0 {
		t.Fatal("重投应有跳过计数")
	}
}

func TestLegacyDeploySetSkips(t *testing.T) {
	d := newLegacyDeployDeps(t)
	bs := seedSet(t, d)

	t.Run("仓缺字节", func(t *testing.T) {
		stableDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(stableDir, "Songs"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Files 引用仓内不存在的哈希（来源收集不完整形态）。
		missing := bs
		missing.Hash = strings.Repeat("f", 64)
		for i := range missing.Files {
			missing.Files[i].Hash = strings.Repeat("e", 64)
		}
		plan := Plan{TargetFork: "stable",
			Target: forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
			Items: []PlanItem{{Kind: hub.KindBeatmapSet, ContentKey: missing.Hash, Action: ActionCreate,
				PayloadJSON: mustJSON(t, missing)}}}
		report, err := d.runner.Deploy(context.Background(), plan, nil)
		if err != nil {
			t.Fatalf("Deploy: %v", err)
		}
		if len(report.Applied) != 0 || len(report.Skipped) == 0 {
			t.Fatalf("applied=%+v skipped=%+v（期望跳过）", report.Applied, report.Skipped)
		}
	})

	t.Run("目标已有不同版本", func(t *testing.T) {
		stableDir := t.TempDir()
		setDir := filepath.Join(stableDir, "Songs", "1002716 Digital Sexy - Til Death (Nightcore Mix)")
		if err := os.MkdirAll(setDir, 0o755); err != nil {
			t.Fatal(err)
		}
		// 既有目录只放一个不同的 .osu（难度集合不同 → 版本分歧）。
		if err := os.WriteFile(filepath.Join(setDir, "x [Other].osu"), []byte("different"), 0o644); err != nil {
			t.Fatal(err)
		}
		plan := Plan{TargetFork: "stable",
			Target: forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
			Items:  []PlanItem{{Kind: hub.KindBeatmapSet, ContentKey: bs.Hash, Action: ActionCreate}}}
		report, err := d.runner.Deploy(context.Background(), plan, nil)
		if err != nil {
			t.Fatalf("Deploy: %v", err)
		}
		if len(report.Applied) != 0 {
			t.Fatalf("版本分歧应跳过，applied = %+v", report.Applied)
		}
	})
}

func TestLegacyCollectionMergeKeepsOthers(t *testing.T) {
	d := newLegacyDeployDeps(t)
	stableDir := t.TempDir()
	// 既有 collection.db 含另一条收藏（保留验证）+ 同名旧成员（替换验证）。
	old := legacydb.CollectionDB{
		Version:     20260924,
		Collections: []legacydb.Collection{
			{Name: "keep-me", BeatmapMD5s: []string{"11"}},
			{Name: "favourites", BeatmapMD5s: []string{"old1", "old2"}},
		},
	}
	if err := os.WriteFile(filepath.Join(stableDir, "collection.db"),
		legacydb.WriteCollectionDB(old), 0o644); err != nil {
		t.Fatal(err)
	}
	plan := Plan{TargetFork: "stable",
		Target: forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
		Items: []PlanItem{{Kind: hub.KindCollection, ContentKey: "favourites", Action: ActionUpdate,
			PayloadJSON: `{"Name":"favourites","BeatmapMD5Hashes":["new1"]}`}}}
	if _, err := d.runner.Deploy(context.Background(), plan, nil); err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	cdata, err := os.ReadFile(filepath.Join(stableDir, "collection.db"))
	if err != nil {
		t.Fatal(err)
	}
	cdb, err := legacydb.ParseCollectionDB(cdata)
	if err != nil {
		t.Fatal(err)
	}
	if len(cdb.Collections) != 2 {
		t.Fatalf("收藏数 = %d（应保留既有 2 条）", len(cdb.Collections))
	}
	byName := map[string][]string{}
	for _, c := range cdb.Collections {
		byName[c.Name] = c.BeatmapMD5s
	}
	if len(byName["keep-me"]) != 1 || byName["keep-me"][0] != "11" {
		t.Errorf("无关收藏被改动: %v", byName["keep-me"])
	}
	if len(byName["favourites"]) != 1 || byName["favourites"][0] != "new1" {
		t.Errorf("目标收藏未替换为决定值: %v", byName["favourites"])
	}
	// 备份生成（S2）。
	matches, _ := filepath.Glob(filepath.Join(stableDir, "collection.db.*"))
	if len(matches) == 0 {
		t.Error("写前备份未生成（S2）")
	}
}

func TestLegacyDeploySkin(t *testing.T) {
	d := newLegacyDeployDeps(t)
	// 皮肤字节入库（skin.ini + 子目录元素文件）。
	h1, f1 := seedFile(t, d, "skin.ini", []byte("[General]\r\nName:cool\r\n"))
	h2, f2 := seedFile(t, d, "cursor.png", []byte("png"))
	setHasher := sha256.New()
	setHasher.Write([]byte("cursor.png\n" + h2 + "\n"))
	setHasher.Write([]byte("skin.ini\n" + h1 + "\n"))
	skin := hub.Skin{
		Hash:    hex.EncodeToString(setHasher.Sum(nil)),
		Name:    "cool skin: v2?",
		Creator: "tester",
		Files:   []hub.NamedFile{f2, f1},
	}
	snap := hub.Snapshot{ForkID: "lazer", CollectedAt: t0, Skins: []hub.Skin{skin}}
	if _, err := d.hub.ApplySnapshot(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	stableDir := t.TempDir()

	plan := Plan{TargetFork: "stable",
		Target: forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
		Items:  []PlanItem{{Kind: hub.KindSkin, ContentKey: skin.Hash, Action: ActionCreate}}}
	report, err := d.runner.Deploy(context.Background(), plan, nil)
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if len(report.Applied) != 1 {
		t.Fatalf("applied = %+v skipped = %+v", report.Applied, report.Skipped)
	}
	// 落地：目录名经 sanitize（非法字符折叠），文件为链接。
	skinDir := filepath.Join(stableDir, "Skins", "cool skin v2")
	for _, name := range []string{"skin.ini", "cursor.png"} {
		info, serr := os.Lstat(filepath.Join(skinDir, name))
		if serr != nil {
			t.Fatalf("皮肤文件未落地 %s: %v", name, serr)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s 不是链接", name)
		}
	}
	// 同名目录已存在 → 重投跳过（Name 弱键防线）。
	report2, err := d.runner.Deploy(context.Background(), plan, nil)
	if err != nil {
		t.Fatalf("重投: %v", err)
	}
	if len(report2.Applied) != 0 || len(report2.Skipped) == 0 {
		t.Fatalf("重投 applied=%+v skipped=%+v（期望跳过）", report2.Applied, report2.Skipped)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestLegacyDeployRulesetSettingWithoutPayload 无 Winner 勾选的计划项不带
// 决定值载荷（planItemFrom 出项）：stable 投放须回退 hub canonical 行取值
// ——否则预演放行、执行恒跳过。可映射键落进 cfg，不可映射键照常跳过。
func TestLegacyDeployRulesetSettingWithoutPayload(t *testing.T) {
	d := newLegacyDeployDeps(t)
	settings := []hub.RulesetSetting{
		{RulesetName: "mania", Variant: 0, Key: "ScrollSpeed", Value: "22"},
		{RulesetName: "osu", Variant: 0, Key: "JudgementPosition", Value: "0.5"}, // lazer 专有键
	}
	if _, err := d.hub.ApplySnapshot(context.Background(),
		hub.Snapshot{ForkID: "lazer", CollectedAt: t0, RulesetSettings: settings}); err != nil {
		t.Fatalf("入库: %v", err)
	}
	stableDir := t.TempDir()
	cfg := filepath.Join(stableDir, "osu!.tester.cfg")
	if err := os.WriteFile(cfg, []byte("ManiaSpeed = 18\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var items []PlanItem
	for _, rs := range settings {
		items = append(items, PlanItem{
			Kind: hub.KindRulesetSetting,
			// 无 PayloadJSON：无 Winner 勾选的出项形态。
			ContentKey: hub.RulesetSettingContentKey(rs.RulesetName, rs.Variant, rs.Key),
			Action:     ActionCreate,
		})
	}
	plan := Plan{
		TargetFork: "stable",
		Target:     forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
		Items:      items,
	}
	report, err := d.runner.Deploy(context.Background(), plan, nil)
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if len(report.FailedBatches) != 0 {
		t.Fatalf("不应有批失败: %+v", report.FailedBatches)
	}
	if len(report.Applied) != 1 {
		t.Fatalf("applied = %+v，期望 1（ManiaSpeed 回退 canonical 后落地）", report.Applied)
	}
	var unsupported int
	for _, sk := range report.Skipped {
		if sk.Reason == LegacyRulesetSettingKeyReason {
			unsupported += sk.Count
		}
	}
	if unsupported != 1 {
		t.Fatalf("不可映射键跳过计数 = %d，期望 1；skips = %+v", unsupported, report.Skipped)
	}
	got, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "ManiaSpeed = 22") {
		t.Fatalf("cfg 未写入 ManiaSpeed = 22: %q", got)
	}
}

// TestValidateLegacyFilename 文件名边界表驱动：嵌套相对路径放行，
// 逃逸/绝对路径/盘符/反斜杠/空组件全部拒绝。
func TestValidateLegacyFilename(t *testing.T) {
	cases := []struct {
		name    string
		wantErr bool
	}{
		{"plain.osu", false},
		{"subdir/nested/file.png", false},
		{"a.b/c.d", false},
		{"../evil.osu", true},
		{"a/../../evil.osu", true},
		{"a/../b.osu", true},
		{"/abs/evil.osu", true},
		{`\win\evil.osu`, true},
		{`C:/evil.osu`, true},
		{`c:\evil.osu`, true},
		{`back\slash.osu`, true},
		{"a//b.osu", true},
		{"/", true},
		{"", true},
		{"..", true},
		{"./x.osu", false}, // 词法上无逃逸组件（join 后仍在目录内）
	}
	for _, c := range cases {
		err := validateLegacyFilename(c.name)
		if c.wantErr && err == nil {
			t.Errorf("validateLegacyFilename(%q) = nil，期望拒绝", c.name)
		}
		if !c.wantErr && err != nil {
			t.Errorf("validateLegacyFilename(%q) = %v，期望放行", c.name, err)
		}
	}
}

// TestLegacyDeployRejectsTraversalFilename 谱面集/皮肤载荷含越界文件名 →
// 整项拒绝（硬错误，不落半套目录），且集目录/皮肤目录未创建。
func TestLegacyDeployRejectsTraversalFilename(t *testing.T) {
	d := newLegacyDeployDeps(t)
	bs := seedSet(t, d)

	t.Run("谱面集 .. 文件名", func(t *testing.T) {
		stableDir := t.TempDir()
		evil := bs
		evil.Files = append([]hub.NamedFile{}, bs.Files...)
		evil.Files[0].Filename = "../evil.osu"
		plan := Plan{TargetFork: "stable",
			Target: forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
			Items: []PlanItem{{Kind: hub.KindBeatmapSet, ContentKey: bs.Hash, Action: ActionCreate,
				PayloadJSON: mustJSON(t, evil)}}}
		if _, err := d.runner.Deploy(context.Background(), plan, nil); err == nil {
			t.Fatal("越界文件名应整项拒绝")
		}
		if _, err := os.Lstat(filepath.Join(stableDir, "evil.osu")); !os.IsNotExist(err) {
			t.Error("逃逸文件不应落地到 Songs 之外")
		}
		entries, _ := os.ReadDir(filepath.Join(stableDir, "Songs"))
		if len(entries) != 0 {
			t.Errorf("集目录不应创建: %v", entries)
		}
	})

	t.Run("皮肤绝对路径文件名", func(t *testing.T) {
		stableDir := t.TempDir()
		_, f1 := seedFile(t, d, "skin.ini", []byte("[General]\r\nName:evil\r\n"))
		f1.Filename = "/tmp/evil-probe.ini"
		setHasher := sha256.New()
		setHasher.Write([]byte("skin.ini\n" + f1.Hash + "\n"))
		skin := hub.Skin{
			Hash: hex.EncodeToString(setHasher.Sum(nil)), Name: "evil-skin",
			Files: []hub.NamedFile{f1},
		}
		plan := Plan{TargetFork: "stable",
			Target: forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
			Items: []PlanItem{{Kind: hub.KindSkin, ContentKey: skin.Hash, Action: ActionCreate,
				PayloadJSON: mustJSON(t, skin)}}}
		if _, err := d.runner.Deploy(context.Background(), plan, nil); err == nil {
			t.Fatal("绝对路径文件名应整项拒绝")
		}
		if _, err := os.Lstat("/tmp/evil-probe.ini"); !os.IsNotExist(err) {
			t.Error("绝对路径文件不应落地")
		}
		if _, err := os.Lstat(filepath.Join(stableDir, "Skins")); !os.IsNotExist(err) {
			t.Error("皮肤目录不应创建")
		}
	})
}

// TestLegacyDeployRulesetSettingBadPayloadFailsPerItem 决定值载荷坏、或
// 无载荷且 hub 无 canonical 行：只有该单项记批失败，其余项照常落地——
// 不再被静默计成「stable 端不支持该规则集设置键」。
func TestLegacyDeployRulesetSettingBadPayloadFailsPerItem(t *testing.T) {
	d := newLegacyDeployDeps(t)
	good := hub.RulesetSetting{RulesetName: "mania", Variant: 0, Key: "ScrollSpeed", Value: "22"}
	if _, err := d.hub.ApplySnapshot(context.Background(),
		hub.Snapshot{ForkID: "lazer", CollectedAt: t0, RulesetSettings: []hub.RulesetSetting{good}}); err != nil {
		t.Fatalf("入库: %v", err)
	}
	stableDir := t.TempDir()
	cfg := filepath.Join(stableDir, "osu!.tester.cfg")
	if err := os.WriteFile(cfg, []byte("ManiaSpeed = 18\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	key := func(ruleset string, variant int, k string) string {
		return hub.RulesetSettingContentKey(ruleset, variant, k)
	}
	plan := Plan{TargetFork: "stable",
		Target: forks.LibraryRef{ForkID: "stable", DataDir: stableDir},
		Items: []PlanItem{
			// 坏决定值载荷。
			{Kind: hub.KindRulesetSetting, ContentKey: key("osu", 0, "ShowCursorRipples"),
				Action: ActionUpdate, PayloadJSON: `{not json`},
			// 无载荷且 hub 无行（并发清除 / 计划与真相源不符）。
			{Kind: hub.KindRulesetSetting, ContentKey: key("osu", 0, "SnakingInSliders"), Action: ActionCreate},
			// 正常项：无载荷回退 canonical，照常落地。
			{Kind: hub.KindRulesetSetting, ContentKey: key("mania", 0, "ScrollSpeed"), Action: ActionCreate},
		},
	}
	report, err := d.runner.Deploy(context.Background(), plan, nil)
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if len(report.FailedBatches) != 2 {
		t.Fatalf("批失败 = %+v，期望 2 条（坏载荷、缺行各一）", report.FailedBatches)
	}
	var sawBad, sawMissing bool
	for _, fb := range report.FailedBatches {
		if strings.Contains(fb.Reason, "决定值解码") {
			sawBad = true
		}
		if strings.Contains(fb.Reason, "hub 缺规则集设置行") {
			sawMissing = true
		}
	}
	if !sawBad || !sawMissing {
		t.Errorf("失败原因应分别是坏载荷与缺行，实际 %+v", report.FailedBatches)
	}
	for _, sk := range report.Skipped {
		if sk.Reason == LegacyRulesetSettingKeyReason {
			t.Errorf("坏载荷/缺行不得被误报成「不支持该键」: %+v", report.Skipped)
		}
	}
	if len(report.Applied) != 1 {
		t.Fatalf("applied = %+v，期望 1（其余项不受影响）", report.Applied)
	}
	got, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "ManiaSpeed = 22") {
		t.Fatalf("cfg 未写入 ManiaSpeed = 22: %q", got)
	}
}
