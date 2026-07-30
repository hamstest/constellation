package tracker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseDocumentYAMLEdgeCases(t *testing.T) {
	raw := `---
id: T-000123
kind: request
title: 'A "quoted" title: detail'
status: draft
backlog: "true"
project: constellation:parser
level: A
knowledge:
  - yaml
  - 3
links:
  changes: [constellation:CH-1, constellation:CH-2]
  runs:
    - run:one
  issues: []
  depends_on:
    - T-000001
  related:
    - T-000002
owner: robot
custom:
  nested: true
---
body
`

	request, err := parseDocument(raw)
	require.NoError(t, err)
	assert.Equal(t, `A "quoted" title: detail`, request.Title)
	assert.True(t, request.Backlog)
	assert.Equal(t, "constellation:parser", request.Project)
	assert.Equal(t, []string{"yaml", "3"}, request.Knowledge)
	assert.Equal(t, []string{"constellation:CH-1", "constellation:CH-2"}, request.Links.Changes)
	assert.Equal(t, []string{"run:one"}, request.Links.Runs)
	assert.Equal(t, []string{"T-000001"}, request.Links.DependsOn)

	serialized, err := SerializeRequest(request)
	require.NoError(t, err)
	assert.Contains(t, serialized, "  related:\n    - T-000002\n")
	assert.Contains(t, serialized, "owner: robot\ncustom:\n  nested: true\n")
}

func TestParseDocumentSupportsMultilineScalar(t *testing.T) {
	raw := `---
id: T-000123
kind: request
title: |-
  first: "quoted"
  second line
status: draft
backlog: false
project: constellation
level: A
knowledge: []
links: {}
---
body
`

	request, err := parseDocument(raw)
	require.NoError(t, err)
	assert.Equal(t, "first: \"quoted\"\nsecond line", request.Title)
}

func TestParseDocumentFallsBackForInvalidLegacyYAML(t *testing.T) {
	raw := `---
id: T-0042
title: legacy: unquoted
status: draft
backlog: false
project: constellation
level: A
knowledge: []
links:
  changes: []
  runs: []
  issues: []
  depends_on: []
---
body
`

	request, err := parseDocument(raw)
	require.NoError(t, err)
	assert.Equal(t, "legacy: unquoted", request.Title)
	assert.Equal(t, KindRequest, request.Kind)
}

func TestParseDocumentExistingDataCompatibility(t *testing.T) {
	tests := []struct {
		name       string
		front      string
		wantID     string
		wantKind   Kind
		wantOrigin string
	}{
		{
			name:     "four digit ID and missing kind",
			front:    "id: T-0042\n",
			wantID:   "T-0042",
			wantKind: KindRequest,
		},
		{
			name:       "migrated issue",
			front:      "id: I-0049\nkind: issue\norigin: constellation:I-0049\n",
			wantID:     "I-0049",
			wantKind:   KindIssue,
			wantOrigin: "constellation:I-0049",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := "---\n" + tt.front + `title: compatibility
status: done
backlog: false
project: constellation
level: A
knowledge: []
links:
  changes: []
  runs: []
  issues: []
  depends_on: []
---
body
`
			request, err := parseDocument(raw)
			require.NoError(t, err)
			assert.Equal(t, tt.wantID, request.ID)
			assert.Equal(t, tt.wantKind, request.Kind)
			assert.Equal(t, tt.wantOrigin, request.Origin)
		})
	}
}

func TestSerializeRequestGoldenIsStable(t *testing.T) {
	goldenPath := filepath.Join("testdata", "frontmatter.golden.md")
	golden, err := os.ReadFile(goldenPath)
	require.NoError(t, err)

	request, err := parseDocument(string(golden))
	require.NoError(t, err)
	actual, err := SerializeRequest(request)
	require.NoError(t, err)
	assert.Equal(t, string(golden), actual)
}
