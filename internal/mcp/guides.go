package mcp

import (
	"context"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gofr.dev/pkg/gofr"

	"github.com/dvjn/goldenportal/docs"
)

const (
	guideURIPrefix = "portal://guide/"
	authoringTopic = "authoring"
	authoringTitle = "Authoring guide"
	authoringAbout = "How configuration documents fit together and the steps to change them safely"
)

// guide is a page of the builder docs, by its topic: its path under docs/
// without .md.
type guide struct {
	Topic    string `json:"topic"`
	Title    string `json:"title"`
	Summary  string `json:"summary,omitempty"`
	Markdown string `json:"markdown,omitempty"`
}

type guideIndex struct {
	Message string  `json:"message,omitempty"`
	Topics  []guide `json:"topics"`
}

type guideArgs struct {
	Topic string `json:"topic,omitempty" jsonschema:"The guide's topic, such as blueprints, dashboards, syncing or connectors/gitlab; empty lists every topic with what it covers"`
}

func topicURI(topic string) string { return guideURIPrefix + topic }

// guides are the builder docs' pages, read once from the binary.
var guides = loadGuides(docs.Pages)

func loadGuides(pages fs.FS) []guide {
	var files []string
	err := fs.WalkDir(pages, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && path.Ext(name) == ".md" {
			files = append(files, name)
		}
		return err
	})
	if err != nil {
		panic(err)
	}
	topics := map[string]bool{}
	for _, name := range files {
		topics[strings.TrimSuffix(name, ".md")] = true
	}
	var out []guide
	for _, name := range files {
		raw, err := fs.ReadFile(pages, name)
		if err != nil {
			panic(err)
		}
		title, summary := heading(string(raw))
		out = append(out, guide{
			Topic: strings.TrimSuffix(name, ".md"), Title: title, Summary: summary,
			Markdown: relink(string(raw), path.Dir(name), topics),
		})
	}
	return out
}

// heading is a page's H1 and the paragraph after it, on one line. A page
// that doesn't open with an H1 has neither, which the docs' tests refuse.
func heading(markdown string) (title, summary string) {
	var paragraph []string
	for line := range strings.Lines(markdown) {
		line = strings.TrimSpace(line)
		switch {
		case title == "" && line == "":
		case title == "":
			var ok bool
			if title, ok = strings.CutPrefix(line, "# "); !ok {
				return "", ""
			}
		case line != "":
			paragraph = append(paragraph, line)
		case len(paragraph) > 0:
			return title, strings.Join(paragraph, " ")
		}
	}
	return title, strings.Join(paragraph, " ")
}

var pageLink = regexp.MustCompile(`\]\(([^()\s:#]+)\.md(#[^()\s]*)?\)`)

// relink points links between pages at the pages' guide URIs, since an
// agent reads a page without the files around it.
func relink(markdown, dir string, topics map[string]bool) string {
	return pageLink.ReplaceAllStringFunc(markdown, func(match string) string {
		parts := pageLink.FindStringSubmatch(match)
		topic := path.Join(dir, parts[1])
		if !topics[topic] {
			return match
		}
		return "](" + topicURI(topic) + parts[2] + ")"
	})
}

func findGuide(topic string) (guide, bool) {
	if topic == authoringTopic {
		return guide{Topic: authoringTopic, Title: authoringTitle, Markdown: authoringHelp}, true
	}
	for _, g := range guides {
		if g.Topic == topic {
			return g, true
		}
	}
	return guide{}, false
}

// readGuide is a topic's page, or for a topic that isn't one, every topic
// with what it covers so the agent can pick again.
func readGuide(_ bridge, _ *gofr.Context, a guideArgs) (any, error) {
	// Agents follow the pages' links by passing them as they are.
	topic, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(a.Topic), guideURIPrefix), "#")
	topic = strings.TrimSuffix(strings.Trim(topic, "/"), ".md")
	if g, ok := findGuide(topic); ok {
		return g, nil
	}
	index := guideIndex{Topics: []guide{{Topic: authoringTopic, Title: authoringTitle, Summary: authoringAbout}}}
	for _, g := range guides {
		index.Topics = append(index.Topics, guide{Topic: g.Topic, Title: g.Title, Summary: g.Summary})
	}
	if topic != "" {
		index.Message = "no guide has topic " + topic + "; call get_guide with one of these topics"
	}
	return index, nil
}

func addGuideResources(s *mcp.Server) {
	for _, g := range guides {
		uri := topicURI(g.Topic)
		s.AddResource(&mcp.Resource{
			URI: uri, Name: g.Topic, Title: g.Title, MIMEType: "text/markdown", Description: g.Summary,
		}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			return textResult(uri, "text/markdown", g.Markdown), nil
		})
	}
}

func embedGuide(topic string) *mcp.PromptMessage {
	g, _ := findGuide(topic)
	return embed(topicURI(topic), "text/markdown", g.Markdown)
}
