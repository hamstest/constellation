package constellation

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// boardSeenLedger は完了列で確認済みの work item を持つ serve 状態。
// ファイル欠如と nil は空として扱い、同じ ID の記録は冪等にする。
type boardSeenLedger struct {
	path string
	IDs  []string `json:"ids"`
}

func loadBoardSeen(cfg Config) (*boardSeenLedger, error) {
	ledger := &boardSeenLedger{
		path: filepath.Join(cfg.StateDir(), "board-seen.json"),
		IDs:  []string{},
	}
	raw, err := os.ReadFile(ledger.path)
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, ledger); err != nil {
		// 初期試作で配列だけを書いた状態も読み取れるよう tolerant に扱う。
		var ids []string
		if arrayErr := json.Unmarshal(raw, &ids); arrayErr != nil {
			return nil, newError("state", "ボード確認台帳を読めません: %s", ledger.path)
		}
		ledger.IDs = ids
	}
	ledger.IDs = normalizedBoardSeenIDs(ledger.IDs)
	return ledger, nil
}

func normalizedBoardSeenIDs(ids []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		result = append(result, id)
	}
	sort.Strings(result)
	return result
}

func (l *boardSeenLedger) contains(id string) bool {
	id = strings.TrimSpace(id)
	for _, found := range l.IDs {
		if found == id {
			return true
		}
	}
	return false
}

func (l *boardSeenLedger) record(id string) (bool, error) {
	return l.recordAll([]string{id})
}

// recordAll は確認済み ID をまとめて記録する。入力をすべて検証してから一度だけ保存するため、
// 一括確認で一部だけ記録されることはない。
func (l *boardSeenLedger) recordAll(ids []string) (bool, error) {
	changed := false
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if !l.contains(id) {
			l.IDs = append(l.IDs, id)
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	l.IDs = normalizedBoardSeenIDs(l.IDs)
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return false, err
	}
	if err := writeFileAll(l.path, string(raw)+"\n"); err != nil {
		return false, err
	}
	return true, nil
}

type boardSeenResult struct {
	OK   bool     `json:"ok"`
	ID   string   `json:"id"`
	IDs  []string `json:"ids,omitempty"`
	Seen []string `json:"seen"`
}

// handleBoardSeen は完了列の確認を server state に記録する。
func (s *server) handleBoardSeen(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID  string   `json:"id"`
		IDs []string `json:"ids"`
	}
	if err := decodeBody(r, &body); err != nil {
		badRequest(w, err)
		return
	}
	ids, err := boardSeenRequestIDs(body.ID, body.IDs)
	if err != nil {
		badRequest(w, err)
		return
	}

	s.write.Lock()
	defer s.write.Unlock()
	s.projection.Lock()
	ledger, err := loadBoardSeen(s.config())
	if err == nil {
		_, err = ledger.recordAll(ids)
	}
	if err == nil {
		// 完了確認は board_seen だけを変える。投影キャッシュもその部分だけ同期し、
		// 汎用 change イベントによる全画面の再取得は起こさない。
		s.updateBoardSeenCache(ledger.IDs)
	}
	s.projection.Unlock()
	if err != nil {
		respondValue(w, nil, err)
		return
	}
	result := boardSeenResult{OK: true, Seen: ledger.IDs}
	if len(ids) == 1 && len(body.IDs) == 0 {
		result.ID = ids[0]
	} else {
		result.IDs = ids
	}
	s.broadcast("board-seen", result)
	respondValue(w, result, nil)
}

// boardSeenRequestIDs は旧来の {id} と一括用の {ids} を排他的に受け入れる。
func boardSeenRequestIDs(id string, ids []string) ([]string, error) {
	id = strings.TrimSpace(id)
	if id != "" && len(ids) > 0 {
		return nil, newError("serve", "id と ids は同時に指定できません")
	}
	if id != "" {
		return []string{id}, nil
	}
	if len(ids) == 0 {
		return nil, newError("serve", "id または ids が必要です")
	}
	for _, value := range ids {
		if strings.TrimSpace(value) == "" {
			return nil, newError("serve", "ids に空の ID は指定できません")
		}
	}
	return normalizedBoardSeenIDs(ids), nil
}

// updateBoardSeenCache は確認状態だけをキャッシュに反映する。未初期化なら、次の
// GET が通常どおり全投影を作る。
func (s *server) updateBoardSeenCache(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache.computedAt.IsZero() {
		return
	}
	s.cache.status.BoardSeen = append([]string{}, ids...)
	s.hashes["status"] = hashOf(s.cache.status)
}
