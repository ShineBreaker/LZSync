package hub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// rowQuerier 抽象 *sql.DB 与 *sql.Tx 的共同查询面（链尾解析在事务内外的
// 只读路径复用）。
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// 证据强度标签（§4.2 第二层；reconcile 查询原样透出给 diff 层）。
const (
	EvidenceStrong = "strong" // OnlineID 强键：默认按版本更新执行
	EvidenceWeak   = "weak"   // 元数据弱键「疑似」：需用户确认组，默认不勾选
)

// identityKey 计算谱面集身份键（§4.2 第二层）：
//   - OnlineID > 0 → "online:<id>"（强键。当前各端谱面域都是 ppy，
//     g0v0 也镜像官方谱面 id，所以同一个数字就是同一张图）；
//   - 否则 → "meta:<artist>|<title>|<author>"（弱键，需用户确认）。
//
// 弱键分隔符 "|" 与字段值碰撞时可能误并——v1 接受该极小概率（谱面身份仅
// 用于配对建议，弱键本就需用户拍板），待真实数据暴露再归一化。
func identityKey(bs *BeatmapSet) (key string, strong bool) {
	return BeatmapSetIdentityKey(bs)
}

// BeatmapSetIdentityKey 计算谱面集身份键（§4.2 第二层）的导出面——
// 判定层（§0.3）需对 presence.local_values（未建身份配对缓存的投影
// DTO，如仅目标端的未知版本）同样算键。
func BeatmapSetIdentityKey(bs *BeatmapSet) (key string, strong bool) {
	if bs.OnlineID > 0 {
		return "online:" + strconv.FormatInt(bs.OnlineID, 10), true
	}
	return "meta:" + bs.Artist + "|" + bs.Title + "|" + bs.AuthorUsername, false
}

// resolveChainTail 返回 content_hash 所在版本链的链尾（superseded_by 为
// NULL 的行，HB1：链尾即该谱面的当前版本）。行不存在、指向行缺失或成环
// 一律按当前行停走（防御：建链只指向已落库行，正常不会出现后两者）。
func resolveChainTail(ctx context.Context, q rowQuerier, hash string) (string, error) {
	seen := map[string]bool{hash: true}
	cur := hash
	for {
		var next sql.NullString
		err := q.QueryRowContext(ctx,
			`SELECT superseded_by FROM beatmap_set WHERE content_hash=?`, cur).Scan(&next)
		if err != nil {
			if err == sql.ErrNoRows {
				return cur, nil
			}
			return "", fmt.Errorf("hub: 解析版本链 %q: %w", cur, err)
		}
		if !next.Valid || next.String == "" || seen[next.String] {
			return cur, nil
		}
		seen[next.String] = true
		cur = next.String
	}
}

// maintainIdentity 在收集事务内维护身份键缓存与版本链（§4.4 对账缓存 +
// HB1）：记录本次 (identity_key, content_hash) 配对；强键自动把同身份键
// 的既有链尾指向本次版本，弱键仅在用户已确认配对（user_confirmed=1）时
// 建链——弱键默认「疑似」，链一建旧版即退出当前版本集合，会剥夺用户
// 在预览页三选一（替换/并存/忽略）的机会（§5.4）。
// 返回本次新维护的 superseded_by 指针数。
func maintainIdentity(ctx context.Context, tx *sql.Tx, bs *BeatmapSet, now int64) (int64, error) {
	ikey, strong := identityKey(bs)
	label := EvidenceWeak
	if strong {
		label = EvidenceStrong
	}
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO beatmap_identity(identity_key, evidence, user_confirmed, first_seen)
VALUES(?,?,0,?)`, ikey, label, now); err != nil {
		return 0, fmt.Errorf("hub: 写身份键 %q: %w", ikey, err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO identity_version(identity_key, content_hash)
VALUES(?,?)`, ikey, bs.Hash); err != nil {
		return 0, fmt.Errorf("hub: 写身份配对 (%q,%q): %w", ikey, bs.Hash, err)
	}
	if !strong {
		var confirmed, rejected int
		if err := tx.QueryRowContext(ctx,
			`SELECT user_confirmed, rejected FROM beatmap_identity WHERE identity_key=?`, ikey).Scan(&confirmed, &rejected); err != nil {
			return 0, fmt.Errorf("hub: 读身份键确认态 %q: %w", ikey, err)
		}
		if rejected == 1 {
			return 0, nil // 已否决的配对：各版本互不相干，永不建链
		}
		if confirmed != 1 {
			return 0, nil // 弱键未拍板：不建链
		}
	}
	// 本次版本若已是历史版本（superseded_by 非 NULL），说明这是某端仍持有
	// 的旧版回扫：把链尾指向它会与既有链尾互指成环（两端各持一个版本时
	// 反复收集即触发），链上再无行是 NULL，整条链退出当前版本集合。收集
	// 只增不改，保持既有链方向即可。
	var self sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT superseded_by FROM beatmap_set WHERE content_hash=?`, bs.Hash).Scan(&self); err != nil {
		if err != sql.ErrNoRows {
			return 0, fmt.Errorf("hub: 读版本链态 %q: %w", bs.Hash, err)
		}
	} else if self.Valid && self.String != "" {
		return 0, nil
	}
	// 本次版本成为同身份键下全部既有链尾的新后继（收集序定链方向，链尾
	// 语义只认指针，§4.4——不用 DateAdded 也不用收集序做「最新」判定）。
	res, err := tx.ExecContext(ctx, `
UPDATE beatmap_set SET superseded_by=?
WHERE superseded_by IS NULL
  AND content_hash IN (
      SELECT content_hash FROM identity_version
      WHERE identity_key=? AND content_hash<>?)`, bs.Hash, ikey, bs.Hash)
	if err != nil {
		return 0, fmt.Errorf("hub: 建版本链 %q→%q: %w", ikey, bs.Hash, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("hub: 计版本链 %q: %w", ikey, err)
	}
	return n, nil
}

// IdentityOf 返回内容哈希注册的身份键（与判定层同序：强键优先 + 序最小；
// 异域副本可同时挂强/弱键）。未注册返回空串。
func (s *Store) IdentityOf(ctx context.Context, contentHash string) (string, error) {
	var ik string
	err := s.db.QueryRowContext(ctx, `
SELECT identity_key FROM identity_version WHERE content_hash=?
ORDER BY CASE WHEN identity_key LIKE 'online:%' THEN 0 ELSE 1 END, identity_key
LIMIT 1`, contentHash).Scan(&ik)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("hub: 读 %q 的身份键: %w", contentHash, err)
	}
	return ik, nil
}

// RejectIdentity 用户否决弱键配对（ui-spec §3.5「不是同一谱面」）：标记
// rejected=1、撤回确认；若此前确认过而已建链，解链让各版本重新成为各自
// 独立的当前版本。强键（online:）不可否决——同一 OnlineID 就是同一谱面，
// 否决只会制造双版本。
func (s *Store) RejectIdentity(ctx context.Context, identityKey string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("hub: 开否决事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	var evidence string
	err = tx.QueryRowContext(ctx, `SELECT evidence FROM beatmap_identity WHERE identity_key=?`, identityKey).Scan(&evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("hub: 身份键 %q 未注册，无可否决的配对", identityKey)
	}
	if err != nil {
		return fmt.Errorf("hub: 读身份键 %q: %w", identityKey, err)
	}
	if evidence != EvidenceWeak {
		return fmt.Errorf("hub: 身份键 %q 是 OnlineID 强键，不可否决（同一谱面 id 即同一谱面）", identityKey)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE beatmap_identity SET rejected=1, user_confirmed=0 WHERE identity_key=?`, identityKey); err != nil {
		return fmt.Errorf("hub: 写否决 %q: %w", identityKey, err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE beatmap_set SET superseded_by=NULL
WHERE superseded_by IN (SELECT content_hash FROM identity_version WHERE identity_key=?)`, identityKey); err != nil {
		return fmt.Errorf("hub: 解除 %q 的版本链: %w", identityKey, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("hub: 提交否决: %w", err)
	}
	return nil
}

// ConfirmIdentity 用户确认弱键版本配对（勾选/选端拍板后调用）：置 user_confirmed=1、
// rejected=0；若指定 winnerHash，将其设为唯一链尾（superseded_by=NULL），并将该身份下
// 其余版本统一链向 winnerHash，避免两版双链尾永久反复触发待确认。
func (s *Store) ConfirmIdentity(ctx context.Context, identityKey, winnerHash string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("hub: 开确认事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	res, err := tx.ExecContext(ctx,
		`UPDATE beatmap_identity SET user_confirmed=1, rejected=0 WHERE identity_key=?`, identityKey)
	if err != nil {
		return fmt.Errorf("hub: 写确认 %q: %w", identityKey, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("hub: 身份键 %q 未注册，无法确认配对", identityKey)
	}
	if winnerHash != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE beatmap_set SET superseded_by=NULL WHERE content_hash=?`, winnerHash); err != nil {
			return fmt.Errorf("hub: 置链尾 %q: %w", winnerHash, err)
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE beatmap_set SET superseded_by=?
WHERE content_hash!=?
  AND content_hash IN (SELECT content_hash FROM identity_version WHERE identity_key=?)`,
			winnerHash, winnerHash, identityKey); err != nil {
			return fmt.Errorf("hub: 收敛版本链 %q→%q: %w", identityKey, winnerHash, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("hub: 提交确认: %w", err)
	}
	return nil
}

// SetDecisionChainTail 把三方判定决定版本设为身份链尾（§0.3：当前版本
// 由判定给出，不再由收集先后决定）。不动确认态与否决态；空键/空版本
// 直接返回。收集侧的建链只作登记（首见成尾），链尾推进权归判定层每轮
// 基线推进时调用。
func (s *Store) SetDecisionChainTail(ctx context.Context, identityKey, winnerHash string) error {
	if identityKey == "" || winnerHash == "" {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("hub: 开链尾推进事务: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(ctx,
		`UPDATE beatmap_set SET superseded_by=NULL WHERE content_hash=?`, winnerHash); err != nil {
		return fmt.Errorf("hub: 置判定链尾 %q: %w", winnerHash, err)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE beatmap_set SET superseded_by=?
WHERE content_hash!=?
  AND content_hash IN (SELECT content_hash FROM identity_version WHERE identity_key=?)`,
		winnerHash, winnerHash, identityKey); err != nil {
		return fmt.Errorf("hub: 收敛判定版本链 %q→%q: %w", identityKey, winnerHash, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("hub: 提交链尾推进: %w", err)
	}
	return nil
}

// RejectedIdentities 全部已否决的身份键（判定层据此把各版本拆成独立单位；
// 对账层据此不再产出弱键「疑似版本更新」）。
func (s *Store) RejectedIdentities(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT identity_key FROM beatmap_identity WHERE rejected=1`)
	if err != nil {
		return nil, fmt.Errorf("hub: 读已否决身份键: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var ik string
		if err := rows.Scan(&ik); err != nil {
			return nil, fmt.Errorf("hub: 扫已否决身份键: %w", err)
		}
		out[ik] = true
	}
	return out, rows.Err()
}
