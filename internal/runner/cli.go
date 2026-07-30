package runner

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const usage = `使い方: runner [--home <dir>] <command>

  start --profile <p> --input <契約md> [--project <label>] [--knowledge <name,...>] [--workspace <dir>] [--task <str>]
  rerun <run-id> [--profile <p>] --workspace <dir>
  resume <run-id> --input <追送md>
  cancel <run-id>
  list [--json]
  show <run-id> [--json]
  tail <run-id> [--lines <n>] [--stderr]`

// IO は CLI の出力先。
type IO struct {
	Stdout io.Writer
	Stderr io.Writer
}

func usageError() error {
	return newError("cli", "%s", usage)
}

func requireString(value, name string) (string, error) {
	if value == "" {
		return "", newError("cli", "%s が必要です", name)
	}
	return value, nil
}

// RunCLI は argv(プログラム名を除く)を処理して終了コードを返す。
// 0 = 成功 / 1 = エラー / 2 = 保留(前提不成立の拒否)。
func RunCLI(argv []string, out IO) int {
	err := dispatch(argv, out)
	if err == nil {
		return 0
	}
	var runnerError *Error
	if errors.As(err, &runnerError) {
		fmt.Fprintln(out.Stderr, runnerError.Msg)
		return runnerError.Exit
	}
	fmt.Fprintln(out.Stderr, err.Error())
	return 1
}

type parsedArgs struct {
	values      map[string]string
	flags       map[string]bool
	positionals []string
}

func (p parsedArgs) value(name string) string { return p.values[name] }
func (p parsedArgs) flag(name string) bool    { return p.flags[name] }
func (p parsedArgs) positional(index int) string {
	if index < len(p.positionals) {
		return p.positionals[index]
	}
	return ""
}

// parseArgs は `--name value` / `--name=value` / `--flag` と位置引数を読む(TS の util.parseArgs 相当)。
func parseArgs(args, stringOptions, boolOptions []string, allowPositionals bool) (parsedArgs, error) {
	parsed := parsedArgs{values: map[string]string{}, flags: map[string]bool{}}
	for index := 0; index < len(args); index++ {
		token := args[index]
		if !strings.HasPrefix(token, "--") {
			if !allowPositionals {
				return parsedArgs{}, newError("cli", "位置引数は受け付けません: %s", token)
			}
			parsed.positionals = append(parsed.positionals, token)
			continue
		}
		name := strings.TrimPrefix(token, "--")
		inline := ""
		hasInline := false
		if equals := strings.IndexByte(name, '='); equals >= 0 {
			inline = name[equals+1:]
			name = name[:equals]
			hasInline = true
		}
		switch {
		case contains(stringOptions, name):
			if hasInline {
				parsed.values[name] = inline
				continue
			}
			if index+1 >= len(args) {
				return parsedArgs{}, newError("cli", "--%s の値が必要です", name)
			}
			index++
			parsed.values[name] = args[index]
		case contains(boolOptions, name):
			parsed.flags[name] = true
		default:
			return parsedArgs{}, newError("cli", "不明なオプションです: %s", token)
		}
	}
	return parsed, nil
}

func dispatch(argv []string, out IO) error {
	rest := append([]string{}, argv...)
	homeOption := ""
	for index, token := range rest {
		if token != "--home" {
			continue
		}
		if index+1 >= len(rest) {
			return newError("cli", "--home のパス が必要です")
		}
		value, err := requireString(rest[index+1], "--home のパス")
		if err != nil {
			return err
		}
		homeOption = value
		rest = append(rest[:index], rest[index+2:]...)
		break
	}
	home, err := resolveHome(homeOption)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return usageError()
	}
	group, tail := rest[0], rest[1:]
	switch group {
	case "start":
		return startCommand(home, tail, out)
	case "resume":
		return resumeCommand(home, tail, out)
	case "rerun":
		return rerunCommand(home, tail, out)
	case "cancel":
		return cancelCommand(home, tail, out)
	case "list":
		return listCommand(home, tail, out)
	case "show":
		return showCommand(home, tail, out)
	case "tail":
		return tailCommand(home, tail, out)
	case "_exec":
		return execCommand(home, tail)
	default:
		return usageError()
	}
}

func rerunCommand(home string, args []string, out IO) error {
	parsed, err := parseArgs(args, []string{"profile", "workspace"}, nil, true)
	if err != nil {
		return err
	}
	runID, err := assertRunID(parsed.positional(0))
	if err != nil {
		return err
	}
	workspace, err := requireString(parsed.value("workspace"), "--workspace")
	if err != nil {
		return err
	}
	result, err := rerunRun(home, runID, parsed.value("profile"), workspace)
	if err != nil {
		return err
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(out.Stderr, "警告: %s\n", warning)
	}
	fmt.Fprintln(out.Stdout, result.RunID)
	return nil
}

func startCommand(home string, args []string, out IO) error {
	parsed, err := parseArgs(args, []string{"profile", "input", "project", "knowledge", "workspace", "task"}, nil, false)
	if err != nil {
		return err
	}
	profile, err := requireString(parsed.value("profile"), "--profile")
	if err != nil {
		return err
	}
	input, err := requireString(parsed.value("input"), "--input")
	if err != nil {
		return err
	}
	result, err := startRun(StartOptions{
		Home:      home,
		Profile:   profile,
		Input:     input,
		Project:   parsed.value("project"),
		Knowledge: commaList(parsed.value("knowledge")),
		Workspace: parsed.value("workspace"),
		Task:      parsed.value("task"),
	})
	if err != nil {
		return err
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(out.Stderr, "警告: %s\n", warning)
	}
	fmt.Fprintln(out.Stdout, result.RunID)
	return nil
}

func commaList(value string) []string {
	result := []string{}
	for _, part := range strings.Split(value, ",") {
		if item := strings.TrimSpace(part); item != "" {
			result = append(result, item)
		}
	}
	return result
}

func resumeCommand(home string, args []string, out IO) error {
	parsed, err := parseArgs(args, []string{"input"}, nil, true)
	if err != nil {
		return err
	}
	raw, err := requireString(parsed.positional(0), "run-id")
	if err != nil {
		return err
	}
	runID, err := assertRunID(raw)
	if err != nil {
		return err
	}
	input, err := requireString(parsed.value("input"), "--input")
	if err != nil {
		return err
	}
	result, err := resumeRun(home, runID, input)
	if err != nil {
		return err
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(out.Stderr, "警告: %s\n", warning)
	}
	fmt.Fprintf(out.Stdout, "resume: %s (追送 %d)\n", result.RunID, result.Attempt)
	return nil
}

func cancelCommand(home string, args []string, out IO) error {
	if len(args) == 0 {
		return newError("cli", "run-id が必要です")
	}
	runID, err := assertRunID(args[0])
	if err != nil {
		return err
	}
	result, err := cancelRun(home, runID)
	if err != nil {
		return err
	}
	suffix := ""
	if result.Pid > 0 {
		suffix = fmt.Sprintf(" (pid %d)", result.Pid)
	}
	fmt.Fprintf(out.Stdout, "cancel: %s%s\n", result.RunID, suffix)
	return nil
}

func listCommand(home string, args []string, out IO) error {
	parsed, err := parseArgs(args, nil, []string{"json"}, false)
	if err != nil {
		return err
	}
	runs, err := ListRuns(home)
	if err != nil {
		return err
	}
	if parsed.flag("json") {
		raw, err := marshalJSON(runs, "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(out.Stdout, string(raw))
		return nil
	}
	for _, run := range runs {
		task := "-"
		if run.Task != nil {
			task = *run.Task
		}
		fmt.Fprintf(out.Stdout, "%s  %-9s  %-7s  %s  %s\n", run.RunID, run.Status, run.Adapter, run.Profile, task)
	}
	return nil
}

func showCommand(home string, args []string, out IO) error {
	parsed, err := parseArgs(args, nil, []string{"json"}, true)
	if err != nil {
		return err
	}
	raw, err := requireString(parsed.positional(0), "run-id")
	if err != nil {
		return err
	}
	runID, err := assertRunID(raw)
	if err != nil {
		return err
	}
	result, err := ShowRun(home, runID)
	if err != nil {
		return err
	}
	if parsed.flag("json") {
		encoded, err := marshalJSON(result, "  ")
		if err != nil {
			return err
		}
		fmt.Fprintln(out.Stdout, string(encoded))
		return nil
	}
	manifest, status, sections := result.Manifest, result.Status, result.Sections
	exit := ""
	if status.Exit != nil {
		exit = fmt.Sprintf(" (exit %d)", *status.Exit)
	}
	fmt.Fprintf(out.Stdout, "%s  %s%s\n", manifest.RunID, status.Status, exit)
	fmt.Fprintf(out.Stdout, "profile: %s  adapter: %s\n", manifest.Profile, manifest.Adapter)
	fmt.Fprintf(out.Stdout, "workspace: %s\n", manifest.Workspace)
	if manifest.Project != nil {
		fmt.Fprintf(out.Stdout, "project: %s\n", *manifest.Project)
	}
	if manifest.Task != nil {
		fmt.Fprintf(out.Stdout, "task: %s\n", *manifest.Task)
	}
	if status.SessionID != nil {
		fmt.Fprintf(out.Stdout, "session: %s\n", *status.SessionID)
	}
	fmt.Fprintf(out.Stdout, "argv: %s\n", strings.Join(manifest.Argv, " "))
	for _, warning := range manifest.Warnings {
		fmt.Fprintf(out.Stdout, "警告: %s\n", warning)
	}
	if status.Blocked != nil {
		fmt.Fprintf(out.Stdout, "blocked:\n%s\n", status.Blocked.Detail)
	}
	if sections != nil {
		for _, name := range sections.Sections.Names() {
			body, _ := sections.Sections.Get(name)
			fmt.Fprintf(out.Stdout, "\n## %s\n%s\n", name, body)
		}
		if len(sections.Missing) > 0 {
			fmt.Fprintf(out.Stdout, "\n欠落セクション: %s\n", strings.Join(sections.Missing, ", "))
		}
	}
	return nil
}

func tailCommand(home string, args []string, out IO) error {
	parsed, err := parseArgs(args, []string{"lines"}, []string{"stderr"}, true)
	if err != nil {
		return err
	}
	raw, err := requireString(parsed.positional(0), "run-id")
	if err != nil {
		return err
	}
	runID, err := assertRunID(raw)
	if err != nil {
		return err
	}
	lines := 40
	if value := parsed.value("lines"); value != "" {
		parsedLines, convErr := strconv.Atoi(value)
		if convErr != nil || parsedLines < 1 {
			return newError("cli", "--lines は 1 以上の整数です")
		}
		lines = parsedLines
	}
	path := outputPath(home, runID)
	if parsed.flag("stderr") {
		path = stderrPath(home, runID)
	}
	text, err := tailFile(path, lines)
	if err != nil {
		return err
	}
	fmt.Fprintln(out.Stdout, text)
	return nil
}

func execCommand(home string, args []string) error {
	parsed, err := parseArgs(args, []string{"attempt"}, nil, true)
	if err != nil {
		return err
	}
	raw, err := requireString(parsed.positional(0), "run-id")
	if err != nil {
		return err
	}
	runID, err := assertRunID(raw)
	if err != nil {
		return err
	}
	attempt := 0
	if value := parsed.value("attempt"); value != "" {
		parsedAttempt, convErr := strconv.Atoi(value)
		if convErr != nil || parsedAttempt < 0 {
			return newError("cli", "--attempt が不正です")
		}
		attempt = parsedAttempt
	}
	return runExec(home, runID, attempt)
}
