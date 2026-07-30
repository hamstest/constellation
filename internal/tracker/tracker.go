// Package tracker implements the request ledger used by the track command.
package tracker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var workItemFile = regexp.MustCompile(`^([A-Z]+)-(\d+)\.md$`)
var workItemRef = regexp.MustCompile(`^([A-Z]+)-(\d+)$`)
var bareRequestRef = regexp.MustCompile(`^\d+$`)
var topLevelField = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*):(.*)$`)
var nestedField = regexp.MustCompile(`^\s{2}([A-Za-z_][A-Za-z0-9_-]*):(.*)$`)
var documentEnvelope = regexp.MustCompile(`(?s)^---\n(.*?)\n---(?:\n|$)(.*)$`)

type Kind string

const (
	KindRequest Kind = "request"
	KindIssue   Kind = "issue"
	KindBug     Kind = "bug"
)

type kindSpec struct {
	kind   Kind
	prefix string
	dir    string
}

var kindSpecs = []kindSpec{
	{kind: KindRequest, prefix: "T", dir: "requests"},
	{kind: KindIssue, prefix: "I", dir: "issues"},
	{kind: KindBug, prefix: "B", dir: "bugs"},
}

type Error struct {
	Kind, Message string
	Exit          int
}

func (e *Error) Error() string { return e.Message }
func errf(kind, format string, args ...any) error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...), Exit: 1}
}

type Links struct {
	Changes   []string `json:"changes"`
	Runs      []string `json:"runs"`
	Issues    []string `json:"issues"`
	Parent    *string  `json:"parent,omitempty"`
	DependsOn []string `json:"depends_on"`
}
type Request struct {
	ID               string   `json:"id"`
	Kind             Kind     `json:"kind"`
	Title            string   `json:"title"`
	Status           string   `json:"status"`
	Backlog          bool     `json:"backlog"`
	Project          string   `json:"project"`
	Level            string   `json:"level"`
	Knowledge        []string `json:"knowledge"`
	Links            Links    `json:"links"`
	Origin           string   `json:"origin,omitempty"`
	Body             string   `json:"body"`
	extra, linkExtra []string
}
type NewOptions struct {
	Title, Project, Level string
	Backlog               bool
	Knowledge             []string
	Kind                  Kind
	Origin                string
	AllowEmptyLevel       bool
}
type ListOptions struct {
	Status, Project string
	Backlog         bool
	Kind            Kind
}

func validStatus(s string) bool {
	return s == "draft" || s == "ready" || s == "in_progress" || s == "done" || s == "cancelled"
}
func validLevel(s string) bool { return s == "S" || s == "A" || s == "B" || s == "C" }
func validKind(kind Kind) bool {
	return kind == KindRequest || kind == KindIssue || kind == KindBug
}
func specForKind(kind Kind) (kindSpec, bool) {
	for _, spec := range kindSpecs {
		if spec.kind == kind {
			return spec, true
		}
	}
	return kindSpec{}, false
}
func specForPrefix(prefix string) (kindSpec, bool) {
	for _, spec := range kindSpecs {
		if spec.prefix == prefix {
			return spec, true
		}
	}
	return kindSpec{}, false
}
func id(kind Kind, n int) string {
	spec, _ := specForKind(kind)
	return fmt.Sprintf("%s-%06d", spec.prefix, n)
}
func parseRef(ref string) (Kind, int, error) {
	value := strings.TrimSpace(ref)
	if bareRequestRef.MatchString(value) {
		value = "T-" + value
	}
	m := workItemRef.FindStringSubmatch(value)
	if m == nil {
		return "", 0, errf("request", "invalid work item ID: %s", ref)
	}
	spec, ok := specForPrefix(m[1])
	if !ok {
		return "", 0, errf("request", "invalid work item ID: %s", ref)
	}
	n, e := strconv.Atoi(m[2])
	if e != nil || n < 1 {
		return "", 0, errf("request", "invalid work item ID: %s", ref)
	}
	return spec.kind, n, nil
}
func path(home string, kind Kind, workItemID string) string {
	spec, _ := specForKind(kind)
	return filepath.Join(home, spec.dir, workItemID+".md")
}

func jsonValue(v any) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}
func scalar(raw, field string) (string, error) {
	if !strings.HasPrefix(raw, "\"") {
		return raw, nil
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) != nil {
		return "", errf("parse", "invalid %s", field)
	}
	return s, nil
}
func stringArray(raw, field string) ([]string, error) {
	var s []string
	if json.Unmarshal([]byte(raw), &s) != nil {
		return nil, errf("parse", "invalid %s", field)
	}
	return s, nil
}

func yamlMapping(front string) (*yaml.Node, error) {
	var document yaml.Node
	if e := yaml.Unmarshal([]byte(front), &document); e != nil {
		return nil, e
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("frontmatter must be a mapping")
	}
	return document.Content[0], nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	for i := len(mapping.Content) - 2; i >= 0; i -= 2 {
		if mapping.Content[i].Kind == yaml.ScalarNode && mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func yamlString(node *yaml.Node, field string) (string, error) {
	if node == nil || node.Tag == "!!null" {
		return "", nil
	}
	if node.Kind != yaml.ScalarNode {
		return "", errf("parse", "invalid %s", field)
	}
	return node.Value, nil
}

func yamlBool(node *yaml.Node, field string) (bool, error) {
	value, e := yamlString(node, field)
	if e != nil {
		return false, e
	}
	switch strings.ToLower(value) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, errf("parse", "invalid %s", field)
	}
}

func yamlStrings(node *yaml.Node, field string) ([]string, error) {
	if node == nil || node.Tag == "!!null" {
		return []string{}, nil
	}
	if node.Kind == yaml.ScalarNode {
		value, e := yamlString(node, field)
		if e != nil {
			return nil, e
		}
		if value == "" {
			return []string{}, nil
		}
		return []string{value}, nil
	}
	if node.Kind != yaml.SequenceNode {
		return nil, errf("parse", "invalid %s", field)
	}
	values := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		value, e := yamlString(item, field)
		if e != nil {
			return nil, e
		}
		values = append(values, value)
	}
	return values, nil
}

func rawUnknownFields(front string, mapping *yaml.Node, known map[string]bool) []string {
	lines := strings.Split(front, "\n")
	var result []string
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		key := mapping.Content[i]
		if key.Kind == yaml.ScalarNode && known[key.Value] {
			continue
		}
		start := key.Line - 1
		end := len(lines)
		if i+2 < len(mapping.Content) {
			end = mapping.Content[i+2].Line - 1
		}
		if start >= 0 && start < end && end <= len(lines) {
			result = append(result, strings.Join(lines[start:end], "\n"))
		}
	}
	return result
}

type chunk struct {
	key   string
	lines []string
}

func chunks(front string) []chunk {
	var result []chunk
	var current *chunk
	for _, line := range strings.Split(front, "\n") {
		if m := topLevelField.FindStringSubmatch(line); m != nil {
			if current != nil {
				result = append(result, *current)
			}
			current = &chunk{key: m[1], lines: []string{line}}
		} else if current == nil {
			current = &chunk{lines: []string{line}}
		} else {
			current.lines = append(current.lines, line)
		}
	}
	if current != nil {
		result = append(result, *current)
	}
	return result
}
func first(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	i := strings.IndexByte(lines[0], ':')
	if i < 0 {
		return ""
	}
	return strings.TrimSpace(lines[0][i+1:])
}
func parseLinks(lines []string) (Links, []string, error) {
	l := Links{Changes: []string{}, Runs: []string{}, Issues: []string{}, DependsOn: []string{}}
	extra := []string{}
	for _, line := range lines[1:] {
		m := nestedField.FindStringSubmatch(line)
		if m == nil {
			if strings.TrimSpace(line) != "" {
				extra = append(extra, line)
			}
			continue
		}
		v := strings.TrimSpace(m[2])
		var e error
		switch m[1] {
		case "changes":
			l.Changes, e = stringArray(v, "links.changes")
		case "runs":
			l.Runs, e = stringArray(v, "links.runs")
		case "issues":
			l.Issues, e = stringArray(v, "links.issues")
		case "depends_on":
			l.DependsOn, e = stringArray(v, "links.depends_on")
		case "parent":
			var p string
			p, e = scalar(v, "links.parent")
			l.Parent = &p
		default:
			extra = append(extra, line)
		}
		if e != nil {
			return l, nil, e
		}
	}
	return l, extra, nil
}

func parseLegacyDocument(front, body string) (Request, error) {
	values := map[string]string{}
	r := Request{}
	for _, c := range chunks(front) {
		switch c.key {
		case "id", "kind", "title", "status", "backlog", "project", "level", "origin":
			values[c.key] = first(c.lines)
		case "knowledge":
			var e error
			r.Knowledge, e = stringArray(first(c.lines), "knowledge")
			if e != nil {
				return r, e
			}
		case "links":
			var e error
			r.Links, r.linkExtra, e = parseLinks(c.lines)
			if e != nil {
				return r, e
			}
		default:
			r.extra = append(r.extra, strings.Join(c.lines, "\n"))
		}
	}
	r.ID = values["id"]
	idKind, _, e := parseRef(r.ID)
	if e != nil {
		return r, errf("parse", "invalid id")
	}
	if values["kind"] == "" {
		r.Kind = KindRequest
	} else {
		kind, scalarErr := scalar(values["kind"], "kind")
		if scalarErr != nil {
			return r, scalarErr
		}
		r.Kind = Kind(kind)
	}
	if !validKind(r.Kind) || r.Kind != idKind {
		return r, errf("parse", "invalid kind for %s", r.ID)
	}
	r.Status = values["status"]
	if !validStatus(r.Status) {
		return r, errf("parse", "invalid status for %s", r.ID)
	}
	if values["backlog"] != "true" && values["backlog"] != "false" {
		return r, errf("parse", "invalid backlog for %s", r.ID)
	}
	r.Backlog = values["backlog"] == "true"
	if values["level"] != "" && !validLevel(values["level"]) {
		return r, errf("parse", "invalid level for %s", r.ID)
	}
	r.Level = values["level"]
	if r.Knowledge == nil {
		r.Knowledge = []string{}
	}
	e = nil
	if r.Title, e = scalar(values["title"], "title"); e != nil {
		return r, e
	}
	if r.Project, e = scalar(values["project"], "project"); e != nil {
		return r, e
	}
	if values["origin"] != "" {
		if r.Origin, e = scalar(values["origin"], "origin"); e != nil {
			return r, e
		}
	}
	r.Body = body
	return r, nil
}

func parseYAMLLinks(front string, node *yaml.Node) (Links, []string, error) {
	links := Links{Changes: []string{}, Runs: []string{}, Issues: []string{}, DependsOn: []string{}}
	if node == nil || node.Tag == "!!null" {
		return links, nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return links, nil, errf("parse", "invalid links")
	}
	var e error
	if links.Changes, e = yamlStrings(mappingValue(node, "changes"), "links.changes"); e != nil {
		return links, nil, e
	}
	if links.Runs, e = yamlStrings(mappingValue(node, "runs"), "links.runs"); e != nil {
		return links, nil, e
	}
	if links.Issues, e = yamlStrings(mappingValue(node, "issues"), "links.issues"); e != nil {
		return links, nil, e
	}
	if links.DependsOn, e = yamlStrings(mappingValue(node, "depends_on"), "links.depends_on"); e != nil {
		return links, nil, e
	}
	if parent := mappingValue(node, "parent"); parent != nil && parent.Tag != "!!null" {
		value, parentErr := yamlString(parent, "links.parent")
		if parentErr != nil {
			return links, nil, parentErr
		}
		links.Parent = &value
	}
	known := map[string]bool{
		"changes": true, "runs": true, "issues": true, "depends_on": true, "parent": true,
	}
	return links, rawUnknownFields(front, node, known), nil
}

func parseYAMLDocument(front, body string, mapping *yaml.Node) (Request, error) {
	r := Request{}
	var e error
	if r.ID, e = yamlString(mappingValue(mapping, "id"), "id"); e != nil {
		return r, e
	}
	idKind, _, e := parseRef(r.ID)
	if e != nil {
		return r, errf("parse", "invalid id")
	}
	kind, e := yamlString(mappingValue(mapping, "kind"), "kind")
	if e != nil {
		return r, e
	}
	if kind == "" {
		r.Kind = KindRequest
	} else {
		r.Kind = Kind(kind)
	}
	if !validKind(r.Kind) || r.Kind != idKind {
		return r, errf("parse", "invalid kind for %s", r.ID)
	}
	if r.Title, e = yamlString(mappingValue(mapping, "title"), "title"); e != nil {
		return r, e
	}
	if r.Status, e = yamlString(mappingValue(mapping, "status"), "status"); e != nil {
		return r, e
	}
	if !validStatus(r.Status) {
		return r, errf("parse", "invalid status for %s", r.ID)
	}
	if r.Backlog, e = yamlBool(mappingValue(mapping, "backlog"), "backlog"); e != nil {
		return r, errf("parse", "invalid backlog for %s", r.ID)
	}
	if r.Project, e = yamlString(mappingValue(mapping, "project"), "project"); e != nil {
		return r, e
	}
	if r.Level, e = yamlString(mappingValue(mapping, "level"), "level"); e != nil {
		return r, e
	}
	if r.Level != "" && !validLevel(r.Level) {
		return r, errf("parse", "invalid level for %s", r.ID)
	}
	if r.Knowledge, e = yamlStrings(mappingValue(mapping, "knowledge"), "knowledge"); e != nil {
		return r, e
	}
	if r.Links, r.linkExtra, e = parseYAMLLinks(front, mappingValue(mapping, "links")); e != nil {
		return r, e
	}
	if r.Origin, e = yamlString(mappingValue(mapping, "origin"), "origin"); e != nil {
		return r, e
	}
	known := map[string]bool{
		"id": true, "kind": true, "title": true, "status": true, "backlog": true,
		"project": true, "level": true, "knowledge": true, "links": true, "origin": true,
	}
	r.extra = rawUnknownFields(front, mapping, known)
	r.Body = body
	return r, nil
}

func parseDocument(raw string) (Request, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	m := documentEnvelope.FindStringSubmatch(raw)
	if m == nil {
		return Request{}, errf("parse", "request frontmatter is invalid")
	}
	mapping, yamlErr := yamlMapping(m[1])
	if yamlErr != nil {
		return parseLegacyDocument(m[1], m[2])
	}
	return parseYAMLDocument(m[1], m[2], mapping)
}

func validateLine(s, field string) error {
	if strings.ContainsAny(s, "\r\n") {
		return errf("request", "%s must be one line", field)
	}
	return nil
}
func SerializeRequest(r Request) (string, error) {
	if !validKind(r.Kind) {
		return "", errf("request", "invalid kind: %s", r.Kind)
	}
	if e := validateLine(r.Project, "project"); e != nil {
		return "", e
	}
	if e := validateLine(r.Origin, "origin"); e != nil {
		return "", e
	}
	for _, name := range r.Knowledge {
		if e := validateLine(name, "knowledge"); e != nil {
			return "", e
		}
	}
	lines := []string{"---", "id: " + r.ID, "kind: " + string(r.Kind), "title: " + jsonValue(r.Title), "status: " + r.Status, "backlog: " + strconv.FormatBool(r.Backlog), "project: " + r.Project, "level: " + r.Level, "knowledge: " + jsonValue(r.Knowledge), "links:", "  changes: " + jsonValue(r.Links.Changes), "  runs: " + jsonValue(r.Links.Runs), "  issues: " + jsonValue(r.Links.Issues)}
	if r.Links.Parent != nil {
		lines = append(lines, "  parent: "+*r.Links.Parent)
	}
	lines = append(lines, "  depends_on: "+jsonValue(r.Links.DependsOn))
	lines = append(lines, r.linkExtra...)
	for _, x := range r.extra {
		if x != "" {
			lines = append(lines, x)
		}
	}
	if r.Origin != "" {
		lines = append(lines, "origin: "+jsonValue(r.Origin))
	}
	lines = append(lines, "---")
	body := strings.ReplaceAll(r.Body, "\r\n", "\n")
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return strings.Join(lines, "\n") + "\n" + body, nil
}

func prepare(home string) error {
	if e := ensureHome(home); e != nil {
		return e
	}
	for _, spec := range kindSpecs {
		if e := os.MkdirAll(filepath.Join(home, spec.dir), 0755); e != nil {
			return e
		}
	}
	return nil
}

type itemEntry struct {
	kind Kind
	id   string
	n    int
}

func entries(home string, filter Kind) ([]itemEntry, error) {
	var result []itemEntry
	for _, spec := range kindSpecs {
		if filter != "" && spec.kind != filter {
			continue
		}
		es, e := os.ReadDir(filepath.Join(home, spec.dir))
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, e
		}
		for _, x := range es {
			if !x.Type().IsRegular() {
				continue
			}
			if m := workItemFile.FindStringSubmatch(x.Name()); m != nil && m[1] == spec.prefix {
				n, parseErr := strconv.Atoi(m[2])
				if parseErr == nil && n > 0 {
					result = append(result, itemEntry{kind: spec.kind, id: strings.TrimSuffix(x.Name(), ".md"), n: n})
				}
			}
		}
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].kind != result[j].kind {
			return kindOrder(result[i].kind) < kindOrder(result[j].kind)
		}
		if result[i].n != result[j].n {
			return result[i].n < result[j].n
		}
		return result[i].id < result[j].id
	})
	return result, nil
}

func kindOrder(kind Kind) int {
	for index, spec := range kindSpecs {
		if spec.kind == kind {
			return index
		}
	}
	return len(kindSpecs)
}
func loadDocument(home, ref string) (Request, error) {
	kind, n, e := parseRef(ref)
	if e != nil {
		return Request{}, e
	}
	all, e := entries(home, kind)
	if e != nil {
		return Request{}, e
	}
	var found []itemEntry
	for _, entry := range all {
		if entry.n == n {
			found = append(found, entry)
		}
	}
	if len(found) == 0 {
		return Request{}, errf("request", "work item does not exist: %s", strings.TrimSpace(ref))
	}
	if len(found) > 1 {
		return Request{}, errf("request", "duplicate numeric work item ID: %s", strings.TrimSpace(ref))
	}
	wanted := found[0]
	b, e := os.ReadFile(path(home, kind, wanted.id))
	if errors.Is(e, os.ErrNotExist) {
		return Request{}, errf("request", "work item does not exist: %s", wanted.id)
	}
	if e != nil {
		return Request{}, e
	}
	r, e := parseDocument(string(b))
	if e != nil {
		return r, e
	}
	if r.ID != wanted.id || r.Kind != wanted.kind {
		return r, errf("parse", "file name and id differ: %s / %s", wanted.id, r.ID)
	}
	return r, nil
}
func LoadRequest(home, ref string) (Request, error) { return loadDocument(home, ref) }
func save(home string, r Request, op string) error {
	raw, e := SerializeRequest(r)
	if e != nil {
		return e
	}
	if e = os.WriteFile(path(home, r.Kind, r.ID), []byte(raw), 0644); e != nil {
		return e
	}
	spec, _ := specForKind(r.Kind)
	return commitRequest(home, filepath.ToSlash(filepath.Join(spec.dir, r.ID+".md")), r.ID+": "+op)
}

func CreateRequest(home string, o NewOptions) (Request, error) {
	if e := prepare(home); e != nil {
		return Request{}, e
	}
	if o.Kind == "" {
		o.Kind = KindRequest
	}
	if !validKind(o.Kind) {
		return Request{}, errf("request", "invalid kind: %s (request / issue / bug)", o.Kind)
	}
	if o.Level == "" && !o.AllowEmptyLevel {
		o.Level = "A"
	}
	if o.Level != "" && !validLevel(o.Level) {
		return Request{}, errf("request", "invalid level: %s (S / A / B / C)", o.Level)
	}
	if e := validateLine(o.Project, "project"); e != nil {
		return Request{}, e
	}
	if e := validateLine(o.Origin, "origin"); e != nil {
		return Request{}, e
	}
	all, e := entries(home, o.Kind)
	if e != nil {
		return Request{}, e
	}
	n := 1
	for _, entry := range all {
		if entry.n >= n {
			n = entry.n + 1
		}
	}
	knowledge := append([]string{}, o.Knowledge...)
	r := Request{ID: id(o.Kind, n), Kind: o.Kind, Title: o.Title, Status: "draft", Backlog: o.Backlog, Project: o.Project, Level: o.Level, Knowledge: knowledge, Links: Links{Changes: []string{}, Runs: []string{}, Issues: []string{}, DependsOn: []string{}}, Origin: o.Origin, Body: "## 目的\n## 受入条件\n\n## 検証方法\n"}
	return r, save(home, r, "new")
}

func UpdateKnowledge(home, ref, operation, name string) (Request, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Request{}, errf("knowledge", "knowledge name is required")
	}
	if e := validateLine(name, "knowledge"); e != nil {
		return Request{}, e
	}
	r, e := loadDocument(home, ref)
	if e != nil {
		return r, e
	}
	index := -1
	for i, existing := range r.Knowledge {
		if existing == name {
			index = i
			break
		}
	}
	switch operation {
	case "add":
		if index >= 0 {
			return r, nil
		}
		r.Knowledge = append(r.Knowledge, name)
	case "remove":
		if index < 0 {
			return r, nil
		}
		r.Knowledge = append(r.Knowledge[:index], r.Knowledge[index+1:]...)
	default:
		return r, errf("knowledge", "unknown knowledge operation: %s", operation)
	}
	return r, save(home, r, "knowledge "+operation)
}
func TransitionRequest(home, ref, op string) (Request, error) {
	r, e := loadDocument(home, ref)
	if e != nil {
		return r, e
	}
	expected := map[string][2]string{"approve": {"draft", "ready"}, "start": {"ready", "in_progress"}, "accept": {"in_progress", "done"}}
	if op == "approve" && !validLevel(r.Level) {
		return r, errf("transition", "%s cannot approve: level is required (S / A / B / C)", r.ID)
	}
	if op == "cancel" {
		if r.Status == "cancelled" {
			return r, errf("transition", "%s is already cancelled", r.ID)
		}
		r.Status = "cancelled"
	} else {
		p, ok := expected[op]
		if !ok || r.Status != p[0] {
			return r, errf("transition", "%s cannot %s: %s (expected %s)", r.ID, op, r.Status, p[0])
		}
		r.Status = p[1]
		if op == "approve" {
			r.Backlog = false
		}
	}
	return r, save(home, r, op)
}
func LinkRequest(home, ref, kind, value string) (Request, error) {
	if value == "" {
		return Request{}, errf("link", "link value is required")
	}
	if e := validateLine(value, "link value"); e != nil {
		return Request{}, e
	}
	r, e := loadDocument(home, ref)
	if e != nil {
		return r, e
	}
	appendUnique := func(values []string, value string) []string {
		for _, current := range values {
			if current == value {
				return values
			}
		}
		return append(values, value)
	}
	switch kind {
	case "change":
		r.Links.Changes = appendUnique(r.Links.Changes, value)
	case "run":
		r.Links.Runs = appendUnique(r.Links.Runs, value)
	case "issue":
		r.Links.Issues = appendUnique(r.Links.Issues, value)
	case "parent":
		r.Links.Parent = &value
	case "depends-on":
		r.Links.DependsOn = appendUnique(r.Links.DependsOn, value)
	}
	return r, save(home, r, "link "+kind)
}
func EditRequestBody(home, ref, body string) (Request, error) {
	r, e := loadDocument(home, ref)
	if e != nil {
		return r, e
	}
	r.Body = strings.ReplaceAll(body, "\r\n", "\n")
	return r, save(home, r, "edit")
}
func ListRequests(home string, o ListOptions) ([]Request, error) {
	if o.Status != "" && !validStatus(o.Status) {
		return nil, errf("request", "invalid status: %s", o.Status)
	}
	if o.Kind != "" && !validKind(o.Kind) {
		return nil, errf("request", "invalid kind: %s", o.Kind)
	}
	all, e := entries(home, o.Kind)
	if e != nil {
		return nil, e
	}
	for index := 1; index < len(all); index++ {
		if all[index-1].kind == all[index].kind && all[index-1].n == all[index].n {
			return nil, errf("request", "duplicate numeric work item ID: %s", all[index-1].id)
		}
	}
	rs := []Request{}
	for _, entry := range all {
		b, e := os.ReadFile(path(home, entry.kind, entry.id))
		if errors.Is(e, os.ErrNotExist) {
			return nil, errf("request", "work item does not exist: %s", entry.id)
		}
		if e != nil {
			return nil, e
		}
		r, e := parseDocument(string(b))
		if e != nil {
			return nil, e
		}
		if r.ID != entry.id || r.Kind != entry.kind {
			return nil, errf("parse", "file name and id differ: %s / %s", entry.id, r.ID)
		}
		if o.Status != "" && r.Status != o.Status {
			continue
		}
		if o.Project != "" && r.Project != o.Project {
			continue
		}
		if o.Backlog && !r.Backlog {
			continue
		}
		rs = append(rs, r)
	}
	return rs, nil
}
