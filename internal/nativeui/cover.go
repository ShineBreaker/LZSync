// CoverCache 谱面集封面缓存：data URL 在 goroutine 上取并 base64 解码，位图在主线程
// 解码并缩到 coverMaxSide 内；按解码后的像素内存记账（原始字节数与内存无关），FIFO
// 淘汰到预算内；失败（无图 / 不支持格式 / 解码错误 / 单张就超预算）记入 failed 不再重试。
// 全部字段只在主线程读写。

package nativeui

import (
	"encoding/base64"
	"errors"
	"strings"

	"github.com/egoist/mygo/ui"
)

// errNoCover 无图或 data URL 形态不对：不是错误，行降级为纯色块。
var errNoCover = errors.New("no cover")

const (
	// coverDefaultBudget 解码位图的默认预算：64 MiB（约 70 张 512×288 的 16:9 封面）。
	coverDefaultBudget = 64 << 20
	// coverMaxSide 封面位图最长边（像素）：行高 80，背景图多为 1920×1080，缩到 512 内
	// 既够铺满一行，解码内存又只有原来的 1/7。
	coverMaxSide = 512
)

// coverCost 一张解码位图的记账字节：RGBA 像素（w·h·4）外加 mipmap 各级（面积 1/4、
// 1/16…）的余量，取 w·h·6。
func coverCost(w, h int) int { return w * h * 6 }

// CoverCache 按内容键缓存封面位图（ui-spec.md §数据行）。
type CoverCache struct {
	budget  int
	used    int
	entries map[string]*ui.Bitmap
	sizes   map[string]int
	order   []string // FIFO：最旧在前
	loading map[string]bool
	failed  map[string]bool
	version *ui.Signal[uint64]
}

// NewCoverCache 建缓存；budgetBytes <= 0 → 64 MiB。预算按解码像素计，不是 data URL 长度。
func NewCoverCache(budgetBytes int) *CoverCache {
	if budgetBytes <= 0 {
		budgetBytes = coverDefaultBudget
	}
	return &CoverCache{
		budget:  budgetBytes,
		entries: map[string]*ui.Bitmap{},
		sizes:   map[string]int{},
		loading: map[string]bool{},
		failed:  map[string]bool{},
		version: ui.NewSignal[uint64](0),
	}
}

// Version 缓存内容变更版本；Get 已隐含跟踪它。
func (c *CoverCache) Version() *ui.Signal[uint64] { return c.version }

// Get 主线程取位图；未就绪 / 失败返回 nil。内部读 Version，放进绑定（func()/Show/
// For/Dynamic）即可跟随缓存变化；不要在 view 体里直接调用。
func (c *CoverCache) Get(contentKey string) *ui.Bitmap {
	c.version.Get()
	return c.entries[contentKey]
}

// Request 在行 / 组件创建时调用一次（view / For 体内）：已缓存、已失败或正在
// 加载则直接返回；否则上 goroutine 取 data URL，主线程解码缩边后淘汰最旧项直到
// 装得下，再写入并 bump Version。
func (c *CoverCache) Request(ctx *ui.Context, b Backend, contentKey string) {
	if c.entries[contentKey] != nil || c.failed[contentKey] || c.loading[contentKey] {
		return
	}
	c.loading[contentKey] = true
	Go(ctx, func() ([]byte, error) {
		url, err := b.CoverImage(contentKey)
		if err != nil {
			return nil, err
		}
		i := strings.Index(url, ",")
		if url == "" || i < 0 {
			return nil, errNoCover
		}
		return base64.StdEncoding.DecodeString(url[i+1:])
	}, func(raw []byte, err error) {
		defer func() {
			delete(c.loading, contentKey)
			c.version.Update(func(v uint64) uint64 { return v + 1 })
		}()
		if err != nil {
			c.failed[contentKey] = true
			return
		}
		bmp, err := ui.DecodeBitmapScaled(raw, coverMaxSide)
		cost := 0
		if err == nil && bmp != nil {
			w, h := bmp.Size()
			cost = coverCost(w, h)
		}
		// 单张就超预算（只有预算小于 coverMaxSide² 时可能）：不入缓存，按失败记，免得
		// 每次建行都重取重解码。
		if cost == 0 || cost > c.budget {
			c.failed[contentKey] = true
			return
		}
		c.evict(cost)
		c.entries[contentKey] = bmp
		c.sizes[contentKey] = cost
		c.order = append(c.order, contentKey)
		c.used += cost
	})
}

// evict 淘汰最旧的项直到装得下 cost；单项自身超预算的由调用方拦下。
func (c *CoverCache) evict(cost int) {
	for c.used+cost > c.budget && len(c.order) > 0 {
		oldest := c.order[0]
		c.order = c.order[1:]
		if _, ok := c.entries[oldest]; ok {
			delete(c.entries, oldest)
			c.used -= c.sizes[oldest]
			delete(c.sizes, oldest)
		}
	}
}

// Clear 清空缓存（数据目录迁移 / 手动刷新）。
func (c *CoverCache) Clear() {
	clear(c.entries)
	clear(c.sizes)
	clear(c.failed)
	clear(c.loading)
	c.order = nil
	c.used = 0
	c.version.Update(func(v uint64) uint64 { return v + 1 })
}
