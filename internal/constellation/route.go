package constellation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// routeLedger は分流台帳(`state/routed.json`)。
// run-id × セクション × 項目 → 起票済み ID を記録し、収穫分流の冪等性を担保する。
// state/ に持つのはこの台帳だけで、他はすべて導出。
type routeLedger struct {
	path string
	Runs map[string]map[string]map[string]string `json:"runs"`
}

func loadLedger(cfg Config) (*routeLedger, error) {
	ledger := &routeLedger{
		path: filepath.Join(cfg.StateDir(), "routed.json"),
		Runs: map[string]map[string]map[string]string{},
	}
	raw, err := os.ReadFile(ledger.path)
	if errors.Is(err, os.ErrNotExist) {
		return ledger, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, ledger); err != nil {
		return nil, newError("state", "分流台帳を読めません: %s", ledger.path)
	}
	if ledger.Runs == nil {
		ledger.Runs = map[string]map[string]map[string]string{}
	}
	return ledger, nil
}

func (l *routeLedger) routed(runID, section, key string) bool {
	sections, ok := l.Runs[runID]
	if !ok {
		return false
	}
	items, ok := sections[section]
	if !ok {
		return false
	}
	_, ok = items[key]
	return ok
}

func (l *routeLedger) record(runID, section, key, id string) error {
	if l.Runs[runID] == nil {
		l.Runs[runID] = map[string]map[string]string{}
	}
	if l.Runs[runID][section] == nil {
		l.Runs[runID][section] = map[string]string{}
	}
	l.Runs[runID][section][key] = id
	return l.save()
}

func (l *routeLedger) save() error {
	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAll(l.path, string(raw)+"\n")
}

// noneValues は「該当なし」の表現(runner の収穫セクションと同じ語彙)。
var noneValues = map[string]bool{
	"":     true,
	"なし":   true,
	"無し":   true,
	"特になし": true,
	"none": true,
	"n/a":  true,
	"-":    true,
	"ー":    true,
}

var trailingNoise = regexp.MustCompile(`[。.\s]+$`)

func isNone(text string) bool {
	return noneValues[strings.ToLower(trailingNoise.ReplaceAllString(strings.TrimSpace(text), ""))]
}

var bulletPattern = regexp.MustCompile(`^\s*(?:[-*・]|\d+[.)])\s+(.*)$`)

// harvestItems は収穫セクション本文を分流単位へ割る。
// 箇条書きなら 1 項目 = 1 起票、そうでなければ本文全体を 1 項目とする。
func harvestItems(body string) []string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if isNone(body) {
		return nil
	}
	items := []string{}
	current := []string{}
	flush := func() {
		if len(current) == 0 {
			return
		}
		text := strings.TrimSpace(strings.Join(current, "\n"))
		if text != "" && !isNone(text) {
			items = append(items, text)
		}
		current = nil
	}
	bulleted := false
	for _, line := range strings.Split(body, "\n") {
		if match := bulletPattern.FindStringSubmatch(line); match != nil {
			bulleted = true
			flush()
			current = append(current, strings.TrimSpace(match[1]))
			continue
		}
		if !bulleted {
			current = append(current, line)
			continue
		}
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		current = append(current, strings.TrimSpace(line))
	}
	flush()
	return items
}

// itemKey は分流台帳の項目キー(本文の正規化ハッシュ)。
func itemKey(item string) string {
	normalized := strings.Join(strings.Fields(item), " ")
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])[:12]
}
