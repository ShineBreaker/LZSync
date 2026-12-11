package deploy

// §0.2-B3 写入列全局交集回归：Plan.ColumnIntersection 非空时，写入器
// 寻址只取交集内的列（交集外的可选列不寻址、不写、不报缺列）。nil
// 交集 = 不限制（旧行为：白名单 ∩ 目标实际列）。

import (
	"context"
	"testing"

	"lzsync/internal/fixture"
)

func TestPrepareWritersRespectColumnIntersection(t *testing.T) {
	lib := mustLib(t)
	ctx := context.Background()
	ref, err := fixture.Build(ctx, fixture.Spec{
		ForkID: fixture.ForkLazer, SchemaVersion: fixture.VersionLazer,
		DataDir: t.TempDir(), Seed: fixture.Seed{},
	})
	if err != nil {
		t.Fatalf("fixture.Build: %v", err)
	}
	r, err := lib.OpenDynamicReadWrite(ref.RealmPath)
	if err != nil {
		t.Fatalf("打开库: %v", err)
	}
	defer r.Close()

	// 交集含结构列（裁掉结构列整面 absent 是语义内行为）+ 身份列与其余
	// 寻址类全列，只裁 Score 的可选标量 MaxCombo/Accuracy/PP。
	allowed := map[string]map[string]bool{
		"Score": {"Hash": true, "BeatmapHash": true, "TotalScore": true,
			"BeatmapInfo": true, "Ruleset": true, "User": true, "Pauses": true, "Files": true},
		"Beatmap":               {"Hash": true, "Hidden": true},
		"Ruleset":               {"ShortName": true, "OnlineID": true, "Name": true, "InstantiationInfo": true, "Available": true},
		"File":                  {"Hash": true},
		"RealmNamedFileUsage":   {"File": true, "Filename": true},
		"RealmUser":             {"OnlineID": true, "Username": true, "CountryString": true},
	}
	w, err := prepareScoreWriter(r, allowed)
	if err != nil || w == nil {
		t.Fatalf("prepareScoreWriter: err=%v w=%v", err, w)
	}
	if w.absent {
		t.Fatalf("不应 absent: %s", w.absentWhy)
	}
	for _, want := range []string{"Hash", "BeatmapHash", "TotalScore"} {
		if _, ok := w.scoreCols[want]; !ok {
			t.Errorf("交集内列 %s 应寻址到", want)
		}
	}
	for _, notWant := range []string{"MaxCombo", "Accuracy", "PP"} {
		if _, ok := w.scoreCols[notWant]; ok {
			t.Errorf("交集外列 %s 不应寻址到", notWant)
		}
	}
	// missingColumns 不报交集外列为缺列。
	for _, m := range w.missingColumns() {
		if m == "Score.MaxCombo" || m == "Score.Accuracy" {
			t.Errorf("交集外列不应报缺列: %v", w.missingColumns())
		}
	}

	// nil 交集（旧行为）照常寻址。
	w2, err := prepareScoreWriter(r, nil)
	if err != nil || w2 == nil || w2.absent {
		t.Fatalf("nil 交集 prepareScoreWriter: err=%v absent=%v", err, w2 != nil && w2.absent)
	}
	if _, ok := w2.scoreCols["MaxCombo"]; !ok {
		t.Error("nil 交集时 MaxCombo 应寻址到（不受限）")
	}
}
