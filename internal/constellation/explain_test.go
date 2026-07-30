package constellation

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"constellation/internal/forge"
)

func explainState(t *testing.T) *State {
	t.Helper()
	home := t.TempDir()
	cfg := Config{
		Home: home, Path: filepath.Join(home, "config.json"),
		RunnerHome: home, TrackerHome: filepath.Join(home, "tracker"),
		Repos:    map[string]string{"demo": filepath.Join(home, "repo")},
		Profiles: map[string]map[string]string{"demo": {"default": "worker"}},
		WIP:      WIPLimits{Global: 2, PerProject: 1},
	}
	tools := newTools(cfg)
	return &State{
		cfg: cfg, tools: tools, Repos: map[string]RepoConfig{
			"demo": {
				Name: "demo", DefaultBranch: "main", Verify: stringPtrForTest("go test"),
				SubmitRules: SubmitRules{
					S: SubmitRule{Require: []string{"human", "operator", "agent"}, Verify: true},
					A: SubmitRule{Require: []string{"operator", "agent"}, Verify: true},
					B: SubmitRule{Require: []string{"agent"}, Verify: true},
					C: SubmitRule{Verify: true},
				},
			},
		},
		details: map[string]*RunDetail{},
	}
}

func stringPtrForTest(value string) *string { return &value }

func forgeGitForTest(repo string, args ...string) (string, error) {
	command := exec.Command("git", args...)
	command.Dir = repo
	var output bytes.Buffer
	command.Stdout = &output
	command.Stderr = &output
	err := command.Run()
	return output.String(), err
}

func TestExplainVerdicts(t *testing.T) {
	tests := []struct {
		name    string
		request Request
		runs    []Run
		want    string
	}{
		{"can advance", Request{ID: "T-000001", Status: "ready", Project: "demo"}, nil, VerdictCanAdvance},
		{"waiting human", Request{ID: "T-000002", Status: "draft", Project: "demo"}, nil, VerdictWaitingHuman},
		{"blocked", Request{ID: "T-000003", Status: "ready", Project: "demo", Backlog: true}, nil, VerdictBlockedByConditions},
		{"terminal", Request{ID: "T-000004", Status: "done", Project: "demo"}, nil, VerdictTerminal},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			state := explainState(t)
			state.Requests = []Request{testCase.request}
			state.Runs = testCase.runs
			result, err := Explain(state, testCase.request.ID)
			if err != nil {
				t.Fatal(err)
			}
			if result.Verdict != testCase.want {
				t.Fatalf("verdict=%s want=%s rules=%+v", result.Verdict, testCase.want, result.Rules)
			}
		})
	}
}

func TestExplainStartConditionCodes(t *testing.T) {
	state := explainState(t)
	state.cfg.WIP = WIPLimits{Global: 1, PerProject: 1}
	state.tools.cfg = state.cfg
	state.Requests = []Request{
		{ID: "T-000001", Status: "ready", Project: "demo", Links: Links{DependsOn: []string{"T-000002"}}},
		{ID: "T-000002", Status: "in_progress", Project: "demo"},
	}
	task := "T-000002"
	state.Runs = []Run{{RunID: "run-20260101000000-0001", Status: "running", Task: &task}}
	result, err := Explain(state, "T-000001")
	if err != nil {
		t.Fatal(err)
	}
	codes := map[string]ExplainCondition{}
	for _, rule := range result.Rules {
		for _, item := range rule.Conditions {
			codes[item.Code] = item
		}
	}
	for _, code := range []string{"backlog", "depends_unmet", "wip_exceeded", "profile_missing", "run_running"} {
		if _, ok := codes[code]; !ok {
			t.Fatalf("code %s がありません: %+v", code, codes)
		}
	}
	if codes["depends_unmet"].Met || codes["wip_exceeded"].Met {
		t.Fatalf("不成立条件が成立扱いです: %+v", codes)
	}
}

func TestReconcileDryRunAndExplainSharePredicate(t *testing.T) {
	state := explainState(t)
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	state.cfg.Bins = map[string]string{"forge": executable, "track": executable, "runner": executable}
	state.tools = newTools(state.cfg)
	state.Requests = []Request{{ID: "T-000001", Status: "ready", Project: "demo"}}

	var output bytes.Buffer
	summary, err := Reconcile(state, &output, ReconcileOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	explanation, err := Explain(state, "T-000001")
	if err != nil {
		t.Fatal(err)
	}
	if summary.Planned != 1 || explanation.Verdict != VerdictCanAdvance ||
		!strings.Contains(output.String(), "[1] T-000001") {
		t.Fatalf("dry-run=%d explain=%s output=%s", summary.Planned, explanation.Verdict, output.String())
	}

	state.Requests[0].Backlog = true
	state.joined = nil
	output.Reset()
	summary, err = Reconcile(state, &output, ReconcileOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	explanation, err = Explain(state, "T-000001")
	if err != nil {
		t.Fatal(err)
	}
	if summary.Planned != 0 || explanation.Verdict != VerdictBlockedByConditions {
		t.Fatalf("dry-run=%d explain=%s", summary.Planned, explanation.Verdict)
	}
}

func TestExplainChangeConditionCodes(t *testing.T) {
	state := explainState(t)
	repo := state.cfg.Repos["demo"]
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		if result, err := forgeGitForTest(repo, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, result)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.name", "tester")
	runGit("config", "user.email", "tester@example.com")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "tracked.txt")
	runGit("commit", "-m", "init")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	task := "T-000001"
	tip := "deadbeef"
	state.Changes = []Change{{
		ID: "CH-000001", Ref: "demo:CH-000001", Repo: "demo", Status: "open", Level: "A", Task: &task,
		CurrentPS: &forge.PatchsetPointer{Ps: 1, Sha: "deadbeef"},
		BranchTip: &tip,
		Reviews:   []ReviewRecord{{Ps: 1, By: "operator", Kind: "operator", Verdict: "pass"}},
	}}
	state.Requests = []Request{{ID: task, Status: "in_progress", Project: "demo"}}
	result, err := Explain(state, "demo:CH-000001")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]ExplainCondition{}
	for _, rule := range result.Rules {
		for _, item := range rule.Conditions {
			found[item.Code] = item
		}
	}
	for _, code := range []string{
		"verify_missing", "review_missing", "checkout_dirty", "merge_conflict",
	} {
		if _, ok := found[code]; !ok {
			t.Fatalf("code %s がありません: %+v", code, result.Rules)
		}
	}
	if found["review_missing"].Met ||
		!strings.Contains(found["review_missing"].Evidence, "missing=agent") ||
		!strings.Contains(found["review_missing"].Evidence, "required=operator, agent") {
		t.Fatalf("必須 review の evidence が不正です: %+v", found["review_missing"])
	}
}

func TestSubmitRuleV3MatrixAndInboxOrder(t *testing.T) {
	state := explainState(t)
	rules := state.Repos["demo"].SubmitRules
	makeChange := func(level string, kinds ...string) Change {
		tip := "deadbeef"
		change := Change{
			ID: "CH-000001", Ref: "demo:CH-000001", Repo: "demo", Status: "open", Level: level,
			CurrentPS: &forge.PatchsetPointer{Ps: 1, Sha: tip}, BranchTip: &tip,
			Verify: []VerifyRecord{{Ps: 1, Ok: true}},
		}
		for _, kind := range kinds {
			change.Reviews = append(change.Reviews, ReviewRecord{
				Ps: 1, By: kind, Kind: kind, Verdict: "pass",
			})
		}
		return change
	}
	tests := []struct {
		name   string
		rule   SubmitRule
		change Change
		want   bool
	}{
		{"S human only", rules.S, makeChange("S", "human"), false},
		{"S all required reviews", rules.S, makeChange("S", "operator", "agent", "human"), true},
		{"A operator without agent", rules.A, makeChange("A", "operator"), false},
		{"A agent and operator", rules.A, makeChange("A", "agent", "operator"), true},
		{"B agent alone", rules.B, makeChange("B", "agent"), true},
		{"C verify only", rules.C, makeChange("C"), true},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			got := (!testCase.rule.Verify || testCase.change.verifyGreen()) &&
				testCase.rule.reviewsPassed(testCase.change)
			if got != testCase.want {
				t.Fatalf("submit predicate=%t want=%t rule=%+v reviews=%+v",
					got, testCase.want, testCase.rule, testCase.change.Reviews)
			}
		})
	}

	humanOnly := makeChange("S", "human")
	if state.submitWaiting(humanOnly) {
		t.Fatalf("S は operator/agent check 前に submit 待ちになっています")
	}
	waiting := makeChange("A", "agent")
	state.Changes = []Change{waiting}
	inbox := Inbox(state)
	var submit *InboxItem
	for index := range inbox.Items {
		if inbox.Items[index].Kind == KindSubmitWait {
			submit = &inbox.Items[index]
		}
	}
	if submit == nil {
		t.Fatalf("agent check 済み A が submit 待ちになりません: %+v", inbox.Items)
	}
	if !containsString(submit.Evidence, "必須 review 未記録(kind: operator)") ||
		!strings.Contains(submit.Detail, "次の確認待ち(kind: operator)") ||
		submit.Action != "review" || submit.ReviewKind != "operator" {
		t.Fatalf("operator の順序ゲートが evidence/detail にありません: %+v", *submit)
	}

	findSubmitWait := func(change Change) *InboxItem {
		state.Changes = []Change{change}
		result := Inbox(state)
		for index := range result.Items {
			if result.Items[index].Kind == KindSubmitWait {
				return &result.Items[index]
			}
		}
		return nil
	}
	if item := findSubmitWait(makeChange("S")); item != nil {
		t.Fatalf("agent 未 pass なのに上位確認が inbox に出ました: %+v", *item)
	}
	if item := findSubmitWait(makeChange("S", "human")); item != nil {
		t.Fatalf("順序外の human pass で agent/operator が飛ばされました: %+v", *item)
	}
	if item := findSubmitWait(makeChange("S", "agent")); item == nil ||
		!strings.Contains(item.Detail, "次の確認待ち(kind: operator)") ||
		item.Action != "review" || item.ReviewKind != "operator" {
		t.Fatalf("agent pass 後に operator 確認が出ません: %+v", item)
	}
	if item := findSubmitWait(makeChange("S", "agent", "operator")); item == nil ||
		!strings.Contains(item.Detail, "次の確認待ち(kind: human)") ||
		item.Action != "review" || item.ReviewKind != "human" {
		t.Fatalf("operator pass 後に human 確認が出ません: %+v", item)
	}
	if item := findSubmitWait(makeChange("S", "agent", "operator", "human")); item == nil ||
		!strings.Contains(item.Detail, "必須 review pass") ||
		item.Action != "submit" || item.ReviewKind != "" {
		t.Fatalf("全必須 review 後に S の submit 待ちが出ません: %+v", item)
	}

	custom := makeChange("C")
	state.Repos["demo"] = RepoConfig{
		Name: "demo", DefaultBranch: "main",
		SubmitRules: SubmitRules{C: SubmitRule{Require: []string{"operator"}, Verify: true}},
	}
	if item := findSubmitWait(custom); item == nil ||
		!strings.Contains(item.Detail, "次の確認待ち(kind: operator)") {
		t.Fatalf("agent 不要の規則で operator 確認を直接提示できません: %+v", item)
	}

	state.Repos["demo"] = RepoConfig{
		Name: "demo", DefaultBranch: "main",
		SubmitRules: SubmitRules{C: SubmitRule{
			Require: []string{"operator", "human"}, Verify: false,
		}},
	}
	custom.Verify = nil
	if item := findSubmitWait(custom); item == nil ||
		!strings.Contains(item.Detail, "verify 不要") ||
		strings.Contains(item.Detail, "verify green") ||
		!containsString(item.Evidence, "検証 不要") ||
		containsString(item.Evidence, "検証 未実行") ||
		!strings.Contains(item.Detail, "次の確認待ち(kind: operator)") {
		t.Fatalf("verify=false の operator 確認表示が不正です: %+v", item)
	}
	afterOperator := makeChange("C", "operator")
	afterOperator.Verify = nil
	if item := findSubmitWait(afterOperator); item == nil ||
		!strings.Contains(item.Detail, "verify 不要") ||
		!containsString(item.Evidence, "検証 不要") ||
		!strings.Contains(item.Detail, "次の確認待ち(kind: human)") {
		t.Fatalf("verify=false の human 確認表示が不正です: %+v", item)
	}

	unneededReview := makeChange("C", "agent")
	unneededReview.Verify = nil
	evidence := changeEvidence(unneededReview, SubmitRule{Require: []string{}, Verify: false})
	if !containsString(evidence, "検証 不要") ||
		!containsString(evidence, "必須 review なし") ||
		!containsString(evidence, "提出版 ps1") ||
		containsString(evidence, "レビュー済み") {
		t.Fatalf("verify=false・必須 review なしの根拠が不正です: %+v", evidence)
	}

	if state.Repos["demo"].SubmitRules.C.agentReviewPending(custom) {
		t.Fatalf("agent 不要の規則が review loop 対象になっています")
	}
	agentRule := SubmitRule{Require: []string{"agent"}, Verify: true}
	if !agentRule.agentReviewPending(makeChange("C")) ||
		agentRule.agentReviewPending(makeChange("C", "agent")) {
		t.Fatalf("review loop の agent pass 起動条件が不正です")
	}

	customA := makeChange("A", "agent")
	state.Repos["demo"] = RepoConfig{
		Name: "demo", DefaultBranch: "main",
		SubmitRules: SubmitRules{A: agentRule},
	}
	state.Changes = []Change{customA}
	if agentRule.requiresHumanAction() {
		t.Fatalf("require=[agent] を人間関与ありと判定しました")
	}
	if state.submitWaiting(customA) {
		t.Fatalf("A でも人間関与不要の規則を inbox 待ちにしています")
	}
	explanation := (&session{state: state, tools: state.tools}).submitRule(customA)
	if explanation.Human {
		t.Fatalf("A の require=[agent] を explain で人間待ちにしています: %+v", explanation)
	}
	state.tools.resolved["forge"] = "forge"
	plans := (&session{state: state, tools: state.tools}).planSubmit()
	if len(plans) != 1 || plans[0].ref != customA.Ref {
		t.Fatalf("A の require=[agent] が自動 submit 対象になりません: %+v", plans)
	}
}

func TestInboxInvalidOutputAndTerminalExclusion(t *testing.T) {
	state := explainState(t)
	activeTask, doneTask := "T-000001", "T-000002"
	state.Requests = []Request{
		{ID: activeTask, Status: "in_progress", Project: "demo"},
		{ID: doneTask, Status: "done", Project: "demo"},
	}
	state.Runs = []Run{
		{RunID: "run-20260101000000-0001", Status: "invalid_output", Task: &activeTask},
		{RunID: "run-20260101000000-0002", Status: "invalid_output", Task: &doneTask},
	}
	result := Inbox(state)
	invalid := []InboxItem{}
	for _, item := range result.Items {
		if item.Kind == KindInvalidOutput {
			invalid = append(invalid, item)
		}
	}
	if len(invalid) != 1 || invalid[0].Ref != "run-20260101000000-0001" ||
		invalid[0].Action != "resume" {
		t.Fatalf("invalid_output inbox=%+v", invalid)
	}
}
