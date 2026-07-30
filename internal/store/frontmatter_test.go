package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseEntryYAMLEdgeCases(t *testing.T) {
	tests := []struct {
		name            string
		tags            string
		wantTags        []string
		description     string
		wantDescription string
	}{
		{
			name:            "flow tags and quoted colon",
			tags:            `[alpha, "beta:two"]`,
			wantTags:        []string{"alpha", "beta:two"},
			description:     `'A "quoted" description: detail'`,
			wantDescription: `A "quoted" description: detail`,
		},
		{
			name:            "block tags and multiline description",
			tags:            "\n  - alpha\n  - beta:two",
			wantTags:        []string{"alpha", "beta:two"},
			description:     "|-\n  first: detail\n  second line",
			wantDescription: "first: detail\nsecond line",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := `---
name: skill-a
kind: skill
scope: global
tags: ` + tt.tags + `
description: ` + tt.description + `
unknown:
  nested: true
---

  body
`
			entry, err := parseEntry(raw, `C:\store\entries\skill-a`, entryRelativePath("skill-a"))
			require.NoError(t, err)
			assert.Equal(t, "skill-a", entry.Name)
			assert.Empty(t, entry.Inject)
			assert.Equal(t, tt.wantTags, entry.Tags)
			assert.Equal(t, tt.wantDescription, entry.Description)
			assert.Equal(t, "body", entry.Body)
		})
	}
}

func TestParseEntryAllowsScalarTypeVariation(t *testing.T) {
	raw := `---
name: 42
kind: skill
scope: global
inject:
tags: alpha, beta
description: true
---
body
`
	entry, err := parseEntry(raw, "dir", "entries/42/SKILL.md")
	require.NoError(t, err)
	assert.Equal(t, "42", entry.Name)
	assert.Empty(t, entry.Inject)
	assert.Equal(t, []string{"alpha", "beta"}, entry.Tags)
	assert.Equal(t, "true", entry.Description)
}

func TestParseEntryFallsBackForInvalidLegacyYAML(t *testing.T) {
	raw := `---
name: legacy
kind: context
scope: global
inject: always
tags: [a, b]
description: A: B
---
body
`
	entry, err := parseEntry(raw, "dir", "entries/legacy/SKILL.md")
	require.NoError(t, err)
	assert.Equal(t, "A: B", entry.Description)
	assert.Equal(t, []string{"a", "b"}, entry.Tags)
}
