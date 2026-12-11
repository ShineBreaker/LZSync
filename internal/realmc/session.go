package realmc

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"unsafe"
)

// ErrNotFound 表示按名称查找的 class 或 property 不存在。调用方可以把
// 它与底层读失败区分开，只有明确缺列时才允许自然降级。
var ErrNotFound = errors.New("realmc: 未找到")

// ErrFileFormatTooNew 表示库文件格式比自带 realm-core 支持的更新（S5a）：
// 拒绝读写并提示升级 LZSync，绝不用更高版本 core 触碰用户库。
var ErrFileFormatTooNew = errors.New("realmc: 文件格式版本过新，请先升级 LZSync 后再读写（S5a）")

// isFileFormatError 判定 realm_open 错误是否为文件格式版本类（S5a 分类）。
// 格式错误原文含 "file format"（禁用自动升级后打开直接以此失败）。
func isFileFormatError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "file format")
}

// Realm 是一次 realm_open 的动态会话（realm_t*）。句柄纪律（design §2）：
// Close = realm_close + realm_release；所有中间句柄（schema/results/object）
// 由各方法用后即 release。
type Realm struct {
	lib *Library
	h   unsafe.Pointer // realm_t*，Close 后置 nil
}

// ClassInfo 是 realm_class_info_t 的 Go 投影（字符串已拷贝，脱离 C 生命周期）。
type ClassInfo struct {
	Name       string
	PrimaryKey string
	Key        uint32 // realm_class_key_t，供后续按 key 访问
	// Flags 含 RLM_CLASS_EMBEDDED（=1）等（realm.h:305-310）；
	// NumComputedProperties 是 backlink 类计算属性数（不占持久列）。
	Flags                 int32
	NumComputedProperties uint64
}

// PropertyInfo 是 realm_property_info_t 的 Go 投影。
type PropertyInfo struct {
	Name string
	Type PropType
	Key  int64 // realm_property_key_t
}

// ClassDef / PropertyDef / Schema 是 realm_schema_new 的构造面（realm.h:1121）。
// 字段足以表达 lazer 系 schema 的持久列集合：主键、可空、集合列（list）、
// 对象链接目标与 embedded 类（backlink 计算属性不落库，构造 schema 可省略）。
type PropertyDef struct {
	Name         string
	Type         PropType
	IsPrimaryKey bool
	IsNullable   bool
	Collection   CollectionType // CollectionNone 单值；CollectionList 列表列
	// LinkTarget 是 Type=PropTypeObject 时的目标 class 名（前向链接，如
	// Beatmap→BeatmapSet，或指向 embedded 类如 Beatmap→BeatmapDifficulty）。
	LinkTarget string
}

type ClassDef struct {
	Name       string
	PrimaryKey string // 主键属性名，空串表示无主键类
	Embedded   bool   // RLM_CLASS_EMBEDDED：BeatmapDifficulty 等嵌入式类
	Properties []PropertyDef
}

type Schema struct {
	Classes []ClassDef
}

func (l *Library) open(path string, schema unsafe.Pointer, version uint64, mode SchemaMode) (*Realm, error) {
	cfg := l.realmConfigNew()
	if cfg == nil {
		return nil, fmt.Errorf("realm_open(%s): realm_config_new: %w", path, l.lastError())
	}
	defer l.realmRelease(cfg)
	l.realmConfigSetPath(cfg, path)
	// S5a：禁止打开时自动升级文件格式（不可逆）——格式不符直接报错，
	// 由下方分类提示用户升级 LZSync。
	l.realmConfigSetDisableFormatUpgrade(cfg, true)
	l.realmConfigSetSchemaMode(cfg, mode)
	if schema != nil {
		// realm.h:641：config 不接管 schema 所有权，open 后仍需我们 release。
		l.realmConfigSetSchema(cfg, schema)
		l.realmConfigSetSchemaVersion(cfg, version)
	}
	// 必须显式注入 scheduler：本构建无平台默认实现（见 lib.go cbAlwaysOnThread 注释）。
	sched, err := l.newDummyScheduler()
	if err != nil {
		return nil, fmt.Errorf("realm_open(%s): %w", path, err)
	}
	defer l.realmRelease(sched)
	l.realmConfigSetScheduler(cfg, sched)
	h := l.realmOpen(cfg)
	if h == nil {
		oe := l.lastError()
		// S5a：文件格式版本过新（禁用自动升级后打开直接失败）——分类为
		// ErrFileFormatTooNew 并提示升级，原始 realm 错误保留在链上。
		if isFileFormatError(oe) {
			return nil, fmt.Errorf("realm_open(%s): %w（%w）", path, oe, ErrFileFormatTooNew)
		}
		return nil, fmt.Errorf("realm_open(%s): %w", path, oe)
	}
	return &Realm{lib: l, h: h}, nil
}

// OpenDynamicReadOnly 动态只读打开（不传 schema、RLM_SCHEMA_MODE_READ_ONLY）。
// 打开必在库旁创建 .lock/.management 伴生文件（design §2 事实约束），
// 故目标路径必须位于可写目录。
func (l *Library) OpenDynamicReadOnly(path string) (*Realm, error) {
	return l.open(path, nil, 0, SchemaModeReadOnly)
}

// OpenWithSchema 显式 schema 打开：文件不存在则按 schema 新建空库，
// 已存在则按版本比对（RLM_SCHEMA_MODE_AUTOMATIC）。仅用于测试体系建库
// （design §8.2），产品路径一律走动态打开（S3）。
func (l *Library) OpenWithSchema(path string, s *Schema, version uint64) (*Realm, error) {
	schemaH, err := l.buildSchema(s)
	if err != nil {
		return nil, fmt.Errorf("realm_schema_new(%s): %w", path, err)
	}
	defer l.realmSchemaRelease(schemaH)
	return l.open(path, schemaH, version, SchemaModeAutomatic)
}

// buildSchema 把 Go 侧定义编译成 realm_schema_t（realm.h:1121）。
// 结构体内的字符串指针指向 Go 分配的 NUL 结尾字节，靠 KeepAlive
// 存活到 realm_schema_new 返回（C 侧构造时拷贝进 std::string）。
//
// 实测约束（realm-core conversion.hpp:398 from_capi / schema.cpp:14-16）：
// realm_class_info_t.primary_key 与 realm_property_info_t 的 public_name/
// link_target/link_origin_property_name 都是 std::string 赋值，NULL 会
// strlen(NULL) 直接 SIGSEGV——必须全部指向有效 NUL 串（空串 "" 即可，
// 空串在 realm-core 语义里 = 无主键/无链接目标）。
func (l *Library) buildSchema(s *Schema) (unsafe.Pointer, error) {
	n := len(s.Classes)
	emptyB := cBytes("")
	classInfos := make([]realmClassInfo, n)
	propArrays := make([][]realmPropertyInfo, n)
	propPtrs := make([]*realmPropertyInfo, n)
	var keep [][]byte
	keep = append(keep, emptyB)
	emptyPtr := unsafe.Pointer(unsafe.SliceData(emptyB))
	for i, c := range s.Classes {
		nameB := cBytes(c.Name)
		keep = append(keep, nameB)
		classInfos[i].name = unsafe.Pointer(unsafe.SliceData(nameB))
		if c.PrimaryKey != "" {
			pkB := cBytes(c.PrimaryKey)
			keep = append(keep, pkB)
			classInfos[i].primaryKey = unsafe.Pointer(unsafe.SliceData(pkB))
		} else {
			classInfos[i].primaryKey = emptyPtr
		}
		classInfos[i].numProperties = uint64(len(c.Properties))
		classInfos[i].flags = classFlagNormal
		if c.Embedded {
			classInfos[i].flags = classFlagEmbedded
		}

		props := make([]realmPropertyInfo, len(c.Properties))
		for j, p := range c.Properties {
			pnB := cBytes(p.Name)
			keep = append(keep, pnB)
			props[j].name = unsafe.Pointer(unsafe.SliceData(pnB))
			props[j].publicName = emptyPtr
			if p.LinkTarget != "" {
				ltB := cBytes(p.LinkTarget)
				keep = append(keep, ltB)
				props[j].linkTarget = unsafe.Pointer(unsafe.SliceData(ltB))
			} else {
				props[j].linkTarget = emptyPtr
			}
			props[j].linkOriginPropName = emptyPtr
			props[j].typ = uint32(p.Type)
			props[j].collectionType = uint32(p.Collection)
			flags := int32(propFlagNormal)
			if p.IsPrimaryKey {
				// realm-core 落盘时主键列一律规范化为 PK|INDEXED（主键天然
				// 索引）；构造期即带上，显式建库会话的结构快照才与落盘
				// 重开后的快照零差异（DriftGuard / golden 比对保真）。
				flags |= propFlagPrimaryKey | propFlagIndexed
			}
			if p.IsNullable {
				flags |= propFlagNullable
			}
			// 实证约束（realm-core Schema::validate，errno=2016）：单值 object
			// 列（embedded 或普通链接）一律必须 nullable——链接存储以 null
			// 态表达「未挂接」，realm-dotnet 生成 schema 时同样自动标记。
			// 对齐引擎硬约束，调用方无须逐一声明。
			if p.Type == PropTypeObject && p.Collection == CollectionNone {
				flags |= propFlagNullable
			}
			props[j].flags = flags
		}
		propArrays[i] = props
		propPtrs[i] = &props[0]
	}
	h := l.realmSchemaNew(&classInfos[0], uint64(n), &propPtrs[0])
	runtime.KeepAlive(keep)
	runtime.KeepAlive(propArrays)
	runtime.KeepAlive(propPtrs)
	if h == nil {
		return nil, l.lastError()
	}
	if !l.realmSchemaValidate(h, 0 /* RLM_SCHEMA_VALIDATION_BASIC, realm.h:150 */) {
		l.realmSchemaRelease(h)
		return nil, fmt.Errorf("schema 校验失败: %w", l.lastError())
	}
	return h, nil
}

func cBytes(s string) []byte {
	return append([]byte(s), 0)
}

// Close 安全关闭：realm_close（realm.h:990）后 realm_release。
// 幂等；close 失败也继续 release 并返回错误。
func (r *Realm) Close() error {
	if r.h == nil {
		return nil
	}
	var err error
	if !r.lib.realmClose(r.h) {
		err = fmt.Errorf("realm_close: %w", r.lib.lastError())
	}
	r.lib.realmRelease(r.h)
	r.h = nil
	return err
}

func (r *Realm) BeginRead() error {
	if !r.lib.realmBeginRead(r.h) {
		return fmt.Errorf("realm_begin_read: %w", r.lib.lastError())
	}
	return nil
}

func (r *Realm) BeginWrite() error {
	if !r.lib.realmBeginWrite(r.h) {
		return fmt.Errorf("realm_begin_write: %w", r.lib.lastError())
	}
	return nil
}

func (r *Realm) Commit() error {
	if !r.lib.realmCommit(r.h) {
		return fmt.Errorf("realm_commit: %w", r.lib.lastError())
	}
	return nil
}

func (r *Realm) Rollback() error {
	if !r.lib.realmRollback(r.h) {
		return fmt.Errorf("realm_rollback: %w", r.lib.lastError())
	}
	return nil
}

// SchemaVersion 返回磁盘 schema 版本（realm.h:1137）。
func (r *Realm) SchemaVersion() uint64 {
	return r.lib.realmGetSchemaVersion(r.h)
}

// ReadVersion reports the transaction version (distinct from the schema version).
func (r *Realm) ReadVersion() (uint64, bool) {
	var found bool
	var id [2]uint64 // realm_version_id_t: version, reader slot
	ok := r.lib.realmGetVersionID(r.h, &found, &id)
	return id[0], ok && found
}

// Classes 枚举全部 class（名称 + 主键 + key）。
// realm_get_class_keys 两段式取容量再填数（realm.h:1239）。
func (r *Realm) Classes() ([]ClassInfo, error) {
	var n uint64
	if !r.lib.realmGetClassKeys(r.h, nil, 0, &n) {
		return nil, fmt.Errorf("realm_get_class_keys(探测): %w", r.lib.lastError())
	}
	keys := make([]uint32, n)
	if !r.lib.realmGetClassKeys(r.h, &keys[0], n, &n) {
		return nil, fmt.Errorf("realm_get_class_keys: %w", r.lib.lastError())
	}
	out := make([]ClassInfo, 0, n)
	for _, k := range keys {
		var ci realmClassInfo
		if !r.lib.realmGetClass(r.h, k, &ci) {
			return nil, fmt.Errorf("realm_get_class(%d): %w", k, r.lib.lastError())
		}
		out = append(out, ClassInfo{
			Name:                  goString(ci.name),
			PrimaryKey:            goString(ci.primaryKey),
			Key:                   ci.key,
			Flags:                 ci.flags,
			NumComputedProperties: ci.numComputedProperties,
		})
	}
	return out, nil
}

// FindClass 按名找 class，返回其 key。
func (r *Realm) FindClass(name string) (uint32, error) {
	var found bool
	var ci realmClassInfo
	if !r.lib.realmFindClass(r.h, name, &found, &ci) {
		return 0, fmt.Errorf("realm_find_class(%s): %w", name, r.lib.lastError())
	}
	if !found {
		return 0, fmt.Errorf("%w: class %s", ErrNotFound, name)
	}
	return ci.key, nil
}

// rawProperties 两段式取某 class 的原始 realm_property_info_t 数组
// （realm.h:1281：先探测容量再填数）。Properties 与结构档案采集共用。
func (r *Realm) rawProperties(classKey uint32) ([]realmPropertyInfo, error) {
	var n uint64
	if !r.lib.realmGetClassProperties(r.h, classKey, nil, 0, &n) {
		return nil, fmt.Errorf("realm_get_class_properties(探测): %w", r.lib.lastError())
	}
	props := make([]realmPropertyInfo, n)
	if !r.lib.realmGetClassProperties(r.h, classKey, &props[0], n, &n) {
		return nil, fmt.Errorf("realm_get_class_properties: %w", r.lib.lastError())
	}
	return props, nil
}

// Properties 枚举某 class 的全部持久属性（realm.h:1281，两段式）。
func (r *Realm) Properties(classKey uint32) ([]PropertyInfo, error) {
	props, err := r.rawProperties(classKey)
	if err != nil {
		return nil, err
	}
	out := make([]PropertyInfo, 0, len(props))
	for _, p := range props {
		out = append(out, PropertyInfo{Name: goString(p.name), Type: PropType(p.typ), Key: p.key})
	}
	return out, nil
}

// FindProperty 按名找属性，返回其 key。
func (r *Realm) FindProperty(classKey uint32, name string) (int64, error) {
	var found bool
	var pi realmPropertyInfo
	if !r.lib.realmFindProperty(r.h, classKey, name, &found, &pi) {
		return 0, fmt.Errorf("realm_find_property(%s): %w", name, r.lib.lastError())
	}
	if !found {
		return 0, fmt.Errorf("%w: property %s", ErrNotFound, name)
	}
	return pi.key, nil
}

// ObjectCount 返回 class 行数（realm.h:1375）。
func (r *Realm) ObjectCount(classKey uint32) (uint64, error) {
	var n uint64
	if !r.lib.realmGetNumObjects(r.h, classKey, &n) {
		return 0, fmt.Errorf("realm_get_num_objects: %w", r.lib.lastError())
	}
	return n, nil
}

// FirstObject 取 class 首行（realm_object_find_all + realm_results_get_object(0)）。
// 返回的 realm_object_t* 由调用方负责用 ReleaseObject 释放。
func (r *Realm) FirstObject(classKey uint32) (unsafe.Pointer, error) {
	results := r.lib.realmObjectFindAll(r.h, classKey)
	if results == nil {
		return nil, fmt.Errorf("realm_object_find_all: %w", r.lib.lastError())
	}
	defer r.lib.realmRelease(results)
	var n uint64
	if !r.lib.realmResultsCount(results, &n) {
		return nil, fmt.Errorf("realm_results_count: %w", r.lib.lastError())
	}
	if n == 0 {
		return nil, fmt.Errorf("realm_object_find_all: class 无行")
	}
	obj := r.lib.realmResultsGetObject(results, 0)
	if obj == nil {
		return nil, fmt.Errorf("realm_results_get_object(0): %w", r.lib.lastError())
	}
	return obj, nil
}

// ReleaseObject 释放 realm_object_t* 句柄。
func (r *Realm) ReleaseObject(obj unsafe.Pointer) {
	r.lib.realmRelease(obj)
}

// ForEach 在已开启的读/写事务内遍历 class 全部行，对每行调用 fn。
// obj 句柄仅在本次回调内有效（回调返回即释放，不得跨回调保存）。
// fn 返回非 nil 错误立即中止遍历并原样上抛；行数为零是合法路径
//（fn 不被调用）。收集投影的全表枚举依赖此原语（design §3.2 步骤②）。
func (r *Realm) ForEach(classKey uint32, fn func(obj unsafe.Pointer) error) error {
	results := r.lib.realmObjectFindAll(r.h, classKey)
	if results == nil {
		return fmt.Errorf("realm_object_find_all: %w", r.lib.lastError())
	}
	defer r.lib.realmRelease(results)
	var n uint64
	if !r.lib.realmResultsCount(results, &n) {
		return fmt.Errorf("realm_results_count: %w", r.lib.lastError())
	}
	for i := uint64(0); i < n; i++ {
		obj := r.lib.realmResultsGetObject(results, i)
		if obj == nil {
			return fmt.Errorf("realm_results_get_object(%d): %w", i, r.lib.lastError())
		}
		err := fn(obj)
		r.lib.realmRelease(obj)
		if err != nil {
			return err
		}
	}
	return nil
}

// CreateObject 在写事务内建新行（无主键类，realm.h:1428）。
func (r *Realm) CreateObject(classKey uint32) (unsafe.Pointer, error) {
	obj := r.lib.realmObjectCreate(r.h, classKey)
	if obj == nil {
		return nil, fmt.Errorf("realm_object_create: %w", r.lib.lastError())
	}
	return obj, nil
}

// GetInt64 读 RLM_TYPE_INT 属性。
func (r *Realm) GetInt64(obj unsafe.Pointer, propKey int64) (int64, error) {
	v, err := r.getValue(obj, propKey)
	if err != nil {
		return 0, err
	}
	if v.typ != rlmTypeInt {
		return 0, fmt.Errorf("属性类型非 INT（实际 type=%d）", v.typ)
	}
	return v.asInt64(), nil
}

// GetString 读 RLM_TYPE_STRING 属性（立即拷贝出 realm 内部内存）。
func (r *Realm) GetString(obj unsafe.Pointer, propKey int64) (string, error) {
	v, err := r.getValue(obj, propKey)
	if err != nil {
		return "", err
	}
	switch v.typ {
	case rlmTypeString:
		data, size := v.asString()
		if data == nil {
			return "", nil
		}
		return string(unsafe.Slice((*byte)(data), size)), nil
	case rlmTypeNull:
		return "", nil
	default:
		return "", fmt.Errorf("属性类型非 STRING（实际 type=%d）", v.typ)
	}
}

func (r *Realm) getValue(obj unsafe.Pointer, propKey int64) (realmValue, error) {
	var v realmValue
	if !r.lib.realmGetValue(obj, propKey, &v) {
		return v, fmt.Errorf("realm_get_value: %w", r.lib.lastError())
	}
	return v, nil
}

// SetString 写 RLM_TYPE_STRING 属性（realm_set_value，value 按值传）。
func (r *Realm) SetString(obj unsafe.Pointer, propKey int64, s string) error {
	b := cBytes(s)
	v := stringValue(unsafe.Pointer(unsafe.SliceData(b)), uint64(len(b)-1))
	ok := r.lib.realmSetValue(obj, propKey, v, false)
	runtime.KeepAlive(b) // C 拷贝完成前字节必须存活
	if !ok {
		return fmt.Errorf("realm_set_value(string): %w", r.lib.lastError())
	}
	return nil
}

// SetInt64 写 RLM_TYPE_INT 属性。
func (r *Realm) SetInt64(obj unsafe.Pointer, propKey int64, n int64) error {
	if !r.lib.realmSetValue(obj, propKey, int64Value(n), false) {
		return fmt.Errorf("realm_set_value(int): %w", r.lib.lastError())
	}
	return nil
}
