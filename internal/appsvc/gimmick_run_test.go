package appsvc

// R6 gimmick 告警端到端回归：delta 含 gimmick section 的谱面集投放预览
//（PrepareRun）应把 deploy 层标记的 Warning 带进逐目标端预览，UI 据此
// 显著呈现（sync_view runSummary）。默认仍可同步（告警不阻断）。

import (
	"strings"
	"testing"

	"lzsync/internal/fixture"
	"lzsync/internal/guard"
)

func TestRunGimmickWarningsInPreview(t *testing.T) {
	seed, err := fixture.DeltaGimmickSeed()
	if err != nil {
		t.Fatalf("DeltaGimmickSeed: %v", err)
	}
	b, _, _, _ := newRunBackendPair(t, guard.NewNoScanGuard(),
		fixture.ForkDelta, fixture.VersionDelta, seed,
		fixture.ForkLazer, fixture.VersionLazer, fixture.Seed{})

	preview, err := b.Sync.PrepareRun()
	if err != nil {
		t.Fatalf("PrepareRun: %v", err)
	}
	var lazerWarnings []string
	for _, tp := range preview.Targets {
		if tp.ForkID == fixture.ForkLazer {
			lazerWarnings = tp.Warnings
		}
	}
	if len(lazerWarnings) == 0 {
		t.Fatalf("lazer 预览应含 gimmick 告警，Targets=%+v", preview.Targets)
	}
	joined := strings.Join(lazerWarnings, " ")
	if !strings.Contains(joined, "gimmick") {
		t.Errorf("告警文案应提及 gimmick（R6）：%q", joined)
	}
	// 告警默认不阻断同步：lazer 仍有可写入项。
	items := 0
	for _, tp := range preview.Targets {
		if tp.ForkID == fixture.ForkLazer {
			items = tp.Items
		}
	}
	if items == 0 {
		t.Error("R6 告警不应阻断同步（lazer 应有可写入项）")
	}
}
