package mcp

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dvjn/goldenportal/internal/connection"
)

// docsPages are the builder docs' pages as they are on disk, wherever under
// docs/ they are, so a page the binary doesn't embed shows up here.
func docsPages(t *testing.T) map[string]string {
	t.Helper()
	dir := os.DirFS("../../docs")
	pages := map[string]string{}
	err := fs.WalkDir(dir, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(name) != ".md" {
			return err
		}
		raw, err := fs.ReadFile(dir, name)
		pages[strings.TrimSuffix(name, ".md")] = string(raw)
		return err
	})
	if err != nil || len(pages) == 0 {
		t.Fatalf("docs pages: %v, %v", pages, err)
	}
	return pages
}

type guideOutput struct {
	Topic, Title, Summary, Markdown, Message string
	Topics                                   []guideOutput
}

func readGuideTool(t *testing.T, session *mcp.ClientSession, topic string) guideOutput {
	t.Helper()
	result := call(t, session, "get_guide", map[string]any{"topic": topic})
	out := output(t, result)
	if result.IsError || out.Status != http.StatusOK {
		t.Fatalf("get_guide %q = %+v", topic, out)
	}
	raw, _ := json.Marshal(out.Data)
	var g guideOutput
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

func TestEveryDocsPageIsAGuide(t *testing.T) {
	session := connect(t, testServer(t, newFake()), builderPath, "builder-reader")
	ctx := context.Background()
	resources, err := session.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	listedURIs := map[string]*mcp.Resource{}
	for _, r := range resources.Resources {
		listedURIs[r.URI] = r
	}
	index := readGuideTool(t, session, "")

	for topic, source := range docsPages(t) {
		if topic == authoringTopic {
			t.Errorf("docs page %s.md hides the authoring guide", topic)
		}
		title, ok := strings.CutPrefix(strings.SplitN(strings.TrimSpace(source), "\n", 2)[0], "# ")
		if !ok || strings.TrimSpace(title) == "" {
			t.Errorf("docs page %s.md doesn't open with an H1 title", topic)
		}
		g := readGuideTool(t, session, topic)
		if g.Topic != topic || g.Title == "" || g.Title != title || !strings.HasPrefix(g.Markdown, "# "+title) {
			t.Errorf("get_guide %s = %q %q", topic, g.Topic, g.Title)
		}
		uri := "portal://guide/" + topic
		r, ok := listedURIs[uri]
		if !ok || r.MIMEType != "text/markdown" || r.Title != title || r.Description == "" {
			t.Errorf("resource %s = %+v", uri, r)
			continue
		}
		read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		if err != nil || read.Contents[0].Text != g.Markdown {
			t.Errorf("read %s: %v", uri, err)
		}
		if !slices.ContainsFunc(index.Topics, func(i guideOutput) bool {
			return i.Topic == topic && i.Title == title && i.Summary != "" && i.Markdown == ""
		}) {
			t.Errorf("topic list lacks %s: %+v", topic, index.Topics)
		}
	}
	if len(index.Topics) != 1+len(docsPages(t)) || index.Topics[0].Topic != authoringTopic {
		t.Errorf("topics = %+v", index.Topics)
	}
}

func TestGetGuideListsTopicsItDoesntHave(t *testing.T) {
	session := connect(t, testServer(t, newFake()), builderPath, "builder-reader")
	empty := readGuideTool(t, session, "")
	if empty.Message != "" || empty.Markdown != "" {
		t.Errorf("empty topic = %+v", empty)
	}
	unknown := readGuideTool(t, session, "widgets")
	if !strings.Contains(unknown.Message, "widgets") || len(unknown.Topics) != len(empty.Topics) {
		t.Errorf("unknown topic = %+v", unknown)
	}
	dashboards := slices.IndexFunc(unknown.Topics, func(g guideOutput) bool { return g.Topic == "dashboards" })
	if dashboards < 0 || unknown.Topics[dashboards].Title != "Dashboards" ||
		!strings.HasPrefix(unknown.Topics[dashboards].Summary, "Widgets show on Home") {
		t.Errorf("dashboards topic = %+v", unknown.Topics)
	}
	authoring := readGuideTool(t, session, "authoring")
	if authoring.Markdown != authoringHelp {
		t.Errorf("authoring = %+v", authoring)
	}
	// Agents pass a page's file name, or a link from another page as it is.
	for _, topic := range []string{"connectors/gitlab.md", "portal://guide/connectors/gitlab", "portal://guide/connectors/gitlab#protected-environments"} {
		if g := readGuideTool(t, session, topic); g.Topic != "connectors/gitlab" {
			t.Errorf("%s = %+v", topic, g)
		}
	}
}

var fileLink = regexp.MustCompile(`\]\(([^()\s:#]+\.md)[#)]`)

// An agent reads pages without the files beside them, so links between
// pages name the guide they open. Links out of docs/ go to files no guide
// holds, so they stay as written.
func TestGuidesLinkToGuides(t *testing.T) {
	for _, g := range guides {
		for _, link := range fileLink.FindAllStringSubmatch(g.Markdown, -1) {
			if target := path.Join(path.Dir(g.Topic), link[1]); !strings.HasPrefix(target, "../") {
				t.Errorf("%s links to a page that isn't a guide: %s", g.Topic, link[1])
			}
		}
	}
	// A link out of docs/ is left as written.
	out := relink("[Plugin](../plugin/README.md)", "connectors", map[string]bool{})
	if out != "[Plugin](../plugin/README.md)" {
		t.Errorf("link out of docs = %s", out)
	}
	gitlab, _ := findGuide("connectors/gitlab")
	if !strings.Contains(gitlab.Markdown, "](portal://guide/syncing#fresh-between-syncs)") {
		t.Error("gitlab's link to syncing wasn't rewritten")
	}
	readme, _ := findGuide("connectors/README")
	if !strings.Contains(readme.Markdown, "](portal://guide/connectors/gitlab)") {
		t.Error("a link within connectors wasn't rewritten")
	}
}

func TestAuthoringPromptsEmbedTheirGuides(t *testing.T) {
	builder := connect(t, testServer(t, newFake()), builderPath, "builder")
	ctx := context.Background()
	for _, test := range []struct {
		name      string
		arguments map[string]string
		guides    []string
		task      []string
	}{
		{"add_blueprint", map[string]string{"what": "teams"}, []string{"blueprints"}, []string{"get_blueprint_usage", "description"}},
		{"create_scorecard", map[string]string{"blueprint": "service"}, []string{"scorecards"}, nil},
		{"add_connection", map[string]string{"connector": "gitlab"}, []string{"connectors/gitlab", "syncing"}, []string{"list_documents", "connector support"}},
		{"add_connection", map[string]string{"connector": "jira"}, []string{"connectors/README", "syncing"}, nil},
		{"build_dashboard", map[string]string{"goal": "deploys"}, []string{"dashboards"}, []string{"brief", "comment at the top", "list_documents"}},
		{
			"build_dashboard",
			map[string]string{"goal": "deploys", "audience": "team leads, weekly", "decision": "where to spend review time"},
			[]string{"dashboards"},
			[]string{"It's for team leads, weekly.", "It helps them decide where to spend review time."},
		},
	} {
		result, err := builder.GetPrompt(ctx, &mcp.GetPromptParams{Name: test.name, Arguments: test.arguments})
		if err != nil {
			t.Errorf("%s %v: %v", test.name, test.arguments, err)
			continue
		}
		task := result.Messages[0].Content.(*mcp.TextContent).Text
		for _, want := range test.task {
			if !strings.Contains(task, want) {
				t.Errorf("%s task lacks %q:\n%s", test.name, want, task)
			}
		}
		var embedded []string
		for _, m := range result.Messages[3:] {
			r := m.Content.(*mcp.EmbeddedResource).Resource
			g, _ := findGuide(strings.TrimPrefix(r.URI, "portal://guide/"))
			if r.MIMEType != "text/markdown" || r.Text == "" || r.Text != g.Markdown {
				t.Errorf("%s embeds %s without its page", test.name, r.URI)
			}
			embedded = append(embedded, strings.TrimPrefix(r.URI, "portal://guide/"))
		}
		if !slices.Equal(embedded, test.guides) {
			t.Errorf("%s %v embeds %v, want %v", test.name, test.arguments, embedded, test.guides)
		}
	}
}

// The manual every client reads, and the prompts, name guides by topic, so
// renaming a page must not leave them pointing at nothing.
func TestNamedTopicsAreGuides(t *testing.T) {
	var getGuide string
	for _, tool := range builderTools {
		if tool.name == "get_guide" {
			getGuide = tool.description
		}
	}
	argument, _ := reflect.TypeFor[guideArgs]().Field(0).Tag.Lookup("jsonschema")
	for text, topics := range map[string][]string{
		builderInstructions: {"blueprints", "scorecards", "dashboards", "actions", "workflows"},
		authoringHelp:       {"blueprints", "dashboards", "connectors/gitlab"},
		getGuide:            {"blueprints", "scorecards", "dashboards", "syncing", "connectors/gitlab", "authoring"},
		argument:            {"blueprints", "dashboards", "syncing", "connectors/gitlab"},
	} {
		for _, topic := range topics {
			if _, ok := findGuide(topic); !ok || !strings.Contains(text, topic) {
				t.Errorf("%q isn't a guide named in %.60q", topic, text)
			}
		}
	}
	// builderInstructions and add_connection name a connection's guide as
	// connectors/<connector>.
	for _, c := range connection.Connectors {
		if _, ok := findGuide("connectors/" + c.ID); !ok {
			t.Errorf("connector %s has no guide", c.ID)
		}
	}
	for _, p := range authoringPrompts {
		for _, topic := range p.topics(args{"connector": "gitlab"}) {
			if _, ok := findGuide(topic); !ok {
				t.Errorf("%s embeds %s, which isn't a guide", p.prompt.Name, topic)
			}
		}
	}
}
