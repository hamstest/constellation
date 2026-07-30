package forge

import (
	"fmt"
	"io"
	"os"
	"strconv"
)

const usageText = `使い方: forge [-C <repo>] <command>

  -C <repo> は最初のコマンド名より前でのみ指定できます。

  init [--name <name>]
  config show | config set <key> <value>
  lease [--branch <b>] | return <dir> | collect <dir> [-m <msg>]
  change new --branch <b> [--title <t>] [--task <ref>] [--level S|A|B|C]
  change list [--json] | show <id> [--json] | diff <id> [--ps <k>]
  change review <id> --verdict pass|fail|needs_fix --by <name> [--kind human|operator|agent] [--notes <file>]
  change verify <id> | submit <id> | abandon <id>`

func usageError() *ForgeError {
	return newError("cli", usageText)
}

func requireString(value, name string) (string, error) {
	if value == "" {
		return "", newError("cli", name+" が必要です")
	}
	return value, nil
}

func positional(positionals []string, idx int) string {
	if idx < 0 || idx >= len(positionals) {
		return ""
	}
	return positionals[idx]
}

// RunCLI runs the forge CLI, writing to stdout/stderr, and returns the
// process exit code (0 success, 1 error, 2 hold).
func RunCLI(argv []string, stdout, stderr io.Writer) int {
	if err := dispatch(argv, stdout, stderr); err != nil {
		if fe, ok := err.(*ForgeError); ok {
			fmt.Fprintln(stderr, fe.Msg)
			return fe.Exit
		}
		fmt.Fprintln(stderr, err.Error())
		return 1
	}
	return 0
}

func dispatch(argv []string, stdout, stderr io.Writer) error {
	rest := append([]string{}, argv...)
	repo, err := os.Getwd()
	if err != nil {
		return err
	}
	for len(rest) > 0 && rest[0] == "-C" {
		if len(rest) < 2 || rest[1] == "" {
			return newError("cli", "-C のパス が必要です")
		}
		repo = rest[1]
		rest = rest[2:]
	}
	if len(rest) == 0 {
		return usageError()
	}
	group, tail := rest[0], rest[1:]
	switch group {
	case "init":
		return initCommand(repo, tail, stdout)
	case "config":
		return configCommand(repo, tail, stdout)
	case "lease":
		return leaseCommand(repo, tail, stdout, stderr)
	case "return":
		return returnCommand(repo, tail, stdout)
	case "collect":
		return collectCommand(repo, tail, stdout)
	case "change":
		return changeCommand(repo, tail, stdout)
	default:
		return usageError()
	}
}

func initCommand(repo string, args []string, stdout io.Writer) error {
	flags, err := parseFlags(args, map[string]flagSpec{"name": {kind: flagString}}, false)
	if err != nil {
		return err
	}
	name, _ := flags.str("name")
	config, err := InitForge(repo, name)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "forge init: %s (default_branch=%s)\n", config.Name, config.DefaultBranch)
	return nil
}

func configCommand(repo string, args []string, stdout io.Writer) error {
	sub := positional(args, 0)
	switch sub {
	case "show":
		config, err := LoadConfig(repo)
		if err != nil {
			return err
		}
		pretty, err := toJSONPretty(config)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, pretty)
		return nil
	case "set":
		key := positional(args, 1)
		value := positional(args, 2)
		key, err := requireString(key, "key")
		if err != nil {
			return err
		}
		value, err = requireString(value, "value")
		if err != nil {
			return err
		}
		config, err := SetConfigValue(repo, key, value)
		if err != nil {
			return err
		}
		pretty, err := toJSONPretty(config)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, pretty)
		return nil
	default:
		return usageError()
	}
}

func leaseCommand(repo string, args []string, stdout, stderr io.Writer) error {
	flags, err := parseFlags(args, map[string]flagSpec{"branch": {kind: flagString}}, false)
	if err != nil {
		return err
	}
	branch, _ := flags.str("branch")
	result, err := Lease(repo, branch)
	if err != nil {
		return err
	}
	fmt.Fprintf(stderr, "lease: branch %s\n", result.Branch)
	fmt.Fprintln(stdout, result.Dir)
	return nil
}

func returnCommand(repo string, args []string, stdout io.Writer) error {
	dir, err := requireString(positional(args, 0), "worktree のパス")
	if err != nil {
		return err
	}
	if err := ReturnLease(repo, dir); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "return: %s\n", dir)
	return nil
}

func collectCommand(repo string, args []string, stdout io.Writer) error {
	flags, err := parseFlags(args, map[string]flagSpec{"message": {kind: flagString, short: "m"}}, true)
	if err != nil {
		return err
	}
	dir, err := requireString(positional(flags.positionals, 0), "worktree のパス")
	if err != nil {
		return err
	}
	message, _ := flags.str("message")
	result, err := Collect(repo, dir, message)
	if err != nil {
		return err
	}
	if !result.Committed {
		fmt.Fprintln(stdout, "回収する変更はありません")
		return nil
	}
	fmt.Fprintf(stdout, "collect: %s(エージェント commit %d 件をまとめました)\n", result.Sha, result.ResetCount)
	return nil
}

func changeCommand(repo string, args []string, stdout io.Writer) error {
	sub := positional(args, 0)
	tail := args
	if len(args) > 0 {
		tail = args[1:]
	}
	switch sub {
	case "new":
		return changeNewCommand(repo, tail, stdout)
	case "list":
		return changeListCommand(repo, tail, stdout)
	case "show":
		return changeShowCommand(repo, tail, stdout)
	case "diff":
		return changeDiffCommand(repo, tail, stdout)
	case "review":
		return changeReviewCommand(repo, tail, stdout)
	case "verify":
		return changeVerifyCommand(repo, tail, stdout)
	case "submit":
		return changeSubmitCommand(repo, tail, stdout)
	case "abandon":
		return changeAbandonCommand(repo, tail, stdout)
	default:
		return usageError()
	}
}

func changeNewCommand(repo string, tail []string, stdout io.Writer) error {
	flags, err := parseFlags(tail, map[string]flagSpec{
		"branch": {kind: flagString},
		"title":  {kind: flagString},
		"task":   {kind: flagString},
		"level":  {kind: flagString},
	}, false)
	if err != nil {
		return err
	}
	branch, err := requireString(func() string { v, _ := flags.str("branch"); return v }(), "--branch")
	if err != nil {
		return err
	}
	opts := CreateChangeOptions{Branch: branch}
	if v, ok := flags.str("title"); ok {
		opts.Title = &v
	}
	if v, ok := flags.str("task"); ok {
		opts.Task = &v
	}
	if v, ok := flags.str("level"); ok {
		opts.Level = &v
	}
	meta, err := CreateChange(repo, opts)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, meta.ID)
	return nil
}

func changeListCommand(repo string, tail []string, stdout io.Writer) error {
	flags, err := parseFlags(tail, map[string]flagSpec{"json": {kind: flagBool}}, false)
	if err != nil {
		return err
	}
	metas, err := ListChanges(repo)
	if err != nil {
		return err
	}
	if flags.boolVal("json") {
		pretty, err := toJSONPretty(metas)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, pretty)
		return nil
	}
	for _, meta := range metas {
		fmt.Fprintf(stdout, "%s  %-9s  %s  %s  %s\n", meta.ID, meta.Status, meta.Level, meta.Branch, meta.Title)
	}
	return nil
}

func changeShowCommand(repo string, tail []string, stdout io.Writer) error {
	flags, err := parseFlags(tail, map[string]flagSpec{"json": {kind: flagBool}}, true)
	if err != nil {
		return err
	}
	id, err := requireString(positional(flags.positionals, 0), "Change ID")
	if err != nil {
		return err
	}
	meta, err := LoadChange(repo, id)
	if err != nil {
		return err
	}
	if flags.boolVal("json") {
		currentPS, err := CurrentPatchset(repo, meta.Number)
		if err != nil {
			return err
		}
		branchTip, ok := RefSHA(repo, "refs/heads/"+meta.Branch)
		var branchTipValue *string
		if ok {
			branchTipValue = &branchTip
		}
		response := struct {
			*ChangeMeta
			CurrentPS PatchsetPointer `json:"current_ps"`
			BranchTip *string         `json:"branch_tip"`
		}{
			ChangeMeta: meta,
			CurrentPS:  currentPS,
			BranchTip:  branchTipValue,
		}
		pretty, err := toJSONPretty(response)
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, pretty)
		return nil
	}
	fmt.Fprintf(stdout, "%s %s\n", meta.ID, meta.Title)
	fmt.Fprintf(stdout, "status: %s  level: %s  branch: %s\n", meta.Status, meta.Level, meta.Branch)
	if meta.Task != nil {
		fmt.Fprintf(stdout, "task: %s\n", *meta.Task)
	}
	if meta.MergedCommit != nil {
		fmt.Fprintf(stdout, "merged: %s\n", *meta.MergedCommit)
	}
	for _, review := range meta.Reviews {
		fmt.Fprintf(stdout, "review ps%d: %s by %s (%s)\n", review.Ps, review.Verdict, review.By, review.Kind)
	}
	for _, verify := range meta.Verify {
		if verify.Ok {
			fmt.Fprintf(stdout, "verify ps%d: green\n", verify.Ps)
		} else {
			fmt.Fprintf(stdout, "verify ps%d: red (exit %d)\n", verify.Ps, verify.Exit)
		}
	}
	return nil
}

func changeDiffCommand(repo string, tail []string, stdout io.Writer) error {
	flags, err := parseFlags(tail, map[string]flagSpec{"ps": {kind: flagString}}, true)
	if err != nil {
		return err
	}
	id, err := requireString(positional(flags.positionals, 0), "Change ID")
	if err != nil {
		return err
	}
	var ps *int
	if v, ok := flags.str("ps"); ok {
		n, convErr := strconv.Atoi(v)
		if convErr != nil {
			return newError("cli", "--ps は数値で指定してください: "+v)
		}
		ps = &n
	}
	diff, err := ChangeDiff(repo, id, ps)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, diff)
	return nil
}

func changeReviewCommand(repo string, tail []string, stdout io.Writer) error {
	flags, err := parseFlags(tail, map[string]flagSpec{
		"verdict": {kind: flagString},
		"by":      {kind: flagString},
		"kind":    {kind: flagString},
		"agent":   {kind: flagBool},
		"notes":   {kind: flagString},
	}, true)
	if err != nil {
		return err
	}
	id, err := requireString(positional(flags.positionals, 0), "Change ID")
	if err != nil {
		return err
	}
	verdictRaw, _ := flags.str("verdict")
	verdict, err := requireString(verdictRaw, "--verdict")
	if err != nil {
		return err
	}
	if verdict != "pass" && verdict != "fail" && verdict != "needs_fix" {
		return newError("cli", "--verdict は pass / fail / needs_fix のいずれかです")
	}
	byRaw, _ := flags.str("by")
	by, err := requireString(byRaw, "--by")
	if err != nil {
		return err
	}
	kind, _ := flags.str("kind")
	if kind == "" {
		kind = "human"
	}
	if flags.boolVal("agent") {
		if kind != "human" {
			return newError("cli", "--agent と --kind は同時に指定できません")
		}
		kind = "agent"
	}
	if !isReviewKind(kind) {
		return newError("cli", "--kind は human / operator / agent のいずれかです")
	}
	opts := RecordReviewOptions{Verdict: verdict, By: by, Kind: kind}
	if v, ok := flags.str("notes"); ok {
		opts.NotesFile = v
	}
	meta, ps, err := RecordReview(repo, id, opts)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "review: %s ps%d %s\n", meta.ID, ps, verdict)
	return nil
}

func changeVerifyCommand(repo string, tail []string, stdout io.Writer) error {
	id, err := requireString(positional(tail, 0), "Change ID")
	if err != nil {
		return err
	}
	_, record, err := RunVerify(repo, id)
	if err != nil {
		return err
	}
	if !record.Ok {
		msg := fmt.Sprintf("verify red (exit %d)", record.Exit)
		if record.Tail != "" {
			msg += ":\n" + record.Tail
		}
		return newError("verify", msg)
	}
	fmt.Fprintf(stdout, "verify: green (ps%d)\n", record.Ps)
	return nil
}

func changeSubmitCommand(repo string, tail []string, stdout io.Writer) error {
	id, err := requireString(positional(tail, 0), "Change ID")
	if err != nil {
		return err
	}
	result, err := SubmitChange(repo, id)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "submit: %s → %s\n", result.Meta.ID, result.MergeCommit)
	return nil
}

func changeAbandonCommand(repo string, tail []string, stdout io.Writer) error {
	id, err := requireString(positional(tail, 0), "Change ID")
	if err != nil {
		return err
	}
	meta, err := AbandonChange(repo, id)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "abandon: %s\n", meta.ID)
	return nil
}
