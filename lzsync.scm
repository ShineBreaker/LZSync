;; LZSync guix 打包定义：`guix build -f lzsync.scm`。
;;
;; 打包对象是 `just build`（go tool mygo build）的产物——编译本身仍由 Go 完成；
;; 本包负责把产物装入 store 并 wrap 出**独立可运行**环境：
;;   - 捆绑 build/native 的 librealm-ffi.so 并以 LZSYNC_LIBREALM 指向它；
;;   - GTK 4 运行库（原生 UI 经 purego Dlopen libgtk-4 栈；guix 无全局库路径也无
;;     ldconfig 缓存，wrap 补 LD_LIBRARY_PATH 等搜索路径）；
;;   - desktop 入口改写 Exec 为绝对路径、安装 mygo build 已生成的 256/512 图标。
;; 先跑 `just build` 再 guix build；产物源目录缺失即构建失败（fail fast）。
;; 说明：依赖源码的 hermetic 构建（Go 全量 vendoring）成本百 MB 级，暂不采用。
;;
;; version 与 mygo.json 保持一致；升版本时两处同改。
(use-modules (guix packages)
             (guix gexp)
             (guix licenses)
             (guix build-system trivial)
             (gnu packages bash)
             (gnu packages gl)
             (gnu packages glib)
             (gnu packages gnome)
             (gnu packages gtk)
             (gnu packages vulkan))

(define dist-dir
  ;; 整目录入 store（含 deb/rpm/tar.gz 共 ~37MB 冗余——local-file 的 #:select?
  ;; 在当前 guix 上筛出空集，行为存疑，弃用换取确定性）。
  (local-file "build/linux-amd64" "lzsync-dist" #:recursive? #t))

(define librealm-so
  (local-file "build/native/linux-amd64/librealm-ffi.so" "librealm-ffi.so"))

(package
  (name "lzsync")
  (version "1.5.3")
  (source #f)
  (build-system trivial-build-system)
  (synopsis "管理多个 osu!lazer fork 数据目录的同步工具")
  (description
   "LZSync 以 SQLite 中枢为单一真相源，对同一台机器上的多个 osu!lazer
fork（官方 lazer、DeltaLazer、Ez2Lazer、g0v0）执行收集（fork→hub）与
投放（hub→fork）双向同步：曲库、收藏夹、皮肤、成绩，实体文件入自有
内容寻址仓、游戏侧以链接方式持有。")
  (home-page #f)
  (license expat)
  (inputs (list bash-minimal
                glib
                gtk
                gsettings-desktop-schemas
                vulkan-loader
                mesa))
  (arguments
   (list
    #:modules '((guix build utils))
    #:builder
    #~(begin
        (use-modules (guix build utils))
        (let* ((out #$output)
               (bin-dir (string-append out "/bin"))
               (lib-dir (string-append out "/lib/lzsync"))
               (share (string-append out "/share"))
               (bin (string-append bin-dir "/lzsync")))
          (mkdir-p bin-dir)
          (mkdir-p lib-dir)
          (mkdir-p (string-append share "/applications"))
          (copy-file (string-append #$dist-dir "/lzsync") bin)
          (chmod bin #o555)
          (copy-file #$librealm-so
                     (string-append lib-dir "/librealm-ffi.so"))
          ;; hicolor 索引只登记到 512x512；1024 目录会被主题查找忽略。
          ;; 两个尺寸由 mygo build 从 resources/icon.png 缩好，直接安装。
          (for-each
           (lambda (size)
             (let ((dir (string-append share "/icons/hicolor/" size "x" size "/apps")))
               (mkdir-p dir)
               (copy-file (string-append #$dist-dir "/lzsync-" size "x" size ".png")
                          (string-append dir "/lzsync.png"))))
           '("256" "512"))
          (let ((desktop (string-append share "/applications/lzsync.desktop")))
            (copy-file (string-append #$dist-dir "/lzsync.desktop") desktop)
            (substitute* desktop
              (("Exec=lzsync") (string-append "Exec=" bin))))
          ;; wrap-program（guix build utils）为二进制生成 env 包壳；
          ;; trivial builder 不自动把 inputs 放进 PATH，先补 bash 供其写 shebang。
          (setenv "PATH" (string-append #$bash-minimal "/bin:" (or (getenv "PATH") "")))
          ;; 原生 UI 最先 Dlopen 的是 glib/gobject/gio 与 libgtk-4，此刻进程里
          ;; 还没有任何 Guix 库，必须由 LD_LIBRARY_PATH 指路；GTK 的其余传递依赖
          ;; 走各自 RUNPATH。XDG_DATA_DIRS 带上 schemas 与 mesa 的 Vulkan ICD
          ;; （找不到 ICD 时 GTK 回落 Cairo 渲染）。
          (wrap-program bin
            `("LZSYNC_LIBREALM" ":" = (,(string-append lib-dir "/librealm-ffi.so")))
            `("LD_LIBRARY_PATH" ":" prefix
              ,(search-path-as-list '("lib") (list #$glib #$gtk #$vulkan-loader)))
            `("XDG_DATA_DIRS" ":" prefix
              ,(search-path-as-list '("share")
                                    (list #$glib #$gtk #$gsettings-desktop-schemas #$mesa))))
          #t)))))
