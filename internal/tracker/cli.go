package tracker

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const usage = "usage: track [--home <path>] <command>\n\n  new [--kind request|issue|bug] [--title <t>] [--project <p>] [--level S|A|B|C] [--backlog] [--knowledge <name,...>] [--origin <ref>]\n  issue new [new options] | bug new [new options]\n  approve|start|accept|cancel <id>\n  knowledge <id> --add <name> | --remove <name>\n  link <id> --change|--run|--issue|--parent|--depends-on <ref>\n  edit <id> --body <file|->\n  list [--kind request|issue|bug] [--status <status>] [--project <project>] [--backlog] [--json]\n  show <id> [--json]"

func ResolveHome(explicit string) string {
	if explicit != "" {
		a, _ := filepath.Abs(explicit)
		return a
	}
	if c := os.Getenv("CONSTELLATION_HOME"); c != "" {
		a, _ := filepath.Abs(filepath.Join(c, "tracker"))
		return a
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".constellation", "tracker")
}
func cliErr(s string) error { return &Error{Kind: "cli", Message: s, Exit: 1} }
func takeHome(args []string) (string, []string, error) {
	var home string
	out := []string{}
	for i := 0; i < len(args); i++ {
		x := args[i]
		if x == "--home" {
			if home != "" || i+1 == len(args) || args[i+1] == "" {
				return "", nil, cliErr(usage)
			}
			home = args[i+1]
			i++
			continue
		}
		if strings.HasPrefix(x, "--home=") {
			if home != "" || len(x) == 7 {
				return "", nil, cliErr(usage)
			}
			home = x[7:]
			continue
		}
		out = append(out, x)
	}
	return ResolveHome(home), out, nil
}
func options(args []string) (map[string]string, []string, error) {
	m := map[string]string{}
	var p []string
	bools := map[string]bool{"backlog": true, "json": true}
	for i := 0; i < len(args); i++ {
		x := args[i]
		if !strings.HasPrefix(x, "--") {
			p = append(p, x)
			continue
		}
		key := strings.TrimPrefix(x, "--")
		if bools[key] {
			if _, ok := m[key]; ok {
				return nil, nil, cliErr(usage)
			}
			m[key] = "true"
			continue
		}
		if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
			return nil, nil, cliErr(usage)
		}
		if _, ok := m[key]; ok {
			return nil, nil, cliErr(usage)
		}
		m[key] = args[i+1]
		i++
	}
	return m, p, nil
}
func writeJSON(w io.Writer, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Fprintln(w, string(b))
}
func RunCLI(argv []string, in io.Reader, out, stderr io.Writer) int {
	e := dispatch(argv, in, out)
	if e == nil {
		return 0
	}
	if te, ok := e.(*Error); ok {
		fmt.Fprintln(stderr, te.Message)
		return te.Exit
	}
	fmt.Fprintln(stderr, e)
	return 1
}
func dispatch(argv []string, in io.Reader, out io.Writer) error {
	home, args, e := takeHome(argv)
	if e != nil {
		return e
	}
	if len(args) == 0 {
		return cliErr(usage)
	}
	cmd := args[0]
	tail := args[1:]
	if cmd == "issue" || cmd == "bug" {
		if len(tail) == 0 || tail[0] != "new" {
			return cliErr(usage)
		}
		tail = append([]string{"--kind", cmd}, tail[1:]...)
		cmd = "new"
	}
	switch cmd {
	case "new":
		o, p, e := options(tail)
		if e != nil || len(p) > 0 {
			return cliErr(usage)
		}
		if o["level"] != "" && !validLevel(o["level"]) {
			return cliErr("--level must be S / A / B / C")
		}
		kind := Kind(o["kind"])
		if kind != "" && !validKind(kind) {
			return cliErr("--kind must be request / issue / bug")
		}
		r, e := CreateRequest(home, NewOptions{Title: o["title"], Project: o["project"], Level: o["level"], Backlog: o["backlog"] == "true", Knowledge: commaSeparated(o["knowledge"]), Kind: kind, Origin: o["origin"]})
		if e == nil {
			fmt.Fprintln(out, r.ID)
		}
		return e
	case "knowledge":
		o, p, e := options(tail)
		if e != nil || len(p) != 1 {
			return cliErr("knowledge requires one request ID and --add or --remove")
		}
		operation, name := "", ""
		for _, candidate := range []string{"add", "remove"} {
			if value, ok := o[candidate]; ok {
				if operation != "" {
					return cliErr("knowledge requires exactly one of --add or --remove")
				}
				operation, name = candidate, value
			}
		}
		if operation == "" {
			return cliErr("knowledge requires exactly one of --add or --remove")
		}
		r, e := UpdateKnowledge(home, p[0], operation, name)
		if e == nil {
			fmt.Fprintf(out, "knowledge: %s %s\n", r.ID, operation)
		}
		return e
	case "approve", "start", "accept", "cancel":
		if len(tail) != 1 {
			return cliErr(usage)
		}
		r, e := TransitionRequest(home, tail[0], cmd)
		if e == nil {
			fmt.Fprintf(out, "%s: %s\n", cmd, r.ID)
		}
		return e
	case "link":
		o, p, e := options(tail)
		if e != nil || len(p) != 1 {
			return cliErr("link requires one request ID and one link option")
		}
		kinds := []string{"change", "run", "issue", "parent", "depends-on"}
		kind, val := "", ""
		for _, k := range kinds {
			if v, ok := o[k]; ok {
				if kind != "" {
					return cliErr("link requires one request ID and one link option")
				}
				kind, val = k, v
			}
		}
		if kind == "" {
			return cliErr("link requires one request ID and one link option")
		}
		r, e := LinkRequest(home, p[0], kind, val)
		if e == nil {
			fmt.Fprintf(out, "link: %s %s\n", r.ID, kind)
		}
		return e
	case "edit":
		o, p, e := options(tail)
		if e != nil || len(p) != 1 || o["body"] == "" {
			return cliErr(usage)
		}
		var b []byte
		if o["body"] == "-" {
			b, e = io.ReadAll(in)
		} else {
			b, e = os.ReadFile(o["body"])
		}
		if e != nil {
			return e
		}
		r, e := EditRequestBody(home, p[0], string(b))
		if e == nil {
			fmt.Fprintf(out, "edit: %s\n", r.ID)
		}
		return e
	case "list":
		o, p, e := options(tail)
		if e != nil || len(p) > 0 {
			return cliErr(usage)
		}
		if o["status"] != "" && !validStatus(o["status"]) {
			return cliErr("invalid --status: " + o["status"])
		}
		kind := Kind(o["kind"])
		if kind != "" && !validKind(kind) {
			return cliErr("--kind must be request / issue / bug")
		}
		rs, e := ListRequests(home, ListOptions{Status: o["status"], Project: o["project"], Backlog: o["backlog"] == "true", Kind: kind})
		if e != nil {
			return e
		}
		if o["json"] == "true" {
			writeJSON(out, rs)
			return nil
		}
		for _, r := range rs {
			b := ""
			if r.Backlog {
				b = " backlog"
			}
			fmt.Fprintf(out, "%s  %-11s  %s  %s%s  %s\n", r.ID, r.Status, r.Level, r.Project, b, r.Title)
		}
		return nil
	case "show":
		o, p, e := options(tail)
		if e != nil || len(p) != 1 {
			return cliErr(usage)
		}
		r, e := LoadRequest(home, p[0])
		if e != nil {
			return e
		}
		if o["json"] == "true" {
			writeJSON(out, r)
			return nil
		}
		s, e := SerializeRequest(r)
		if e == nil {
			fmt.Fprint(out, s)
		}
		return e
	default:
		return cliErr(usage)
	}
}

func commaSeparated(value string) []string {
	result := []string{}
	for _, part := range strings.Split(value, ",") {
		if item := strings.TrimSpace(part); item != "" {
			result = append(result, item)
		}
	}
	return result
}
