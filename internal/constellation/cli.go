package constellation

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const usage = `使い方: cst [--home <dir>] <command>

  読み
    inbox [--json]                       判断待ちの導出(分類・次に打つべきコマンド付き)
    status [--project <p>] [--json]      Request × Change × Run の結合ビュー
    metrics [--json]                     git 履歴+run 記録の再走査(リードタイム・ゲート待ち)
    show <T-id|run-id|repo:CH-id> [--json]
    explain <T-id|run-id|repo:CH-id> [--json]

  書き
    reconcile [--once] [--dry-run]       照合表の評価と実行(ワンショット。--dry-run は予定表示)
    approve <T-id>                       実行承認(draft → ready)
    submit <repo>:CH-id                  マージ承認
    accept <T-id>                        受入(in_progress → done)
    resolve <run-id> [--choice <n>]      blocked の解消(選択肢 → runner resume)
    rerun <run-id> [--profile <name>]    元 run と同じ input.md で新しい run を起動
    cancel <T-id|run-id|repo:CH-id>      中止
    review <repo>:CH-id --verdict pass|fail --by <name> [--kind human|operator] [--notes <file>]
                                          レビュー記録(forge への 1:1 中継)

  operator
    config validate                       config.json の未知キー・型・参照先を検証する
    doctor [--json]                       config・各ドメイン・バイナリを read-only 診断する
    mcp                                  stdio MCP シム(CST_ROLE=worker では承認系を公開しない)
    serve [--addr <host:port>]           HTTP API + WebUI(既定 127.0.0.1:9700。外部へはバインドしない)`

type options struct {
	values map[string]string
	flags  map[string]bool
	rest   []string
}

func parseOptions(args []string, stringOptions, boolOptions []string) (options, error) {
	parsed := options{values: map[string]string{}, flags: map[string]bool{}}
	for index := 0; index < len(args); index++ {
		token := args[index]
		if !strings.HasPrefix(token, "--") {
			parsed.rest = append(parsed.rest, token)
			continue
		}
		name := strings.TrimPrefix(token, "--")
		inline := ""
		hasInline := false
		if equals := strings.IndexByte(name, '='); equals >= 0 {
			inline, name, hasInline = name[equals+1:], name[:equals], true
		}
		switch {
		case containsString(stringOptions, name):
			if hasInline {
				parsed.values[name] = inline
				continue
			}
			if index+1 >= len(args) {
				return options{}, newError("cli", "--%s の値が必要です", name)
			}
			index++
			parsed.values[name] = args[index]
		case containsString(boolOptions, name):
			parsed.flags[name] = true
		default:
			return options{}, newError("cli", "不明なオプションです: %s", token)
		}
	}
	return parsed, nil
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// RunCLI は argv(プログラム名を除く)を処理して終了コードを返す。
// 0 = 成功 / 1 = エラー / 2 = 保留(中継先の拒否をそのまま持ち上げる)。
func RunCLI(argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	err := dispatch(argv, stdin, stdout, stderr)
	if err == nil {
		return 0
	}
	var typed *Error
	if errors.As(err, &typed) {
		fmt.Fprintln(stderr, typed.Msg)
		if typed.Exit == 0 {
			return 1
		}
		return typed.Exit
	}
	fmt.Fprintln(stderr, err.Error())
	return 1
}

func dispatch(argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
	rest := append([]string{}, argv...)
	home := ""
	for index := 0; index < len(rest); index++ {
		if rest[index] != "--home" {
			continue
		}
		if index+1 >= len(rest) || rest[index+1] == "" {
			return newError("cli", "--home のパス が必要です")
		}
		home = rest[index+1]
		rest = append(rest[:index], rest[index+2:]...)
		break
	}
	if len(rest) == 0 {
		return newError("cli", "%s", usage)
	}
	resolvedHome := ResolveHome(home)
	group, tail := rest[0], rest[1:]
	if group == "config" {
		if len(tail) != 1 || tail[0] != "validate" {
			return newError("cli", "%s", usage)
		}
		diagnostics := ValidateConfig(resolvedHome)
		errorLines := []string{}
		for _, diagnostic := range diagnostics {
			if diagnostic.Level == "warning" {
				fmt.Fprintln(stdout, diagnostic.String())
			} else {
				errorLines = append(errorLines, diagnostic.String())
			}
		}
		if len(errorLines) > 0 {
			return newError("config", "%s", strings.Join(errorLines, "\n"))
		}
		fmt.Fprintln(stdout, "config は有効です")
		return nil
	}
	if group == "doctor" {
		parsed, err := parseOptions(tail, nil, []string{"json"})
		if err != nil || len(parsed.rest) > 0 {
			return newError("cli", "%s", usage)
		}
		report := Doctor(resolvedHome)
		if parsed.flags["json"] {
			if err := writeJSON(stdout, report); err != nil {
				return err
			}
		} else {
			WriteDoctor(stdout, report)
		}
		if report.Status == HealthUnavailable {
			return newError("doctor", "利用不能なコンポーネントがあります")
		}
		return nil
	}

	cfg, err := LoadConfig(resolvedHome)
	if err != nil {
		return err
	}
	t := newTools(cfg)

	switch group {
	case "inbox":
		parsed, err := parseOptions(tail, nil, []string{"json"})
		if err != nil || len(parsed.rest) > 0 {
			return newError("cli", "%s", usage)
		}
		result := Inbox(loadState(t))
		if parsed.flags["json"] {
			return writeJSON(stdout, result)
		}
		WriteInbox(stdout, result)
		return nil

	case "status":
		parsed, err := parseOptions(tail, []string{"project"}, []string{"json"})
		if err != nil || len(parsed.rest) > 0 {
			return newError("cli", "%s", usage)
		}
		result := Status(loadState(t), parsed.values["project"])
		if parsed.flags["json"] {
			return writeJSON(stdout, result)
		}
		WriteStatus(stdout, result)
		return nil

	case "metrics":
		parsed, err := parseOptions(tail, nil, []string{"json"})
		if err != nil || len(parsed.rest) > 0 {
			return newError("cli", "%s", usage)
		}
		result := Metrics(loadState(t))
		if parsed.flags["json"] {
			return writeJSON(stdout, result)
		}
		WriteMetrics(stdout, result)
		return nil

	case "show":
		parsed, err := parseOptions(tail, nil, []string{"json"})
		if err != nil || len(parsed.rest) != 1 {
			return newError("cli", "%s", usage)
		}
		result, err := Show(loadState(t), parsed.rest[0])
		if err != nil {
			return err
		}
		if parsed.flags["json"] {
			return writeJSON(stdout, result)
		}
		WriteShow(stdout, result)
		return nil

	case "explain":
		parsed, err := parseOptions(tail, nil, []string{"json"})
		if err != nil || len(parsed.rest) != 1 {
			return newError("cli", "%s", usage)
		}
		result, err := Explain(loadState(t), parsed.rest[0])
		if err != nil {
			return err
		}
		if parsed.flags["json"] {
			return writeJSON(stdout, result)
		}
		WriteExplain(stdout, result)
		return nil

	case "reconcile":
		parsed, err := parseOptions(tail, nil, []string{"once", "dry-run"})
		if err != nil || len(parsed.rest) > 0 {
			return newError("cli", "%s", usage)
		}
		_, err = Reconcile(loadState(t), stdout, ReconcileOptions{DryRun: parsed.flags["dry-run"], Once: parsed.flags["once"]})
		return err

	case "approve", "accept":
		if len(tail) != 1 {
			return newError("cli", "%s", usage)
		}
		state := loadState(t)
		var output string
		if group == "approve" {
			output, err = Approve(state, tail[0])
		} else {
			output, err = Accept(state, tail[0])
		}
		fmt.Fprint(stdout, output)
		return err

	case "submit":
		if len(tail) != 1 {
			return newError("cli", "%s", usage)
		}
		output, err := Submit(loadState(t), tail[0])
		fmt.Fprint(stdout, output)
		return err

	case "cancel":
		if len(tail) != 1 {
			return newError("cli", "%s", usage)
		}
		output, err := Cancel(loadState(t), tail[0])
		fmt.Fprint(stdout, output)
		return err

	case "review":
		parsed, err := parseOptions(tail, []string{"verdict", "by", "kind", "notes"}, nil)
		if err != nil || len(parsed.rest) != 1 {
			return newError("cli", "%s", usage)
		}
		output, err := Review(loadState(t), parsed.rest[0], ReviewOptions{
			Verdict:   parsed.values["verdict"],
			By:        parsed.values["by"],
			Kind:      parsed.values["kind"],
			NotesFile: parsed.values["notes"],
		})
		fmt.Fprint(stdout, output)
		return err

	case "resolve":
		parsed, err := parseOptions(tail, []string{"choice"}, nil)
		if err != nil || len(parsed.rest) != 1 {
			return newError("cli", "%s", usage)
		}
		choice := 0
		if raw := parsed.values["choice"]; raw != "" {
			choice, err = strconv.Atoi(raw)
			if err != nil {
				return newError("cli", "--choice は整数です: %s", raw)
			}
		}
		result, resolveErr := Resolve(loadState(t), parsed.rest[0], choice)
		if choice == 0 && resolveErr == nil {
			fmt.Fprintf(stdout, "%s の選択肢:\n", result.RunID)
			for index, item := range result.Choices {
				fmt.Fprintf(stdout, "  %d) %s\n", index+1, item)
			}
			fmt.Fprintf(stdout, "→ cst resolve %s --choice <n>\n", result.RunID)
			return nil
		}
		if resolveErr != nil {
			return resolveErr
		}
		fmt.Fprintf(stdout, "resolve: %s(%s)\n", result.RunID, result.Chosen)
		if result.Output != "" {
			fmt.Fprintln(stdout, result.Output)
		}
		return nil

	case "rerun":
		parsed, err := parseOptions(tail, []string{"profile"}, nil)
		if err != nil || len(parsed.rest) != 1 {
			return newError("cli", "%s", usage)
		}
		result, err := Rerun(loadState(t), parsed.rest[0], parsed.values["profile"])
		if err != nil {
			return err
		}
		fmt.Fprint(stdout, WriteRerun(result))
		return nil

	case "mcp":
		if len(tail) != 0 {
			return newError("cli", "%s", usage)
		}
		return RunMCP(cfg, stdin, stdout)

	case "serve":
		parsed, err := parseOptions(tail, []string{"addr"}, nil)
		if err != nil || len(parsed.rest) > 0 {
			return newError("cli", "%s", usage)
		}
		return Serve(cfg, stdout, ServeOptions{Addr: parsed.values["addr"]})

	default:
		return newError("cli", "%s", usage)
	}
}
