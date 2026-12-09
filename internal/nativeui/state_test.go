package nativeui

// 非 view 逻辑的单元测试：i18n、暂存表、封面缓存、收件箱、路径注册、一轮状态机。

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
	"lzsync/internal/forks"
	"lzsync/internal/hub"
)

// ctxView 建一个空 view 的 Tester，返回其 view 内取到的 Context（状态机方法要 c）。
func ctxView(t *testing.T) (*ui.Tester, *ui.Context) {
	t.Helper()
	var c *ui.Context
	tt := ui.NewTester(func() { c = ui.Current() }, 200, 100)
	if c == nil {
		t.Fatal("view 内取不到 Context")
	}
	return tt, c
}

// settle 推帧直到 cond 成立：goroutine 侧的 Backend 调用经 c.Post 回来要等到下一帧。
// 帧是虚拟时间、不耗真实时间，慢机器（CI 的 macOS runner）上固定帧数可能在 goroutine
// 完成前就跑完，故按真实时间设上限并让出 CPU。
func settle(t *testing.T, tt *ui.Tester, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("5 秒内未就绪")
		}
		tt.Frame()
		time.Sleep(time.Millisecond)
	}
}

// assertClean Tester 的两条硬断言：无未跟踪读、无静态 Effect。
func assertClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) != 0 {
		t.Errorf("Untracked: %v", u)
	}
	if s := tt.StaticEffects(); len(s) != 0 {
		t.Errorf("StaticEffects: %v", s)
	}
}

// testPNG 生成 w×h 纯色 PNG。
func testPNG(w, h int, c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// noisePNG w×h 噪声 PNG：各像素独立随机，编码后字节数与像素数同量级，而缩边后的
// 解码记账远小于它。
func noisePNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < len(img.Pix); i += 4 {
		v := rng.Uint32()
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(v), byte(v>>8), byte(v>>16), 255
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func TestI18n(t *testing.T) {
	if got := T(LangZH, "nav.sync"); got != "同步" {
		t.Errorf("zh nav.sync = %q", got)
	}
	if got := T(LangEN, "nav.sync"); got != "Sync" {
		t.Errorf("en nav.sync = %q", got)
	}
	if got := T(LangZH, "bar.staged", 3); got != "已选 3" {
		t.Errorf("zh bar.staged = %q", got)
	}
	if got := T(LangEN, "btn.writeN", 7); got != "Write 7 items" {
		t.Errorf("en btn.writeN = %q", got)
	}
	// 未知语言回退 zh；缺键回退键名本身
	if got := T(Lang("fr"), "nav.sync"); got != "同步" {
		t.Errorf("fr → zh fallback = %q", got)
	}
	if got := T(LangEN, "nope.key"); got != "nope.key" {
		t.Errorf("missing key = %q", got)
	}
	if got := T(LangZH, "kind.score"); got != "成绩" {
		t.Errorf("KindLabel score = %q", got)
	}
	if got := KindLabel(LangZH, string(hub.KindBeatmapSet)); got != "谱面集" {
		t.Errorf("KindLabel = %q", got)
	}
	for _, tc := range []struct {
		n    int64
		want string
	}{{0, "0B"}, {1023, "1023B"}, {1536, "2KiB"}, {3 << 20, "3MiB"}, {1536 << 20, "1.5GiB"}} {
		if got := FormatBytes(tc.n); got != tc.want {
			t.Errorf("FormatBytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
	// 备份时间戳：basename 里 .YYYYMMDDTHHMMSS.mmmZ → 本地「MM-DD HH:MM」；不匹配原样返回 basename
	if got := FormatBackupTime("/backups/lazer-2026.20261201T031500.123Z"); len(got) != 11 || got[2] != '-' || got[5] != ' ' {
		t.Errorf("FormatBackupTime = %q", got)
	}
	if got := FormatBackupTime("/backups/readme.txt"); got != "readme.txt" {
		t.Errorf("FormatBackupTime 非时间戳 = %q", got)
	}
	if title, sub := SplitSummary("Artist - Title"); title != "Title" || sub != "Artist" {
		t.Errorf("SplitSummary = %q / %q", title, sub)
	}
	if title, sub := SplitSummary("Only"); title != "Only" || sub != "" {
		t.Errorf("SplitSummary 无分隔 = %q / %q", title, sub)
	}
}

func TestStagedTable(t *testing.T) {
	st := NewStagedTable()
	if st.Len() != 0 || len(st.All()) != 0 {
		t.Fatal("新表应为空")
	}
	v0 := st.Version().Peek()
	st.Put(StagedEntry{Kind: hub.KindCollection, ContentKey: "b", Label: "B", Action: StageWinner, Winner: "delta"})
	st.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "a", Action: StageSelect})
	if st.Len() != 2 || st.Version().Peek() == v0 {
		t.Fatalf("Put 后 Len=%d version 未变", st.Len())
	}
	if e, ok := st.Get(hub.KindCollection, "b"); !ok || e.Winner != "delta" {
		t.Fatalf("Get = %+v %v", e, ok)
	}
	if _, ok := st.Get(hub.KindCollection, "zzz"); ok {
		t.Fatal("不存在的键应 ok=false")
	}
	// 覆盖同键不增条目
	st.Put(StagedEntry{Kind: hub.KindCollection, ContentKey: "b", Action: StageReject})
	if st.Len() != 2 {
		t.Fatalf("覆盖后 Len=%d", st.Len())
	}
	if e, _ := st.Get(hub.KindCollection, "b"); e.Action != StageReject || e.Winner != "" {
		t.Fatalf("覆盖后 = %+v", e)
	}
	all := st.All()
	if len(all) != 2 || all[0].Kind != hub.KindBeatmapSet || all[1].ContentKey != "b" {
		t.Fatalf("All 排序 = %+v", all)
	}
	// All 是副本：改它不影响表
	all[0].ContentKey = "mutated"
	if e, _ := st.Get(hub.KindBeatmapSet, "a"); e.ContentKey != "a" {
		t.Fatal("All 应返回副本")
	}
	st.Remove(hub.KindCollection, "b")
	if st.Len() != 1 {
		t.Fatalf("Remove 后 Len=%d", st.Len())
	}
	v1 := st.Version().Peek()
	st.Remove(hub.KindCollection, "b") // 不存在：不动版本
	if st.Version().Peek() != v1 {
		t.Fatal("移除不存在的键不应变版本")
	}
	st.Clear()
	if st.Len() != 0 {
		t.Fatal("Clear 后应为空")
	}
	st.Clear() // 空表：不动版本
	if st.Version().Peek() != v1+1 {
		t.Fatalf("Clear 版本 = %d", st.Version().Peek())
	}
}

func TestCoverCache(t *testing.T) {
	tt, c := ctxView(t)
	raw := testPNG(4, 4, color.RGBA{R: 255, A: 255})
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)
	fake := newFakeBackend()
	fake.covers["good"] = dataURL
	fake.covers["bad"] = "data:image/png;base64,@@@@"
	cost := coverCost(4, 4)
	cache := NewCoverCache(2 * cost) // 按解码像素记账：够两张 4×4，远小于 data URL 长度

	// 同键并发请求只打一次后端；成功后 Get 命中，记账是解码字节而非 data URL 长度
	cache.Request(c, fake, "good")
	cache.Request(c, fake, "good")
	settle(t, tt, func() bool { return cache.Get("good") != nil })
	if n := fake.called("CoverImage"); n != 1 {
		t.Fatalf("CoverImage 调用 %d 次，应为 1（去重）", n)
	}
	if w, h := cache.Get("good").Size(); w != 4 || h != 4 {
		t.Fatalf("封面尺寸 = %dx%d", w, h)
	}
	if cache.used != cost {
		t.Fatalf("记账应按解码像素字节：used=%d want=%d", cache.used, cost)
	}

	// 坏数据：标记失败、不重试
	cache.Request(c, fake, "bad")
	settle(t, tt, func() bool { return fake.called("CoverImage") == 2 && !cache.loading["bad"] })
	if cache.Get("bad") != nil {
		t.Fatal("坏数据不应入缓存")
	}
	cache.Request(c, fake, "bad")
	tt.Frame()
	tt.Frame()
	if n := fake.called("CoverImage"); n != 2 {
		t.Fatalf("失败键不应重试，调用 %d 次", n)
	}

	// 预算只够两张：第三张到来时淘汰最早的，用量始终不超预算
	fake.covers["good2"] = dataURL
	fake.covers["good3"] = dataURL
	cache.Request(c, fake, "good2")
	settle(t, tt, func() bool { return cache.Get("good2") != nil })
	cache.Request(c, fake, "good3")
	settle(t, tt, func() bool { return cache.Get("good3") != nil })
	if cache.Get("good") != nil || cache.Get("good2") == nil {
		t.Fatal("超出预算时最早的一张应被淘汰")
	}
	if cache.used != 2*cost || len(cache.order) != 2 || len(cache.sizes) != 2 {
		t.Fatalf("used=%d order=%d sizes=%d", cache.used, len(cache.order), len(cache.sizes))
	}

	cache.Clear()
	if cache.Get("good3") != nil || cache.used != 0 || len(cache.order) != 0 || len(cache.failed) != 0 {
		t.Fatal("Clear 后应为空")
	}
	assertClean(t, tt)
}

// TestCoverCacheDecodedBudget 大封面缩边后按解码像素记账：data URL 比预算还长也不
// 拒绝；单张解码成本就超预算的才跳过（不超预算、不重试）。
func TestCoverCacheDecodedBudget(t *testing.T) {
	tt, c := ctxView(t)
	// 1024×600 噪声图的字节数远超缩边后（512×300）的记账，按 data URL 长度会被误拒。
	fake := newFakeBackend()
	fake.covers["big"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(noisePNG(1024, 600))
	cost := coverCost(512, 300)
	if len(fake.covers["big"]) <= cost {
		t.Fatalf("测试图只有 %d 字节，压不过解码记账 %d", len(fake.covers["big"]), cost)
	}
	cache := NewCoverCache(cost)
	// 2.4 MB 的 base64 解码在 goroutine 上要几毫秒，比 settle 的 200 帧长：按时间等。
	waitLoaded := func(cache *CoverCache, key string) {
		t.Helper()
		for i := 0; i < 2000 && cache.loading[key]; i++ {
			tt.Frame()
			time.Sleep(time.Millisecond)
		}
		if cache.loading[key] {
			t.Fatalf("%q 2000 毫秒内未加载完", key)
		}
	}
	cache.Request(c, fake, "big")
	waitLoaded(cache, "big")
	bmp := cache.Get("big")
	if bmp == nil {
		t.Fatal("大封面不应按 data URL 长度拒绝")
	}
	if w, h := bmp.Size(); w != 512 || h != 300 {
		t.Fatalf("应缩到最长边 %d：%dx%d", coverMaxSide, w, h)
	}
	if cache.used != cost || cache.used > cache.budget {
		t.Fatalf("used=%d budget=%d", cache.used, cache.budget)
	}

	// 单张就超预算：不入缓存、用量不超预算，且按失败记不重试
	tiny := NewCoverCache(cost - 1)
	tiny.Request(c, fake, "big")
	waitLoaded(tiny, "big")
	if tiny.Get("big") != nil || tiny.used != 0 || len(tiny.order) != 0 || !tiny.failed["big"] {
		t.Fatalf("超预算的单张应跳过：used=%d order=%d failed=%v", tiny.used, len(tiny.order), tiny.failed)
	}
	before := fake.called("CoverImage")
	tiny.Request(c, fake, "big")
	tt.Frame()
	tt.Frame()
	if fake.called("CoverImage") != before {
		t.Fatal("超预算的封面不应重试")
	}
	assertClean(t, tt)
}

func TestLoadInbox(t *testing.T) {
	fake := newFakeBackend()
	fake.conflicts = []appsvc.ConflictRow{
		{Kind: "beatmap_set", ContentKey: "k2", Label: "B", Forks: []string{"g0v0", "delta"}, BaselineFork: "delta"},
		{Kind: "collection", ContentKey: "k1", Label: "", Forks: []string{"lazer"}},
	}
	fake.library[hub.KindBeatmapSet] = []appsvc.LibraryItem{
		{Kind: hub.KindBeatmapSet, ContentKey: "k3", Summary: "S3", State: "confirm",
			Forks: []appsvc.ForkCoverage{{ForkID: "lazer", State: "confirm"}, {ForkID: "delta", State: "ok"}, {ForkID: "g0v0", State: "confirm"}}},
		{Kind: hub.KindBeatmapSet, ContentKey: "k4", Summary: "S4", State: "ok"},
	}
	items, err := LoadInbox(fake)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("items = %+v", items)
	}
	want := []InboxItem{
		{Mode: InboxConflict, Kind: hub.KindBeatmapSet, ContentKey: "k2", Label: "B", Holders: []string{"delta", "g0v0"}, BaselineFork: "delta"},
		{Mode: InboxConflict, Kind: hub.KindCollection, ContentKey: "k1", Label: "k1", Holders: []string{"lazer"}},
		{Mode: InboxConfirm, Kind: hub.KindBeatmapSet, ContentKey: "k3", Label: "S3", Holders: []string{"g0v0", "lazer"}},
	}
	if !slices.EqualFunc(items, want, inboxItemEqual) {
		t.Fatalf("items = %+v\nwant %+v", items, want)
	}
	// 原始 Forks 切片不被排序改动
	if fake.conflicts[0].Forks[0] != "g0v0" {
		t.Fatal("LoadInbox 不应改动后端返回的切片")
	}
	// 后端出错原样返回
	fake.errs["Conflicts"] = errCancelled
	if _, err := LoadInbox(fake); err != errCancelled {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadInboxDeduplicatesConfirmByIdentity(t *testing.T) {
	fake := newFakeBackend()
	fake.baseline = "lazer"
	fake.library[hub.KindBeatmapSet] = []appsvc.LibraryItem{
		{Kind: hub.KindBeatmapSet, ContentKey: "h1", IdentityKey: "meta:a|b|c", Summary: "Dance", State: "confirm",
			Forks: []appsvc.ForkCoverage{{ForkID: "delta", State: "confirm"}, {ForkID: "lazer", State: "confirm"}}},
		{Kind: hub.KindBeatmapSet, ContentKey: "h2", IdentityKey: "meta:a|b|c", Summary: "Dance", State: "confirm",
			Forks: []appsvc.ForkCoverage{{ForkID: "g0v0", State: "confirm"}, {ForkID: "ez2lazer", State: "confirm"}}},
	}
	items, err := LoadInbox(fake)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("同身份待确认应归并成一行：%d %+v", len(items), items)
	}
	if items[0].BaselineFork != "lazer" || len(items[0].Holders) != 4 {
		t.Fatalf("归并后应保留全部持有端与基准端：%+v", items[0])
	}
}

func TestRegisterPaths(t *testing.T) {
	fake := newFakeBackend()
	fake.registered["/p/delta"] = forks.LibraryRef{ForkID: "delta", RealmPath: "/p/delta"}
	fake.registered["/p/dup"] = forks.LibraryRef{RealmPath: "/p/dup", DiskVersion: 7}
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	st.RegisterPaths(c, []string{"/p/delta", "/p/unknown", "/p/dup", "/p/dup"})
	settle(t, tt, func() bool { return fake.called("Register") == 4 && len(st.PendingClients.Peek()) == 2 })
	refs := st.PendingClients.Peek()
	if len(refs) != 2 || !slices.ContainsFunc(refs, func(r forks.LibraryRef) bool { return r.RealmPath == "/p/unknown" && r.ForkID == "" }) ||
		!slices.ContainsFunc(refs, func(r forks.LibraryRef) bool { return r.RealmPath == "/p/dup" && r.DiskVersion == 7 }) {
		t.Fatalf("PendingClients = %+v", refs)
	}
	// 注册出错：toast，不进待指派
	fake.errs["Register"] = errCancelled
	st.RegisterPaths(c, []string{"/p/fail"})
	settle(t, tt, func() bool { return fake.called("Register") == 5 && int(st.Data.Peek()) == 5 }) // 每次回调都 Bump
	if len(st.PendingClients.Peek()) != 2 {
		t.Fatal("失败的路径不应进待指派")
	}
	assertClean(t, tt)
}

func TestRunStateFullRound(t *testing.T) {
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{RunID: "r1", Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 2}, {ForkID: "g0v0", Items: 1}}}
	fake.report = appsvc.RunReport{Forks: []appsvc.ForkRunReport{{ForkID: "delta"}}}
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	if !r.CanStart() || r.Phase.Peek() != RunIdle {
		t.Fatal("初始应 idle 且可起步")
	}
	r.StartAll(c, st)
	if r.Phase.Peek() != RunPreparing || r.Source.Peek() != RunAll {
		t.Fatalf("起步后 %v/%v", r.Phase.Peek(), r.Source.Peek())
	}
	if r.CanStart() {
		t.Fatal("busy 期不可起步")
	}
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady })
	if r.Total.Peek() != 3 || r.Preview.Peek() == nil || r.Preview.Peek().RunID != "r1" {
		t.Fatalf("ready: total=%d preview=%+v", r.Total.Peek(), r.Preview.Peek())
	}
	r.Confirm(c, st)
	if r.Phase.Peek() != RunCommitting {
		t.Fatalf("确认后相位 %v", r.Phase.Peek())
	}
	settle(t, tt, func() bool { return r.Phase.Peek() == RunDone })
	if fake.committed == nil || !slices.Equal(fake.committed, []string{"r1"}) || r.Report.Peek() == nil {
		t.Fatalf("committed=%v report=%+v", fake.committed, r.Report.Peek())
	}
	// 全量轮停在 done（TS afterDone 只对勾选轮定时回 idle）；done 仍可起步
	tt.Advance(1900 * time.Millisecond)
	if r.Phase.Peek() != RunDone || !r.CanStart() {
		t.Fatalf("全量轮 done 应保持且可再起步，现为 %v", r.Phase.Peek())
	}
	r.Confirm(c, st)
	if len(fake.committed) != 1 {
		t.Fatal("done 下 Confirm 应无操作")
	}
	// 再次全量轮：reset 清掉上轮报告
	r.StartAll(c, st)
	if r.Report.Peek() != nil || r.Phase.Peek() != RunPreparing {
		t.Fatalf("再起步 report=%+v phase=%v", r.Report.Peek(), r.Phase.Peek())
	}
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady && fake.called("PrepareRun") == 2 })
	assertClean(t, tt)
}

func TestRunStateZeroItemsAutoIdle(t *testing.T) {
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{RunID: "r0"}
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	r.StartAll(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady })
	if r.Total.Peek() != 0 {
		t.Fatalf("total = %d", r.Total.Peek())
	}
	// 1 秒时仍 ready，2 秒后回 idle
	tt.Advance(1 * time.Second)
	if r.Phase.Peek() != RunReady {
		t.Fatalf("1 秒时应仍 ready，现为 %v", r.Phase.Peek())
	}
	tt.Advance(1200 * time.Millisecond)
	if r.Phase.Peek() != RunIdle || r.Preview.Peek() != nil {
		t.Fatalf("0 项 2 秒后应回 idle 并清预览：%v %v", r.Phase.Peek(), r.Preview.Peek())
	}
	assertClean(t, tt)
}

func TestRunStateCancelWhilePreparing(t *testing.T) {
	fake := newFakeBackend()
	fake.prepareGate = make(chan struct{})
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	r.StartAll(c, st)
	settle(t, tt, func() bool { return fake.called("PrepareRun") == 1 }) // goroutine 卡在门上
	if r.Phase.Peek() != RunPreparing {
		t.Fatalf("应在 preparing，现为 %v", r.Phase.Peek())
	}
	r.Cancel(c, st) // 置取消标志
	if !fake.cancelled || r.Phase.Peek() != RunPreparing {
		t.Fatal("Cancel 后应已通知后端、相位仍 preparing 直到在途调用返回")
	}
	close(fake.prepareGate)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunIdle })
	if r.Preview.Peek() != nil || r.Total.Peek() != 0 {
		t.Fatal("取消后应清预览")
	}
	// ready 时取消：本地丢弃，不打后端
	fake.mu.Lock()
	fake.cancelled = false
	fake.mu.Unlock()
	fake.preview = appsvc.RunPreview{RunID: "r9", Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 1}}}
	r.StartAll(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady })
	before := fake.called("CancelRun")
	r.Cancel(c, st)
	if r.Phase.Peek() != RunIdle || r.Preview.Peek() != nil || r.Total.Peek() != 0 || fake.called("CancelRun") != before {
		t.Fatal("ready 取消应只丢本地预览")
	}
	assertClean(t, tt)
}

func TestRunStatePrepareError(t *testing.T) {
	fake := newFakeBackend()
	fake.errs["PrepareRun"] = errCancelled
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	r.StartAll(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunIdle && fake.called("PrepareRun") == 1 })
	if !r.CanStart() {
		t.Fatal("失败后应可再次起步")
	}
	assertClean(t, tt)
}

func TestRunStateStagedRound(t *testing.T) {
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{RunID: "r2", Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 1}}}
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "pick", Action: StageWinner, Winner: "delta"})
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "rej", Action: StageReject})
	st.Staged.Put(StagedEntry{Kind: hub.KindCollection, ContentKey: "keep", Action: StageKeep})
	r.StartStaged(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady })
	// 否决与保留已先处置并从表摘除；只剩勾选项进 PrepareSelected
	if !slices.Equal(fake.rejected, []string{"beatmap_set|rej"}) {
		t.Fatalf("rejected = %v", fake.rejected)
	}
	if len(fake.kept) != 1 || fake.kept[0] != (appsvc.Selection{Kind: hub.KindCollection, ContentKey: "keep"}) {
		t.Fatalf("kept = %+v", fake.kept)
	}
	if len(fake.preparedSel) != 1 || !slices.Equal(fake.preparedSel[0], []appsvc.Selection{{Kind: hub.KindBeatmapSet, ContentKey: "pick", Winner: "delta"}}) {
		t.Fatalf("preparedSel = %+v", fake.preparedSel)
	}
	if st.Staged.Len() != 1 || r.Source.Peek() != RunSelection || r.Total.Peek() != 1 {
		t.Fatalf("staged=%d source=%v total=%d", st.Staged.Len(), r.Source.Peek(), r.Total.Peek())
	}
	r.Confirm(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunDone })
	if r.DoneFlash.Peek() != 3 { // TS 闪示 execStaged.length：含已处置的否决 / 保留项
		t.Fatalf("DoneFlash = %d", r.DoneFlash.Peek())
	}
	// 闪示期间暂存项还在，1.8 秒后摘除并回 idle
	if st.Staged.Len() != 1 {
		t.Fatal("闪示期间暂存项应仍在")
	}
	tt.Advance(1900 * time.Millisecond)
	if st.Staged.Len() != 0 || r.Phase.Peek() != RunIdle || r.DoneFlash.Peek() != 0 {
		t.Fatalf("闪示后 staged=%d phase=%v flash=%d", st.Staged.Len(), r.Phase.Peek(), r.DoneFlash.Peek())
	}
	assertClean(t, tt)
}

func TestRunStateStagedDisposeOnly(t *testing.T) {
	fake := newFakeBackend()
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "rej", Action: StageReject})
	st.Staged.Put(StagedEntry{Kind: hub.KindCollection, ContentKey: "keep", Action: StageKeep})
	r.StartStaged(c, st)
	// 无剩余勾选：直接闪示「✓ 2」，不 PrepareSelected
	settle(t, tt, func() bool { return r.Phase.Peek() == RunDone })
	if r.DoneFlash.Peek() != 2 || fake.called("PrepareSelected") != 0 || len(fake.kept) != 1 || len(fake.rejected) != 1 {
		t.Fatalf("flash=%d prepare=%d kept=%v rejected=%v", r.DoneFlash.Peek(), fake.called("PrepareSelected"), fake.kept, fake.rejected)
	}
	if st.Staged.Len() != 0 {
		t.Fatalf("处置项应已摘除，剩 %d", st.Staged.Len())
	}
	tt.Advance(1900 * time.Millisecond)
	if r.Phase.Peek() != RunIdle || r.DoneFlash.Peek() != 0 {
		t.Fatal("闪示后应回 idle")
	}
	assertClean(t, tt)
}

func TestRunStateStagedRejectErrorStops(t *testing.T) {
	fake := newFakeBackend()
	fake.errs["RejectPairing"] = errCancelled
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "rej", Action: StageReject})
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "pick", Action: StageSelect})
	r.StartStaged(c, st)
	settle(t, tt, func() bool { return fake.called("RejectPairing") == 1 })
	tt.Frame()
	tt.Frame()
	if r.Phase.Peek() != RunIdle || st.Staged.Len() != 2 || fake.called("PrepareSelected") != 0 {
		t.Fatalf("否决失败应停在 idle 且不动暂存表：phase=%v staged=%d", r.Phase.Peek(), st.Staged.Len())
	}
	assertClean(t, tt)
}

// TestRunStateStagedReentrant 处置链在途期间：起步即 busy，再点「同步」不重跑链。
func TestRunStateStagedReentrant(t *testing.T) {
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{RunID: "r3", Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 1}}}
	fake.disposeGate = make(chan struct{})
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "rej", Action: StageReject})
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "pick", Action: StageSelect})
	r.StartStaged(c, st)
	if r.Phase.Peek() != RunPreparing || r.Source.Peek() != RunSelection || r.CanStart() {
		t.Fatalf("起步即应 busy：phase=%v source=%v canStart=%v", r.Phase.Peek(), r.Source.Peek(), r.CanStart())
	}
	settle(t, tt, func() bool { return fake.called("RejectPairing") == 1 }) // 否决卡在门上
	r.StartStaged(c, st)                                                    // 处置链在途再点一次：无效
	tt.Frame()
	tt.Frame()
	close(fake.disposeGate)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady })
	if fake.called("RejectPairing") != 1 || fake.called("PrepareSelected") != 1 || len(fake.preparedSel) != 1 ||
		!slices.Equal(fake.preparedSel[0], []appsvc.Selection{{Kind: hub.KindBeatmapSet, ContentKey: "pick"}}) {
		t.Fatalf("重复起步不应重跑处置链：reject=%d prepare=%d sel=%+v", fake.called("RejectPairing"), fake.called("PrepareSelected"), fake.preparedSel)
	}
	assertClean(t, tt)
}

// TestRunStateStagedCancelDuringDispose 处置链在途时取消：不等后端直接回 idle；在途
// 调用回来后不再推进（不 PrepareSelected、不闪示），暂存表保留未处置的项。
func TestRunStateStagedCancelDuringDispose(t *testing.T) {
	fake := newFakeBackend()
	fake.disposeGate = make(chan struct{})
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "rej", Action: StageReject})
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "pick", Action: StageSelect})
	r.StartStaged(c, st)
	settle(t, tt, func() bool { return fake.called("RejectPairing") == 1 })
	r.Cancel(c, st)
	if r.Phase.Peek() != RunIdle || !r.CanStart() || fake.called("CancelRun") != 0 {
		t.Fatalf("处置链在途取消应直接回 idle：phase=%v cancelRun=%d", r.Phase.Peek(), fake.called("CancelRun"))
	}
	close(fake.disposeGate)
	tt.Frame()
	tt.Frame()
	if r.Phase.Peek() != RunIdle || fake.called("PrepareSelected") != 0 || r.DoneFlash.Peek() != 0 || st.Staged.Len() != 2 {
		t.Fatalf("取消后在途回调不应推进：phase=%v prepare=%d flash=%d staged=%d", r.Phase.Peek(), fake.called("PrepareSelected"), r.DoneFlash.Peek(), st.Staged.Len())
	}
	assertClean(t, tt)
}

// TestRunStateZeroItemsReenterReady 0 项 ready 取消后 2 秒内再进 ready(0)：旧定时器已取消
// 且按代数作废，不会把新一轮提前打回 idle。
func TestRunStateZeroItemsReenterReady(t *testing.T) {
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{RunID: "r0"}
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	r.StartAll(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady })
	tt.Advance(500 * time.Millisecond)
	r.Cancel(c, st)
	r.StartAll(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady })
	tt.Advance(1600 * time.Millisecond) // 旧定时器在首轮 ready 后 2 秒处触发
	if r.Phase.Peek() != RunReady || r.Preview.Peek() == nil {
		t.Fatalf("旧定时器不应打断新一轮的 ready：%v", r.Phase.Peek())
	}
	tt.Advance(1000 * time.Millisecond) // 新一轮 ready 后满 2 秒
	if r.Phase.Peek() != RunIdle || r.Preview.Peek() != nil {
		t.Fatalf("新一轮 2 秒后应回 idle：%v", r.Phase.Peek())
	}
	assertClean(t, tt)
}

// TestRunStateAfterDonePreservesRestaged 闪示 1.8 秒内同一行被改选：是新的决定，闪示结束
// 后保留；没动过的执行项照常摘除。
func TestRunStateAfterDonePreservesRestaged(t *testing.T) {
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{RunID: "r4", Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 2}}}
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	r := st.Run
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "pick", Action: StageSelect})
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "same", Action: StageSelect})
	r.StartStaged(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunReady })
	r.Confirm(c, st)
	settle(t, tt, func() bool { return r.Phase.Peek() == RunDone })
	st.Staged.Put(StagedEntry{Kind: hub.KindBeatmapSet, ContentKey: "pick", Action: StageWinner, Winner: "delta"})
	tt.Advance(1900 * time.Millisecond)
	if st.Staged.Len() != 1 {
		t.Fatalf("闪示后应只剩改选的那条：staged=%d", st.Staged.Len())
	}
	if e, ok := st.Staged.Get(hub.KindBeatmapSet, "pick"); !ok || e.Action != StageWinner || e.Winner != "delta" {
		t.Fatalf("改选的项应原样保留：%+v %v", e, ok)
	}
	if _, ok := st.Staged.Get(hub.KindBeatmapSet, "same"); ok || r.Phase.Peek() != RunIdle || r.DoneFlash.Peek() != 0 {
		t.Fatal("没动过的执行项应摘除并回 idle")
	}
	assertClean(t, tt)
}

func TestHandleProgress(t *testing.T) {
	r := NewRunState()
	near := func(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-5 }
	lane := func(id string) LaneProgress { return r.Lanes.Peek()[id] }

	// idle：忽略
	r.HandleProgress(appsvc.ProgressEvent{Stage: "guard", ForkID: "delta", Current: 1, Total: 1})
	if len(r.Lanes.Peek()) != 0 {
		t.Fatal("idle 时不应记进度")
	}
	r.Phase.Set(RunPreparing)
	// 全局事件（ForkID 空）更新实时状态文字但不改轨道
	r.HandleProgress(appsvc.ProgressEvent{Stage: "project", ForkID: "", Current: 10, Total: 10, Message: "正在汇总"})
	if len(r.Lanes.Peek()) != 0 {
		t.Fatal("全局事件不应改轨道")
	}
	if r.Status.Peek() != "正在汇总" {
		t.Fatalf("全局事件应更新 Status：%q", r.Status.Peek())
	}
	// 未知阶段忽略
	r.HandleProgress(appsvc.ProgressEvent{Stage: "zzz", ForkID: "delta", Current: 10, Total: 10})
	if len(r.Lanes.Peek()) != 0 {
		t.Fatal("未知阶段应忽略")
	}
	// 收集三段：project 一半 → 1/6；apply 完 → 2/3；不回退
	r.HandleProgress(appsvc.ProgressEvent{Stage: "project", ForkID: "delta", Current: 5, Total: 10})
	if !near(lane("delta").Pull, 1.0/6) || lane("delta").Write != 0 {
		t.Fatalf("lane = %+v", lane("delta"))
	}
	r.HandleProgress(appsvc.ProgressEvent{Stage: "apply", ForkID: "delta", Current: 10, Total: 10})
	if !near(lane("delta").Pull, 2.0/3) {
		t.Fatalf("lane = %+v", lane("delta"))
	}
	r.HandleProgress(appsvc.ProgressEvent{Stage: "project", ForkID: "delta", Current: 0, Total: 10})
	if !near(lane("delta").Pull, 2.0/3) {
		t.Fatal("进度不应回退")
	}
	// preparing 时 write 阶段忽略；Total 0 视作 0
	r.HandleProgress(appsvc.ProgressEvent{Stage: "guard", ForkID: "delta", Current: 1, Total: 1})
	r.HandleProgress(appsvc.ProgressEvent{Stage: "adopt", ForkID: "lazer", Current: 0, Total: 0})
	if lane("delta").Write != 0 || lane("lazer").Pull != 2.0/3 {
		t.Fatalf("lanes = %+v", r.Lanes.Peek())
	}
	// committing：write 阶段一半 → 0.7；另一端独立
	r.Phase.Set(RunCommitting)
	r.HandleProgress(appsvc.ProgressEvent{Stage: "write", ForkID: "delta", Current: 1, Total: 2})
	r.HandleProgress(appsvc.ProgressEvent{Stage: "guard", ForkID: "g0v0", Current: 1, Total: 1})
	if !near(lane("delta").Write, 0.7) || !near(lane("g0v0").Write, 0.2) || !near(lane("delta").Pull, 2.0/3) {
		t.Fatalf("lanes = %+v", r.Lanes.Peek())
	}
	// 超过 Total 视作 1
	r.HandleProgress(appsvc.ProgressEvent{Stage: "verify", ForkID: "g0v0", Current: 5, Total: 2})
	if !near(lane("g0v0").Write, 1) {
		t.Fatalf("lane g0v0 = %+v", lane("g0v0"))
	}
}

func TestRunStateZeroItemsFeedbackReasons(t *testing.T) {
	// 1) 端被跳过导致 0 项 → 明确提示跳过原因，不静默回空闲
	fake := newFakeBackend()
	fake.preview = appsvc.RunPreview{
		RunID:   "r-skip-fork",
		Skipped: []appsvc.RunSkippedFork{{ForkID: "lazer", Reason: "打开库失败: permission denied"}},
	}
	tt, c := ctxView(t)
	st := NewAppState(fake, 0)
	st.Run.StartAll(c, st)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	if !tt.HasText("无可写入项（1 端被跳过）") || !tt.HasText("permission denied") {
		t.Fatalf("跳过端 0 项应提示具体原因：%v", tt.Texts())
	}
	tt.Advance(2100 * time.Millisecond)

	// 2) 所选项全被跳过导致 0 项 → 提示跳过项数
	fake.preview = appsvc.RunPreview{
		RunID:   "r-skip-items",
		Targets: []appsvc.RunTargetPreview{{ForkID: "delta", Items: 0, Breakdown: map[string]int{"beatmap_set|skip": 4}}},
	}
	st.Run.StartAll(c, st)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	if !tt.HasText("无可写入项（跳过 4 项）") {
		t.Fatalf("跳过项 0 项应提示跳过项数：%v", tt.Texts())
	}
	tt.Advance(2100 * time.Millisecond)

	// 3) 真正已是最新 → 明确提示已是最新
	fake.preview = appsvc.RunPreview{RunID: "r-clean"}
	st.Run.StartAll(c, st)
	settle(t, tt, func() bool { return st.Run.Phase.Peek() == RunReady })
	if !tt.HasText("已是最新，无需写入") {
		t.Fatalf("0 项无跳过应提示已是最新：%v", tt.Texts())
	}
	assertClean(t, tt)
}
