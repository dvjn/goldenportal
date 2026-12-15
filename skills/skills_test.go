// Package skills holds the agent skills this repository ships. Its test
// keeps them in step with the builder MCP server they drive.
package skills

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v3"

	"github.com/dvjn/goldenportal/internal/action"
	"github.com/dvjn/goldenportal/internal/blueprint"
	"github.com/dvjn/goldenportal/internal/configdoc"
	"github.com/dvjn/goldenportal/internal/connection"
	"github.com/dvjn/goldenportal/internal/dashboard"
	"github.com/dvjn/goldenportal/internal/scorecard"
)

// pendingTools are named by the skill ahead of the server change that adds
// them; drop each one here once the server has it.
var pendingTools = map[string]bool{"get_guide": true}

// backticked finds quoted words, and toolShaped those shaped like a tool
// name: a lowercase word or snake_case name, optionally called with
// arguments, such as `search` or `get_guide(topic)`. topicPath is a
// get_guide topic under a folder of docs, such as `connectors/gitlab` or
// `connectors/<type>`.
var (
	backticked = regexp.MustCompile("`([^`]+)`")
	toolShaped = regexp.MustCompile(`^([a-z]+(?:_[a-z]+)*)(?:\([^)]*\))?$`)
	topicPath  = regexp.MustCompile(`^[a-z-]+(?:/(?:[a-z-]+|<[a-z]+>))+$`)
)

func TestSkillsNameOnlyBuilderTools(t *testing.T) {
	tools := builderTools(t)
	if !tools["search"] || !tools["validate_document"] {
		t.Fatalf("read the builder server's tools wrong: %v", tools)
	}
	files := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		files++
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(raw), "\n") {
			for _, quoted := range backticked.FindAllStringSubmatch(line, -1) {
				if topicPath.MatchString(quoted[1]) {
					if !guideTopic(quoted[1]) {
						t.Errorf("%s:%d names the guide topic %s, which has no page under docs", path, i+1, quoted[1])
					}
					continue
				}
				m := toolShaped.FindStringSubmatch(quoted[1])
				if m == nil || tools[m[1]] || pendingTools[m[1]] || guideTopic(m[1]) {
					continue
				}
				t.Errorf("%s:%d names %s, which the builder MCP server doesn't offer", path, i+1, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatal("found no skill files in this folder")
	}
}

// guideTopic is whether name is a builder docs page, which get_guide takes
// as its topic. A placeholder last part, such as connectors/<type>, stands
// for any page in that folder.
func guideTopic(name string) bool {
	if folder, last := filepath.Split(name); strings.HasPrefix(last, "<") {
		pages, _ := filepath.Glob(filepath.Join("..", "docs", folder, "*.md"))
		return len(pages) > 0
	}
	_, err := os.Stat(filepath.Join("..", "docs", name+".md"))
	return err == nil
}

// builderTools reads the names of the tools the builder server registers
// from internal/mcp's source: the lists builderServer's tools field is made
// of, and the tools defined in each.
func builderTools(t *testing.T) map[string]bool {
	t.Helper()
	set := token.NewFileSet()
	paths, err := filepath.Glob("../internal/mcp/*.go")
	if err != nil {
		t.Fatal(err)
	}
	lists := map[string]ast.Expr{}
	var composed ast.Expr
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(set, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if i >= len(value.Values) {
						continue
					}
					lists[name.Name] = value.Values[i]
					if name.Name == "builderServer" {
						composed = field(value.Values[i], "tools")
					}
				}
			}
		}
	}
	if composed == nil {
		t.Fatal("found no tools field on builderServer in internal/mcp")
	}
	tools := map[string]bool{}
	ast.Inspect(composed, func(n ast.Node) bool {
		if ident, ok := n.(*ast.Ident); ok && lists[ident.Name] != nil {
			collectTools(lists[ident.Name], tools)
		}
		return true
	})
	return tools
}

// field is the value of a composite literal's keyed field.
func field(literal ast.Expr, key string) ast.Expr {
	lit, ok := literal.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			if ident, ok := kv.Key.(*ast.Ident); ok && ident.Name == key {
				return kv.Value
			}
		}
	}
	return nil
}

// collectTools finds each tool definition, read("name", ...), run(...) or
// author(...), within a list's literal.
func collectTools(list ast.Expr, tools map[string]bool) {
	ast.Inspect(list, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		fn := call.Fun
		if index, ok := fn.(*ast.IndexExpr); ok {
			fn = index.X
		}
		ident, ok := fn.(*ast.Ident)
		if !ok || (ident.Name != "read" && ident.Name != "run" && ident.Name != "author") {
			return true
		}
		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if name, err := strconv.Unquote(lit.Value); err == nil {
				tools[name] = true
			}
		}
		return true
	})
}

// parsers check a whole document of each kind as the portal does before
// saving it.
var parsers = map[string]func(string) []configdoc.Issue{
	"Blueprint":  func(s string) []configdoc.Issue { _, issues := blueprint.Parse(s); return issues },
	"Connection": func(s string) []configdoc.Issue { _, issues := connection.Parse(s); return issues },
	"Scorecard":  func(s string) []configdoc.Issue { _, issues := scorecard.Parse(s); return issues },
	"Dashboard":  func(s string) []configdoc.Issue { _, issues := dashboard.Parse(s); return issues },
	"Action":     func(s string) []configdoc.Issue { _, issues := action.Parse(s); return issues },
	"Workflow":   func(s string) []configdoc.Issue { _, issues := action.ParseWorkflow(s); return issues },
}

var (
	yamlBlock   = regexp.MustCompile("(?ms)^```yaml\n(.*?)^```")
	kindLine    = regexp.MustCompile(`(?m)^kind:\s*(\w+)\s*$`)
	fragmentTag = "# fragment"
)

// TestSkillExamplesAreValid checks every YAML example in the skills: a
// whole document must be one the portal accepts, and anything else must say
// it's a fragment on its first line, so a reader doesn't take it for one.
func TestSkillExamplesAreValid(t *testing.T) {
	checked := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, block := range yamlBlock.FindAllStringSubmatchIndex(string(raw), -1) {
			source := string(raw)[block[2]:block[3]]
			at := fmt.Sprintf("%s:%d", path, strings.Count(string(raw)[:block[0]], "\n")+1)
			if strings.HasPrefix(source, fragmentTag) {
				continue
			}
			kind := kindLine.FindStringSubmatch(source)
			if kind == nil {
				t.Errorf("%s: a YAML example without kind must start with %q", at, fragmentTag)
				continue
			}
			parse, ok := parsers[kind[1]]
			if !ok {
				t.Errorf("%s: unknown kind %s", at, kind[1])
				continue
			}
			checked++
			for _, issue := range parse(source) {
				if issue.Severity == configdoc.SeverityError {
					t.Errorf("%s: %s: %s", at, issue.Path, issue.Message)
				}
			}
			if err := validateSchema(kind[1], source); err != nil {
				t.Errorf("%s: against the %s schema: %v", at, kind[1], err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("found no whole YAML documents in the skills")
	}
}

func validateSchema(kind, source string) error {
	raw, ok := configdoc.Schema(kind)
	if !ok {
		return fmt.Errorf("no schema")
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return err
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return err
	}
	var value any
	if err := yaml.Unmarshal([]byte(source), &value); err != nil {
		return err
	}
	// Round trip through JSON, as the schema reads JSON values.
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var instance any
	if err := json.Unmarshal(data, &instance); err != nil {
		return err
	}
	return resolved.Validate(instance)
}
