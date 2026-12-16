// 设置页（ui-spec.md §9 / src/pages/settings.ts，design §6.4）：基础行（语言 /
// 基准端 / 存储 / 引擎 / 链接支持 / 守卫名单）、高级行（改动即存）与日志查看器。
// 语言切换整页重绘并重取数据（main.ts 的 lzsync:lang → paintPage）；数据变更
// （AppState.Data）后重取，迟到的旧结果按请求代数丢弃。

package nativeui

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"lzsync/internal/appsvc"
)

// 语言下拉的两个选项文本（settings.ts 的字面量：value 与文本分离，UI 只显示文本）。
const (
	langZHLabel = "中文"
	langENLabel = "English"
)

// 链接策略三档（settings.ts 的 auto / copy / link）。
var linkModes = []string{"auto", "copy", "link"}

// 每批上限的四类实体（settings.ts：谱面集占位 50，其余 500）。
var batchKinds = []string{"beatmap_set", "score", "skin", "collection"}

// 设置页样式（style.css「设置页」段）。
var (
	setPane = s.Of(s.Width(s.Fill), s.MaxWidth(900), s.Gap(Space5), s.Align(s.Stretch))
	setCard = s.Of(s.Align(s.Stretch), s.Background(ColorCard), s.BorderWidth(StrokeBase),
		s.BorderColor(ColorBorder), s.Radius(RadiusLarge), s.Overflow(s.Clip))
	setRowStyle = s.Of(s.Align(s.Center), s.Gap(Space4), s.Padding(Space3, Space4), s.MinHeight(36))
	setName     = s.Of(s.Width(160), s.NoShrink(true), s.FontSize(FontStrong), s.TextColor(ColorTextHi),
		s.MaxLines(1), s.SingleLine(true))
	setValue = s.Of(s.Grow(1), s.MinWidth(0), s.FontSize(FontBody), s.TextColor(ColorTextMid),
		s.MaxLines(1), s.SingleLine(true))
	setInput = s.Of(s.Grow(1), s.MinWidth(0), s.FontSize(FontBody))
	setNum   = s.Of(s.Width(82), s.FontSize(FontBody))
	setChips = s.Of(s.Grow(1), s.Wrap(true), s.Gap(Space2))
	setLog   = s.Of(s.Height(220), s.Padding(Space3), s.Background(ColorBase), s.BorderWidth(StrokeBase),
		s.BorderColor(ColorBorder), s.Radius(RadiusMedium))
	setLogText = s.Of(s.Font("monospace"), s.FontSize(FontCaption), s.TextColor(ColorTextLow))
	chipOn     = s.Of(s.TextColor(ColorOk), s.BorderColor(ColorOk))
	chipOff    = s.Of(s.TextColor(ColorTextLow), s.BorderColor(ColorBorder))
)

// settingsSnapshot 设置页一次取回的基础数据：SettingsInfo 与基准端候选（SyncScope.Forks）。
type settingsSnapshot struct {
	info  appsvc.SettingsInfo
	forks []string
}

// settingsPage 设置页的请求代数：页面销毁或重新取数后，迟到结果作废。日志单独一代
// （手动刷新只作废在途的日志请求，不连坐基础数据与高级项）。
type settingsPage struct {
	gen     uint64
	logsGen uint64
}

// SettingsView 设置页：向当前父元素（壳层内容列）创建内容。
func SettingsView(a *AppState) {
	c := ui.Current()
	page := &settingsPage{}
	saver := &advSaver{} // 页面存活期唯一，高级项与日志区调试开关共用工作副本与串行落盘
	snap := ui.NewSignal[*settingsSnapshot](nil)
	adv := ui.NewSignal[*appsvc.AdvancedSettings](nil)
	debugLog := ui.NewSignal(false)
	logs := ui.NewSignalFunc([]string{}, slices.Equal[[]string])
	lang := ui.NewSignal(langLabel(a.Lang.Peek()))

	ui.OnCleanup(func() {
		page.gen++
		page.logsGen++
	})
	ui.Effect(func() {
		// 语言切换整页重绘并重取（main.ts 的 lzsync:lang → paintPage）。
		a.Lang.Get()
		a.Data.Get()
		page.gen++
		loadSettings(c, a, snap, page, page.gen)
		loadAdvanced(c, a, adv, debugLog, saver, page, page.gen)
		loadLogs(c, a, logs, page)
	})

	ui.ScrollView().Style(s.Grow(1), s.MinHeight(0)).Children(func() {
		ui.Column().Style(setPane).Children(func() {
			ui.Text(func() string { return T(a.Lang.Get(), "set.title") }).Style(TitleText)
			basicsSection(c, a, lang, snap)
			advancedSection(c, a, snap, adv, saver)
			logsSection(c, a, snap, adv, debugLog, logs, page, saver)
		})
	})
}

// ---------- 取数 ----------

// fetchSettings 装配方 Backend 上取 Settings 与 SyncScope（基准端候选）。
func fetchSettings(b Backend) (*settingsSnapshot, error) {
	info, err := b.Settings()
	if err != nil {
		return nil, err
	}
	scope, err := b.SyncScope()
	if err != nil {
		return nil, err
	}
	out := &settingsSnapshot{info: info}
	for _, f := range scope.Forks {
		out.forks = append(out.forks, f.ForkID)
	}
	return out, nil
}

// loadSettings 取基础数据；gen 已过期则丢弃结果。
func loadSettings(c *ui.Context, a *AppState, sig *ui.Signal[*settingsSnapshot], page *settingsPage, gen uint64) {
	Go(c, func() (*settingsSnapshot, error) { return fetchSettings(a.Backend) }, func(v *settingsSnapshot, err error) {
		if gen != page.gen {
			return
		}
		if err != nil {
			a.Toast(c, ToastErr, err.Error())
			return
		}
		sig.Set(v)
	})
}

// loadAdvanced 取高级项；失败只 toast（基础行照常可用）。
func loadAdvanced(c *ui.Context, a *AppState, sig *ui.Signal[*appsvc.AdvancedSettings], debugLog *ui.Signal[bool], saver *advSaver, page *settingsPage, gen uint64) {
	Go(c, func() (*appsvc.AdvancedSettings, error) {
		v, err := a.Backend.Advanced()
		return &v, err
	}, func(v *appsvc.AdvancedSettings, err error) {
		if gen != page.gen {
			return
		}
		if err != nil {
			a.Toast(c, ToastErr, err.Error())
			return
		}
		saver.seed(*v)
		debugLog.Set(v.DebugLog)
		sig.Set(v)
	})
}

// loadLogs 取日志尾部（500 行）：首屏与刷新按钮共用，各自占一代（旧结果丢弃）。
func loadLogs(c *ui.Context, a *AppState, sig *ui.Signal[[]string], page *settingsPage) {
	page.logsGen++
	gen := page.logsGen
	Go(c, func() ([]string, error) { return a.Backend.Logs(500) }, func(lines []string, err error) {
		if gen != page.logsGen {
			return
		}
		if err != nil {
			a.Toast(c, ToastErr, err.Error())
			return
		}
		sig.Set(lines)
	})
}

// ---------- 基础行 ----------

// basicsSection 语言 / 基准端 / 存储 / 引擎 / 链接支持 / 守卫名单。
func basicsSection(c *ui.Context, a *AppState, lang *ui.Signal[string], snap *ui.Signal[*settingsSnapshot]) {
	ui.Column().Style(setCard).Children(func() {
		setRow(langText(a, "set.lang"), false, func() {
			ui.Select(lang, []string{langZHLabel, langENLabel}).Style(s.Width(140)).
				Label(langText(a, "set.lang")).OnChange(func() {
				a.Lang.Set(langOf(lang.Peek()))
			})
		})
		// 语言之外的行都依赖一次取数；取数换代即重建（Dynamic 跟随快照）。
		ui.Dynamic(func() {
			info := snap.Get()
			if info == nil {
				return
			}
			basicRows(c, a, info)
		})
	})
}

// basicRows 基础行中依赖后端数据的部分（基准端起）。
func basicRows(c *ui.Context, a *AppState, snap *settingsSnapshot) {
	info := snap.info
	base := baselineOf(info, snap.forks)
	forks := forkOptions(snap.forks, base)

	setRow(langText(a, "set.baseline"), true, func() {
		cur := ui.NewSignal(base)
		ui.Select(cur, forks).Style(s.Width(140)).Label(langText(a, "set.baseline")).OnChange(func() {
			fork := cur.Peek()
			GoErr(c, func() error { return a.Backend.SetBaseline(fork) }, func(err error) {
				if err != nil {
					a.Toast(c, ToastErr, err.Error())
					return
				}
				a.Toast(c, ToastOK, T(a.Lang.Get(), "set.baselineSaved"))
				a.Bump()
			})
		})
	})

	setRow(langText(a, "set.dataDir"), true, func() { setValueText(info.DataDir) })
	setRow(langText(a, "set.hubDb"), true, func() { setValueText(info.HubDBPath) })
	setRow(langText(a, "set.backups"), true, func() {
		setValueText(info.BackupsDir)
		ui.Text(langText(a, "set.backupsCount", info.BackupsCount)).
			Style(s.NoShrink(true), s.FontSize(FontBody), s.TextColor(ColorTextLow))
	})

	modeKey, modeColor := engineMode(info)
	engine := setRow(langText(a, "set.engine"), true, func() {
		ui.Text(langText(a, modeKey)).
			Style(s.FontSize(FontBody), s.FontWeight(s.Semibold), s.TextColor(modeColor))
	})
	if detail := engineDetail(info); detail != "" {
		engine.Tooltip(detail)
	}

	links := setRow(langText(a, "set.links"), true, func() {
		ui.Row().Style(setChips).Children(func() {
			linkChip(langText(a, "set.sym"), info.LinkSymlink)
			linkChip(langText(a, "set.hard"), info.LinkHardlink)
		})
	})
	if info.LinkNote != "" {
		links.Tooltip(info.LinkNote)
	}

	setRow(langText(a, "set.guard"), true, func() {
		ui.Row().Style(setChips).Children(func() {
			for _, name := range info.GuardNames {
				Chip(name, nil, false)
			}
		})
	})
}

// ---------- 高级行 ----------

// advancedSection 高级项：就地编辑、改动即保存（design §6.4）。
func advancedSection(c *ui.Context, a *AppState, snap *ui.Signal[*settingsSnapshot], adv *ui.Signal[*appsvc.AdvancedSettings], saver *advSaver) {
	ui.Column().Style(s.Gap(Space2)).Children(func() {
		SectionTitle(langText(a, "set.advanced"))
		ui.Dynamic(func() {
			settings := adv.Get()
			// 补充进程名要按已注册端出行，快照晚到时也重建一次。
			snapshot := snap.Get()
			// 链接策略的选项文本是译文：换语言就地重建，不必等重取回来。
			a.Lang.Get()
			if settings == nil || snapshot == nil {
				return
			}
			advancedRows(c, a, settings, snapshot.forks, saver)
		})
	})
}

// advancedRows 高级行本体；save 改共享工作副本后即存（改动即时生效，成功 toast「已保存」），
// 落盘经 saver 串行。
func advancedRows(c *ui.Context, a *AppState, adv *appsvc.AdvancedSettings, forks []string, saver *advSaver) {
	save := func(mutate func(*appsvc.AdvancedSettings)) {
		saver.mutate(c, a, mutate)
	}

	ui.Column().Style(setCard).Children(func() {
		backupKeepRow(a, adv, save)
		linkModeRow(a, adv, save)
		batchRows(a, adv, save)
		guardExtraRows(a, adv, forks, save)
		iniKeysRow(a, adv, save)
	})
}

// advancedSettingsCopy 深拷可改字段：保存时交出去的 BatchSizes / GuardExtra /
// IniKeysDisabled 不与页面里的工作副本共享（IniKeys 是只读键目录，直接借用）。
func advancedSettingsCopy(v appsvc.AdvancedSettings) appsvc.AdvancedSettings {
	out := v
	out.BatchSizes = maps.Clone(v.BatchSizes)
	if v.GuardExtra != nil {
		out.GuardExtra = make(map[string][]string, len(v.GuardExtra))
		for fork, names := range v.GuardExtra {
			out.GuardExtra[fork] = slices.Clone(names)
		}
	}
	out.IniKeysDisabled = slices.Clone(v.IniKeysDisabled)
	return out
}

// advSaver 串行落盘 SetAdvanced：同一时刻只有一个写在途；在途期间的新改动只留最新一份
// （每次都是整份快照，中间值不必落盘），前一个回来再发。共享 work 副本保证高级区与日志区
// 调试开关并发修改时互不覆盖。
type advSaver struct {
	saving  bool
	work    *appsvc.AdvancedSettings
	pending *appsvc.AdvancedSettings
}

func (q *advSaver) seed(v appsvc.AdvancedSettings) {
	cp := advancedSettingsCopy(v)
	q.work = &cp
}

func (q *advSaver) mutate(c *ui.Context, a *AppState, fn func(*appsvc.AdvancedSettings)) {
	if q.work == nil {
		return
	}
	fn(q.work)
	q.save(c, a, advancedSettingsCopy(*q.work))
}

func (q *advSaver) save(c *ui.Context, a *AppState, next appsvc.AdvancedSettings) {
	q.pending = &next
	q.flush(c, a)
}

func (q *advSaver) flush(c *ui.Context, a *AppState) {
	if q.saving || q.pending == nil {
		return
	}
	q.saving = true
	next := *q.pending
	q.pending = nil
	GoErr(c, func() error { return a.Backend.SetAdvanced(next) }, func(err error) {
		q.saving = false
		if err != nil {
			a.Toast(c, ToastErr, err.Error())
		} else {
			a.Toast(c, ToastOK, T(a.Lang.Get(), "set.saved"))
		}
		// 失败也继续发最新一份：它是整份快照，不依赖前一次成功。
		q.flush(c, a)
	})
}

// backupKeepRow 备份保留份数（0 = 全部保留）。
func backupKeepRow(a *AppState, adv *appsvc.AdvancedSettings, save func(func(*appsvc.AdvancedSettings))) {
	keep := ui.NewSignal(strconv.Itoa(adv.BackupKeep))
	setRow(langText(a, "set.backupKeep"), false, func() {
		ui.Text(func() string {
			if n := parseCount(keep.Get(), 0); n > 0 {
				return T(a.Lang.Get(), "set.backupKeep.unit", n)
			}
			return T(a.Lang.Get(), "set.backupKeep.none")
		}).Style(setValue)
		ui.TextInput(keep).Style(setNum).Label(langText(a, "set.backupKeep")).OnChange(func() {
			n := parseCount(keep.Peek(), 0)
			save(func(x *appsvc.AdvancedSettings) { x.BackupKeep = n })
		})
	})
}

// linkModeRow 链接策略：auto / copy / link（选项文本跟随语言，值仍是三档之一）。
func linkModeRow(a *AppState, adv *appsvc.AdvancedSettings, save func(func(*appsvc.AdvancedSettings))) {
	mode := adv.LinkMode
	if !slices.Contains(linkModes, mode) {
		mode = linkModes[0]
	}
	cur := ui.NewSignal(T(a.Lang.Peek(), "set.linkMode."+mode))
	setRow(langText(a, "set.linkMode"), true, func() {
		ui.Select(cur, linkModeLabels(a.Lang.Peek())).Style(s.Width(140)).
			Label(langText(a, "set.linkMode")).OnChange(func() {
			next := linkModeOf(a.Lang.Peek(), cur.Peek())
			save(func(x *appsvc.AdvancedSettings) { x.LinkMode = next })
		})
	})
}

// batchRows 每批上限：谱面集 / 成绩 / 皮肤 / 收藏（空串 = 删除该键，用内置默认）。
func batchRows(a *AppState, adv *appsvc.AdvancedSettings, save func(func(*appsvc.AdvancedSettings))) {
	for _, kind := range batchKinds {
		kind := kind
		raw := ""
		if n, ok := adv.BatchSizes[kind]; ok && n > 0 {
			raw = strconv.Itoa(n)
		}
		text := ui.NewSignal(raw)
		placeholder := "500"
		if kind == "beatmap_set" {
			placeholder = "50"
		}
		name := func() string { return T(a.Lang.Get(), "set.batch") + " · " + kind }
		setRow(name, true, func() {
			ui.TextInput(text).Placeholder(placeholder).Style(setNum).Label(name).OnChange(func() {
				field := strings.TrimSpace(text.Peek())
				if field == "" {
					save(func(x *appsvc.AdvancedSettings) {
						if x.BatchSizes != nil {
							delete(x.BatchSizes, kind)
						}
					})
					return
				}
				n := parseCount(field, 1)
				save(func(x *appsvc.AdvancedSettings) {
					if x.BatchSizes == nil {
						x.BatchSizes = map[string]int{}
					}
					x.BatchSizes[kind] = n
				})
			})
		})
	}
}

// guardExtraRows 补充进程名：按端一行、逗号分隔（trim 后过滤空串）。
func guardExtraRows(a *AppState, adv *appsvc.AdvancedSettings, forks []string, save func(func(*appsvc.AdvancedSettings))) {
	for _, fork := range guardForks(forks, adv.GuardExtra) {
		fork := fork
		text := ui.NewSignal(strings.Join(adv.GuardExtra[fork], ", "))
		name := func() string { return T(a.Lang.Get(), "set.guardExtra") + " · " + fork }
		setRow(name, true, func() {
			ui.TextInput(text).Placeholder(langText(a, "set.guardExtra.hint")).Style(setInput).
				Label(name).OnChange(func() {
				names := splitNames(text.Peek())
				save(func(x *appsvc.AdvancedSettings) {
					if x.GuardExtra == nil {
						x.GuardExtra = map[string][]string{}
					}
					x.GuardExtra[fork] = names
				})
			})
		})
	}
}

// iniKeysRow game.ini 共有键芯片：红灯键锁定列出，其余点击切换（改动即存）。
func iniKeysRow(a *AppState, adv *appsvc.AdvancedSettings, save func(func(*appsvc.AdvancedSettings))) {
	shown := make([]appsvc.IniKeyInfo, 0, len(adv.IniKeys))
	for _, k := range adv.IniKeys {
		if iniKeyShown(k) {
			shown = append(shown, k)
		}
	}
	off := ui.NewSignal(disabledIniKeys(adv.IniKeys))
	setRow(langText(a, "set.iniKeys"), true, func() {
		ui.Show(func() bool { return off.Get() > 0 }, func() {
			ui.Text(func() string { return T(a.Lang.Get(), "set.iniKeys.off", off.Get()) }).
				Style(s.NoShrink(true), s.FontSize(FontBody), s.TextColor(ColorTextLow))
		})
		ui.Row().Style(setChips).Children(func() {
			for _, k := range shown {
				k := k
				on := ui.NewSignal(!k.Disabled)
				chip := Chip(k.Key, nil, false, s.Dynamic(func() s.Attr {
					if on.Get() {
						return chipOn
					}
					return chipOff
				}))
				if k.RedLight {
					chip.Disabled(true).Tooltip(langText(a, "set.iniKeys.locked"))
					continue
				}
				chip.OnClick(func() {
					next := !on.Peek()
					on.Set(next)
					if next {
						off.Update(func(n int) int { return n - 1 })
					} else {
						off.Update(func(n int) int { return n + 1 })
					}
					save(func(x *appsvc.AdvancedSettings) {
						if next {
							x.IniKeysDisabled = slices.DeleteFunc(x.IniKeysDisabled,
								func(key string) bool { return key == k.Key })
							return
						}
						if !slices.Contains(x.IniKeysDisabled, k.Key) {
							x.IniKeysDisabled = append(x.IniKeysDisabled, k.Key)
						}
					})
				})
			}
		})
	})
}

// ---------- 日志 ----------

// logsSection 日志尾部 500 行：调试级别开关 + 复制 + 手动刷新 + 日志文件路径，空则「暂无日志」。
func logsSection(c *ui.Context, a *AppState, snap *ui.Signal[*settingsSnapshot],
	adv *ui.Signal[*appsvc.AdvancedSettings], debugLog *ui.Signal[bool], logs *ui.Signal[[]string], page *settingsPage, saver *advSaver) {
	ui.Column().Style(s.Gap(Space2), s.Align(s.Stretch)).Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(Space2)).Children(func() {
			SectionTitle(langText(a, "set.logs"))
			ui.Spacer()
			ui.Show(func() bool { return adv.Get() != nil }, func() {
				Chip(langText(a, "set.logs.debug"), nil, false, s.Cursor(s.CursorPointer), s.Dynamic(func() s.Attr {
					if debugLog.Get() {
						return chipOn
					}
					return chipOff
				})).Role(ui.RoleSwitch).Checked(debugLog).Label(langText(a, "set.logs.debug")).OnClick(func() {
					next := !debugLog.Peek()
					debugLog.Set(next)
					saver.mutate(c, a, func(x *appsvc.AdvancedSettings) { x.DebugLog = next })
				})
			})
			ui.Button(langText(a, "set.logs.copy")).Style(BtnStyle, BtnSmall).
				Disabled(func() bool { return len(logs.Get()) == 0 }).
				OnClick(func() {
					text := strings.Join(logs.Peek(), "\n")
					if text == "" {
						return
					}
					c.WriteClipboardThen(text, func(err error) {
						if err != nil {
							a.Toast(c, ToastErr, err.Error())
							return
						}
						a.Toast(c, ToastOK, T(a.Lang.Get(), "set.logs.copied"))
					})
				})
			ui.Button(langText(a, "set.logs.refresh")).Style(BtnStyle, BtnSmall).OnClick(func() {
				loadLogs(c, a, logs, page)
			})
		})
		ui.Show(func() bool {
			s := snap.Get()
			return s != nil && s.info.LogFilePath != ""
		}, func() {
			ui.Text(func() string {
				s := snap.Get()
				if s == nil || s.info.LogFilePath == "" {
					return ""
				}
				return T(a.Lang.Get(), "set.logs.file") + ": " + s.info.LogFilePath
			}).Style(setLogText, s.MaxLines(1), s.SingleLine(true))
		})
		ui.ScrollView().Style(setLog).Children(func() {
			ui.Show(func() bool { return len(logs.Get()) > 0 }, func() {
				ui.Text(func() string { return strings.Join(logs.Get(), "\n") }).Style(setLogText)
			}, func() {
				ui.Text(langText(a, "set.logs.empty")).Style(MutedText)
			})
		})
	})
}

// ---------- 行与小助手 ----------

// setRow 设置行：名称（定宽）+ 值区（占满）；div = 上方分隔线（首行不需要）。
func setRow[V ui.StringValue](name V, div bool, build func()) ui.Element {
	st := []s.Attr{setRowStyle}
	if div {
		st = append(st, s.BorderWidth(StrokeBase, 0, 0, 0), s.BorderColor(ColorBorder))
	}
	return ui.Row().Style(st...).Children(func() {
		ui.Text(name).Style(setName)
		build()
	})
}

// setValueText 行值文本（单行、省略）。
func setValueText[V ui.StringValue](v V) ui.Element {
	return ui.Text(v).Style(setValue)
}

// linkChip 链接能力片：开 = 成功色实线，关 = 虚线低色；尾随 ✓ / ✕。
func linkChip(label func() string, on bool) ui.Element {
	mark := " ✕"
	if on {
		mark = " ✓"
	}
	text := func() string { return label() + mark }
	if on {
		return Chip(text, nil, false, chipOn)
	}
	return Chip(text, nil, true)
}

// langText 跟随当前语言的文案绑定。
func langText(a *AppState, key string, args ...any) func() string {
	return func() string { return T(a.Lang.Get(), key, args...) }
}

// langLabel 语言下拉的显示文本（下拉内部值是选项文本本身）。
func langLabel(l Lang) string {
	if l == LangEN {
		return langENLabel
	}
	return langZHLabel
}

// langOf 选项文本 → 语言。
func langOf(label string) Lang {
	if label == langENLabel {
		return LangEN
	}
	return LangZH
}

// linkModeLabels 链接策略三个选项的当前语言文本。
func linkModeLabels(l Lang) []string {
	out := make([]string, 0, len(linkModes))
	for _, m := range linkModes {
		out = append(out, T(l, "set.linkMode."+m))
	}
	return out
}

// linkModeOf 选项文本 → 链接策略值（未知按 auto）。
func linkModeOf(l Lang, label string) string {
	for i, text := range linkModeLabels(l) {
		if text == label {
			return linkModes[i]
		}
	}
	return linkModes[0]
}

// baselineOf 基准端初值：SettingsInfo.BaselineFork，空则 lazer（settings.ts）。
func baselineOf(info appsvc.SettingsInfo, forks []string) string {
	if info.BaselineFork != "" {
		return info.BaselineFork
	}
	if slices.Contains(forks, "lazer") || len(forks) == 0 {
		return "lazer"
	}
	return forks[0]
}

// forkOptions 基准端下拉选项：已注册端，缺当前值则补在最前（保证显示值可选）。
func forkOptions(forks []string, baseline string) []string {
	out := slices.Clone(forks)
	if !slices.Contains(out, baseline) {
		out = append([]string{baseline}, out...)
	}
	return out
}

// guardForks 补充进程名的行顺序：已注册端在前，GuardExtra 里多出的端按字母序接后。
func guardForks(forks []string, extra map[string][]string) []string {
	out := slices.Clone(forks)
	rest := make([]string, 0, len(extra))
	for id := range extra {
		if !slices.Contains(out, id) {
			rest = append(rest, id)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// engineMode 引擎状态词与色（real / mock / 其他一律降级）。
func engineMode(info appsvc.SettingsInfo) (string, s.Color) {
	switch info.Mode {
	case "real":
		return "set.engine.real", ColorOk
	case "mock":
		return "set.engine.mock", ColorWarn
	}
	return "set.engine.fallback", ColorDanger
}

// engineDetail 引擎行悬浮：有 native 库版本时显示「路径 版本」，否则降级原因或加载错误。
func engineDetail(info appsvc.SettingsInfo) string {
	if info.NativeLibVersion != "" {
		return strings.TrimSpace(info.NativeLibPath + " " + info.NativeLibVersion)
	}
	if info.Reason != "" {
		return info.Reason
	}
	return info.NativeLibErr
}

// iniKeyShown game.ini 键芯片的显示谓词（settings.ts 逐字保留）：红灯、已关闭、
// 或 Skin / ShowStoryboard 这两个用户最常改的键。
func iniKeyShown(k appsvc.IniKeyInfo) bool {
	return k.RedLight || k.Disabled || k.Key == "Skin" || k.Key == "ShowStoryboard"
}

// disabledIniKeys 已关闭同步的 game.ini 键数（只读目录项的 Disabled 标记）。
func disabledIniKeys(keys []appsvc.IniKeyInfo) int {
	n := 0
	for _, k := range keys {
		if k.Disabled {
			n++
		}
	}
	return n
}

// parseCount 数字输入文本 → 整数：非法按 lo，其余截断并下限 lo（settings.ts 的
// max(lo, trunc(Number(raw)))）。
func parseCount(raw string, lo int) int {
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return lo
	}
	if n := int(math.Trunc(v)); n > lo {
		return n
	}
	return lo
}

// splitNames 逗号分隔的进程名：逐个 trim 并丢掉空串（settings.ts 的 split/map/filter）。
func splitNames(raw string) []string {
	out := []string{}
	for _, part := range strings.Split(raw, ",") {
		if name := strings.TrimSpace(part); name != "" {
			out = append(out, name)
		}
	}
	return out
}
