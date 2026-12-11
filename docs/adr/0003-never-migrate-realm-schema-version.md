# 绝不改动 realm 库的磁盘 schema 版本，绝不代替客户端做迁移

LZSync 打开任何 .realm 都以动态模式钉死磁盘版本号，该值只读不写；想让库升版本，引导用户用对应 fork 的客户端打开一次。删除一律写软删标记（DeletePending），物理清理由目标客户端兑现。

理由：官方客户端对打不开的 client.realm 的处理是**删除重建**——擅自改版本号或做迁移，一旦出错等于替用户清空游戏数据；版本号是客户端迁移逻辑的输入，工具侧迁移必然与客户端竞速。EZRealmSync 把"不改 schema、不迁移"定为不可违背的纪律，LZSync 继承。

## Consequences

- 跨版本库（如 delta 的 51 与官方 52）天然可读可写：写入集取官方基线列 ∩ 目标库实际列，源库缺列的值在载荷里是零值，缺列自然降级。
- 把 Ez 的版本编码（52011）误写进官方库会导致官方客户端立即 SchemaMismatch——Ez 方向的投放永远写 Ez 自己的版本化库文件。
- 测试体系的构造库走显式 schema 建库（C API 实测可用），与产品路径的"钉死动态打开"是两条通道，测试不破例。

## 实现例外：物理删行

代码里有两处物理删行（`realmc.Realm.DeleteObject`）：版本替换走「同 Guid 就地刷新」分支时，旧难度行先解绑成绩再删行后重建（`deploy/writer_set_inplace.go`）；键位按集合值同步，决定值之外的多余键位行按键位内容键删除（`deploy/writer_key.go` 的 `execDelete`，键位表没有软删列）。

`BeatmapCollection` 也没有软删列，但没有任何投放路径移除收藏：realm 端与旧版端都只新建收藏或整表重写成员列表（`deploy/writer.go`、`deploy/legacy.go`），删除整条收藏不传播（B6）。
