# AGENTS.md

> LZSync 工作区指引（ZCode 子智能体注入会读到本文件，保持精简）

## 概述

LZSync：管理同一台机器上多个 osu! 客户端（官方 lazer、DeltaLazer、Ez2Lazer、g0v0 四个 lazer fork，以及旧版 osu!stable）数据的同步工具。**hub-and-spoke 架构**：SQLite 中枢为单一真相源，游戏侧 realm 库只是投影/挂载点——收集（fork→hub）与投放（hub→fork）两个方向，实体文件入自有内容寻址仓、游戏侧以链接方式持有。Go 后端 + mygo 1.0 原生 UI。

## 目录

| 路径                                              | 内容                                                                                                                               |
| ------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------- |
| `internal/realmc`                                 | purego→realm-core C API 纯绑定层（不 import 任何领域包）                                                                           |
| `internal/forks`                                  | ForkProfile 注册表（四个 lazer fork + stable 旧版端）与身份识别（全部 fork 知识只存在于此包数据）                                                |
| `internal/hub`                                    | SQLite 中枢（版本链/tombstone/origin_fork/对账查询）                                                                               |
| `internal/{collect,deploy}`                       | 收集/投放编排                                                                                                                      |
| `internal/{filestore,guard}`                      | 内容寻址仓与链接分级、进程守卫与备份                                                                                               |
| `internal/{inisettings,legacydb}`                 | game.ini 与 stable cfg 的保真读写、stable 旧版库（osu!.db / collection.db）二进制编解码                                            |
| `internal/{container,datamove,logbuf}`            | 容器导出降级路径（.osz/.osk/.osr）、数据目录迁移、日志环形缓冲与落盘                                                               |
| `internal/{diff,fixture,itests}`                  | 对账查询、测试库构造器、集成验收断言                                                                                               |
| `internal/appsvc` + `internal/nativeui` + `main.go` | mygo 1.0 原生 UI 服务层与界面（同步台 / 资料库 / 设置，UI 规范见 `docs/ui-spec.md`）                                               |
| `cmd/{realdbtool,schemadump}`                     | 真库全链测试驱动 / realm 结构只读导出（诊断工具；realdbtool 会打开并迁移其 data-dir 的中枢，勿指向真实数据目录）                    |
| `mygo.json`                                       | mygo 配置（名称 / 版本 / 标识符；原生 UI，`linux.webview: false`，无 Web 前端与 bun）                                              |
| `docs/design.md`                                  | 施工蓝图：**§0 产品行为模型（B1-B12、三方判定、一轮流程、G 差距清单）优先级最高**，其后 18 硬约束 + HB1-HB4；改同步行为/内核前必读 |
| `docs/research/`                                  | 各端差异的唯一事实源（四个 lazer fork 与 stable 旧版端；自包含，reference/ 已删除）                                                |
| `GLOSSARY.md` / `docs/adr/`                       | 领域术语表与架构决策记录                                                                                                           |
| `justfile` / `manifest.scm` / `lzsync.scm`        | 开发指令封装 / guix 开发环境（direnv use guix 加载）/ guix 打包定义（`guix build -f lzsync.scm`）                                  |
| `scripts/fetch-librealm.sh` / `build-librealm.sh` | native 库可复现获取（钉死 realm-core 20.1.1）/ CI 三平台构建                                                                       |
| `.github/workflows/release.yml`                   | 推 `v*` tag 即发版：deb/rpm/AppImage/exe/dmg（CHANGELOG.md 摘 notes）                                                              |

## 常用命令（justfile，门禁）

```bash
just go-check    # go build ./... + go vet ./... + go tool mygo vet（主包与 internal/nativeui 的原生 UI 模型检查）
just test        # go test ./... -count=1（含 itests 集成断言）
just build       # go tool mygo build 完整编译打包 → build/linux-amd64/（deb / rpm / PKGBUILD / tar.gz + install.sh）
just package     # guix 打包（先 build；lzsync.scm 装配进 store，wrap 好运行环境）
just gates       # 三道门禁一次跑全
just run         # 启动主程序（调试入口）：优先 guix 包 binary，回退直跑 build 产物
go test -tags localdb ./internal/appsvc -run TestLocalRealmReadOnly  # 真实库只读冒烟（不进 CI，§8.2-8）
# 数据目录迁移（应用必须已退出、游戏全关）：
#   ./build/linux-amd64/lzsync migrate-data <新目录> --dry-run   # 体检
#   ./build/linux-amd64/lzsync migrate-data <新目录>             # 执行（幂等可续跑）
#   ./build/linux-amd64/lzsync repair-links [--dry-run]          # 修复指向已消失仓的断链
# 反向/换位迁移：当前数据不在默认路径时，用 LZSYNC_DATA_DIR 指出「从哪搬」：
#   trash-put ~/.local/share/lzsync   # 先摘垫片（只删链接；切勿 rm -rf，会跟随删仓）
#   LZSYNC_DATA_DIR=~/data/lzsync ./build/linux-amd64/lzsync migrate-data ~/.local/share/lzsync
just dev         # mygo dev 热重载（Go 代码 / 配置 / 资源变更即重建重启）
```

## 架构边界与硬约束

- **C-1 自包含**：fork 知识（目录名、版本编码、追加列/专有表、键位动作枚举）只进 `docs/research/` 摘录与 `internal/forks` 包数据，**代码与文档零引用 reference/**（该镜像已删除）；官方基线的列白名单在 `internal/deploy` 写入器。
- **依赖方向**：`appsvc → {collect,deploy} → {hub,diff,filestore,guard} → {realmc,forks}`；`realmc` 之上无业务、`hub` 之下无 realm。
- **内核不知道任何具体 fork**：新增一个 lazer fork = 新增一份 ForkProfile，不改内核。
- **同步行为以 `docs/design.md` §0 为准**：收集只增不改、各端差异分别存；导出取全部目标端的全局交集；只传播基线三方判定能确定的改动，判不准保留差异；一切同步入口遵循设置（板块开关 + 端的来源/目标角色）。施工消除 §0.5 差距项后在该表标注。
- **数据安全 18 条硬约束**见 `docs/design.md` §1（写前备份、不改 schema 版本、软删优先、占用拒写、DriftGuard 等），施工与修改不得违背。
- 决策级改动先读 `docs/adr/`（为何 SQLite 中枢而非库对库直连、为何 purego+realm-core、为何绝不迁移 schema 版本、为何基线三方判定 + 全局交集）。

## 协作约定

- 修改前先读本文件、`docs/design.md` 相关章节与 `GLOSSARY.md` 术语。
- 保持改动最小化，沿用现有风格；完成一小部分即 commit 一次（规范见 `~/.config/git/gitmessage`）。
- 必须使用 direnv 套件来进行环境管理，若 manifest.scm 存在时则优先利用它来管理环境（改 manifest.scm 后 `direnv reload` 生效；GTK 4 运行库与工具链全部声明其中）。

## 已知坑

- **GTK 4 运行库（gtk 等）只在 manifest 环境里可见**：guix 无全局库路径，原生 UI 经 purego Dlopen libglib / libgtk-4，`just run`/`just dev` 经 `GUIX_ENVIRONMENT/lib` 补 LD_LIBRARY_PATH；裸跑产物二进制会报 `cannot load libglib-2.0.so.0`。
- **`mygo doctor` 在 Guix 上的 gtk ✗ 是假阴性**：它用 `ldconfig -p` 探测 GTK 4 / Vulkan，而 Guix 无 `/etc/ld.so.cache`，装了 gtk 也照样 ✗ 并 exit 1；不要为此加 ldconfig 垫片，GTK 4 是否可用以 `just run`/`just dev` 能起窗口为准（`webkit` 行因 `linux.webview: false` 显示 not needed 属正常）。
- **realm-core 构建必须 gcc-toolchain@13**：GCC 16 与 glibc 的 isnan 宏冲突报 196 错，`-include cmath` 等救不了；其余坑（REALM_NO_TESTS、librealm-ffi target、REALM_ENABLE_SYNC）记录在 `scripts/fetch-librealm.sh` 头注。
- **键位动作枚举表是静态数据**：`internal/forks` 的 `KeyBindingAction` 钉住各端调研提交，同号未必是同一个动作（g0v0 的全局枚举自 12 起与官方错位）。上游在枚举中间增删成员后须按 `docs/research/fork-comparison.md` D20 重新对照，否则同号异名会重新放行。
- **真实库冒烟的收仓方向**：对真实游戏目录跑收集时**绝不能**用 `Sync.Collect`（按角色选 `ModeFull`，会把游戏侧实体文件收进仓并**回链成指向仓的符号链接**）——用临时仓跑它会把用户库改成指向 `/tmp` 的断链（本机 2026-12-01 已踩：`TestLocalRealmReadOnly` 用 ModeFull 致 delta/g0v0 各 3,780 条断链，靠 `repair-links` 修复）。测试与诊断一律显式 `collect.CollectWith(..., Mode: ModeSourceOnly)`。
- **Mimosa 安全门禁**：`internal/fixture` 的 MD5（osu! 谱面哈希格式要求）与测试辅助函数（copyFile/exec.Command 硬编码路径）是已裁定误报，已登记 `mimosa-ignore` 行注释（只对单文件扫描/IDE 层生效；1.0.4 的 L3 深扫不读注释）。L3 commit 门禁经用户拍板降为 warn 档（`.mimosa/config.json`，已 gitignore）：扫描与风险提示照常输出但不拦 commit；写入门禁仍全拦——编辑触到误报行本身被拦时，临时写 `{"hook":{"blockMode":"warn"}}` 过桥、用完 trash-put 恢复。勿整体关闭门禁。
- 删除/补丁类命令在本环境冻结：文件清理走 trash-put，改动走 Edit 工具。

## 技能索引

- `.agents/skills/` — 项目技能与工作流（mygo-maintenance：改 UI/appsvc 前先读；mygo-native-modules：写原生模块时读）
