package forge

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Level is a protection level: S, A, B, or C.
type Level = string

// LEVELS enumerates the valid protection levels, in canonical order.
var LEVELS = []string{"S", "A", "B", "C"}

func isLevel(s string) bool {
	for _, l := range LEVELS {
		if l == s {
			return true
		}
	}
	return false
}

// SubmitRule is the submit precondition for one protection level.
type SubmitRule struct {
	// Require is an all-of set: every listed kind must have a pass.
	Require []string `json:"require"`
	Verify  bool     `json:"verify"`
}

func cloneKinds(kinds []string) []string {
	cloned := make([]string, len(kinds))
	copy(cloned, kinds)
	return cloned
}

// MarshalJSON always writes the v3 require/verify form.
func (r SubmitRule) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Require []string `json:"require"`
		Verify  bool     `json:"verify"`
	}{
		Require: cloneKinds(r.Require),
		Verify:  r.Verify,
	})
}

const submitRuleMigrationError = "submit_rules の旧形式(final / checks / review_kinds / human_review)は使用できません。forge config set submit_rules '<v3 JSON>' で v3 形式(require / verify)へ移行してください"

// UnmarshalJSON accepts only the v3 require/verify form.
func (r *SubmitRule) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, key := range []string{"final", "checks", "review_kinds", "human_review"} {
		if _, ok := fields[key]; ok {
			return errors.New(submitRuleMigrationError)
		}
	}
	var value struct {
		Require *[]string `json:"require"`
		Verify  *bool     `json:"verify"`
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	if value.Require == nil || value.Verify == nil {
		return errors.New("submit rule requires both require and verify")
	}
	require := append([]string{}, (*value.Require)...)
	if !validReviewKinds(require) {
		return errors.New("submit rule contains an invalid or duplicate review kind")
	}
	r.Require = require
	r.Verify = *value.Verify
	return nil
}

func containsReviewKind(kinds []string, target string) bool {
	for _, kind := range kinds {
		if kind == target {
			return true
		}
	}
	return false
}

func validReviewKinds(kinds []string) bool {
	seen := map[string]bool{}
	for _, kind := range kinds {
		if !isReviewKind(kind) || seen[kind] {
			return false
		}
		seen[kind] = true
	}
	return true
}

// AllowsReviewKind reports whether kind participates in the rule.
func (r SubmitRule) AllowsReviewKind(kind string) bool {
	return containsReviewKind(r.Require, kind)
}

// RequiresReview reports whether any review is required.
func (r SubmitRule) RequiresReview() bool {
	return len(r.Require) > 0
}

func newSubmitRule(require []string, verify bool) SubmitRule {
	return SubmitRule{
		Require: cloneKinds(require),
		Verify:  verify,
	}
}

// SubmitRules holds one SubmitRule per level. A named struct (rather than a
// map) is used so JSON marshaling always emits keys in canonical S,A,B,C
// order, matching the TS Record<Level,...> insertion order.
type SubmitRules struct {
	S SubmitRule `json:"S"`
	A SubmitRule `json:"A"`
	B SubmitRule `json:"B"`
	C SubmitRule `json:"C"`
}

func (r SubmitRules) forLevel(level string) (SubmitRule, bool) {
	switch level {
	case "S":
		return r.S, true
	case "A":
		return r.A, true
	case "B":
		return r.B, true
	case "C":
		return r.C, true
	default:
		return SubmitRule{}, false
	}
}

// ForgeConfig is refs/constellation/config's config.json.
type ForgeConfig struct {
	Name           string      `json:"name"`
	DefaultBranch  string      `json:"default_branch"`
	Verify         *string     `json:"verify"`
	Setup          *string     `json:"setup"`
	CollectExclude []string    `json:"collect_exclude"`
	SubmitRules    SubmitRules `json:"submit_rules"`
}

const ConfigRef = "refs/constellation/config"

// DefaultCollectExclude are the orchestrator-managed paths excluded from
// collect by default (ported from the pre-C1 workspace.ts).
var DefaultCollectExclude = []string{
	".constellation",
	".constellation/**",
	".akasha",
	".akasha/**",
	".claude",
	".claude/**",
	// .agents は codex への skill 配置先(<workspace>/.agents/skills/<name>/)。
	// runner が起動前に置いたものが成果物に混ざらないよう回収から外す(I-0025)。
	".agents",
	".agents/**",
	"AGENTS.md",
	"CLAUDE.md",
	"manifest.json",
	"REPORT.md",
	"SUBTASKS.md",
}

func defaultRules() SubmitRules {
	return SubmitRules{
		S: newSubmitRule([]string{"human", "operator", "agent"}, true),
		A: newSubmitRule([]string{"operator", "agent"}, true),
		B: newSubmitRule([]string{"agent"}, true),
		C: newSubmitRule(nil, true),
	}
}

// repoRoot returns the top-level directory of the repository containing repo.
func repoRoot(repo string) (string, error) {
	result, err := Git(repo, []string{"rev-parse", "--show-toplevel"})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(result.Stdout), nil
}

// resolvePath mimics Node's path.resolve(base, target): if target is
// absolute it wins outright, otherwise it is joined onto base.
func resolvePath(base, target string) string {
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	return filepath.Clean(filepath.Join(base, target))
}

// ensureExclude hides .constellation/ (worktrees) from the primary
// checkout's status via the repo-local (uncommitted) git exclude file.
func ensureExclude(repo string) error {
	commonResult, err := Git(repo, []string{"rev-parse", "--git-common-dir"})
	if err != nil {
		return err
	}
	common := strings.TrimSpace(commonResult.Stdout)
	dir := filepath.Join(resolvePath(repo, common), "info")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, "exclude")
	current := ""
	if data, err := os.ReadFile(path); err == nil {
		current = string(data)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(current, "\n") {
		if strings.TrimRight(line, "\r") == ".constellation/" {
			return nil
		}
	}
	separator := ""
	if current != "" && !strings.HasSuffix(current, "\n") {
		separator = "\n"
	}
	return os.WriteFile(path, []byte(current+separator+".constellation/\n"), 0o644)
}

// InitForge creates refs/constellation/config. name defaults to the
// repository's directory name.
func InitForge(repo string, name string) (*ForgeConfig, error) {
	if _, ok := RefSHA(repo, ConfigRef); ok {
		return nil, newError("init", "既に forge init 済みです")
	}
	root, err := repoRoot(repo)
	if err != nil {
		return nil, err
	}
	branchResult, err := GitAccept(repo, []string{"symbolic-ref", "--quiet", "--short", "HEAD"}, []int{0, 1})
	if err != nil {
		return nil, err
	}
	if branchResult.ExitCode != 0 {
		return nil, newError("init", "現在のブランチを特定できません(detached HEAD)")
	}
	if name == "" {
		name = filepath.Base(root)
	}
	config := &ForgeConfig{
		Name:           name,
		DefaultBranch:  strings.TrimSpace(branchResult.Stdout),
		Verify:         nil,
		Setup:          nil,
		CollectExclude: []string{},
		SubmitRules:    defaultRules(),
	}
	if err := SaveConfig(repo, config, "forge init", true); err != nil {
		return nil, err
	}
	if err := ensureExclude(repo); err != nil {
		return nil, err
	}
	return config, nil
}

// LoadConfig loads refs/constellation/config.
func LoadConfig(repo string) (*ForgeConfig, error) {
	raw, ok, err := readRefFile(repo, ConfigRef, "config.json")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newError("config", "forge init されていません(refs/constellation/config がありません)")
	}
	var config ForgeConfig
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return nil, err
	}
	return &config, nil
}

// loadConfigForSubmitRulesUpdate loads every config field except submit_rules.
// It is used only while replacing submit_rules so a legacy value can be
// overwritten without first accepting it through the normal config loader.
func loadConfigForSubmitRulesUpdate(repo string) (*ForgeConfig, error) {
	raw, ok, err := readRefFile(repo, ConfigRef, "config.json")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, newError("config", "forge init されていません(refs/constellation/config がありません)")
	}
	var config struct {
		Name           string          `json:"name"`
		DefaultBranch  string          `json:"default_branch"`
		Verify         *string         `json:"verify"`
		Setup          *string         `json:"setup"`
		CollectExclude []string        `json:"collect_exclude"`
		SubmitRules    json.RawMessage `json:"submit_rules"`
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return nil, err
	}
	return &ForgeConfig{
		Name:           config.Name,
		DefaultBranch:  config.DefaultBranch,
		Verify:         config.Verify,
		Setup:          config.Setup,
		CollectExclude: config.CollectExclude,
	}, nil
}

// SaveConfig writes config.json. message/mustCreate default to "forge config
// update"/false at call sites that don't care (matching the TS defaults).
func SaveConfig(repo string, config *ForgeConfig, message string, mustCreate bool) error {
	pretty, err := toJSONPretty(config)
	if err != nil {
		return err
	}
	return writeRefFile(repo, ConfigRef, "config.json", pretty+"\n", message, mustCreate)
}

var configKeys = []string{"name", "default_branch", "verify", "setup", "collect_exclude", "submit_rules"}

func isConfigKey(key string) bool {
	for _, k := range configKeys {
		if k == key {
			return true
		}
	}
	return false
}

func invalidConfigValue(key string) *ForgeError {
	return newError("config", "設定値が不正です: "+key)
}

func isSubmitRuleValue(v any) (SubmitRule, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return SubmitRule{}, false
	}
	vf, ok := m["verify"].(bool)
	if !ok {
		return SubmitRule{}, false
	}
	rawRequire, hasRequire := m["require"]
	if !hasRequire {
		return SubmitRule{}, false
	}
	require, ok := submitRuleKinds(rawRequire)
	if !ok {
		return SubmitRule{}, false
	}
	return newSubmitRule(require, vf), true
}

func containsLegacySubmitRule(m map[string]any) bool {
	for _, value := range m {
		rule, ok := value.(map[string]any)
		if !ok {
			continue
		}
		for _, key := range []string{"final", "checks", "review_kinds", "human_review"} {
			if _, ok := rule[key]; ok {
				return true
			}
		}
	}
	return false
}

func submitRuleKinds(value any) ([]string, bool) {
	values, ok := value.([]any)
	if !ok {
		return nil, false
	}
	kinds := make([]string, len(values))
	for index, value := range values {
		kind, ok := value.(string)
		if !ok {
			return nil, false
		}
		kinds[index] = kind
	}
	if !validReviewKinds(kinds) {
		return nil, false
	}
	return kinds, true
}

// SetConfigValue parses rawValue as JSON (falling back to the literal string
// if it isn't valid JSON, matching the TS behavior), validates it against
// key's expected shape, and persists the updated config.
func SetConfigValue(repo, key, rawValue string) (*ForgeConfig, error) {
	if !isConfigKey(key) {
		return nil, newError("config", "不明な設定キー: "+key+"("+strings.Join(configKeys, " / ")+")")
	}
	var config *ForgeConfig
	var err error
	if key == "submit_rules" {
		config, err = loadConfigForSubmitRulesUpdate(repo)
	} else {
		config, err = LoadConfig(repo)
	}
	if err != nil {
		return nil, err
	}
	var value any = rawValue
	var parsed any
	if err := json.Unmarshal([]byte(rawValue), &parsed); err == nil {
		value = parsed
	}

	switch key {
	case "name":
		s, ok := value.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, invalidConfigValue(key)
		}
		config.Name = s
	case "default_branch":
		s, ok := value.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return nil, invalidConfigValue(key)
		}
		config.DefaultBranch = s
	case "verify":
		if value == nil {
			config.Verify = nil
		} else if s, ok := value.(string); ok {
			config.Verify = &s
		} else {
			return nil, invalidConfigValue(key)
		}
	case "setup":
		if value == nil {
			config.Setup = nil
		} else if s, ok := value.(string); ok {
			config.Setup = &s
		} else {
			return nil, invalidConfigValue(key)
		}
	case "collect_exclude":
		arr, ok := value.([]any)
		if !ok {
			return nil, invalidConfigValue(key)
		}
		strs := make([]string, len(arr))
		for i, v := range arr {
			s, ok := v.(string)
			if !ok {
				return nil, invalidConfigValue(key)
			}
			strs[i] = s
		}
		config.CollectExclude = strs
	case "submit_rules":
		m, ok := value.(map[string]any)
		if ok && containsLegacySubmitRule(m) {
			return nil, newError("config", submitRuleMigrationError)
		}
		if !ok || len(m) != len(LEVELS) {
			return nil, invalidConfigValue(key)
		}
		var rules SubmitRules
		for _, level := range LEVELS {
			raw, present := m[level]
			if !present {
				return nil, invalidConfigValue(key)
			}
			rule, ok := isSubmitRuleValue(raw)
			if !ok {
				return nil, invalidConfigValue(key)
			}
			switch level {
			case "S":
				rules.S = rule
			case "A":
				rules.A = rule
			case "B":
				rules.B = rule
			case "C":
				rules.C = rule
			}
		}
		config.SubmitRules = rules
	}

	if err := SaveConfig(repo, config, "forge config update", false); err != nil {
		return nil, err
	}
	return config, nil
}
