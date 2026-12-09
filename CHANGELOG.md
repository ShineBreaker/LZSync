# Changelog

本文件记录 LZSync 的全部版本变更，格式遵循 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，
版本号遵循 [语义化版本](https://semver.org/lang/zh-CN/)。

## [Unreleased]

## [1.6.0] - 2026-12-09

界面由 Web 前端整体换成 MyGo 原生 UI：同步台、资料库与设置页改由 Go 直接构建 GTK 4 窗口。冲突处置、设置文件识别与中枢查询同步调整。

### 界面

- **原生 UI（MyGo v1.0.0-beta.4）**：`internal/nativeui` 直接构建窗口，页面状态、后端调用与中英文案表以 Go 重写；Web 前端（`src/`、Vite、bun 与 `mygo.config.ts`）整体移除。三页结构与操作流程不变：同步台（客户端拓扑、拉取/写入轨、待确认收件箱、决策卡）、资料库（谱面集 / 收藏 / 皮肤 / 成绩）、设置。

### 新增

- **一键处置冲突**：在待确认收件箱勾选条目并选定处置（更新为新版本 / 恢复 / 保留差异 / 不是同一谱面），处置随本轮写入一并生效，不再要求这些变更先出现在预演计划里。
- **弱键配对确认**：写入成功后把弱证据配对记为已确认，旧版本链向胜出版本，后续轮次不再重复提示；某端持有同一谱面集的多个历史版本时，先剔除已被取代的副本，收敛到唯一版本才允许「以该端为准」。
- **按 fork 识别设置文件**：DeltaLazer 依次查找 `game.ini`、`game.dev.ini`，Ez2Lazer 优先 `Ez2game.ini`（`ForkProfile.IniFileNames`）；stable 端从 `osu!.<user>.cfg` 收集设置，此前该端设置面整块跳过。
- **stable cfg 双向编解码**：`osu!.<user>.cfg` 与规范键之间做可逆映射，含 ManiaSpeed 对应 mania 滚动速度、CursorRipple、SnakingSliders 等规则集设置；只写白名单键，凭据键不进入映射，原子写保留未映射行、`#` 注释与 CRLF。
- **日志落盘与分级**：按天写 `<数据目录>/logs/lzsync-YYYYMMDD.log`（保留 7 份），每轮同步记录运行日志；设置页可开调试级别（等同 `LZSYNC_DEBUG=1`），日志查看器可刷新与复制，进程内缓冲由 500 行增至 2000 行。
- **中枢查询索引（schema v6/v7）**：补齐 presence、身份版本与集合哈希索引；新增 `beatmap_set_meta` / `presence_set_meta` 两张由触发器维护的摘要表，对账与摘要查询不再逐行解析 JSON 载荷。
- **预览计入设置键**：同步预览的写入项数与分板块明细包含本轮将写的 game.ini 键数。

### 修复

- **同 Guid 谱面集投放撞主键**：目标端已存在同 Guid 的谱面集时改为原地换内容（哈希、标量与难度列表），不再按新内容键新建行导致整批回滚；旧版本链上的陈旧载荷按链尾解析。
- **对账忽略用户确认**：对账不再把用户已确认或已否决的弱键配对重新判为待确认；原地更新释放被替换难度的句柄。
- **待确认收件箱含不可处置项**：全局交集判为不支持的单元不再进入收件箱。
- **设置写入失败仍推进基线**：目标端缺设置文件，或该键被交集与策略跳过而未实际落盘时，不再把决定值写入基线，避免下一轮判成目标端删除。
- **同步台与暂存反馈**：同步轨进度、待确认暂存、封面解码预算、重入与日志查看器的审计 P1 项一并修正。

### 性能

- **stable 收集并行**：Songs/ 目录按 CPU 数并行投影（上限 8），进度每 100 个谱面集刷新一次。
- **stable 收集复用链接哈希**：已指向仓内有效文件的符号链接直接复用哈希，跳过整份文件复算。
- **只读视图缓存**：按中枢事务版本、配置与注册表版本失效的内存快照，减少切页与重复对账；大目录的体积与复制形态探测结果落盘，冷启动不必重新遍历。

### 构建与发布

- **版本号**：`mygo.json` 与 `lzsync.scm` 同步升至 `1.6.0`。
- **构建链**：`go tool mygo build` 一次产出 deb / rpm / PKGBUILD / tar.gz，RPM 不再走独立脚本；CI 移除 bun、Node 与 imagemagick，图标由构建从 `resources/icon.png` 生成 256/512 两档。
- **Linux 运行库**：Guix 包装从 WebKitGTK / libsecret（GTK 3）换成 GTK 4、vulkan-loader 与 mesa，原生 UI 经 purego 加载 libglib / libgtk-4。
- **验证**：`just go-check`（go build / go vet / mygo vet）与 `just test`（全量测试）通过。

## [1.5.3] - 2026-12-03

### 性能

- 已同步的曲库再次同步时，可复用经过事务版本和文件哈希校验的 Realm 投影。两个客户端各有 3,072 个相同谱面集、当轮无需新增写入时，Linux 上五次测量的中位数从 11.905 秒降至 0.781 秒，速度达到原来的 15.2 倍。
- 谱面资料库按当前类型查询，封面按内容键读取并在滚动接近时加载。在同一测试曲库中，获取完整谱面列表从 10.115 秒降至 0.777 秒，读取并编码一张约 49 KB 的 PNG 从 55.35 毫秒降至 0.282 毫秒。
- 同步进度只更新轨道，浏览资料库时可保留滚动位置和勾选框焦点。WebKitGTK 回放 288 条进度消息时，P95 帧间隔从 171 毫秒降至 17 毫秒。[基准环境与复测方法](https://github.com/ShineBreaker/LZSync/blob/v1.5.3/docs/performance.md)

### 修复

- 数据目录迁移报告保留迁移前的计数，便于核对迁移结果。工作区指引补充了从自定义数据目录迁回默认路径的用法。
- 通过父目录的符号链接访问数据仓时（如 macOS 的 `/var`），迁移能识别并改写游戏侧链接，校验时也能发现仍指向旧仓的链接。

## [1.5.1] - 2026-12-01

数据目录迁移与断链修复。

### 新增

- **数据目录迁移**：`lzsync migrate-data <新目录> [--dry-run]`。整目录搬家（同卷 `rename` 瞬时完成、跨卷复制校验），旧路径留符号链接垫片，按注册表与 ForkProfile 找出全部端目录并**逐条原子改写**游戏侧符号链接（外链不动、仓内缺目标不改死链），完成后做三重校验（无悬空/旧前缀链接、仓内容寻址抽检、`hub.db` integrity_check 与关键表计数）。全过程有 `migration-journal.json`，中断可原样重跑。
- **断链修复**：`lzsync repair-links [--dry-run]`。内容寻址让「链接指向已消失的仓」可无损恢复——仓内有同名哈希即重新指向，缺的如实报告，绝不造占位文件。
- 启动时把「旧路径垫片」解析为真实目录，应用写入的绝对路径永远指向真实位置，删掉垫片也不会断。

### 修复

- **真实库冒烟测试会破坏用户库**：`TestLocalRealmReadOnly` 原先调 `Sync.Collect`（按角色选 `ModeFull`），会把真实游戏侧实体文件收进临时仓并回链成指向 `/tmp` 的符号链接，临时目录清理后用户库满目断链。改为显式 `ModeSourceOnly`（只复制入仓、绝不改游戏侧文件），并在 AGENTS.md 已知坑里写明这条禁忌。
- 迁移/修复前置检查：游戏客户端未关闭、存在其他 `lzsync` 实例（Linux）时拒绝执行。

### 构建与发布

- **版本号**：`mygo.config.ts` 与 `lzsync.scm` 同步升至 `1.5.1`。
- **验证**：四道门禁全绿；本机数据目录已实际迁移（`~/.local/share/lzsync` → `~/data/lzsync`，30.8 GB、45.8 万条链接改写、六端零断链），真实库只读冒烟四端通过，GUI 启动正常。

## [1.5.0] - 2026-12-01

对账面收口 hub、Ez2Lazer ez 12 对齐、配对否决与设置页高级项。

### 新增

- **配对否决（「不是同一谱面」）**：待确认的疑似版本更新多了一张虚线卡——否决这条元数据配对后，两个版本视为互不相干的谱面各自补缺，不再提示（hub schema v5 的 `beatmap_identity.rejected`，OnlineID 配对不可否决）。冲突取值卡同时补上「保留差异」虚线卡。
- **设置页高级项**：备份保留份数、链接策略（自动/复制/仅链接）、每批上限（按数据板块）、game.ini 键开关、按端补充守卫进程名、native 库实际加载路径与版本——改动即保存、运行期即时生效。
- **日志查看器**：进程内 500 行环形缓冲旁路 `log` 输出（stderr 照常），设置页可刷新回看最近 200 行。
- **从失败处重续**：报告里某端有失败批时给出「重续」按钮，重跑一轮即续（计划项按内容键幂等）。
- **库卡健康检查**：库可读性、`.lock`/`.realm.management` 伴生文件、所在卷剩余空间、`files/` 是否含复制形态文件；异常时卡片给告警点、原因进悬浮。
- **对账面收口 hub**：`hub.ReconcileAgainst` 覆盖全部七类实体（皮肤/成绩/键位/规则集设置/Mod 预设下沉到 hub，逐条对齐同一套 create/conflict/恢复组语义），`deploy.BuildPlan` 补齐成绩面并复用出口闸（legacy 载荷、Protected/专有/缺 Guid 皮肤）。
- **真实库只读冒烟**：`go test -tags localdb ./internal/appsvc -run TestLocalRealmReadOnly`（默认不进 CI）。

### 修复

- **Ez2Lazer ez 12 结构对齐**：磁盘版本 52011 → 52012（`client_52012.realm`）；扩展列 10 → 7（移除 `Beatmap.XxyStarRating` 与 `Ruleset` 两列）、专有表 7 → 4（`EzAnalysisState` / `EzBeatmapSkillValue` / `EzBeatmapChartSkillInfo` / `EzChartDan`）；三个内置皮肤 Guid 全部登记；**任一 Ez 修订号都凭编码认身份**，旧 52011 库不因 Profile 抬版而失认。
- **官方 mod / HitResult 名录按真机取样修正**：Statistics 键 15 → 18（2026 客户端把 `ignore` 拆成 `ignore_hit`/`ignore_miss`，并有 taiko 的 `good`/`perfect`，旧名录会把 998/1074 条真实成绩静默滤掉 4 个键）；mod 名录补规则集专属集与 `TC`/`TR`/`GR`，不再把官方端自己产生的联系方式成绩整条误拒。
- **配置写入**：高级项落 `config.json.advanced` 并原子写；gate 内配置写入失败回滚内存态。

### 构建与发布

- **版本号**：`mygo.config.ts` 与 `lzsync.scm` 同步升至 `1.5.0`。
- **验证**：四道门禁全绿；真实库只读冒烟四端（lazer 52 / delta 51 / g0v0 52 / ez2lazer 52012）识别、收集、预演全部通过。

## [1.4.0] - 2026-12-01

同步引擎三处语义修正（谱面集版本等价、legacy 载荷全局交集、批失败边界）与 Ez2Lazer ez 12 兼容修复。起因是五端同步后 Ez2Lazer 零皮肤、谱面集只落到 168/3243——根因是一条 stable 回环而非皮肤本身（ADR-0004「2026-11-30 语义修正」）。

### 新增

- **谱面集版本等价**：难度 MD5 集合全同的集哈希视为同一版本，判定值取等价类代表（优先 realm 来源）。lazer 的集哈希是导入缓存、谱面更新后不重算，stable 目录复算会得到不同哈希；此前二者被当成两个版本，投进 stable 的集被重收集成「新版本」要回灌 lazer（真机 791 个 version-replace），现归零。
- **ForkProfile.EmbeddedDefaults**：fork 本地 embedded 记录以数据声明（deploy 内核不认识具体 fork），投放新建行时同事务创建；Ez2Lazer 首条登记 `Beatmap.EzRatingData`（八列 -1）。
- `cmd/schemadump`：只读导出 realm 结构（embedded 宿主、EzRatingData 缺失统计）的诊断工具。

### 修复

- **Ez2Lazer ez 12 启动崩溃**：LZSync 投放新建的 Beatmap 行缺 `EzRatingData` embedded，客户端选歌筛选与启动回填无条件解引用即 NullReference。现新建行必带；`RepairBeatmapLeaderboards` 对既有缺失行补齐（幂等）。
- **legacy 来源载荷不进 realm 端**：stable 投影的谱面集/皮肤没有 Guid、星数、日期，写入 realm 按空 Guid 主键新建第二行即撞、整批回滚。现按全局交集计不支持（「请在 realm 端导入后再同步」），写入器以缺 Guid 兜底跳过、不拖垮同批。
- **单项级批失败只停同板块**：此前任一批失败 `Deploy` 整端中止且不上报失败批，谱面集之后排队的皮肤/成绩/键位整轮不执行（Ez2Lazer 零皮肤的直接原因）。现系统性失败（取消 / DriftGuard / 回滚未完成 / 事务环境）仍整端中止，批内单项写入异常且干净回滚只放弃同 kind 后续批；主页面该端显示 ✕ 并给出失败批摘要。
- **计划项确定性排序**：按（板块切批顺序，内容键）排序后切批，批成员不再每轮随机，「从失败处重续」可复现。
- **守卫**：识别 `Ez2osu!` 进程名。

### 构建与发布

- **版本号**：`mygo.config.ts` 与 `lzsync.scm` 同步升至 `1.4.0`。
- **验证**：四道门禁全绿；真实 hub 只读复判：lazer 谱面集写入 791→0、Ez2Lazer 计划载荷全部 realm 来源、任一端计划零 legacy 级载荷。

## [1.3.0] - 2026-11-30

同步目标缺口补齐与一批写入安全加固：收集、投放、文件仓和守卫链路的错误上报与边界检查收紧。

### 新增

- **目标端缺口补齐**：基线缺席时不再把目标端差异一律判为来源独有，改以规范状态补齐缺失内容；预览文案同步更新。

### 修复

- **stable 收集错误失真**：缺列与底层读取错误分开处理，避免零值写入 hub；补齐依赖校验，扫描与能力探测失败如实上报。
- **结构档案自愈**：档案文件名限定在安全范围，损坏档案改走原子替换重建，不留半写入残片。
- **批量投放回滚静默**：回滚失败改为哨兵错误向上传递，事务状态不再停在未知态。
- **稳定端文件仓边界**：legacy 文件名加长度与字符约束，熵源失败不再 panic，替换改为原子写。
- **恢复链越界与并发**：还原操作与收集、投放共用写前预检，恢复源限定在备份目录内。

### 构建与发布

- **版本号**：`mygo.config.ts` 与 `lzsync.scm` 同步升至 `1.3.0`。
- **验证**：四道门禁全绿；Guix 包装产物在 Mock 模式下实测启动正常。

## [1.2.0] - 2026-11-27

跨端版本差异识别、同步写入安全加固，以及 Linux 图标打包修复。

### 新增

- **跨端版本更新识别**：补齐 fork↔fork 对比与 hub 对账实现。谱面集按
  身份键匹配不同内容键，强证据归类为版本更新、弱证据保留为待确认，
  不再一律显示成来源独有或目标独有。

### 修复

- **备份还原纳入任务互斥**：还原操作与收集/投放共用运行状态，避免并发
  写同一目标库。
- **tombstone 清理原子化**：恢复投放的 tombstone 删除改为单事务提交；
  缺少 hub 时明确失败，不再静默跳过。
- **文件与备份完整性校验**：内容寻址仓命中已有文件时校验哈希，错误
  内容原子替换；备份写入 `.sha256` 摘要，还原前校验备份与临时文件，
  且摘要按实际落盘文件计算。
- **收集前置检查**：缺少守卫或文件仓依赖时立即失败，不再拖到扫描或
  写入阶段。
- **前端同步状态一致性**：进度更新改为不可变状态，快速切换页面时丢弃
  过期计数响应，避免数据串线或界面卡住。

### 构建与发布

- **Linux 图标打包**：Guix 与 RPM 改用 hicolor 标准的 256/512 目录，
  修复 1024x1024 不在主题索引中、桌面菜单可能不显示图标的问题；图标
  仍统一由 `resources/icon.png` 生成。
- **图标配置显式化**：`mygo.config.ts` 明确指定应用图标，窗口、Deb、
  RPM、Guix、AppImage、Windows 与 macOS 产物继续共用同一源文件。
- **版本号**：`mygo.config.ts` 与 `lzsync.scm` 同步升至 `1.2.0`。

## [1.1.2] - 2026-11-22

g0v0 私服谱面排行榜修复与图标更新。此前投放会清掉 g0v0 的谱面
`OnlineID` 和排行榜状态，导致已同步谱面在私服不可用；本版保留官方
谱面 id，并自动修复已经被旧版本破坏的数据。

### 修复

- **g0v0 谱面排行榜身份**（#7）：g0v0-server 使用 Bancho 的谱面 id，
  客户端在 `Beatmap.OnlineID <= 0` 或状态低于 `Pending` 时不加载排行榜、
  不提交成绩。谱面 id 改按 `BeatmapServerRealm`（g0v0 与官方同属
  `ppy`）跨端携带；成绩 id 与账号 id 仍按 `g0v0.top` 隔离，来源 id
  尚未解析时不覆盖目标已有值。
- **已受损数据自动补回**（#7）：旧版本清成 `-1` 的谱面 id 不会出现在
  差异计划里。现在每次投放及后续同步都会扫描目标库，从同一谱面域的
  hub 记录或本库旧版本补回缺失 id；排行榜状态只从本库旧行恢复，避免
  给从未上过榜的谱面凭空开放排行榜。

### 体验

- **应用图标重绘**：按 osu!lazer argon 设计语言重绘三段接力环，修正
  中心点偏移与箭头切线错位，统一深色/浅色底及多尺寸版本。

### 构建与发布

- **发版检出 Git LFS**：三端构建与 Release 汇总 job 显式拉取 LFS
  对象，图标和 README 截图不再以指针文件进入产物。
- **RPM 装配兼容新版 rpmbuild**：payload 改从稳定的 `SOURCES/`
  目录读取，不再依赖会随包名和版本变化的 `%{_builddir}`。
- **Guix 包版本对齐**：`lzsync.scm` 版本与 `mygo.config.ts` 同步为
  `1.1.2`。

## [1.1.1] - 2026-11-08

Windows 端安全与体验修复批次：写前两道占用防线（进程守卫 + 占用拒写）
在 Windows 全部失效的缺陷修复，CI 三平台补齐测试门禁，扫描零结果反馈。

### 修复

- **进程守卫 Windows 漏检**（#2）：`matchProcess` 把 `.exe` 后缀追加到
  tasklist 枚举名而非名单名（`osu!.exe` + `.exe` 永远匹配不上按程序集
  名登记的名单），官方 lazer / Ez2Lazer / g0v0 在 Windows 检测不到，
  游戏运行时守卫仍放行。改为把后缀加到名单名上对齐枚举名。
- **占用拒写（S5）Windows 未实现**（#3）：`lock_windows.go` 的占用探针
  恒返回 nil，目标库被其他进程持有写会话时 Deploy 不拒绝反而写入。
  落地命名互斥体试锁探测：realm-core 在 Windows 的跨进程写互斥是命名
  互斥体（`Local\realm_named_intermutex_…`，写事务期间由
  `DB::do_begin_write` 持有至 commit/rollback），试拿同名互斥体 0ms
  超时即判 `ErrTargetOccupied`——语义与 Unix flock 探测对齐，拦住真正
  的写冲突。
- **文档大小写冲突**（#4）：git 索引同时存在 `docs/DESIGN.md` 与
  `docs/design.md`，Windows/macOS 大小写不敏感文件系统上克隆即告警、
  工作区缺文件、`git status` 幽灵改动。UI 准则更名 `docs/ui-spec.md`，
  全部引用同步更新。

### 测试与 CI

- CI windows/macos job 补上与 Linux 对齐的 `go vet + go test` 门禁
  （#5）——此前仅 Linux 跑测试，Windows 专属回归发布前不可见。
- 测试三平台可移植化：TestExpandHome 按平台设 HOME/USERPROFILE；权限
  注入用例在 Windows 显式跳过（os.Chmod 无法表达目录权限剥夺，等价
  注入需 ACL）。
- 集成测试 hermetic 化：Guard 增进程枚举注入缝（`NewNoScanGuard`），
  宿主机恰好运行真实 osu! 时测试不再被误拦。

### 体验

- 扫描按结果数量反馈（#6）：干净环境零结果时不再静默无操作，弹引导
  toast（+ → 选择文件夹… 手动添加）；首次自动扫描失败不再吞错。

## [1.1.0] - 2026-11-07

新增**旧版 osu!（stable）端**接入：与四个 lazer fork 并列的第五端，
hub-and-spoke 模型下的双向同步（谱面集 / 收藏夹 / 皮肤；成绩、键位、
设置因两端模型不同构不适用）。

### stable 端（新端）

- **端形态**：无 realm 库——谱面为 `Songs/` 解包目录 + `osu!.db` 二进制
  索引、收藏为 `collection.db`、皮肤为 `Skins/` 目录。注册按目录特征
  （含 `osu!.db`）自动识别，安装目录任意（如 `~/Games/osu!`）。
- **收集**：以 Songs/ 目录扫描为真相源（投放后未开过游戏的目录立即
  可见，闭环不依赖游戏跑过一遍）；`osu!.db` 供难度 MD5/星数等补充
  元数据，缺失或损坏只计数不阻断。`internal/legacydb` 解析器经真机
  20260924 样本逐字节验证（208/208 难度 MD5 与 .osu 文件一致、解析
  终点与文件尾重合，覆盖三个历史版本形态分叉）。
- **投放（链接式）**：谱面集构造 `Songs/<setID> <artist> - <title>/`
  目录、逐文件链接到内容寻址仓（与收集回链同形态，磁盘只存一份字节）；
  收藏 `collection.db` 整文件原子重写（写前备份 → 临时 → 回读自检 →
  rename）；**永不写 `osu!.db`**，新目录由游戏启动自动导入。游戏内删
  谱面删除的只是链接，天然落入 tombstone/恢复模型。
- **跨端同键锚点**（经真机对拍验证）：难度 Hash = .osu SHA-256、难度
  MD5、集哈希 = 集 .osu 按文件名序拼接的 SHA-256——同一谱面两端同键，
  三方判定直接可比；集身份键 `online:<BeatmapSetID>` 两端对齐。
- **皮肤**：收集按目录规范化哈希（stable 变体自有其键）；跨端配对走
  Name 弱键，双侧防重复防线（同名不同内容键视为同皮肤变体，跳过不
  覆盖，确需导入改名重投）。
- **现场复核**：同内容（难度 Hash 集合一致——含 lazer 集哈希导入缓存
  stale 的兜底）/ 版本分歧（替换走确认不自动写）/ 仓缺字节（绝不落
  半套目录）三路跳过。

### 架构

- `ForkProfile.Storage` 端存储载体类型（realm / legacy 文件系统）：
  collect/deploy 按其分派投影器与写入后端，判定引擎、hub、板块开关
  零改动——「新增端 = 新增一份 Profile，不改内核」承诺在写入载体层
  兑现。
- 守卫消歧：wine 进程名 `osu!.exe` 与 lazer 的 `osu!` 精确匹配天然
  区分；Windows 上两端镜像同名属平台固有项（按可执行路径消歧留待
  后续）。
- 格式知识自包含固化于 `docs/research/stable-legacy.md`（ppy/osu 官方
  wiki 格式表 + 本机实测注记：lazer 集哈希 stale、NaN 净化、同内容
  重复目录去重等）。

## [1.0.0] - 2026-10-28

首个正式版本。LZSync 以 SQLite 中枢为单一真相源，对同一台机器上的多个
osu!lazer fork（官方 lazer、DeltaLazer、Ez2Lazer、g0v0）执行收集
（fork → hub）与投放（hub → fork）双向同步。

### 同步

- **Hub-and-spoke 架构**：SQLite 中枢持有版本链、tombstone、`origin_fork`
  与对账查询；游戏侧 realm 库只是投影/挂载点。
- **收集方向**：曲库、收藏夹、皮肤、成绩、键位、Mod 预设、ruleset 设置、
  game.ini 逐键快照——各端差异分别存、只增不改；实体文件入自有内容寻址仓，
  游戏侧以符号链接/硬链接/复制分级方式持有。
- **投放方向**：导出取全部目标端的全局交集；只传播基线三方判定能确定的
  改动，判不准保留差异；一切同步入口遵循设置（板块开关 + 端的来源/目标
  角色）。
- **基线三方判定**（§0.3）：谱面集逐成员、键位三段键组合集合、game.ini
  逐键；冲突默认不动，支持逐端拍板、「以某端为准」与「保留差异」处置。
- **数据安全**：写前备份、软删优先、占用拒写（进程守卫 + realm 写会话
  探测）、DriftGuard 结构零漂移校验、收集/投放失败自动回滚。

### 平台与打包

- Go + mygo（系统 webview：WebKitGTK / WebView2 / WKWebView），无 cgo，
  realm-core 20.1.1 经 purego Dlopen 接入，版本钉死与四端 Realm NuGet
  对齐（file format v24，绝不自动升级）。
- 分发形态：Linux（.deb / .rpm / .AppImage / tar.gz + install.sh）、
  Windows（NSIS 安装程序 + 便携 zip）、macOS（universal .dmg，Apple
  Silicon 与 Intel 通用）。
- GitHub Actions 自动发版：推送 `v*` 标签即三 runner 并行构建并发布
  Release（`.github/workflows/release.yml`）。
- realm-core 三平台构建脚本 `scripts/build-librealm.sh`（linux-amd64 /
  windows-x64 / macos-universal），产物随应用打包，运行时按打包布局解析。

### 界面

- 三页结构：同步台（拓扑 + 收件箱 + 决策卡）、资料库（聚合视图 + 逐端
  presence）、设置（板块开关 / 端角色 / 进程守卫名单）；中英双语切换；
  深色纯色风格。
- Mock 后端降级：`LZSYNC_MOCK=1` 或 native 库/数据目录不可用时降级演示
  模式，不闪退。
