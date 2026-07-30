package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const usage = `使い方: know [--store <path>] <command>

  init
  lint
  select [--query-file <path> | --query <q>] [--project <label>] [--tags <t,...>]
         [--designate <name,...>] [--base <name,...>] [--limit <K>] [--explain] [--json]
  search <q> [--project <label>] [--log <file>]
  get <name> [--log <file>]
  mcp --log <file> [--skills-dir <dir>] [--project <label>]`

// RunCLI dispatches know commands and returns the process exit code.
func RunCLI(argv []string, stdout, stderr io.Writer, stdin io.Reader) int {
	err := dispatch(argv, stdout, stderr, stdin)
	if err == nil {
		return 0
	}
	_, _ = fmt.Fprintln(stderr, err)
	var storeErr *Error
	if errors.As(err, &storeErr) {
		return storeErr.Exit
	}
	return 1
}

func dispatch(argv []string, stdout, stderr io.Writer, stdin io.Reader) error {
	args := append([]string(nil), argv...)
	storeArg := ""
	for i, arg := range args {
		if arg != "--store" {
			continue
		}
		if i+1 >= len(args) || args[i+1] == "" {
			return newError("cli", "--store のパス が必要です")
		}
		storeArg = args[i+1]
		args = append(args[:i], args[i+2:]...)
		break
	}
	storePath, err := resolveStore(storeArg)
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return newError("cli", usage)
	}
	command := args[0]
	tail := args[1:]
	switch command {
	case "init":
		if err := initStore(storePath); err != nil {
			return err
		}
		_, err := fmt.Fprintf(stdout, "know init: %s\n", storePath)
		return err
	case "lint":
		lintErrors, warnings, err := lintStoreReport(storePath)
		if err != nil {
			return err
		}
		for _, warning := range warnings {
			_, _ = fmt.Fprintln(stderr, "warning: "+warning)
		}
		for _, lintError := range lintErrors {
			_, _ = fmt.Fprintln(stderr, lintError)
		}
		if len(lintErrors) != 0 {
			return newError("lint", fmt.Sprintf("lint red: %d 件のエラー", len(lintErrors)))
		}
		_, err = fmt.Fprintln(stdout, "lint green")
		return err
	case "select":
		return selectCommand(storePath, tail, stdout, stderr)
	case "search":
		return searchCommand(storePath, tail, stdout)
	case "get":
		return getCommand(storePath, tail, stdout)
	case "mcp":
		return mcpCommand(storePath, tail, stdin, stdout)
	default:
		return newError("cli", usage)
	}
}

func selectCommand(storePath string, args []string, stdout, stderr io.Writer) error {
	values, positionals, err := parseOptions(args, map[string]bool{
		"query": true, "query-file": true, "project": true, "tags": true,
		"designate": true, "base": true, "limit": true, "explain": false, "json": false,
	})
	if err != nil {
		return err
	}
	if len(positionals) != 0 {
		return newError("cli", "予期しない引数です: "+positionals[0])
	}
	query := values["query"]
	if queryFile := values["query-file"]; queryFile != "" {
		raw, readErr := os.ReadFile(queryFile)
		if readErr != nil {
			return wrapError("select", "query-file を読めません: "+queryFile, readErr)
		}
		query = string(raw)
	}
	limit := 0
	if rawLimit := values["limit"]; rawLimit != "" {
		limit, err = strconv.Atoi(rawLimit)
		if err != nil || limit < 0 {
			return newError("cli", "--limit は 0 以上の整数です")
		}
	}
	manifest, err := selectEntries(storePath, SelectOptions{
		QueryText: query,
		Project:   values["project"],
		Tags:      splitCommaList(values["tags"]),
		Designate: splitCommaList(values["designate"]),
		Base:      splitCommaList(values["base"]),
		Limit:     limit,
		Explain:   values["explain"] == "true",
	}, stderr)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(manifest)
}

func searchCommand(storePath string, args []string, stdout io.Writer) error {
	values, positionals, err := parseOptions(args, map[string]bool{"log": true, "project": true})
	if err != nil {
		return err
	}
	query := ""
	if len(positionals) > 0 {
		query = positionals[0]
	}
	query, err = requireValue(query, "検索クエリ")
	if err != nil {
		return err
	}
	results, err := searchEntries(storePath, SearchOptions{
		Query: query, Project: values["project"], LogFile: values["log"],
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, formatSearchResults(results))
	return err
}

func getCommand(storePath string, args []string, stdout io.Writer) error {
	values, positionals, err := parseOptions(args, map[string]bool{"log": true})
	if err != nil {
		return err
	}
	name := ""
	if len(positionals) > 0 {
		name = positionals[0]
	}
	name, err = requireValue(name, "エントリ名")
	if err != nil {
		return err
	}
	entry, err := getEntry(storePath, name, GetOptions{LogFile: values["log"]})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, entry.Body)
	return err
}

func mcpCommand(storePath string, args []string, stdin io.Reader, stdout io.Writer) error {
	values, positionals, err := parseOptions(args, map[string]bool{
		"log": true, "skills-dir": true, "project": true,
	})
	if err != nil {
		return err
	}
	if len(positionals) != 0 {
		return newError("cli", "予期しない引数です: "+positionals[0])
	}
	return runMCPServer(storePath, mcpOptions{
		LogFile:   values["log"],
		SkillsDir: values["skills-dir"],
		Project:   values["project"],
	}, stdin, stdout)
}

func splitCommaList(value string) []string {
	var result []string
	for _, part := range strings.Split(value, ",") {
		if item := strings.TrimSpace(part); item != "" {
			result = append(result, item)
		}
	}
	return result
}

// parseOptions accepts options before or after positionals, matching
// node:util.parseArgs as used by the source implementation.
func parseOptions(args []string, specification map[string]bool) (map[string]string, []string, error) {
	values := make(map[string]string)
	var positionals []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") || arg == "--" {
			if arg == "--" {
				positionals = append(positionals, args[i+1:]...)
				break
			}
			if strings.HasPrefix(arg, "-") && arg != "-" {
				return nil, nil, newError("cli", "未知のオプションです: "+arg)
			}
			positionals = append(positionals, arg)
			continue
		}
		nameValue := strings.TrimPrefix(arg, "--")
		name, inlineValue, hasInlineValue := strings.Cut(nameValue, "=")
		needsValue, ok := specification[name]
		if !ok {
			return nil, nil, newError("cli", "未知のオプションです: --"+name)
		}
		if !needsValue {
			if hasInlineValue {
				return nil, nil, newError("cli", "値を取らないオプションです: --"+name)
			}
			values[name] = "true"
			continue
		}
		if hasInlineValue {
			values[name] = inlineValue
			continue
		}
		if i+1 >= len(args) {
			return nil, nil, newError("cli", "--"+name+" の値が必要です")
		}
		if strings.HasPrefix(args[i+1], "-") {
			return nil, nil, newError("cli", "--"+name+" の値が必要です")
		}
		i++
		values[name] = args[i]
	}
	return values, positionals, nil
}

func requireValue(value, name string) (string, error) {
	if value == "" {
		return "", newError("cli", name+" が必要です")
	}
	return value, nil
}
