;; LZSync 开发环境（direnv use guix 自动加载；工具链与运行库全部在此声明）。
;; - go / just：日常工具链；mygo CLI 是 go.mod 里的 tool（go tool mygo …），
;;   原生 UI 项目没有 npm 包，不需要 bun。
;; - gtk（GTK 4）+ glib：mygo 原生 UI 后端经 purego Dlopen 的运行库——guix 无
;;   全局库路径，启动时由 justfile 以 GUIX_ENVIRONMENT/lib 补 LD_LIBRARY_PATH。
;; - gsettings-desktop-schemas：GTK 4 读的 GSettings schema（界面缩放 / 字体等设置），
;;   与打包定义 lzsync.scm 保持一致。
;; - vulkan-loader + mesa：GTK 4 的 Vulkan 渲染器及其 ICD 驱动（可选，无 GPU 时
;;   mygo 选 Cairo 软件渲染）。
;; - librealm（build/native/）日常直接取钉死产物；仅重建 realm-core 时才需
;;   scripts/fetch-librealm.sh 头注里的 gcc-toolchain@13 等重型工具，不进日常环境。
(specifications->manifest
 (list "go" "just"
       "glib" "gtk" "gsettings-desktop-schemas" "vulkan-loader" "mesa"))
