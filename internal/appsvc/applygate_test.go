package appsvc

// 并行收集的「入 hub」排序闸门（applyGate）单测：canonical 首见即定且
// 不可改（§0-B2），入 hub 顺序必须是端序而非 goroutine 调度序。用例全部
// 确定性构造（逆序到达 + 按序放行），不靠 sleep 碰运气。

import (
	"sync"
	"testing"
	"time"
)

// gateRecv 按序读入「某端已进入」事件，带超时：闸门卡死时测试失败而
// 不是挂死。
func gateRecv(t *testing.T, ch <-chan int) int {
	t.Helper()
	select {
	case got := <-ch:
		return got
	case <-time.After(5 * time.Second):
		t.Fatalf("闸门卡死：5 秒内无端进入")
		return -1
	}
}

func gateNext(g *applyGate) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.next
}

// newTestGate 造一个 n 端位的闸门与每端的放行信号。
func newTestGate(n int) (*applyGate, []chan struct{}) {
	gate := &applyGate{}
	gate.cond = sync.NewCond(&gate.mu)
	release := make([]chan struct{}, n)
	for i := range release {
		release[i] = make(chan struct{})
	}
	return gate, release
}

// TestApplyGateOrdersByIndex 逆序到达（序号大的先到）也按端序进入：第 i
// 端进入并放行之前，i+1 进不来。
func TestApplyGateOrdersByIndex(t *testing.T) {
	const n = 6
	gate, release := newTestGate(n)
	entered := make(chan int, n)
	// 逆序启动 + 序号越大越早到达：没有闸门时进入顺序必然是 5,4,3,2,1,0。
	for i := n - 1; i >= 0; i-- {
		go func(i int) {
			time.Sleep(time.Duration(n-i) * 20 * time.Millisecond)
			applyTicket{gate, i}.Enter()
			entered <- i
			<-release[i] // 主协程确认顺序后才放行
			applyTicket{gate, i}.Leave()
		}(i)
	}
	for want := 0; want < n; want++ {
		if got := gateRecv(t, entered); got != want {
			t.Fatalf("第 %d 个进入的是端 %d，期望端 %d（入 hub 未按端序）", want, got, want)
		}
		close(release[want])
	}
}

// TestApplyGateSkippedSlotDoesNotBlock 投影失败的端没 Enter 直接 Leave：
// 等到轮到自己再跳过，后续端不被卡住。
func TestApplyGateSkippedSlotDoesNotBlock(t *testing.T) {
	gate, release := newTestGate(3)
	entered := make(chan int, 2)
	// 端 2 先于所有人放弃（next 仍是 0）：必须等到轮到自己才跳过。
	go func() { applyTicket{gate, 2}.Leave() }()
	// 端 2 的放弃不得越过端 0：否则端 0 永远进不来。
	go func() {
		applyTicket{gate, 0}.Enter()
		entered <- 0
		<-release[0]
		applyTicket{gate, 0}.Leave()
	}()
	if got := gateRecv(t, entered); got != 0 {
		t.Fatalf("进入的是端 %d，期望端 0（越序放弃推进了 next）", got)
	}
	close(release[0])
	go func() {
		applyTicket{gate, 1}.Enter()
		entered <- 1
		<-release[1]
		applyTicket{gate, 1}.Leave()
	}()
	if got := gateRecv(t, entered); got != 1 {
		t.Fatalf("进入的是端 %d，期望端 1", got)
	}
	close(release[1])
	// 端 0、1 放行后端 2 的放弃才生效：闸门停在 next == 3。
	deadline := time.Now().Add(5 * time.Second)
	for gateNext(gate) != 3 {
		if time.Now().After(deadline) {
			t.Fatalf("放弃的端未跳过：next = %d，期望 3", gateNext(gate))
		}
		time.Sleep(time.Millisecond)
	}
}

// TestApplyGateLeaveIsIdempotent 入 hub 后的 Leave 与调用方兜底的 Leave
// 重叠：next 只前进一格。
func TestApplyGateLeaveIsIdempotent(t *testing.T) {
	gate, release := newTestGate(2)
	t0 := applyTicket{gate, 0}
	t0.Enter()
	t0.Leave()
	t0.Leave() // CollectWith 内放行后，run.go 的 defer 兜底再放一次
	if got := gateNext(gate); got != 1 {
		t.Fatalf("两次 Leave 后 next = %d，期望 1（Leave 不幂等会跳过端 1）", got)
	}
	entered := make(chan int, 1)
	go func() {
		applyTicket{gate, 1}.Enter()
		entered <- 1
		<-release[1]
		applyTicket{gate, 1}.Leave()
	}()
	if got := gateRecv(t, entered); got != 1 {
		t.Fatalf("端 1 未能进入（被跳过），实际进入端 %d", got)
	}
	close(release[1])
}
