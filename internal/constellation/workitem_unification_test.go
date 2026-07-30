package constellation

import (
	"reflect"
	"testing"
)

func TestTrackerIssueLinksUseUnifiedLedgerAndLegacyQualifier(t *testing.T) {
	state := &State{
		Requests: []Request{
			{
				ID: "T-000001", Kind: "request",
				Links: Links{Issues: []string{"constellation:I-34", "B-000009"}},
			},
			{ID: "I-0034", Kind: "issue"},
		},
	}

	rows := state.join()
	if len(rows) != 2 {
		t.Fatalf("joined rows = %d, want 2", len(rows))
	}
	var requestRow Joined
	for _, row := range rows {
		if row.Request.ID == "T-000001" {
			requestRow = row
		}
	}
	if got, want := requestRow.Dangling, []string{"work item B-000009"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("dangling = %#v, want %#v", got, want)
	}
	if issue, ok := state.workItemByRef("old-repo:I-000034"); !ok || issue.ID != "I-0034" {
		t.Fatalf("legacy qualified link did not resolve: %+v, %t", issue, ok)
	}
}
