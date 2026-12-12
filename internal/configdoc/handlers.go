package configdoc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gofr.dev/pkg/gofr"
	"gofr.dev/pkg/gofr/http/response"

	"github.com/dvjn/goldenportal/internal/audit"
	"github.com/dvjn/goldenportal/internal/auth"
	"github.com/dvjn/goldenportal/internal/httpx"
)

var identifierPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// ValidIdentifier reports whether s can name a document.
func ValidIdentifier(s string) bool { return identifierPattern.MatchString(s) }

// Register serves the documents of kind under <plural>. Members can
// read them; builders can change them. The handlers read the request and
// call the kind's service, which MCP calls too.
func Register[S Spec](app httpx.Routes, kind Kind[S]) {
	h := documents[S]{kind: kind}
	kinds = append(kinds, h)
	base := kind.Plural
	app.GET(base, h.list)
	app.POST(base+"/validate", h.validate)
	app.GET(base+"/{identifier}", h.get)
	app.DELETE(base+"/{identifier}", h.remove)
	app.PUT(base+"/{identifier}/draft", h.saveDraft)
	app.DELETE(base+"/{identifier}/draft", h.discardDraft)
	app.GET(base+"/{identifier}/draft/impact", h.impact)
	app.POST(base+"/{identifier}/draft/publish", h.publish)
	app.GET(base+"/{identifier}/versions", h.versions)
	app.GET(base+"/{identifier}/versions/{version}", h.version)
	app.GET(base+"/{identifier}/export", h.export)
}

// documents is the service for one kind's documents.
type documents[S Spec] struct{ kind Kind[S] }

func (h documents[S]) store(ctx *gofr.Context) Store { return NewStore(ctx.SQL, h.kind.Name) }

// Summary is a document as lists show it.
type Summary struct {
	Identifier string `json:"identifier"`
	Meta
	PublishedVersion int            `json:"publishedVersion"`
	HasDraft         bool           `json:"hasDraft"`
	Stats            map[string]int `json:"stats"`
	Facts            map[string]any `json:"facts,omitempty"`
	// PublishedFacts are the published version's, which differ from Facts
	// while a draft changes them.
	PublishedFacts map[string]any `json:"publishedFacts,omitempty"`
	UpdatedAt      time.Time      `json:"updatedAt"`
}

func (h documents[S]) list(ctx *gofr.Context) (any, error) { return h.List(ctx) }

// List summarizes the documents the caller can read.
func (h documents[S]) List(ctx *gofr.Context) ([]Summary, error) {
	if _, err := auth.Require(ctx, auth.RoleMember); err != nil {
		return nil, err
	}
	records, err := h.store(ctx).List(ctx)
	if err != nil {
		return nil, err
	}

	summaries := make([]Summary, 0, len(records))
	for _, record := range records {
		if !h.canRead(ctx, record) {
			continue
		}
		spec := h.current(record)
		p, _ := auth.FromContext(ctx)
		if h.kind.Readable != nil && !p.Can(auth.RoleBuilder) {
			spec, _ = h.kind.Parse(record.PublishedSource)
			record.DraftSource = ""
		}
		updated := record.PublishedAt
		if record.HasDraft() {
			updated = record.DraftUpdatedAt
		}
		s := Summary{
			Identifier: record.Identifier, Meta: h.meta(record, spec),
			PublishedVersion: record.PublishedVersion, HasDraft: record.HasDraft(),
			Stats: spec.Stats(), UpdatedAt: updated,
		}
		if factual, ok := any(spec).(Factual); ok {
			s.Facts = factual.Facts()
		}
		if record.Published() {
			s.PublishedFacts = s.Facts
			if record.HasDraft() {
				published, _ := h.kind.Parse(record.PublishedSource)
				if factual, ok := any(published).(Factual); ok {
					s.PublishedFacts = factual.Facts()
				}
			}
		}
		summaries = append(summaries, s)
	}

	return summaries, nil
}

// current is the spec the document shows: the draft while there is one,
// since that's what builders are working on, and otherwise the published one.
func (h documents[S]) current(record Record) S {
	source := record.PublishedSource
	if record.HasDraft() {
		source = record.DraftSource
	}
	spec, _ := h.kind.Parse(source)

	return spec
}

func (h documents[S]) meta(record Record, spec S) Meta {
	meta := spec.Meta()
	if meta.Title == "" {
		meta.Title = record.Identifier
	}

	return meta
}

type sourceRequest struct {
	Source string `json:"source"`
}

type validation[S Spec] struct {
	Spec   S       `json:"spec"`
	Issues []Issue `json:"issues"`
}

func (h documents[S]) bindSource(ctx *gofr.Context) (string, error) {
	var req sourceRequest
	if err := ctx.Bind(&req); err != nil {
		return "", httpx.BadRequest(`send the ` + h.kind.Name + ` YAML as {"source": "..."}`)
	}

	return req.Source, nil
}

func (h documents[S]) validate(ctx *gofr.Context) (any, error) {
	source, err := h.bindSource(ctx)
	if err != nil {
		return nil, err
	}

	return h.Validate(ctx, source)
}

// Validate checks a source without saving it.
func (h documents[S]) Validate(ctx *gofr.Context, source string) (any, error) {
	if _, err := auth.Require(ctx, auth.RoleBuilder); err != nil {
		return nil, err
	}
	spec, issues, err := h.check(ctx, source)
	if err != nil {
		return nil, err
	}

	return validation[S]{Spec: spec, Issues: issues}, nil
}

// check parses source and runs the kind's cross-document checks.
func (h documents[S]) check(ctx *gofr.Context, source string) (S, []Issue, error) {
	spec, issues := h.kind.Parse(source)
	if HasErrors(issues) || h.kind.Check == nil {
		return spec, orEmpty(issues), nil
	}
	more, err := h.kind.Check(ctx, ctx.SQL, spec)
	if err != nil {
		return spec, nil, err
	}

	return spec, orEmpty(append(issues, more...)), nil
}

type publishedView[S Spec] struct {
	Version     int       `json:"version"`
	Source      string    `json:"source"`
	Spec        S         `json:"spec"`
	PublishedAt time.Time `json:"publishedAt"`
	PublishedBy string    `json:"publishedBy"`
}

type draftView[S Spec] struct {
	Source    string    `json:"source"`
	Spec      S         `json:"spec"`
	Issues    []Issue   `json:"issues"`
	UpdatedAt time.Time `json:"updatedAt"`
	UpdatedBy string    `json:"updatedBy"`
}

type detail[S Spec] struct {
	Identifier string `json:"identifier"`
	Meta
	Published *publishedView[S] `json:"published"`
	Draft     *draftView[S]     `json:"draft"`
	CreatedAt time.Time         `json:"createdAt"`
}

func (h documents[S]) get(ctx *gofr.Context) (any, error) {
	return h.Get(ctx, ctx.PathParam("identifier"))
}

// Get reads a document: its published version and, for those who may see
// it, its draft.
func (h documents[S]) Get(ctx *gofr.Context, identifier string) (any, error) {
	if _, err := auth.Require(ctx, auth.RoleMember); err != nil {
		return nil, err
	}
	record, err := h.load(ctx, identifier)
	if err != nil {
		return nil, err
	}

	p, _ := auth.FromContext(ctx)
	if h.kind.Readable != nil && !p.Can(auth.RoleBuilder) {
		record.DraftSource = ""
	}
	out := detail[S]{Identifier: record.Identifier, Meta: h.meta(record, h.current(record)), CreatedAt: record.CreatedAt}
	if record.Published() {
		published, _ := h.kind.Parse(record.PublishedSource)
		out.Published = &publishedView[S]{
			Version: record.PublishedVersion, Source: record.PublishedSource,
			Spec: published, PublishedAt: record.PublishedAt, PublishedBy: record.PublishedBy,
		}
	}
	if record.HasDraft() {
		draft, issues, err := h.check(ctx, record.DraftSource)
		if err != nil {
			return nil, err
		}
		out.Draft = &draftView[S]{
			Source: record.DraftSource, Spec: draft, Issues: issues,
			UpdatedAt: record.DraftUpdatedAt, UpdatedBy: record.DraftUpdatedBy,
		}
	}

	return out, nil
}

// Saved is a saved draft: whether it created the document, and its warnings.
type Saved struct {
	Created bool    `json:"created"`
	Issues  []Issue `json:"issues"`
}

func (h documents[S]) saveDraft(ctx *gofr.Context) (any, error) {
	source, err := h.bindSource(ctx)
	if err != nil {
		return nil, err
	}

	return httpx.Result(h.SaveDraft(ctx, ctx.PathParam("identifier"), source))
}

// SaveDraft stores a valid source as the draft, creating the document if
// it's new. Warnings don't stop it.
func (h documents[S]) SaveDraft(ctx *gofr.Context, identifier, source string) (Saved, error) {
	p, err := auth.Require(ctx, auth.RoleBuilder)
	if err != nil {
		return Saved{}, err
	}
	if !ValidIdentifier(identifier) {
		return Saved{}, httpx.NotFound("no such " + h.kind.Name)
	}

	spec, issues, err := h.check(ctx, source)
	if err != nil {
		return Saved{}, err
	}
	if err := h.invalid(issues); err != nil {
		return Saved{}, err
	}
	if spec.Key() != identifier {
		return Saved{}, httpx.Unprocessable(fmt.Sprintf("the YAML's identifier is %q, not %q; identifiers can't change", spec.Key(), identifier))
	}

	created, err := h.store(ctx).SaveDraft(ctx, identifier, source, p.ID)
	if err != nil {
		return Saved{}, err
	}
	auth.Record(ctx, p, h.kind.Action(OpDraftSave), h.target(identifier, spec), map[string]any{"created": created})

	return Saved{Created: created, Issues: issues}, nil
}

func (h documents[S]) discardDraft(ctx *gofr.Context) (any, error) {
	return nil, h.DiscardDraft(ctx, ctx.PathParam("identifier"))
}

// DiscardDraft drops the draft, and the document too if it was never published.
func (h documents[S]) DiscardDraft(ctx *gofr.Context, identifier string) error {
	p, err := auth.Require(ctx, auth.RoleBuilder)
	if err != nil {
		return err
	}
	record, err := h.load(ctx, identifier)
	if err != nil {
		return err
	}

	deleted, err := h.store(ctx).DiscardDraft(ctx, record.Identifier)
	if errors.Is(err, ErrNoDraft) {
		return httpx.NotFound("this " + h.kind.Name + " has no draft")
	}
	if err != nil {
		return err
	}
	auth.Record(ctx, p, h.kind.Action(OpDraftDiscard), h.target(record.Identifier, h.current(record)),
		map[string]any{"deleted": deleted})

	return nil
}

// Impact is what publishing a draft would change.
type Impact struct {
	FirstVersion bool     `json:"firstVersion"`
	Changes      []Change `json:"changes"`
	Breaking     bool     `json:"breaking"`
	// Affected counts the data the breaking changes reach, such as entities.
	Affected int     `json:"affected"`
	Issues   []Issue `json:"issues"`
}

func (h documents[S]) impact(ctx *gofr.Context) (any, error) {
	return httpx.Result(h.Impact(ctx, ctx.PathParam("identifier")))
}

// Impact previews what publishing the draft would change.
func (h documents[S]) Impact(ctx *gofr.Context, identifier string) (Impact, error) {
	if _, err := auth.Require(ctx, auth.RoleBuilder); err != nil {
		return Impact{}, err
	}
	record, err := h.load(ctx, identifier)
	if err != nil {
		return Impact{}, err
	}
	view, draft, err := h.draftImpact(ctx, record)
	// Only the preview runs the preflight, since it can wait on other systems.
	if err == nil && !HasErrors(view.Issues) && h.kind.Preflight != nil {
		view.Issues = append(view.Issues, h.kind.Preflight(ctx, ctx.SQL, draft)...)
	}

	return view, err
}

func (h documents[S]) draftImpact(ctx *gofr.Context, record Record) (Impact, S, error) {
	var zero S
	if !record.HasDraft() {
		return Impact{}, zero, httpx.NotFound("this " + h.kind.Name + " has no draft")
	}
	draft, issues, err := h.check(ctx, record.DraftSource)
	if err != nil {
		return Impact{}, zero, err
	}

	view := Impact{FirstVersion: !record.Published(), Issues: issues, Changes: []Change{}}
	if record.Published() && h.kind.Diff != nil {
		published, _ := h.kind.Parse(record.PublishedSource)
		view.Changes = h.kind.Diff(published, draft)
		view.Breaking = Breaking(view.Changes)
	}
	if view.Breaking && h.kind.Affected != nil {
		if view.Affected, err = h.kind.Affected(ctx, ctx.SQL, record.Identifier); err != nil {
			return Impact{}, zero, err
		}
	}

	return view, draft, nil
}

type publishRequest struct {
	AcknowledgeBreaking bool `json:"acknowledgeBreaking"`
}

func (h documents[S]) publish(ctx *gofr.Context) (any, error) {
	var req publishRequest
	// An empty body means no acknowledgement.
	_ = ctx.Bind(&req)

	return httpx.Result(h.Publish(ctx, ctx.PathParam("identifier"), req.AcknowledgeBreaking))
}

// Publish makes the draft the next version. Breaking changes need
// acknowledgeBreaking, so scripts can't break data by accident.
func (h documents[S]) Publish(ctx *gofr.Context, identifier string, acknowledgeBreaking bool) (Published, error) {
	p, err := auth.Require(ctx, auth.RoleBuilder)
	if err != nil {
		return Published{}, err
	}
	if !ValidIdentifier(identifier) {
		return Published{}, httpx.NotFound("no such " + h.kind.Name)
	}

	tx, err := ctx.SQL.Begin()
	if err != nil {
		return Published{}, err
	}
	defer func() { _ = tx.Rollback() }()
	out, err := h.publishDraft(ctx, tx, p, identifier, acknowledgeBreaking)
	if err != nil {
		return Published{}, err
	}
	if err := tx.Commit(); err != nil {
		return Published{}, err
	}
	h.afterPublish(ctx, p, out)

	return out, nil
}

// publishDraft checks a draft and publishes it within tx. Checks see what
// ctx has pending, so drafts published together can refer to each other.
func (h documents[S]) publishDraft(ctx *gofr.Context, tx DB, p auth.Principal, identifier string, acknowledgeBreaking bool) (Published, error) {
	record, err := NewStore(ctx.SQL, h.kind.Name).Get(ctx, identifier)
	if errors.Is(err, ErrNotFound) {
		return Published{}, httpx.NotFound("no such " + h.kind.Name)
	}
	if err != nil {
		return Published{}, err
	}
	view, spec, err := h.draftImpact(ctx, record)
	if err != nil {
		return Published{}, err
	}
	if err := h.invalid(view.Issues); err != nil {
		return Published{}, err
	}
	if view.Breaking && !acknowledgeBreaking {
		return Published{}, httpx.Conflict(identifier + " has breaking changes; review the impact and publish with acknowledgeBreaking")
	}

	v, err := NewStore(tx, h.kind.Name).Publish(ctx, record.Identifier, record.DraftSource, p.ID)
	if errors.Is(err, ErrDraftChanged) {
		return Published{}, httpx.Conflict("the draft of " + identifier + " changed while publishing; review it and try again")
	}
	if err != nil {
		return Published{}, err
	}
	if h.kind.Published != nil {
		var previous *S
		if record.Published() {
			spec, _ := h.kind.Parse(record.PublishedSource)
			previous = &spec
		}
		if err := h.kind.Published(ctx, tx, previous, spec); err != nil {
			return Published{}, err
		}
	}

	return Published{
		Kind: h.kind.Document, Identifier: identifier, Version: v, Breaking: view.Breaking,
		title: h.target(identifier, spec).Label, changes: len(view.Changes),
		committed: func(ctx *gofr.Context) {
			if h.kind.Committed != nil {
				h.kind.Committed(ctx, spec)
			}
		},
	}, nil
}

func (h documents[S]) afterPublish(ctx *gofr.Context, p auth.Principal, out Published) {
	auth.Record(ctx, p, h.kind.Action(OpPublish), audit.Target{Type: h.kind.Name, ID: out.Identifier, Label: out.title},
		map[string]any{"version": out.Version, "changes": out.changes, "breaking": out.Breaking})
	out.committed(ctx)
}

func (h documents[S]) documentKind() string { return h.kind.Document }

func (h documents[S]) plural() string { return h.kind.Plural }

// plan works out what applying source would do, checking it against
// whatever ctx has pending.
func (h documents[S]) plan(ctx context.Context, db DB, source string) (Planned, error) {
	spec, issues := h.kind.Parse(source)
	out := Planned{Kind: h.kind.Document, Identifier: spec.Key(), Changes: []Change{}, source: source}
	if !HasErrors(issues) && h.kind.Check != nil {
		more, err := h.kind.Check(ctx, db, spec)
		if err != nil {
			return Planned{}, err
		}
		issues = append(issues, more...)
	}
	out.Issues = orEmpty(issues)
	if HasErrors(issues) {
		return out, nil
	}

	record, err := NewStore(db, h.kind.Name).Get(ctx, spec.Key())
	switch {
	case errors.Is(err, ErrNotFound):
		out.Action = ActionCreate
		return out, nil
	case err != nil:
		return Planned{}, err
	}
	current, _ := h.kind.Parse(h.currentSource(record))
	out.Action = ActionUpdate
	if sameSpec(current, spec) {
		out.Action = ActionUnchanged
	}
	if record.Published() && h.kind.Diff != nil {
		published, _ := h.kind.Parse(record.PublishedSource)
		out.Changes = h.kind.Diff(published, spec)
		out.Breaking = Breaking(out.Changes)
	}

	return out, nil
}

func (h documents[S]) currentSource(record Record) string {
	if record.HasDraft() {
		return record.DraftSource
	}

	return record.PublishedSource
}

func (h documents[S]) saveDraftAs(ctx *gofr.Context, db DB, p auth.Principal, name, source string) error {
	created, err := NewStore(db, h.kind.Name).SaveDraft(ctx, name, source, p.ID)
	if err != nil {
		return err
	}
	spec, _ := h.kind.Parse(source)
	auth.Record(ctx, p, h.kind.Action(OpDraftSave), h.target(name, spec), map[string]any{"created": created, "applied": true})

	return nil
}

// errors are what a source's checks find wrong, as "<path>: <message>".
func (h documents[S]) errors(ctx context.Context, db DB, source string) ([]string, error) {
	spec, issues := h.kind.Parse(source)
	if !HasErrors(issues) && h.kind.Check != nil {
		more, err := h.kind.Check(ctx, db, spec)
		if err != nil {
			return nil, err
		}
		issues = append(issues, more...)
	}
	var errs []string
	for _, issue := range issues {
		if issue.Severity == SeverityError {
			errs = append(errs, issue.Path+": "+issue.Message)
		}
	}

	return errs, nil
}

func (h documents[S]) publishedSources(ctx context.Context, db DB) (map[string]string, error) {
	sources, err := NewStore(db, h.kind.Name).PublishedSources(ctx)
	if err != nil {
		return nil, err
	}
	p, _ := auth.FromContext(ctx)
	if h.kind.Readable != nil && !p.Can(auth.RoleBuilder) {
		for name, source := range sources {
			spec, issues := h.kind.Parse(source)
			if HasErrors(issues) || !h.kind.Readable(spec, p) {
				delete(sources, name)
			}
		}
	}
	return sources, nil
}

func (h documents[S]) draftSource(ctx context.Context, db DB, name string) (string, error) {
	record, err := NewStore(db, h.kind.Name).Get(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return "", httpx.NotFound("no such " + h.kind.Name + " " + name)
	}
	if err != nil {
		return "", err
	}
	if !record.HasDraft() {
		return "", httpx.Conflict(name + " has no draft to publish")
	}

	return record.DraftSource, nil
}

func (h documents[S]) versions(ctx *gofr.Context) (any, error) {
	return h.Versions(ctx, ctx.PathParam("identifier"))
}

// Versions lists a document's published versions.
func (h documents[S]) Versions(ctx *gofr.Context, identifier string) ([]Version, error) {
	if _, err := auth.Require(ctx, auth.RoleMember); err != nil {
		return nil, err
	}
	record, err := h.load(ctx, identifier)
	if err != nil {
		return nil, err
	}

	return h.store(ctx).Versions(ctx, record.Identifier)
}

func (h documents[S]) version(ctx *gofr.Context) (any, error) {
	n, err := strconv.Atoi(ctx.PathParam("version"))
	if err != nil {
		return nil, httpx.NotFound("no such version")
	}

	return httpx.Result(h.Version(ctx, ctx.PathParam("identifier"), n))
}

// Version reads a numbered version's exact source.
func (h documents[S]) Version(ctx *gofr.Context, identifier string, n int) (Version, error) {
	if _, err := auth.Require(ctx, auth.RoleMember); err != nil {
		return Version{}, err
	}
	record, err := h.load(ctx, identifier)
	if err != nil {
		return Version{}, err
	}
	if n < 1 {
		return Version{}, httpx.NotFound("no such version")
	}

	v, err := h.store(ctx).Version(ctx, record.Identifier, n)
	if errors.Is(err, ErrNotFound) {
		return Version{}, httpx.NotFound("no such version")
	}

	if err == nil && h.kind.Readable != nil {
		p, _ := auth.FromContext(ctx)
		spec, issues := h.kind.Parse(v.Source)
		if !p.Can(auth.RoleBuilder) && (HasErrors(issues) || !h.kind.Readable(spec, p)) {
			return Version{}, httpx.NotFound("no such " + h.kind.Name)
		}
	}
	return v, err
}

func (h documents[S]) export(ctx *gofr.Context) (any, error) {
	source, err := h.Export(ctx, ctx.PathParam("identifier"), ctx.Param("draft") == "true")
	if err != nil {
		return nil, err
	}

	return response.File{Content: []byte(source), ContentType: "application/yaml"}, nil
}

// Export returns the published YAML as written, or the draft.
func (h documents[S]) Export(ctx *gofr.Context, identifier string, draft bool) (string, error) {
	if _, err := auth.Require(ctx, auth.RoleMember); err != nil {
		return "", err
	}
	record, err := h.load(ctx, identifier)
	if err != nil {
		return "", err
	}

	source := record.PublishedSource
	if draft {
		p, _ := auth.FromContext(ctx)
		if h.kind.Readable != nil && !p.Can(auth.RoleBuilder) {
			return "", httpx.NotFound("no such " + h.kind.Name)
		}
		source = record.DraftSource
	}
	if source == "" {
		return "", httpx.NotFound("there is nothing to export yet")
	}

	return source, nil
}

func (h documents[S]) remove(ctx *gofr.Context) (any, error) {
	return nil, h.Delete(ctx, ctx.PathParam("identifier"), ctx.Param("confirm"))
}

// Delete deletes a document. The caller confirms by repeating its
// identifier.
func (h documents[S]) Delete(ctx *gofr.Context, identifier, confirm string) error {
	p, err := auth.Require(ctx, auth.RoleBuilder)
	if err != nil {
		return err
	}
	record, err := h.load(ctx, identifier)
	if err != nil {
		return err
	}
	if confirm != record.Identifier {
		return httpx.BadRequest("confirm the deletion by passing the " + h.kind.Name + "'s identifier as confirm")
	}
	if h.kind.Deletable != nil {
		if err := h.kind.Deletable(ctx, ctx.SQL, record.Identifier); err != nil {
			return err
		}
	}
	deleted := func() {}
	if h.kind.Deleting != nil {
		if deleted, err = h.kind.Deleting(ctx, record.Identifier); err != nil {
			return err
		}
	}

	if err := h.store(ctx).Delete(ctx, record.Identifier); err != nil {
		return err
	}
	auth.Record(ctx, p, h.kind.Action(OpDelete), h.target(record.Identifier, h.current(record)), nil)
	deleted()

	return nil
}

func (h documents[S]) load(ctx *gofr.Context, identifier string) (Record, error) {
	if !ValidIdentifier(identifier) {
		return Record{}, httpx.NotFound("no such " + h.kind.Name)
	}
	record, err := h.store(ctx).Get(ctx, identifier)
	if errors.Is(err, ErrNotFound) {
		return Record{}, httpx.NotFound("no such " + h.kind.Name)
	}

	if err == nil && !h.canRead(ctx, record) {
		return Record{}, httpx.NotFound("no such " + h.kind.Name)
	}
	return record, err
}

func (h documents[S]) canRead(ctx context.Context, record Record) bool {
	if h.kind.Readable == nil {
		return true
	}
	p, _ := auth.FromContext(ctx)
	if p.Can(auth.RoleBuilder) {
		return true
	}
	if !record.Published() {
		return false
	}
	spec, issues := h.kind.Parse(record.PublishedSource)
	return !HasErrors(issues) && h.kind.Readable(spec, p)
}

// invalid turns errors among issues into a 422 naming the first few.
func (h documents[S]) invalid(issues []Issue) error {
	var messages []string
	for _, issue := range issues {
		if issue.Severity != SeverityError {
			continue
		}
		message := issue.Message
		if issue.Line > 0 {
			message = fmt.Sprintf("line %d: %s", issue.Line, message)
		}
		messages = append(messages, message)
	}
	if len(messages) == 0 {
		return nil
	}
	if len(messages) > 3 {
		messages = append(messages[:3], fmt.Sprintf("and %d more", len(messages)-3))
	}

	return httpx.Unprocessable("the " + h.kind.Name + " isn't valid: " + strings.Join(messages, "; "))
}

func (h documents[S]) target(identifier string, spec S) audit.Target {
	title := spec.Meta().Title
	if title == "" {
		title = identifier
	}

	return audit.Target{Type: h.kind.Name, ID: identifier, Label: title}
}

func orEmpty(issues []Issue) []Issue {
	if issues == nil {
		return []Issue{}
	}

	return issues
}
