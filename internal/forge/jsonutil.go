package forge

import (
	"bytes"
	"encoding/json"
	"strings"
)

// toJSONPretty renders v as 2-space-indented JSON, matching JSON.stringify(v,
// null, 2) byte-for-byte: no HTML escaping, no trailing newline. Callers
// append "\n" themselves where TypeScript did (ref content) or rely on
// fmt.Fprintln (CLI output), so a value's on-disk and printed forms stay
// identical to the original.
func toJSONPretty(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// jsonQuote renders s as a JSON string literal, matching JSON.stringify(s)
// (no HTML escaping).
func jsonQuote(s string) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}
