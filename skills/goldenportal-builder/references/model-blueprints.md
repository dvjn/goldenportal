# Model blueprints

A blueprint is schema plus vocabulary: people read its titles and descriptions in the catalog, and agents reason from them. Look first with `list_blueprints`, `get_catalog` and `get_blueprint_usage`.

## One blueprint per real thing, described

Model the core first, such as team, repository and service, and relate other data to it. Describe the blueprint and every property: what it means, where it comes from, and what each fixed value means. Title relations by what they mean. Use the type that fits: numbers for counts, date-times for times, URIs for links, a relation for another entity. Close a property to an enum only when the system documents the set as closed: a value outside it makes the sync skip the whole entity.

```yaml
kind: Blueprint
metadata:
  identifier: repository
  title: Repository
  description: A Git repository, one per GitLab project, synced every 15 minutes.
spec:
  properties:
    owner:
      title: Owning Team
      description: The team whose group holds the project.
      relation: team
    ci:
      title: CI
      description: Status of the default branch's latest pipeline; empty when it has no CI.
      type: string
    lastActivityAt:
      title: Last Activity
      description: When anything last happened in the project.
      type: string
      format: date-time
```

## Extend before adding

Another view of the same resource is a property, or a query on a dashboard, on the existing blueprint.

- Before: a second blueprint `active-repository` sourced from the same projects resource, filtered to recent activity.
- After: a query on repository, filtered on `lastActivityAt` within 90 days.

Add a property only for a scorecard, dashboard, filter or page that reads it, and name the reader.

## Short source jq, shared derivations

Source jq reads a field, renames it or converts a unit. Past about 500 characters, an expression is a connector field or a computed property waiting to happen. A value two readers need is one computed property they both read.

```yaml
# fragment: before, the same test repeated in a scorecard check, a dashboard filter and a column
filter: {property: ci, op: in, values: [failed, canceled]}
# after: one computed property on the blueprint, read by name everywhere
properties:
  ciBroken:
    title: CI Broken
    description: The latest default-branch pipeline failed or was canceled.
    type: boolean
    compute: .ci == "failed" or .ci == "canceled"
```

Lookup data stays in its source system. Never hard-code lists of teams or projects in jq; read them from a relation, the identity provider, or a property the system already has.

```yaml
# fragment: before, a team map that goes stale the day a team is added
owner: '{"payments": "team-a", "search": "team-b"}[.namespace.path]'
# after: the group path is the team's identifier
owner: .namespace.path
```

## Retention on event blueprints

A blueprint that grows with every sync, such as pipelines or deployments, keeps rows only as long as someone reads them. Its sources use upsert mode. `get_guide(topic)` with `syncing` covers the rules.

```yaml
# fragment: on the pipeline blueprint, kept 30 days, or 90 on main
retention:
  by: triggeredAt
  keep: 30d
  rules:
    - filter: {property: ref, op: eq, value: main}
      keep: 90d
sources:
  - connection: gitlab
    resource: pipelines
    mode: upsert
```

After publishing, `get_blueprint_usage` lists properties empty on every entity, and `get_entity` on a few shows whether values read as their descriptions promise.
