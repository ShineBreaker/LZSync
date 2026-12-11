package forks_test

// 键位动作枚举数据的自检：钉住 2026-12-11 逐成员核对的结论。g0v0 的
// GlobalAction 与官方成员总数相同而编号错位，此前只按成员计数登记值域
// 上界，没有任何断言能发现——2026-12-08 lazer 的全局键位因此按编号原样
// 写进 g0v0，93 个全局动作挂到了相邻的功能上。

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"lzsync/internal/forks"
)

func TestKeyBindingActionTables(t *testing.T) {
	lazer, _ := forks.Profile("lazer")
	g0v0, _ := forks.Profile("g0v0")
	ez, _ := forks.Profile("ez2lazer")
	delta, _ := forks.Profile("delta")
	stable, _ := forks.Profile("stable")

	// 官方 GlobalAction：0..120，TakeAndUploadScreeshot 在末尾。
	official := lazer.KeyBindingAction.Global
	if len(official) != 121 || official[11] != "TakeScreenshot" ||
		official[12] != "ToggleGameplayMouseButtons" || official[13] != "Back" ||
		official[120] != "TakeAndUploadScreeshot" {
		t.Fatalf("官方 GlobalAction 表与源码不符：长度 %d，[11]=%q [12]=%q [13]=%q [120]=%q",
			len(official), official[11], official[12], official[13], official[120])
	}
	// g0v0：成员总数在 0..120 段与官方相同，但值 12 插入了 TakeAndUpload-
	// Screeshot，官方 12..119 顺延到 13..120；末尾另有 2 个独有成员。
	g := g0v0.KeyBindingAction.Global
	if len(g) != 123 || g[12] != "TakeAndUploadScreeshot" || g[13] != "ToggleGameplayMouseButtons" ||
		g[120] != "EditorSeekToEnd" || g[121] != "ToggleVideoRecording" || g[122] != "ToggleLiveStreaming" {
		t.Fatalf("g0v0 GlobalAction 表与源码不符：长度 %d，[12]=%q [13]=%q [120]=%q [121]=%q [122]=%q",
			len(g), g[12], g[13], g[120], g[121], g[122])
	}
	for v, name := range official {
		want := v
		switch {
		case v >= 12 && v <= 119:
			want = v + 1
		case v == 120:
			want = 12 // 官方把 g0v0 的值 12 那个成员放在了末尾
		}
		if g[want] != name {
			t.Fatalf("官方 %d=%q 在 g0v0 应为 %d，实际 g0v0[%d]=%q", v, name, want, want, g[want])
		}
	}
	// 全局键位：只有 0..11 两端同值同名；13..120 两端同值异名。
	for v := 0; v < 121; v++ {
		a, _ := lazer.KeyBindingActionName(nil, v)
		b, _ := g0v0.KeyBindingActionName(nil, v)
		if same := a == b; same != (v < 12) {
			t.Errorf("全局动作 %d：lazer=%q g0v0=%q，同名=%v，期望 %v", v, a, b, same, v < 12)
		}
	}
	// Ez2Lazer：全局与规则集都与官方逐值同名。
	if len(ez.KeyBindingAction.Global) != len(official) {
		t.Fatalf("ez2lazer GlobalAction 长度 = %d，期望 %d", len(ez.KeyBindingAction.Global), len(official))
	}
	for v, name := range official {
		if ez.KeyBindingAction.Global[v] != name {
			t.Errorf("ez2lazer 全局动作 %d = %q，期望与官方相同 %q", v, ez.KeyBindingAction.Global[v], name)
		}
	}
	// delta：全局是官方前缀 0..98。
	if len(delta.KeyBindingAction.Global) != 99 {
		t.Fatalf("delta GlobalAction 长度 = %d，期望 99", len(delta.KeyBindingAction.Global))
	}
	for v, name := range delta.KeyBindingAction.Global {
		if official[v] != name {
			t.Errorf("delta 全局动作 %d = %q，官方 %q：delta 不是官方的前缀子集", v, name, official[v])
		}
	}
	// 规则集：lazer / g0v0 / ez2lazer 逐值同名；delta 是去掉 Editor* 段的前缀。
	for _, rs := range []string{"osu", "taiko", "fruits", "mania"} {
		base := lazer.KeyBindingAction.Rulesets[rs]
		if len(base) == 0 {
			t.Fatalf("官方规则集 %s 的动作表缺失", rs)
		}
		for v, name := range base {
			if g0v0.KeyBindingAction.Rulesets[rs][v] != name || ez.KeyBindingAction.Rulesets[rs][v] != name {
				t.Errorf("规则集 %s 动作 %d=%q：g0v0=%q ez2lazer=%q，期望与官方同名",
					rs, v, name, g0v0.KeyBindingAction.Rulesets[rs][v], ez.KeyBindingAction.Rulesets[rs][v])
			}
			got, sampled := delta.KeyBindingAction.Rulesets[rs][v]
			switch {
			case v >= 10000:
				if sampled {
					t.Errorf("规则集 %s 的 Editor* 段 %d 不该出现在 delta，实际 %q", rs, v, got)
				}
			case got != name:
				t.Errorf("规则集 %s 动作 %d：delta=%q，期望 %q", rs, v, got, name)
			}
		}
	}
	// 三态：越域（有表、无此值）/ 未取样（无表）/ 正常取名。
	if name, sampled := lazer.KeyBindingActionName(nil, 121); name != "" || !sampled {
		t.Errorf("官方全局 121 应为越域，得到 (%q, %v)", name, sampled)
	}
	if name, sampled := lazer.KeyBindingActionName(nil, -1); name != "" || !sampled {
		t.Errorf("官方全局 -1 应为越域，得到 (%q, %v)", name, sampled)
	}
	bms := "bms"
	if name, sampled := lazer.KeyBindingActionName(&bms, 0); name != "" || sampled {
		t.Errorf("官方没有 bms 规则集，应为未取样，得到 (%q, %v)", name, sampled)
	}
	if name, sampled := lazer.KeyBindingActionName(nil, 12); name != "ToggleGameplayMouseButtons" || !sampled {
		t.Errorf("官方全局 12 = (%q, %v)，期望 ToggleGameplayMouseButtons", name, sampled)
	}
	// 规则集名为空串与 null 同义：按全局查表，不当未取样放行。
	empty := ""
	if name, sampled := lazer.KeyBindingActionName(&empty, 12); name != "ToggleGameplayMouseButtons" || !sampled {
		t.Errorf("规则集名为空串的全局 12 = (%q, %v)，期望 (ToggleGameplayMouseButtons, true)", name, sampled)
	}
	if _, sampled := stable.KeyBindingActionName(nil, 12); sampled {
		t.Error("stable 端键位未取样（NoDeploy），应为未取样")
	}
}

// TestKeyBindingActionTableDigests 用校验和钉住官方的整张枚举表。上面的
// 断言多数让各端互相比对，官方表自己录错一项（比如中段两个成员写反）
// 抓不到。期望值由独立脚本直接解析上游源码的枚举体算出（每行「值 成员
// 名」，按值升序，换行连接后取 SHA-256），不经过本包：官方 c752ffb 的
// osu.Game/Input/Bindings/GlobalActionContainer.cs 与四个规则集的
// <X>InputManager.cs。重核枚举表时同步更新。
func TestKeyBindingActionTableDigests(t *testing.T) {
	digest := func(actions map[int]string) string {
		values := slices.Sorted(maps.Keys(actions))
		lines := make([]string, len(values))
		for i, v := range values {
			lines[i] = strconv.Itoa(v) + " " + actions[v]
		}
		sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
		return hex.EncodeToString(sum[:])
	}
	lazer, _ := forks.Profile("lazer")
	global := map[int]string{}
	for v, name := range lazer.KeyBindingAction.Global {
		global[v] = name
	}
	got := map[string]string{"GlobalAction": digest(global)}
	for rs, actions := range lazer.KeyBindingAction.Rulesets {
		got[rs] = digest(actions)
	}
	want := map[string]string{
		"GlobalAction": "6c3051f25a699ab027b684d68529b737af20b6eae552718992d119b31521b89f",
		"osu":          "b0d5ae301a991a96f6f2949129d33d2770d0c1f5b9a9451062f68d04fc181d1a",
		"taiko":        "1a449a873a306ab7c4e3c6cb44f60cb02b35ba7a942ab104a7729376b83dd1d6",
		"fruits":       "80c1670c134a1800a98b5b35b9187db9563557c77e504b52e6d08c666b4d4ff3",
		"mania":        "efbe0c222a2941e87fe38cc177d92a2c7dcee21548cab1c6e918220921ae6b6c",
	}
	for table, w := range want {
		if got[table] != w {
			t.Errorf("官方 %s 枚举表与上游源码不符：校验和 %s，期望 %s", table, got[table], w)
		}
	}
}
