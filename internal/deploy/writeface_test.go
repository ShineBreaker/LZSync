package deploy

// 写面比较（writeface.go）与拍板项决定值载荷的测试：纯函数逐字段覆盖、
// 与真实写入器重续判定的对偶性机械核对（纯函数说「相等」⟺ 写入器按重续
// 跳过）、PayloadJSON 优先于 canonical 的写入行为。

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lzsync/internal/filestore"
	"lzsync/internal/fixture"
	"lzsync/internal/hub"
)

func faceScore() hub.Score {
	pp := 266.5
	legacy := int64(951753)
	return hub.Score{
		ID: "f3333333-3333-4333-8333-3333333333f1", BeatmapHash: "d-face", Hash: "r-face",
		RulesetShortName: "osu", ClientVersion: "lazer 2026.1001.0",
		TotalScore: 1234567, TotalScoreWithoutMods: 1180000, TotalScoreVersion: 30000019,
		LegacyTotalScore: &legacy, MaxCombo: 728, Accuracy: 0.9876,
		Date: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC), PP: &pp,
		OnlineID: 55001, LegacyOnlineID: -1,
		User:                  hub.RealmUser{OnlineID: 1, Username: "score-player", CountryString: "CN"},
		ModsJson:              `[{"acronym":"HD","settings":{}}]`,
		StatisticsJson:        `{"great":900,"ok":20,"miss":0}`,
		MaximumStatisticsJson: `{"great":1000}`,
		Pauses:                []int32{2500, 60000},
		RankInt:               1, Combo: 728,
	}
}

func TestSkinWriteFaceEqual(t *testing.T) {
	base := hub.Skin{Name: "n", Creator: "c", InstantiationInfo: "i"}
	if !SkinWriteFaceEqual(base, base) {
		t.Fatal("同一份皮肤载荷应判相等")
	}
	for name, mutate := range map[string]func(*hub.Skin){
		"Name":              func(s *hub.Skin) { s.Name = "n2" },
		"Creator":           func(s *hub.Skin) { s.Creator = "c2" },
		"InstantiationInfo": func(s *hub.Skin) { s.InstantiationInfo = "i2" },
		"Protected":         func(s *hub.Skin) { s.Protected = true },
		"DeletePending":     func(s *hub.Skin) { s.DeletePending = true },
	} {
		other := base
		mutate(&other)
		if SkinWriteFaceEqual(base, other) {
			t.Errorf("%s 不同应判不等", name)
		}
	}
	// 不写不比：ID/Hash/Files 差异不影响。
	other := base
	other.ID, other.Hash = "id2", "hash2"
	if !SkinWriteFaceEqual(base, other) {
		t.Error("ID/Hash 不在写面内，应判相等")
	}
}

func TestScoreWriteFaceEqual(t *testing.T) {
	a := faceScore()
	if !ScoreWriteFaceEqual(a, a, true) || !ScoreWriteFaceEqual(a, a, false) {
		t.Fatal("同一份成绩载荷应判相等")
	}
	legacy2 := int64(1)
	pp2 := 1.5
	// 每个变体只动一个写面字段：同域、异域都应判不等。
	writeFace := map[string]func(*hub.Score){
		"ClientVersion":           func(s *hub.Score) { s.ClientVersion = "lazer 2026.2002.0" },
		"TotalScore":              func(s *hub.Score) { s.TotalScore++ },
		"TotalScoreWithoutMods":   func(s *hub.Score) { s.TotalScoreWithoutMods++ },
		"TotalScoreVersion":       func(s *hub.Score) { s.TotalScoreVersion++ },
		"MaxCombo":                func(s *hub.Score) { s.MaxCombo-- },
		"RankInt":                 func(s *hub.Score) { s.RankInt = 2 },
		"Combo":                   func(s *hub.Score) { s.Combo-- },
		"LegacyTotalScore→nil":    func(s *hub.Score) { s.LegacyTotalScore = nil },
		"LegacyTotalScore→值":      func(s *hub.Score) { s.LegacyTotalScore = &legacy2 },
		"BackgroundReprocessing…": func(s *hub.Score) { s.BackgroundReprocessingFailed = true },
		"IsLegacyScore":           func(s *hub.Score) { s.IsLegacyScore = true },
		"DeletePending":           func(s *hub.Score) { s.DeletePending = true },
		"Accuracy":                func(s *hub.Score) { s.Accuracy += 0.01 },
		"Date":                    func(s *hub.Score) { s.Date = s.Date.Add(time.Second) },
		"ModsJson":                func(s *hub.Score) { s.ModsJson = `[]` },
		"StatisticsJson":          func(s *hub.Score) { s.StatisticsJson = `{}` },
		"MaximumStatisticsJson":   func(s *hub.Score) { s.MaximumStatisticsJson = `{}` },
		"Pauses 追加":               func(s *hub.Score) { s.Pauses = append(s.Pauses, 9) },
		"Pauses 置空":               func(s *hub.Score) { s.Pauses = nil },
		"RulesetShortName":        func(s *hub.Score) { s.RulesetShortName = "fruits" },
		"User.Username":           func(s *hub.Score) { s.User.Username = "other" },
		"User.CountryString":      func(s *hub.Score) { s.User.CountryString = "JP" },
	}
	for name, mutate := range writeFace {
		b := a
		mutate(&b)
		if ScoreWriteFaceEqual(a, b, true) || ScoreWriteFaceEqual(a, b, false) {
			t.Errorf("%s 不同应判不等", name)
		}
	}
	// S8 三列：同域在写面内，异域更新不触碰也不比。
	for name, mutate := range map[string]func(*hub.Score){
		"OnlineID":       func(s *hub.Score) { s.OnlineID++ },
		"LegacyOnlineID": func(s *hub.Score) { s.LegacyOnlineID = 7 },
		"User.OnlineID":  func(s *hub.Score) { s.User.OnlineID++ },
	} {
		b := a
		mutate(&b)
		if ScoreWriteFaceEqual(a, b, true) {
			t.Errorf("同域：%s 不同应判不等", name)
		}
		if !ScoreWriteFaceEqual(a, b, false) {
			t.Errorf("异域：%s 不在写面内，应判相等", name)
		}
	}
	// 不写不比：PP 是端本地字段；ID/Hash/Files 是键面。
	b := a
	b.PP = &pp2
	if !ScoreWriteFaceEqual(a, b, true) {
		t.Error("PP 是端本地字段，差异应判相等")
	}
	b = a
	b.ID, b.Files = "id2", []hub.NamedFile{{Hash: "h"}}
	if !ScoreWriteFaceEqual(a, b, true) {
		t.Error("ID/Files 不在写面内，应判相等")
	}
	// 谱面挂接面：目标投影带关系信息时按关系目标比——关系为空（断链）
	// 或指向别的难度都不等；不带关系信息（nil）时退回比 BeatmapHash 列。
	unlinked, otherHash := "", "d-other-difficulty"
	b = a
	b.BeatmapInfoHash = &unlinked
	if ScoreWriteFaceEqual(b, a, true) {
		t.Error("目标行谱面关系为空（断链）应判不等")
	}
	b.BeatmapInfoHash = &otherHash
	if ScoreWriteFaceEqual(b, a, true) {
		t.Error("目标行谱面关系指向别的难度应判不等")
	}
	linked := a.BeatmapHash
	b.BeatmapInfoHash = &linked
	if !ScoreWriteFaceEqual(b, a, true) {
		t.Error("目标行谱面关系已指向载荷难度应判相等")
	}
	b.BeatmapInfoHash, b.BeatmapHash = nil, "d-other-difficulty"
	if ScoreWriteFaceEqual(b, a, true) {
		t.Error("目标行不带关系信息时按 BeatmapHash 列比，不同应判不等")
	}
	// 等价形态：同一时刻的别的时区；nil 与空的 Pauses。
	b = a
	b.Date = a.Date.In(time.FixedZone("x", 3600))
	if !ScoreWriteFaceEqual(a, b, true) {
		t.Error("同时刻异时区应判相等")
	}
	emptyA, emptyB := a, a
	emptyA.Pauses, emptyB.Pauses = nil, []int32{}
	if !ScoreWriteFaceEqual(emptyA, emptyB, true) {
		t.Error("nil 与空 Pauses 应判相等")
	}
}

// TestScoreWriteFaceMatchesWriterResumeCheck 对偶性机械核对：目标行（真实
// realm 读回）与候选载荷的纯函数判定，必须与写入器的重续判定逐字段一致
// ——纯函数说相等 ⟺ Deploy 按重续跳过。每个变体先复位目标行再验证。
// 同域目标（delta，账号域 ppy）S8 三列在写面内；异域目标（g0v0，账号域
// g0v0.top）就地更新既不触碰也不比这三列，两套各核一遍。
func TestScoreWriteFaceMatchesWriterResumeCheck(t *testing.T) {
	t.Run("同域 delta", func(t *testing.T) {
		checkScoreWriteFaceVsWriter(t, fixture.ForkDelta, fixture.VersionDelta)
	})
	t.Run("异域 g0v0", func(t *testing.T) {
		checkScoreWriteFaceVsWriter(t, fixture.ForkG0v0, fixture.VersionG0v0)
	})
}

func checkScoreWriteFaceVsWriter(t *testing.T, targetFork string, schemaVersion uint64) {
	t.Helper()
	lib := mustLib(t)
	ctx := context.Background()
	sameRealm := SameRealm(fixture.ForkLazer, targetFork)

	setFiles := map[string][]byte{}
	set, err := fixture.MaterializeSet(9251, "Face Artist", "Face Title", "mapperF",
		[]fixture.DiffMaterial{{Name: "Only", OsuBytes: []byte("face anchor osu bytes")}}, nil, setFiles)
	if err != nil {
		t.Fatalf("MaterializeSet: %v", err)
	}
	refB, err := fixture.Build(ctx, fixture.Spec{
		ForkID: targetFork, SchemaVersion: schemaVersion,
		DataDir: t.TempDir(),
		Seed:    fixture.Seed{BeatmapSets: []hub.BeatmapSet{set}, Files: setFiles},
	})
	if err != nil {
		t.Fatalf("fixture.Build(%s): %v", targetFork, err)
	}
	files := map[string][]byte{}
	sc := makeScore("d4444444-4444-4444-8444-4444444444f1", set.Beatmaps[0].Hash, "osu",
		[]byte("face replay bytes"), files)
	h := openMemHub(t)
	// canonical 来源 lazer（账号域 ppy）。
	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkLazer, CollectedAt: t0, Scores: []hub.Score{sc}})
	store, err := filestore.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatalf("filestore.Open: %v", err)
	}
	fillStore(t, store, files)
	runner := NewRunner(Deps{Hub: h, Files: filestore.NewEngine(store)})
	if report, err := runner.Deploy(ctx, scorePlan(t, refB.ForkID, refB, []hub.Score{sc}), nil); err != nil || len(report.Applied) != 1 {
		t.Fatalf("首投应落地 1 条: err=%v report=%+v", err, report)
	}
	// 候选载荷经拍板项形态（update + 决定值载荷）进写入器：现场已有同键
	// 行 → 就地更新 → 走重续判定。无 peers（计划未设交集端）。
	deploy := func(want hub.Score) Report {
		t.Helper()
		payload, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := NewPlan(refB.ForkID, []PlanItem{{Kind: hub.KindScore,
			ContentKey: hub.ScoreContentKey(want.BeatmapHash, want.Hash),
			Action:     ActionUpdate, PayloadJSON: string(payload), SourceFork: fixture.ForkLazer}})
		if err != nil {
			t.Fatalf("NewPlan: %v", err)
		}
		plan.Target = refB
		report, err := runner.Deploy(ctx, plan, nil)
		if err != nil {
			t.Fatalf("Deploy: %v（report=%+v）", err, report)
		}
		return report
	}

	legacy2 := int64(1)
	pp2 := 1.5
	for _, v := range []struct {
		name          string
		mutate        func(*hub.Score)
		resume        bool // 期望：写入器按重续判定跳过
		sameRealmOnly bool // 仅同域时在写面内：异域更新不触碰也不比
	}{
		{"原值", func(s *hub.Score) {}, true, false},
		{"ClientVersion", func(s *hub.Score) { s.ClientVersion = "lazer 2026.2002.0" }, false, false},
		{"TotalScore", func(s *hub.Score) { s.TotalScore++ }, false, false},
		{"TotalScoreWithoutMods", func(s *hub.Score) { s.TotalScoreWithoutMods++ }, false, false},
		{"TotalScoreVersion", func(s *hub.Score) { s.TotalScoreVersion++ }, false, false},
		{"MaxCombo", func(s *hub.Score) { s.MaxCombo-- }, false, false},
		{"RankInt", func(s *hub.Score) { s.RankInt = 2 }, false, false},
		{"Combo", func(s *hub.Score) { s.Combo-- }, false, false},
		{"LegacyTotalScore→nil", func(s *hub.Score) { s.LegacyTotalScore = nil }, false, false},
		{"LegacyTotalScore→值", func(s *hub.Score) { s.LegacyTotalScore = &legacy2 }, false, false},
		// PP 是端本地字段：写入器不比也不写——重续跳过。
		{"PP（端本地字段）", func(s *hub.Score) { s.PP = &pp2 }, true, false},
		{"BackgroundReprocessingFailed", func(s *hub.Score) { s.BackgroundReprocessingFailed = true }, false, false},
		{"IsLegacyScore", func(s *hub.Score) { s.IsLegacyScore = true }, false, false},
		{"Accuracy", func(s *hub.Score) { s.Accuracy += 0.01 }, false, false},
		{"Date", func(s *hub.Score) { s.Date = s.Date.Add(time.Second) }, false, false},
		{"OnlineID", func(s *hub.Score) { s.OnlineID++ }, false, true},
		{"LegacyOnlineID", func(s *hub.Score) { s.LegacyOnlineID = 7 }, false, true},
		{"User.OnlineID", func(s *hub.Score) { s.User.OnlineID++ }, false, true},
		{"User.Username", func(s *hub.Score) { s.User.Username = "other" }, false, false},
		{"User.CountryString", func(s *hub.Score) { s.User.CountryString = "JP" }, false, false},
		{"ModsJson", func(s *hub.Score) { s.ModsJson = `[]` }, false, false},
		{"StatisticsJson", func(s *hub.Score) { s.StatisticsJson = `{}` }, false, false},
		{"MaximumStatisticsJson", func(s *hub.Score) { s.MaximumStatisticsJson = `{}` }, false, false},
		{"Pauses 追加", func(s *hub.Score) { s.Pauses = append(s.Pauses, 9) }, false, false},
		{"Pauses 置空", func(s *hub.Score) { s.Pauses = nil }, false, false},
		{"RulesetShortName", func(s *hub.Score) { s.RulesetShortName = "fruits" }, false, false},
	} {
		// 复位：上一变体可能改写过目标行，先写回原值。
		deploy(sc)
		var have hub.Score
		withSetReader(t, lib, refB.RealmPath, func(sr *setReader) {
			have, _ = readScoreRow(t, sr, sc)
		})
		want := sc
		v.mutate(&want)
		adapted, reject := AdaptScoreForIntersection(want, targetFork, nil)
		if reject != "" {
			t.Fatalf("%s：交集拒绝 %q", v.name, reject)
		}
		faceEqual := ScoreWriteFaceEqual(have, adapted, sameRealm)
		report := deploy(want)
		writerResumed := len(report.Applied) == 0 && skipCountOf(report, "重续判定") == 1
		if faceEqual != writerResumed {
			t.Errorf("%s：纯函数判「相等=%v」，写入器重续跳过=%v——两处不一致",
				v.name, faceEqual, writerResumed)
		}
		if wantResume := v.resume || (v.sameRealmOnly && !sameRealm); writerResumed != wantResume {
			t.Errorf("%s：写入器重续跳过=%v，期望 %v（report=%+v）", v.name, writerResumed, wantResume, report)
		}
	}
}

// TestScoreWriteFaceMatchesWriterWhenUnlinked 断链对偶：目标端成绩行的
// BeatmapInfo 关系为空（版本替换解绑后的历史成绩形态），其余列与候选
// 载荷一致。写入器因关系为空不重续（就地更新补链），预演的纯函数必须
// 同样判「不等」——否则拍板项被计入空转，断链永远补不上。
func TestScoreWriteFaceMatchesWriterWhenUnlinked(t *testing.T) {
	lib := mustLib(t)
	ctx := context.Background()

	setFiles := map[string][]byte{}
	set, err := fixture.MaterializeSet(9253, "Link Artist", "Link Title", "mapperL",
		[]fixture.DiffMaterial{{Name: "Only", OsuBytes: []byte("link anchor osu bytes")}}, nil, setFiles)
	if err != nil {
		t.Fatalf("MaterializeSet: %v", err)
	}
	refB, err := fixture.Build(ctx, fixture.Spec{
		ForkID: fixture.ForkDelta, SchemaVersion: fixture.VersionDelta,
		DataDir: t.TempDir(),
		Seed:    fixture.Seed{BeatmapSets: []hub.BeatmapSet{set}, Files: setFiles},
	})
	if err != nil {
		t.Fatalf("fixture.Build(B): %v", err)
	}
	files := map[string][]byte{}
	sc := makeScore("d6666666-6666-4666-8666-6666666666f1", set.Beatmaps[0].Hash, "osu",
		[]byte("link replay bytes"), files)
	h := openMemHub(t)
	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkLazer, CollectedAt: t0, Scores: []hub.Score{sc}})
	store, err := filestore.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatalf("filestore.Open: %v", err)
	}
	fillStore(t, store, files)
	runner := NewRunner(Deps{Hub: h, Files: filestore.NewEngine(store)})
	if report, err := runner.Deploy(ctx, scorePlan(t, refB.ForkID, refB, []hub.Score{sc}), nil); err != nil || len(report.Applied) != 1 {
		t.Fatalf("首投应落地 1 条: err=%v report=%+v", err, report)
	}
	// 解绑：与写入器解绑旧难度成绩同一手法（关系列置 null），其余列不动。
	func() {
		r, err := lib.OpenDynamicReadWrite(refB.RealmPath)
		if err != nil {
			t.Fatalf("写会话打开: %v", err)
		}
		defer r.Close()
		if err := r.BeginWrite(); err != nil {
			t.Fatalf("BeginWrite: %v", err)
		}
		scoreCK, err := r.FindClass("Score")
		if err != nil {
			t.Fatalf("FindClass(Score): %v", err)
		}
		hashKey, err := r.FindProperty(scoreCK, "Hash")
		if err != nil {
			t.Fatalf("FindProperty(Score.Hash): %v", err)
		}
		score, err := r.FindFirstByString(scoreCK, hashKey, sc.Hash)
		if err != nil || score == nil {
			t.Fatalf("定位成绩行: %v", err)
		}
		defer r.ReleaseObject(score)
		bmKey, err := r.FindProperty(scoreCK, "BeatmapInfo")
		if err != nil {
			t.Fatalf("FindProperty(Score.BeatmapInfo): %v", err)
		}
		if err := r.SetNull(score, bmKey); err != nil {
			t.Fatalf("解绑 Score.BeatmapInfo: %v", err)
		}
		if err := r.Commit(); err != nil {
			t.Fatalf("提交解绑: %v", err)
		}
	}()
	// 拍板项（update + 决定值载荷）进写入器：现场已有同键行 → 就地更新。
	decide := func() Report {
		t.Helper()
		payload, err := json.Marshal(sc)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := NewPlan(refB.ForkID, []PlanItem{{Kind: hub.KindScore,
			ContentKey: hub.ScoreContentKey(sc.BeatmapHash, sc.Hash),
			Action:     ActionUpdate, PayloadJSON: string(payload), SourceFork: fixture.ForkLazer}})
		if err != nil {
			t.Fatalf("NewPlan: %v", err)
		}
		plan.Target = refB
		report, err := runner.Deploy(ctx, plan, nil)
		if err != nil {
			t.Fatalf("Deploy: %v（report=%+v）", err, report)
		}
		return report
	}
	adapted, reject := AdaptScoreForIntersection(sc, refB.ForkID, nil)
	if reject != "" {
		t.Fatalf("交集拒绝 %q", reject)
	}
	var have hub.Score
	withSetReader(t, lib, refB.RealmPath, func(sr *setReader) {
		have, _ = readScoreRow(t, sr, sc)
	})
	if have.Hash != sc.Hash || have.BeatmapInfoHash == nil || *have.BeatmapInfoHash != "" {
		t.Fatalf("夹具未造成断链：Hash=%s 关系目标=%v", have.Hash, have.BeatmapInfoHash)
	}
	if ScoreWriteFaceEqual(have, adapted, true) {
		t.Error("断链行与载荷被判「写面相等」——预演会把补链计成空转")
	}
	if report := decide(); len(report.Applied) != 1 || report.Applied[0].Action != ActionUpdate {
		t.Fatalf("拍板项 applied = %+v skipped = %+v，期望 1 条 update（补链）", report.Applied, report.Skipped)
	}
	withSetReader(t, lib, refB.RealmPath, func(sr *setReader) {
		got, _ := readScoreRow(t, sr, sc)
		if got.BeatmapInfoHash == nil || *got.BeatmapInfoHash != sc.BeatmapHash {
			t.Errorf("写后关系目标 = %v，期望挂到难度 %s", got.BeatmapInfoHash, sc.BeatmapHash)
		}
	})
	// 补链后再拍板一次：两边都收敛为空转（纯函数判等 ⟺ 写入器重续）。
	withSetReader(t, lib, refB.RealmPath, func(sr *setReader) {
		have, _ = readScoreRow(t, sr, sc)
	})
	if !ScoreWriteFaceEqual(have, adapted, true) {
		t.Error("补链后纯函数应判相等")
	}
	if report := decide(); len(report.Applied) != 0 || skipCountOf(report, "重续判定") != 1 {
		t.Errorf("补链后重拍 applied = %+v skipped = %+v，期望重续跳过", report.Applied, report.Skipped)
	}
}

// TestSkinWriteFaceMatchesWriterResumeCheck 皮肤版对偶性核对（走 PayloadJSON
// 的拍板项就地更新路径）。
func TestSkinWriteFaceMatchesWriterResumeCheck(t *testing.T) {
	lib := mustLib(t)
	ctx := context.Background()

	files, skins := buildSkinFixture(t)
	refB, err := fixture.Build(ctx, fixture.Spec{
		ForkID: fixture.ForkDelta, SchemaVersion: fixture.VersionDelta,
		DataDir: t.TempDir(), Seed: fixture.Seed{},
	})
	if err != nil {
		t.Fatalf("fixture.Build(B): %v", err)
	}
	h := openMemHub(t)
	applySnap(t, h, hub.Snapshot{ForkID: refB.ForkID, CollectedAt: t0})
	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkLazer, CollectedAt: t0.Add(time.Hour), Skins: skins})
	store, err := filestore.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatalf("filestore.Open: %v", err)
	}
	fillStore(t, store, files)
	runner := NewRunner(Deps{Hub: h, Files: filestore.NewEngine(store)})
	plan, err := BuildPlan(ctx, h, refB, BuildOptions{})
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	if report, err := runner.Deploy(ctx, plan, nil); err != nil || len(report.Applied) != 2 {
		t.Fatalf("首投: err=%v report=%+v", err, report)
	}
	base := skins[0]
	deploy := func(want hub.Skin) Report {
		t.Helper()
		payload, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		p, err := NewPlan(refB.ForkID, []PlanItem{{Kind: hub.KindSkin, ContentKey: base.Hash,
			Action: ActionUpdate, PayloadJSON: string(payload)}})
		if err != nil {
			t.Fatalf("NewPlan: %v", err)
		}
		p.Target = refB
		report, err := runner.Deploy(ctx, p, nil)
		if err != nil {
			t.Fatalf("Deploy: %v（report=%+v）", err, report)
		}
		return report
	}
	for _, v := range []struct {
		name   string
		mutate func(*hub.Skin)
		resume bool
	}{
		{"原值", func(s *hub.Skin) {}, true},
		{"Name", func(s *hub.Skin) { s.Name += "·改" }, false},
		{"Creator", func(s *hub.Skin) { s.Creator += "·改" }, false},
		{"InstantiationInfo", func(s *hub.Skin) { s.InstantiationInfo = "skin.lua" }, false},
	} {
		deploy(base) // 复位
		var have hub.Skin
		withSetReader(t, lib, refB.RealmPath, func(sr *setReader) {
			have, _ = readSkinRow(t, sr, base.Hash)
		})
		want := base
		v.mutate(&want)
		faceEqual := SkinWriteFaceEqual(have, want)
		report := deploy(want)
		writerResumed := len(report.Applied) == 0 && skipCountOf(report, "重续判定") == 1
		if faceEqual != writerResumed || writerResumed != v.resume {
			t.Errorf("%s：纯函数相等=%v，写入器重续跳过=%v，期望 %v（report=%+v）",
				v.name, faceEqual, writerResumed, v.resume, report)
		}
	}
}

// TestDeployScoreDecisionPayloadOverridesTarget 拍板项的决定值载荷优先于
// canonical：目标端已持有同键行、胜者端载荷与 canonical 不同时，写入器按
// 胜者载荷就地改写（「以某端为准」真正生效），PP 等端本地字段不动。
func TestDeployScoreDecisionPayloadOverridesTarget(t *testing.T) {
	lib := mustLib(t)
	ctx := context.Background()

	setFiles := map[string][]byte{}
	set, err := fixture.MaterializeSet(9252, "Win Artist", "Win Title", "mapperW",
		[]fixture.DiffMaterial{{Name: "Only", OsuBytes: []byte("winner anchor osu bytes")}}, nil, setFiles)
	if err != nil {
		t.Fatalf("MaterializeSet: %v", err)
	}
	refB, err := fixture.Build(ctx, fixture.Spec{
		ForkID: fixture.ForkDelta, SchemaVersion: fixture.VersionDelta,
		DataDir: t.TempDir(),
		Seed:    fixture.Seed{BeatmapSets: []hub.BeatmapSet{set}, Files: setFiles},
	})
	if err != nil {
		t.Fatalf("fixture.Build(B): %v", err)
	}
	files := map[string][]byte{}
	canonical := makeScore("d5555555-5555-4555-8555-555555555551", set.Beatmaps[0].Hash, "osu",
		[]byte("winner replay bytes"), files)
	h := openMemHub(t)
	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkLazer, CollectedAt: t0, Scores: []hub.Score{canonical}})
	store, err := filestore.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatalf("filestore.Open: %v", err)
	}
	fillStore(t, store, files)
	runner := NewRunner(Deps{Hub: h, Files: filestore.NewEngine(store)})
	if report, err := runner.Deploy(ctx, scorePlan(t, refB.ForkID, refB, []hub.Score{canonical}), nil); err != nil || len(report.Applied) != 1 {
		t.Fatalf("首投: err=%v report=%+v", err, report)
	}

	// 胜者端投影：同键，TotalScore/Username 与 canonical 不同，PP 也不同
	//（端本地字段，就地更新不得覆写目标值）。
	winner := canonical
	winner.TotalScore = 9999999
	winner.User.Username = "winner-name"
	winnerPP := 1.25
	winner.PP = &winnerPP
	payload, err := json.Marshal(winner)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := NewPlan(refB.ForkID, []PlanItem{{Kind: hub.KindScore,
		ContentKey: hub.ScoreContentKey(winner.BeatmapHash, winner.Hash),
		Action:     ActionUpdate, PayloadJSON: string(payload), SourceFork: fixture.ForkLazer}})
	if err != nil {
		t.Fatalf("NewPlan: %v", err)
	}
	plan.Target = refB
	report, err := runner.Deploy(ctx, plan, nil)
	if err != nil {
		t.Fatalf("Deploy(拍板项): %v", err)
	}
	if len(report.Applied) != 1 || report.Applied[0].Action != ActionUpdate {
		t.Fatalf("拍板项 applied = %+v skipped = %+v，期望 1 条 update", report.Applied, report.Skipped)
	}
	withSetReader(t, lib, refB.RealmPath, func(sr *setReader) {
		got, ok := readScoreRow(t, sr, canonical)
		if !ok {
			t.Fatal("读回缺成绩")
		}
		if got.TotalScore != winner.TotalScore || got.User.Username != winner.User.Username {
			t.Errorf("目标行未按胜者载荷改写：TotalScore=%d（期望 %d）Username=%q（期望 %q）",
				got.TotalScore, winner.TotalScore, got.User.Username, winner.User.Username)
		}
		if got.PP == nil || *got.PP != *canonical.PP {
			t.Errorf("PP 被拍板项覆写（端本地字段不得覆写）：%v，期望保持 %v", got.PP, *canonical.PP)
		}
	})

	// 决定值载荷与内容键不符：不能进写入器。
	misaligned := winner
	misaligned.BeatmapHash = "d-not-the-planned-one"
	payload, _ = json.Marshal(misaligned)
	plan, err = NewPlan(refB.ForkID, []PlanItem{{Kind: hub.KindScore,
		ContentKey: hub.ScoreContentKey(winner.BeatmapHash, winner.Hash),
		Action:     ActionUpdate, PayloadJSON: string(payload)}})
	if err != nil {
		t.Fatalf("NewPlan: %v", err)
	}
	plan.Target = refB
	report, err = runner.Deploy(ctx, plan, nil)
	if err == nil && len(report.FailedBatches) == 0 {
		t.Fatalf("错位的决定值载荷应被拒绝：err=%v report=%+v", err, report)
	}
	if err != nil && !strings.Contains(err.Error(), "与计划项不符") {
		t.Errorf("拒绝原因 = %q，期望含「与计划项不符」", err.Error())
	}
}

// TestDeploySkinDecisionPayloadOverridesTarget 皮肤版：拍板项按胜者载荷
// 改写标量列，目标 Guid 保留（内容键命中，update 不动 ID）。
func TestDeploySkinDecisionPayloadOverridesTarget(t *testing.T) {
	lib := mustLib(t)
	ctx := context.Background()

	files, skins := buildSkinFixture(t)
	refB, err := fixture.Build(ctx, fixture.Spec{
		ForkID: fixture.ForkDelta, SchemaVersion: fixture.VersionDelta,
		DataDir: t.TempDir(), Seed: fixture.Seed{},
	})
	if err != nil {
		t.Fatalf("fixture.Build(B): %v", err)
	}
	h := openMemHub(t)
	applySnap(t, h, hub.Snapshot{ForkID: refB.ForkID, CollectedAt: t0})
	applySnap(t, h, hub.Snapshot{ForkID: fixture.ForkLazer, CollectedAt: t0.Add(time.Hour), Skins: skins})
	store, err := filestore.Open(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatalf("filestore.Open: %v", err)
	}
	fillStore(t, store, files)
	runner := NewRunner(Deps{Hub: h, Files: filestore.NewEngine(store)})
	plan, err := BuildPlan(ctx, h, refB, BuildOptions{})
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	if report, err := runner.Deploy(ctx, plan, nil); err != nil || len(report.Applied) != 2 {
		t.Fatalf("首投: err=%v report=%+v", err, report)
	}
	base := skins[0]
	winner := base
	winner.Creator = "winner-creator"
	payload, err := json.Marshal(winner)
	if err != nil {
		t.Fatal(err)
	}
	plan, err = NewPlan(refB.ForkID, []PlanItem{{Kind: hub.KindSkin, ContentKey: base.Hash,
		Action: ActionUpdate, PayloadJSON: string(payload)}})
	if err != nil {
		t.Fatalf("NewPlan: %v", err)
	}
	plan.Target = refB
	report, err := runner.Deploy(ctx, plan, nil)
	if err != nil || len(report.Applied) != 1 {
		t.Fatalf("拍板项: err=%v report=%+v", err, report)
	}
	withSetReader(t, lib, refB.RealmPath, func(sr *setReader) {
		got, ok := readSkinRow(t, sr, base.Hash)
		if !ok {
			t.Fatal("读回缺皮肤")
		}
		if got.Creator != winner.Creator {
			t.Errorf("Creator = %q，期望按胜者载荷改写为 %q", got.Creator, winner.Creator)
		}
		if got.ID != base.ID && !guidEqual(got.ID, base.ID) {
			t.Errorf("就地更新不得改目标 Guid：%s → %s", base.ID, got.ID)
		}
	})
}
