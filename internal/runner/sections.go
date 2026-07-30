package runner

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// Sections は見出し名 → 本文の対応を、出力契約の順序を保ったまま JSON へ書き出すための型。
// (Go の map は順序を持たず、TS 版の JSON.stringify は挿入順で書くため。)
type Sections struct {
	names  []string
	bodies map[string]string
}

func newSections() *Sections {
	return &Sections{bodies: map[string]string{}}
}

// Set は名前と本文を記録する。既知の名前なら本文だけを差し替える(位置は変えない)。
func (s *Sections) Set(name, body string) {
	if _, known := s.bodies[name]; !known {
		s.names = append(s.names, name)
	}
	s.bodies[name] = body
}

// Get は本文を返す。存在しなければ ok=false。
func (s *Sections) Get(name string) (string, bool) {
	if s == nil {
		return "", false
	}
	body, ok := s.bodies[name]
	return body, ok
}

// Names は記録順の名前列。
func (s *Sections) Names() []string {
	if s == nil {
		return nil
	}
	return s.names
}

// MarshalJSON は記録順のオブジェクトとして書き出す。
func (s *Sections) MarshalJSON() ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for index, name := range s.names {
		if index > 0 {
			buffer.WriteByte(',')
		}
		key, err := marshalJSON(name, "")
		if err != nil {
			return nil, err
		}
		value, err := marshalJSON(s.bodies[name], "")
		if err != nil {
			return nil, err
		}
		buffer.Write(key)
		buffer.WriteByte(':')
		buffer.Write(value)
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

// UnmarshalJSON はオブジェクトの記述順を保って読み戻す。
func (s *Sections) UnmarshalJSON(raw []byte) error {
	s.names = nil
	s.bodies = map[string]string{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if delimiter, ok := token.(json.Delim); !ok || delimiter != '{' {
		return json.Unmarshal(raw, &s.bodies)
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return err
		}
		name, ok := keyToken.(string)
		if !ok {
			return json.Unmarshal(raw, &s.bodies)
		}
		var body string
		if err := decoder.Decode(&body); err != nil {
			return err
		}
		s.Set(name, body)
	}
	_, err = decoder.Token()
	return err
}

// SectionsRecord は `sections.json` の内容。
type SectionsRecord struct {
	// Routed は常に false。分流状態は conductor が別台帳で持ち、runner は抽出までが責務。
	Routed   bool      `json:"routed"`
	Sections *Sections `json:"sections"`
	Missing  []string  `json:"missing"`
	Extra    []string  `json:"extra"`
	// Diagnostics は構造化成果の検証エラー。Markdown へフォールバックした場合も残す。
	Diagnostics []string `json:"diagnostics,omitempty"`
}

var headingPattern = regexp.MustCompile(`(?m)^##[ \t]+(.+?)[ \t]*$`)

type headingSpan struct {
	name      string
	bodyStart int
	end       int
}

func headings(output string) []headingSpan {
	matches := headingPattern.FindAllStringSubmatchIndex(output, -1)
	spans := make([]headingSpan, 0, len(matches))
	for index, match := range matches {
		end := len(output)
		if index+1 < len(matches) {
			end = matches[index+1][0]
		}
		spans = append(spans, headingSpan{
			name:      strings.TrimSpace(output[match[2]:match[3]]),
			bodyStart: match[1],
			end:       end,
		})
	}
	return spans
}

// extractSections は output_contract の見出しで最終出力を分割する。同名が複数あれば最後の出現を採る。
func extractSections(output string, contract []string) SectionsRecord {
	found := headings(output)
	byName := newSections()
	for _, heading := range found {
		byName.Set(heading.name, strings.TrimSpace(output[heading.bodyStart:heading.end]))
	}
	sections := newSections()
	missing := []string{}
	for _, name := range contract {
		body, ok := byName.Get(name)
		if !ok {
			missing = append(missing, name)
			continue
		}
		sections.Set(name, body)
	}
	extra := []string{}
	for _, name := range byName.Names() {
		if !contains(contract, name) {
			extra = append(extra, name)
		}
	}
	return SectionsRecord{Routed: false, Sections: sections, Missing: missing, Extra: extra}
}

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

func normalizeSectionBody(text string) string {
	return strings.ToLower(trailingNoise.ReplaceAllString(strings.TrimSpace(text), ""))
}

// BlockedVerdict は blocked 判定の結果。
type BlockedVerdict struct {
	Blocked bool
	Detail  string
}

// judgeBlocked は `## 詰まり` が「なし」以外なら exit 0 でも blocked とする(design-c2)。
func judgeBlocked(record SectionsRecord) BlockedVerdict {
	body, ok := record.Sections.Get(blockedSection)
	if !ok {
		return BlockedVerdict{}
	}
	if noneValues[normalizeSectionBody(body)] {
		return BlockedVerdict{}
	}
	return BlockedVerdict{Blocked: true, Detail: body}
}
