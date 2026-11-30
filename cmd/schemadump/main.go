// Package main 临时诊断工具：只读打开 realm 库，导出权威结构（embedded
// 类、宿主列、行数）并统计 Beatmap 行缺失 EzRatingData 的数量。
package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"unsafe"

	"lzsync/internal/realmc"
)

const rlmClassEmbedded = 1

func main() {
	lib, err := realmc.Load()
	if err != nil {
		panic(err)
	}
	for _, path := range os.Args[1:] {
		dump(lib, path)
	}
}

func dump(lib *realmc.Library, path string) {
	r, err := lib.OpenDynamicReadOnly(path)
	if err != nil {
		fmt.Printf("=== %s\n  OPEN ERR: %v\n", path, err)
		return
	}
	defer r.Close()
	if err := r.BeginRead(); err != nil {
		fmt.Printf("=== %s\n  BeginRead ERR: %v\n", path, err)
		return
	}
	defer r.Rollback()
	snap, err := r.CaptureSchemaSnapshot()
	if err != nil {
		fmt.Printf("=== %s\n  Snapshot ERR: %v\n", path, err)
		return
	}
	fmt.Printf("=== %s (disk schema %d)\n", path, snap.SchemaVersion)
	embedded := map[string]bool{}
	for _, c := range snap.Classes {
		if c.Flags&rlmClassEmbedded != 0 {
			embedded[c.Name] = true
		}
	}
	type host struct{ class, prop, target, coll string }
	var hosts []host
	for _, c := range snap.Classes {
		n, err := r.ObjectCount(c.Key)
		if err != nil {
			n = 0
		}
		tag := "table"
		if embedded[c.Name] {
			tag = "EMBEDDED"
		}
		fmt.Printf("  [%s] %-28s rows=%-7d pk=%q props=%d\n", tag, c.Name, n, c.PrimaryKey, len(c.Properties))
		if embedded[c.Name] {
			var cols []string
			for _, p := range c.Properties {
				cols = append(cols, fmt.Sprintf("%s:%d", p.Name, p.Type))
			}
			fmt.Printf("        cols: %s\n", strings.Join(cols, " "))
		}
		for _, p := range c.Properties {
			if embedded[p.LinkTarget] {
				coll := "single"
				if p.Collection != 0 {
					coll = fmt.Sprintf("collection=%d", p.Collection)
				}
				hosts = append(hosts, host{c.Name, p.Name, p.LinkTarget, coll})
			}
		}
	}
	sort.Slice(hosts, func(i, j int) bool {
		if hosts[i].target != hosts[j].target {
			return hosts[i].target < hosts[j].target
		}
		return hosts[i].class+"."+hosts[i].prop < hosts[j].class+"."+hosts[j].prop
	})
	fmt.Println("  -- embedded hosts (parent.prop -> embedded class) --")
	for _, h := range hosts {
		fmt.Printf("  %-26s . %-16s -> %-22s [%s]\n", h.class, h.prop, h.target, h.coll)
	}
	// 统计每个表上单值 embedded 宿主列为空的行数（客户端解引用风险点）。
	classKeys := map[string]uint32{}
	for _, c := range snap.Classes {
		classKeys[c.Name] = c.Key
	}
	fmt.Println("  -- null single embedded per table --")
	for className, classKey := range classKeys {
		var props []struct {
			name string
			key  int64
		}
		for _, h := range hosts {
			if h.class != className || h.coll != "single" {
				continue
			}
			key, err := r.FindProperty(classKey, h.prop)
			if err != nil {
				continue
			}
			props = append(props, struct {
				name string
				key  int64
			}{h.prop, key})
		}
		if len(props) == 0 {
			continue
		}
		missing := make([]int, len(props))
		total := 0
		err := r.ForEach(classKey, func(obj unsafe.Pointer) error {
			total++
			for i, p := range props {
				linked, err := r.GetLinkedObject(obj, p.key)
				if err != nil {
					return err
				}
				if linked == nil {
					missing[i]++
				} else {
					r.ReleaseObject(linked)
				}
			}
			return nil
		})
		if err != nil {
			fmt.Printf("  %s scan ERR: %v\n", className, err)
			continue
		}
		fmt.Printf("  %-18s rows=%-7d null: ", className, total)
		for i, p := range props {
			fmt.Printf("%s=%d ", p.name, missing[i])
		}
		fmt.Println()
	}
	dumpEzRatingValues(r, classKeys)
}

// dumpEzRatingValues 统计 Beatmap.EzRatingData 八列取值分布（修复行应为
// 客户端默认全 -1；其他值只能来自客户端自身回填）。
func dumpEzRatingValues(r *realmc.Realm, classKeys map[string]uint32) {
	ezCk, ok := classKeys["EzRatingData"]
	if !ok {
		return
	}
	bmCk := classKeys["Beatmap"]
	ezProps, err := r.Properties(ezCk)
	if err != nil {
		fmt.Printf("  EzRatingData props ERR: %v\n", err)
		return
	}
	ezKey, err := r.FindProperty(bmCk, "EzRatingData")
	if err != nil {
		return
	}
	hist := map[string]int{}
	err = r.ForEach(bmCk, func(obj unsafe.Pointer) error {
		ez, err := r.GetLinkedObject(obj, ezKey)
		if err != nil || ez == nil {
			hist["<null>"]++
			return err
		}
		defer r.ReleaseObject(ez)
		var sb strings.Builder
		for _, p := range ezProps {
			v, err := r.GetFloat64(ez, p.Key)
			if err != nil {
				return err
			}
			if v == -1 {
				sb.WriteString("- ")
			} else {
				fmt.Fprintf(&sb, "%s=%.3g ", p.Name, v)
			}
		}
		hist[sb.String()]++
		return nil
	})
	if err != nil {
		fmt.Printf("  EzRatingData values ERR: %v\n", err)
		return
	}
	fmt.Println("  -- EzRatingData value patterns (非 -1 的列才列出) --")
	for k, n := range hist {
		fmt.Printf("  %6d × %q\n", n, k)
	}
}
