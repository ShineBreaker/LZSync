package forks_test

import (
	"slices"
	"testing"

	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// TestNoDeployMatchesEntityKindLiterals NoDeploy 用 hub.EntityKind 的字面量
// 跨包耦合（取值 = 字符串）：这里把它对到真实常量上，写错字符串立刻暴露。
// stable 是文件系统端，成绩/键位/模组预设没有投放载体；其余端全可承载。
func TestNoDeployMatchesEntityKindLiterals(t *testing.T) {
	want := []string{string(hub.KindScore), string(hub.KindKeyBinding), string(hub.KindModPreset)}
	sawStable := false
	for _, p := range forks.All() {
		if p.ID == "stable" {
			sawStable = true
			if !slices.Equal(p.NoDeploy, want) {
				t.Errorf("stable.NoDeploy = %q，期望 %q", p.NoDeploy, want)
			}
			for _, k := range want {
				if p.DeploysKind(k) {
					t.Errorf("stable 不应可承载 %s", k)
				}
			}
			continue
		}
		if len(p.NoDeploy) != 0 {
			t.Errorf("%s.NoDeploy = %q，期望空（全部板块可承载）", p.ID, p.NoDeploy)
		}
		for _, k := range want {
			if !p.DeploysKind(k) {
				t.Errorf("%s 应可承载 %s", p.ID, k)
			}
		}
	}
	if !sawStable {
		t.Fatal("注册表缺 stable 端")
	}
}
