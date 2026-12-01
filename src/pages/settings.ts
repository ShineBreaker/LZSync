// 设置页（ui-spec.md §8）：语言 / 存储 / 引擎 / 链接支持 / 守卫名单——
// 行式布局，无同步范围（角色与板块开关都在同步台就地操作）。

import { getLang, setLang, t } from "../i18n";
import { SettingsService } from "../mygo";
import type { SettingsInfo } from "../mygo";
import { clear, el, errText, text, toast } from "../ui";

export function renderSettings(root: HTMLElement): () => void {
  clear(root);
  root.append(el("h1", { class: "page-title" }, [text(t("set.title"))]));
  const list = el("div", { class: "set-list" });
  root.append(list);

  function row(name: string, val: string, act?: HTMLElement): HTMLElement {
    const r = el("div", { class: "srow" });
    r.append(el("span", { class: "sname" }, [text(name)]));
    r.append(el("span", { class: "sval" }, [text(val)]));
    if (act) r.append(el("span", { class: "sact" }, [act]));
    return r;
  }

  function paint(info: SettingsInfo): void {
    clear(list);

    // 语言
    const sel = el("select", { class: "input" }) as HTMLSelectElement;
    sel.append(
      el("option", { value: "zh" }, [text("中文")]),
      el("option", { value: "en" }, [text("English")]),
    );
    sel.value = getLang();
    sel.addEventListener("change", () => {
      setLang(sel.value as "zh" | "en");
      window.dispatchEvent(new Event("lzsync:lang"));
    });
    list.append(row(t("set.lang"), "", sel));

    // 基准端（收件箱外环 + 冲突处置默认参照；默认 lazer）
    const blSel = el("select", { class: "input" }) as HTMLSelectElement;
    void SettingsService.getSyncScope()
      .then((scope) => {
        for (const fr of scope.Forks) {
          blSel.append(el("option", { value: fr.ForkID }, [text(fr.ForkID)]));
        }
        blSel.value = info.BaselineFork || "lazer";
      })
      .catch(() => undefined);
    blSel.addEventListener("change", () => {
      void SettingsService.setBaseline(blSel.value)
        .then(() => toast("ok", t("set.baselineSaved")))
        .catch((e) => toast("err", errText(e)));
    });
    list.append(row(t("set.baseline"), "", blSel));

    // 存储
    list.append(row(t("set.dataDir"), info.DataDir));
    list.append(row(t("set.hubDb"), info.HubDBPath));
    list.append(row(t("set.backups"), info.BackupsDir, el("span", { class: "count" }, [text(t("set.backupsCount", info.BackupsCount))])));

    // 引擎：状态词一行，原始原因进悬浮提示。
    const modeKey = info.Mode === "real" ? "set.engine.real" : info.Mode === "mock" ? "set.engine.mock" : "set.engine.fallback";
    const engVal = el("span", { class: "sval" });
    engVal.title = info.Reason || info.NativeLibErr || "";
    engVal.append(text(t(modeKey)));
    if (info.NativeLibVersion) {
      engVal.title = `${info.NativeLibPath || ""} ${info.NativeLibVersion}`.trim();
    }
    const engRow = el("div", { class: "srow" });
    engRow.append(el("span", { class: "sname" }, [text(t("set.engine"))]), engVal);
    list.append(engRow);

    // 链接支持：能力片 + 说明进悬浮。
    const linkRow = el("div", { class: "srow" });
    linkRow.title = info.LinkNote || "";
    const linkChips = el("div", { class: "svals" });
    linkChips.append(
      el("span", { class: `chip${info.LinkSymlink ? " on" : " off"}` }, [text(`${t("set.sym")} ${info.LinkSymlink ? "✓" : "✕"}`)]),
      el("span", { class: `chip${info.LinkHardlink ? " on" : " off"}` }, [text(`${t("set.hard")} ${info.LinkHardlink ? "✓" : "✕"}`)]),
    );
    linkRow.append(el("span", { class: "sname" }, [text(t("set.links"))]), linkChips);
    list.append(linkRow);

    // 守卫名单
    const chips = el("div", { class: "svals" });
    for (const n of info.GuardNames) {
      chips.append(el("span", { class: "sec" }, [text(n)]));
    }
    const guardRow = el("div", { class: "srow" });
    guardRow.append(el("span", { class: "sname" }, [text(t("set.guard"))]), chips);
    list.append(guardRow);
  }

  // ---- 高级项（design §6.4）：就地编辑、改动即保存 ----
  function advancedSection(info: SettingsInfo): HTMLElement {
    const sec = el("div", { class: "set-adv" });
    sec.append(el("h2", { class: "set-h2" }, [text(t("set.advanced"))]));

    let adv: Awaited<ReturnType<typeof SettingsService.getAdvanced>> | undefined;

    const save = (mutate: (a: NonNullable<typeof adv>) => void): void => {
      if (!adv) return;
      mutate(adv);
      void SettingsService.setAdvanced(adv)
        .then(() => toast("ok", t("set.saved")))
        .catch((e) => toast("err", errText(e)));
    };

    const body = el("div", { class: "set-list" });
    sec.append(body);

    void SettingsService.getAdvanced()
      .then((a) => {
        adv = a;

        // 备份保留份数
        const keep = el("input", { class: "input num", type: "number", min: "0" }) as HTMLInputElement;
        keep.value = String(a.BackupKeep);
        keep.addEventListener("change", () => {
          const n = Math.max(0, Math.trunc(Number(keep.value) || 0));
          save((x) => { x.BackupKeep = n; });
        });
        body.append(row(t("set.backupKeep"),
          a.BackupKeep > 0 ? t("set.backupKeep.unit", a.BackupKeep) : t("set.backupKeep.none"), keep));

        // 链接策略
        const lm = el("select", { class: "input" }) as HTMLSelectElement;
        for (const m of ["auto", "copy", "link"]) {
          lm.append(el("option", { value: m }, [text(t(`set.linkMode.${m}`))]));
        }
        lm.value = a.LinkMode || "auto";
        lm.addEventListener("change", () => save((x) => { x.LinkMode = lm.value; }));
        body.append(row(t("set.linkMode"), "", lm));

        // 每批上限（谱面集 / 其余一类代表：按 kind 覆盖，空 = 默认）
        for (const kind of ["beatmap_set", "score", "skin", "collection"]) {
          const inp = el("input", { class: "input num", type: "number", min: "1" }) as HTMLInputElement;
          inp.value = String(a.BatchSizes[kind] ?? "");
          inp.placeholder = kind === "beatmap_set" ? "50" : "500";
          inp.addEventListener("change", () => {
            const raw = inp.value.trim();
            save((x) => {
              if (raw === "") delete x.BatchSizes[kind];
              else x.BatchSizes[kind] = Math.max(1, Math.trunc(Number(raw) || 1));
            });
          });
          body.append(row(`${t("set.batch")} · ${kind}`, "", inp));
        }

        // 守卫补充进程名（按端，逗号分隔）
        for (const fr of Object.keys({ ...a.GuardExtra, ...(info.GuardExtra ?? {}) })) {
          const inp = el("input", { class: "input" }) as HTMLInputElement;
          inp.value = (a.GuardExtra[fr] ?? []).join(", ");
          inp.placeholder = t("set.guardExtra.hint");
          inp.addEventListener("change", () => {
            const names = inp.value.split(",").map((x) => x.trim()).filter((x) => x !== "");
            save((x) => { x.GuardExtra[fr] = names; });
          });
          body.append(row(`${t("set.guardExtra")} · ${fr}`, "", inp));
        }

        // game.ini 键：红灯列出但锁定；其余可开关
        const off = a.IniKeys.filter((k) => k.Disabled).length;
        const chips = el("div", { class: "svals" });
        const shown = a.IniKeys.filter((k) => k.RedLight || k.Disabled || k.Key === "Skin" || k.Key === "ShowStoryboard");
        for (const k of shown) {
          const chip = el("button", {
            class: `chip${k.RedLight ? " off" : k.Disabled ? " off" : " on"}`,
            title: k.RedLight ? t("set.iniKeys.locked") : k.Key,
          }) as HTMLButtonElement;
          chip.append(text(k.Key));
          if (!k.RedLight) {
            chip.addEventListener("click", () => {
              const nowOff = !k.Disabled;
              k.Disabled = nowOff;
              chip.className = `chip${nowOff ? " off" : " on"}`;
              save((x) => {
                const set = new Set(x.IniKeysDisabled);
                if (nowOff) set.add(k.Key); else set.delete(k.Key);
                x.IniKeysDisabled = [...set];
              });
            });
          } else {
            chip.disabled = true;
          }
          chips.append(chip);
        }
        const iniRow = el("div", { class: "srow" });
        iniRow.append(el("span", { class: "sname" }, [text(t("set.iniKeys"))]),
          el("span", { class: "sval" }, [text(t("set.iniKeys.off", off))]), chips);
        body.append(iniRow);
      })
      .catch((e) => toast("err", errText(e)));

    return sec;
  }

  // ---- 日志查看器（design §6.4）：进程内环形缓冲的尾部，手动刷新 ----
  function logSection(): HTMLElement {
    const sec = el("div", { class: "set-adv" });
    const head = el("div", { class: "set-h2row" });
    head.append(el("h2", { class: "set-h2" }, [text(t("set.logs"))]));
    const btn = el("button", { class: "btn small" }, [text(t("set.logs.refresh"))]) as HTMLButtonElement;
    btn.addEventListener("click", () => void load());
    head.append(btn);
    sec.append(head);
    const out = el("pre", { class: "logview" });
    sec.append(out);
    function load(): void {
      void SettingsService.getLogs(200)
        .then((lines) => {
          clear(out);
          out.append(text(lines.length > 0 ? lines.join("\n") : t("set.logs.empty")));
          out.scrollTop = out.scrollHeight;
        })
        .catch((e) => toast("err", errText(e)));
    }
    load();
    return sec;
  }

  void SettingsService.get()
    .then((info) => {
      paint(info);
      root.append(advancedSection(info));
      root.append(logSection());
    })
    .catch((e) => toast("err", errText(e)));

  return () => undefined;
}
