# Blueprints

A blueprint is a kind of entity, such as repository or team: the properties each entity has, and the sources that fill them.

## Properties

```yaml
properties:
  ci:  # stored: a source writes it
    title: CI
    type: string
  owner:  # relation: another blueprint's entities
    relation: team
  team:  # lookup: read through relations
    lookup: owner.title
  stale:  # computed: jq over the entity
    type: boolean
    compute: .ci == null
  releases:  # rollup: worked out from related entities
    rollup:
      query:
        blueprint: release
        filter: {property: project, op: eq, value: $entity}
  readiness:  # scorecard: the tier reached
    type: scorecard
    scorecard: readiness
```

- Types: `string`, `number`, `integer`, `boolean`, `array`, `object`.
- A string's `format`: `date`, `date-time`, `uri`, `email`, `markdown`.
- `many: true` makes a relation hold several entities.
- `display` sets how a property shows everywhere, such as `{as: badge, colors: {failed: red}}`.
- Every entity also has `identifier` and `title`.
- Computed properties see the entity flat: `.owner`, not `.properties.owner`.
- A computed property can read another by name, such as `.topicCount > 0`; it's worked out after the ones it names. They can't read each other in a loop.
- A computed property worked out as each entity is written sees the entity's stored properties and relations, `identifier`, `title` and `blueprint`, and the computed properties it names. It doesn't see those it doesn't name, so one reading its input as a whole, as `keys` does, gives the same value whatever order the properties are written in.
- A computed property is worked out as each entity is written, unless it reads a rollup or lookup, directly or through another computed property; see [Computed Properties Reading Rollups and Lookups](#computed-properties-reading-rollups-and-lookups).

## Rollups

A rollup sums up related entities and stores the result on each entity, such as a repository's latest release or a team's production deploys. Checks, columns and filters read it like any stored property.

```yaml
properties:
  latestReleaseAt:
    title: Latest Release
    rollup:
      query:
        blueprint: release
        filter:
          and:
            - {property: project, op: eq, value: $entity}
            - {property: upcoming, op: ne, value: true}
      max: releasedAt
  latestReleaseShipsArtifact:
    rollup:
      query:
        blueprint: release
        filter: {property: project, op: eq, value: $entity}
      latest: shipsArtifact
      by: releasedAt
```

- `query` picks the entities: a `blueprint` and a `filter`. `$entity` is the entity the value is for, and `$entity.<property>` one of its properties.
- A condition compares with `$entity` using `eq`, `ne`, `gt`, `gte`, `lt` or `lte`, and only a property holding one value, not a list, many-relation or object, as `$entity.<property>`.
- Without an op it counts them. Otherwise it takes one of `distinct`, `sum`, `avg`, `min`, `max`, `p50`, `p90`, `p95`, `p99` or `share`, as a [stat's value](dashboards.md) does.
- `latest` takes a value from the latest entity, the one with the greatest `by`. Entities without a `by` come last; ties go to the highest identifier.
- `type` is optional. `count` and `distinct` give an integer, the other ops a number, and `min`, `max` and `latest` the type of the value they read. The min or max of a date is a date.
- With nothing to sum up, `count` and `distinct` store 0, and the other ops store nothing.
- A rollup whose query stops fitting, such as when the blueprint it reads drops a property it uses, stores nothing until you fix it; the blueprint's other rollups carry on.
- Rollups refresh after each sync, push or action that changes what they read, after retention deletes it, and every hour (the `ROLLUP_REFRESH_SCHEDULE` setting). A change whose refresh is lost, as in a restart, shows within the hour.
- A new rollup fills in shortly after you publish it; checks on it may read empty until then.
- A query that relates entities to `$entity` through a relation, such as `{property: project, op: eq, value: $entity}` with or without other conditions, is the fastest to refresh. Queries through a hop (`project.owner`), comparisons with `$entity.<property>` and shares of scorecard tiers are worked out entity by entity, so they take longer on large blueprints.
- `within` keeps recent entities, such as `{property: finishedAt, op: within, value: 30d}`; the hourly refresh moves the window on. To check how recent something is, store the date with `max` and compare it in the check.
- A rollup can't compare with `$me`, `$input` or `$today`, nor with another rollup through `$entity`. Rollups can read other blueprints' rollups and scorecard tiers, but not in a loop.

### Computed Properties Reading Rollups and Lookups

A computed property that reads a rollup or lookup, or a computed property that does, is worked out after each sync, once the rollups are:

```yaml
properties:
  ownerChannel:
    lookup: owner.slackChannel
  releaseState:
    type: string
    compute: 'if .latestReleaseAt == null then "never" elif .latestReleaseShipsArtifact then "ships" else "no-artifact" end'
  reachable:
    type: boolean
    compute: .ownerChannel != null
```

- It sees what one worked out as it's written sees, and also every rollup, every computed property worked out as it's written, and the lookups and other computed properties worked out after each sync that it names.
- The blueprint's page shows **Worked out after each sync** beside its source. Publishing says when one moves between being worked out as it's written and after each sync.
- It refreshes with the rollups: after a change to the entity, to what a rollup it reads sums up, or to an entity a lookup it reads goes through.
- Read each property by its name, such as `.ownerChannel`, `.["ownerChannel"]` or `. as {ownerChannel: $c}`. A name only a string holds, such as `"ownerChannel"`, or one built as jq runs, such as `.["owner" + "Channel"]`, doesn't count: a computed property reading rollups or lookups only that way is worked out as it's written, where they read empty.
- Checks, columns and filters read it like any stored property. Retention rules and `$entity` in a rollup's query can't use it.

## Sources

```yaml
sources:
  - connection: gitlab
    resource: projects
    filter: .marked_for_deletion_on == null
    entity:
      identifier: .path_with_namespace
      title: .name
      properties:
        owner: .namespace.path  # a relation takes identifiers
        ci: ._latestPipeline.status
```

- Each source reads one resource of one connection. Each value is a jq expression over one object of it; see [Writing jq](#writing-jq).
- Each object carries the resource's fields, such as `.web_url` on a GitLab project. Fields starting with `_` are extras the connector looks up for you, such as `._latestPipeline`. [Connectors](connectors/README.md) lists them.
- `filter` keeps the objects it's true for. It never stops a deletion.
- `entity.identifier` is required. `entity.title` defaults to it.
- `entity.properties` fills stored properties and relations. No result leaves a property empty.
- A stored property that no entity has a value for is marked **Empty on Every Entity** under the source. An empty list counts as no value, while an empty string or object counts as one. This happens when its expression reads a field the objects lack, or a list that is always empty. A value from any writer clears it. Syncs check after each run, pushes at most every 15 minutes, and marks are checked again hourly.

## Writing jq

Source values, source filters and computed properties are written in [jq](https://jqlang.org/manual/), a small language for picking and shaping JSON. A few patterns cover most needs:

- Only the first result counts: wrap a stream in `[ ]` to keep all of it.
- Quote what YAML would read as a list or mapping: `'[.labels[].name]'`.
- Fall back with `//`: `.name // .tag_name`.
- Combine fields: `._project + "!" + (.iid | tostring)`.
- Slugify: `.name | ascii_downcase | gsub("[^a-z0-9]+"; "-")`.

## Modes

- `reconcile`, the default: complete syncs delete entities the resource no longer has.
- `upsert`: deletes only what objects mark deleted; otherwise rows go by retention.
- A blueprint's sources from one connection share a mode. With `retention`, all must be `upsert`.
