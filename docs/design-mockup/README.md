# LZSync UI Mockup · 2026-10-25

> **已过时**：本目录 SVG/PNG 是 v1 设计稿（卡片式 + Figma 路径）。
> 现行设计准则与视觉事实源在 `docs/ui-spec.md`；本目录保留作历史参考与
> icon-master.svg（应用图标唯一权威源）的存放位置。
> 若要找当前真实 UI，请读 `internal/nativeui/`（MyGo 原生 UI）与 `docs/ui-spec.md`。

## 文件用途（当前）

| 文件 | 当前价值 |
|---|---|
| `icon-master.svg` | **图标权威源**，修改图标改这里，重出 `resources/icon.png`（1024²） |
| `icons.svg/.png` | v1 三候选参考（A/B/C），已选 C 落地为 icon-master |
| `tokens.svg/.png` | v1 色板参考；现行色值看 `docs/ui-spec.md` §6 与 `internal/nativeui/theme.go` |
| `pages.svg/.png` | v1 四页合一参考；现行页面结构看 `docs/ui-spec.md` §3 与 `internal/nativeui/` |
