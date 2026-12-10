package deploy

// 版本替换的「同 Guid 就地刷新」分支（§5.4 的另一半语义）：
//
// 同一谱面集在各端共享 BeatmapSet.ID（Guid）——版本更新（排面/元数据变化）
// 改变的是内容键 Hash，Guid 不变。若一律「新建新版本 + 软删旧行」，新建会
// 撞主键（realm errno 1013）导致整批回滚。目标端那一行本身就是「新版本
// 对象」，正解是就地换内容：Hash 换新、标量就地更新、Files/难度列表整体
// 换新（旧难度先解绑成绩再删行，Guids 由新难度复用）。

import (
	"fmt"

	"lzsync/internal/hub"
)

// sameGuidSet 目标行与决定值谱面集是否同一 Guid（同 Guid = 同一集对象）。
// 读不到 ID 列或解析失败时按「不同」处理（走原新建链路）。
func (w *beatmapSetWriter) sameGuidSet(obj realmObjectPtr, bs hub.BeatmapSet) (bool, error) {
	key, ok := w.setCols["ID"]
	if !ok {
		return false, nil
	}
	want, err := parseGuid(bs.ID)
	if err != nil || want == ([16]byte{}) {
		return false, nil // 载荷无 Guid（legacy 投影/夹具）：不按同对象处理
	}
	got, err := w.r.GetGuid(obj, key)
	if err != nil || got == ([16]byte{}) {
		return false, nil
	}
	return got == want, nil
}

// SameSetGuid 两个谱面集 Guid 字符串是否同一对象：与写入器判「同 Guid
// 就地刷新」（sameGuidSet）同一套解析，任一侧缺 Guid 或为零 UUID 即不同。
// 供预演按 presence 与 canonical 的 Guid 判写入器走哪个分支。
func SameSetGuid(a, b string) bool {
	ga, err := parseGuid(a)
	if err != nil || ga == ([16]byte{}) {
		return false
	}
	gb, err := parseGuid(b)
	return err == nil && gb != ([16]byte{}) && ga == gb
}

// unlinkScoresForBeatmapHash 解绑 BeatmapInfo 关系指向指定难度 Hash 的本地
// 成绩（关系列置 null，BeatmapHash 字符串列保留作历史锚点——与
// softDeleteAndUnlink 同一保守子集，但按单难度收敛：被保留的难度成绩不动）。
func (w *beatmapSetWriter) unlinkScoresForBeatmapHash(hash string) error {
	scoreCK, err := w.r.FindClass("Score")
	if err != nil {
		return nil // 无成绩表 = 无本地成绩可解绑
	}
	bmLink, err := w.r.FindProperty(scoreCK, "BeatmapInfo")
	if err != nil {
		return nil // 无关系列 = 无关系可解绑
	}
	return w.r.ForEach(scoreCK, func(score realmObjectPtr) error {
		bm, err := w.r.GetLinkedObject(score, bmLink)
		if err != nil {
			return err
		}
		if bm == nil {
			return nil // 已解绑（历史成绩常态）
		}
		h, err := w.r.GetString(bm, w.bmCols["Hash"])
		w.r.ReleaseObject(bm)
		if err != nil {
			return err
		}
		if h != hash {
			return nil
		}
		return w.r.SetNull(score, bmLink)
	})
}

// replaceContentInPlace 同 Guid 版本的内容整体换新（单批事务内）：
//  1. 旧难度逐个解绑成绩后删行，再清空 Beatmaps 链接列表；
//  2. Files（RealmNamedFileUsage）列表清空——File 行按内容哈希共享，不动字节；
//  3. Hash 换新 + 集标量就地更新（端本地字段仍不覆写）；
//  4. 按决定值重挂 Files 与难度（复用新建链路的写面）。
func (w *beatmapSetWriter) replaceContentInPlace(setRow realmObjectPtr, bs hub.BeatmapSet, scope idScope) (string, error) {
	type heldDifficulty struct {
		obj  realmObjectPtr
		hash string
	}
	var oldDiffs []heldDifficulty
	defer func() {
		for _, d := range oldDiffs {
			w.r.ReleaseObject(d.obj)
		}
	}()
	lst, err := w.r.GetList(setRow, w.setCols["Beatmaps"])
	if err != nil {
		return "", fmt.Errorf("deploy: 取谱面集 %s 难度列表: %w", bs.Hash, err)
	}
	n, err := lst.Size()
	if err != nil {
		lst.Close()
		return "", err
	}
	for i := uint64(0); i < n; i++ {
		bm, err := lst.GetLinkedObject(i)
		if err != nil {
			lst.Close()
			return "", err
		}
		if bm == nil {
			continue
		}
		h, err := w.r.GetString(bm, w.bmCols["Hash"])
		if err != nil {
			w.r.ReleaseObject(bm)
			lst.Close()
			return "", err
		}
		oldDiffs = append(oldDiffs, heldDifficulty{obj: bm, hash: h})
	}
	for _, d := range oldDiffs {
		if err := w.unlinkScoresForBeatmapHash(d.hash); err != nil {
			lst.Close()
			return "", err
		}
		if err := w.r.DeleteObject(d.obj); err != nil {
			lst.Close()
			return "", fmt.Errorf("deploy: 删除旧难度 %s: %w", hashPrefix(d.hash), err)
		}
	}
	if err := lst.Clear(); err != nil {
		lst.Close()
		return "", fmt.Errorf("deploy: 清空谱面集 %s 难度列表: %w", bs.Hash, err)
	}
	lst.Close()

	if lst, err := w.r.GetList(setRow, w.setCols["Files"]); err == nil {
		if err := lst.Clear(); err != nil {
			lst.Close()
			return "", fmt.Errorf("deploy: 清空谱面集 %s 文件列表: %w", bs.Hash, err)
		}
		lst.Close()
	}

	if key, ok := w.setCols["Hash"]; ok {
		if err := w.r.SetString(setRow, key, bs.Hash); err != nil {
			return "", fmt.Errorf("deploy: 就地刷新谱面集 %s Hash: %w", bs.Hash, err)
		}
	}
	if err := w.writeSetScalars(setRow, bs, false, scope); err != nil {
		return "", err
	}

	if len(bs.Files) > 0 {
		lst, err := w.r.GetList(setRow, w.setCols["Files"])
		if err != nil {
			return "", fmt.Errorf("deploy: 取谱面集 %s Files 列表: %w", bs.Hash, err)
		}
		for _, nf := range bs.Files {
			if err := w.appendUsage(lst, nf); err != nil {
				lst.Close()
				return "", err
			}
		}
		lst.Close()
	}

	if len(bs.Beatmaps) > 0 {
		lst, err := w.r.GetList(setRow, w.setCols["Beatmaps"])
		if err != nil {
			return "", fmt.Errorf("deploy: 取谱面集 %s Beatmaps 列表: %w", bs.Hash, err)
		}
		for _, bm := range bs.Beatmaps {
			rsObj, ok, err := w.resolveRuleset(bm.RulesetShortName)
			if err != nil {
				lst.Close()
				return "", err
			}
			if !ok {
				w.diffSkips[fmt.Sprintf("难度 %s 引用规则集 %q 在目标不可解析（fork 专有规则集不凭空插，§5.1）",
					bm.DifficultyName, bm.RulesetShortName)]++
				continue
			}
			bmObj, err := w.createBeatmap(bm, setRow, rsObj, scope)
			w.r.ReleaseObject(rsObj)
			if err != nil {
				lst.Close()
				return "", err
			}
			err = lst.AddLinkedObject(bmObj)
			w.r.ReleaseObject(bmObj)
			if err != nil {
				lst.Close()
				return "", fmt.Errorf("deploy: 挂接难度 %s: %w", bm.DifficultyName, err)
			}
		}
		lst.Close()
	}
	return "同 Guid 版本就地刷新（该集对象即新版本：难度与文件列表整体换新）", nil
}
