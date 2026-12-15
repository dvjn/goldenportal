---
name: goldenportal-builder
description: Method for building and reviewing Golden Portal configuration through its builder MCP server, deciding what to build and how to build it well. Use when connecting a system, modelling blueprints, writing scorecards or dashboards, reviewing or cleaning up a portal's configuration, or when someone asks what to build in Golden Portal to see, track or enforce something.
---

# Golden Portal builder

This skill is the method: what to build, and how to judge it. The portal's builder MCP server holds the facts: every field, allowed value, connector resource and existing document. Ask the server for facts every time; they change with the portal's version, and this skill doesn't repeat them.

## First, check the connection

The builder MCP server is at `<portal URL>/api/mcp/builder`, and only builders can connect.

- Look for its tools: `list_documents` and `get_document_schema` to read, `validate_document` and `save_draft` to write. The server offers write tools only when the sign-in granted author access.
- No tools: ask the builder to add it as a remote MCP server in their agent's settings: streamable HTTP at `<portal URL>/api/mcp/builder`, signing in through the browser with OAuth. In Claude Code, for example: `claude mcp add --transport http goldenportal-builder <portal URL>/api/mcp/builder`. Stop until it's connected.
- Read tools but no write tools: ask the builder to sign in again and grant author access. You can review, but don't write.
- Refused as a member: the builder needs the builder role in the portal. Stop.

## How the portal fits together

- Connections read systems through connectors; each connector reads resources.
- Blueprints are kinds of entity. Their sources map a connection's resources into entities with short jq.
- Scorecards grade one blueprint's entities in tiers of pass/fail checks.
- Dashboards are Home tabs of widgets over queries; a blueprint's catalog and entity pages take the same widgets as tabs.
- Actions and workflows run steps for people, from the Self-Service catalog.
- Each of these is a YAML document: kind, metadata, spec. Drafts are validated, previewed and then published as numbered versions.

For how a feature works, call `get_guide(topic)` with the builder docs page, such as `dashboards`, `blueprints`, `scorecards`, `syncing` or `connectors/gitlab`. For a kind's fields, call `get_document_schema`. If `get_guide` isn't offered, the schema's descriptions and examples are the reference.

## The build loop

1. **Look first.** `search`, `list_documents` and `get_document` for what exists; `list_blueprints` and `get_catalog` for what the catalog holds; `get_blueprint_usage` for what depends on a blueprint. Reuse and extend before adding.
2. **Agree the intent.** Say in two or three lines what you'll build, for whom and why, and what you'll change that exists. Use "What to build" below. Wait for the builder's yes.
3. **Write.** Read the kind's schema with `get_document_schema` first. Follow the reference for the task.
4. **Validate.** `validate_document`, and fix every error. Warnings about dependencies not yet published are expected when you publish several documents together.
5. **Save and preview.** `save_draft`, then `preview_impact`. For several documents, `apply_documents` checks them as a set, and saves them together only when called with dryRun false.
6. **Show the builder** the YAML and the impact: entities affected, breaking changes, what members will see differently.
7. **Publish only on the builder's yes**, with `publish_document` or `publish_documents`.
8. **Check it as members see it.** `get_catalog` and `get_entity` for entities, `get_scorecard` for results, `get_dashboard` for a published dashboard, `list_sync_runs` for syncs. A result that looks wrong goes back to step 3.

## Route to the reference for the task

- Connecting a system, or adding a resource to a connection: [connect-a-system.md](references/connect-a-system.md).
- Adding or changing a blueprint, its properties or its sources: [model-blueprints.md](references/model-blueprints.md).
- Writing or changing a scorecard: [design-scorecards.md](references/design-scorecards.md).
- Building or changing a dashboard or an entity tab: [design-dashboards.md](references/design-dashboards.md).
- Auditing what's there, or "clean this up": [review-config.md](references/review-config.md).

Read the whole reference before you write. A task that spans several, such as a new system all the way to a dashboard, reads each in turn: connection, blueprints, scorecard, dashboard.

## What to build

Match the need to the smallest thing that meets it:

- **One entity must meet a standard, and its owner fixes it**: a scorecard check. "Every repository has an owner."
- **One team needs a view of its own things**: a tab on the team blueprint's entity page, filtered to the entity. "Our repositories failing CI."
- **People check a rate, trend or backlog now and then to steer**: a Home dashboard. "Share of repositories passing CI, by team, this month."
- **They already have a dashboard, and this is one more thing they check**: a section in it.
- **Someone needs a list to work through**: a filtered catalog page, which is a link to share rather than a document, or a table on a page they already open. "Repositories with no owner."
- **Someone must act within minutes when a value crosses a line**: an alert in the monitoring system, not a portal page. Say so.
- **A one-off question, or a finding that needs explaining**: a written report in your reply. Read the numbers with `get_catalog` and `get_scorecard`, and build nothing.

When nobody can name who would open it and what they'd do next, build nothing and say why.

## Never

- Put a secret value in YAML. Secrets come from the portal's environment as `{env: GP_SECRET_*}`; tell the builder which variable to set.
- Publish without the builder's yes to the YAML and impact you showed.
- Acknowledge breaking changes on the builder's behalf. Show them, and set the acknowledgement only when the builder says to.
- Invent a blueprint, property, connector, resource or field the server didn't show you. When something is missing, say what and propose how to add it.
