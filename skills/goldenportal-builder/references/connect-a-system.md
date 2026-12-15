# Connect a system

Aim for the fewest connections, each read by an official connector, with sources that only rename and reshape what the connector gives.

## Reuse the connection that reads the system

`list_documents` for connections, then `get_document` on any that point at the same system. Add a resource or a source to it rather than a second connection.

- Before: an HTTP connection, gitlab-pipelines, calling the GitLab API while the gitlab connection exists.
- After: a source on the pipeline blueprint reading the gitlab connection's pipelines resource.

## Official connector first

`list_connectors` gives the connector types and the resources each reads; `get_guide(topic)` with `connectors/<type>` explains one. Use them in this order:

1. An official connector for the system.
2. A connector-support request (below), when it lacks a resource or field.
3. An HTTP pull from a stable API no connector covers, as a stopgap; its description names the request it stands in for.
4. An HTTP push, when the system already sends events after each change.

```yaml
kind: Connection
metadata:
  identifier: gitlab
  title: GitLab
  description: Projects, pipelines and members from GitLab.
spec:
  connector:
    type: gitlab
    config:
      url: https://gitlab.example.com
      token:
        env: GP_SECRET_GITLAB_TOKEN
      groups:
        - example
  sync:
    interval: 15m
```

Secrets come from the portal's environment, as the token above. Tell the builder the variable and what it must hold, such as the token's scopes; never ask for the value.

## Long HTTP config means a missing connector

Stop and draft a connector-support request when an HTTP connection would:

- call an API an official connector already reads;
- repeat a resource that differs only by a project, branch or cluster, more than about 5 times;
- hard-code IDs or paths, so each new project needs a config change;
- carry a GraphQL query in a URL, or define its own jq functions;
- re-read everything on every sync because the API can't say what changed.

```yaml
# fragment: before, one resource per project, edited for every new one
resources:
  project101Deploys:
    url: https://deploy.example.com/api/projects/101/deploys
  project102Deploys:
    url: https://deploy.example.com/api/projects/102/deploys
```

After: one request for a deploys resource in the connector, selected by group.

## Read what a sync brings, then write jq

1. Read the connector's guide for the fields it adds to each object. They hold what you'd otherwise parse: a GitLab project carries its CI config already linted into jobs with names and stages, so read that and never re-parse CI files in jq.
2. Start with a thin source: identifier, title, and the properties you're surest of.
3. After publishing, `sync_connection`, then `list_sync_runs` until the run has finished, and read its item errors.
4. Look at what arrived with `get_catalog` and `get_entity`. `get_blueprint_usage` lists source properties that came out empty on every entity, usually a field the objects lack.
5. Add the rest a few properties at a time.

```yaml
# fragment: a thin first source on the repository blueprint
sources:
  - connection: gitlab
    resource: projects
    entity:
      identifier: .path_with_namespace
      title: .name
      properties:
        ci: ._latestPipeline.status
```

## A connector-support request

Give it to the builder in your reply; filing it is theirs.

- The system, and the connector that should read it.
- The resource and fields, with the API endpoint that has them.
- How items are selected, such as by group or a list in the connection.
- How often the data changes, and whether webhooks or change queries exist.
- The HTTP connection it replaces, and what reads it.

> Deploy tool: add a deploys resource with service, environment, status and finishedAt, from `GET /api/projects/{id}/deploys?since=`, for every project in the connection's groups. Changes hourly; the API can list what changed since a time. Replaces the `deploy-tool` HTTP connection; the deployment blueprint reads it.
