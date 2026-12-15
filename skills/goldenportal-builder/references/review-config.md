# Review configuration

An audit of what a portal has, against the other references, ending in a ranked list of fixes. A review changes nothing; each fix goes through the build loop afterwards, with the builder's yes. Scope it to what the builder asked: one document, a kind, or everything.

## 1. Gather

- `export_documents` for every published document; `list_documents` per kind for unpublished drafts.
- `list_blueprints` for entity counts; `get_blueprint_usage` per blueprint for sources, writers, properties left empty, and the documents that reference it.
- `list_sync_runs` per connection for failed runs and item errors.
- `get_scorecard` per scorecard for pass, fail and skip counts per check.
- `get_dashboard` per dashboard for what members see, and widgets that fail to load.

No tool lists who reads a property. Search the `export_documents` output for its name in scorecards, dashboards, other blueprints and actions.

## 2. Check against the references

Apply every rule of each reference to every document of its kind. Common findings:

- **Connections**: an HTTP connection that trips a stop rule; two connections to one system; failing syncs.
- **Blueprints**: two blueprints from one resource; missing descriptions; relations titled by target; times stored as plain text; long or repeated jq; hard-coded lists; properties empty on every entity or read by nothing; event blueprints without retention.
- **Scorecards**: checks without a fix; rates scored as checks; checks most entities fail; checks that fail where they should skip.
- **Dashboards**: no brief comment; over budget; numbers without links; share links that open everything; shares over the wrong base; queries that ignore an input; scorecard checks rebuilt as stats; one copy per team; a dashboard of 4 widgets or fewer that belongs as a section.

## 3. Rank and report

Rank biggest first: by how many people or entities a finding misleads or blocks, and how much configuration fixing it removes. Group repeats into one finding. Give each the document and path, why it matters in one line, and a fix specific enough to build.

> 1. **Dashboard ci-health, widget passing**: shares over all repositories, so those without CI count as failing; the headline reads 61% where it's 84%. Fix: base it on a `withCI` query.
> 2. **Blueprint repository**: 9 of 14 properties have no description, so agents and readers guess what CI means. Fix: add the descriptions listed below.
> 3. **Connection deploy-tool**: 23 HTTP resources that differ only by project ID. Fix: the connector-support request below, then delete the connection.

End with the order to fix them in, noting dependencies, such as a property before the dashboard that reads it, and offer to make the first fix.
