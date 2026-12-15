# Design dashboards

A dashboard answers one question on one screen, and every number on it leads to the entities behind it. Build the smallest page that answers the brief. The same method covers a blueprint's catalog and entity tabs. Fields, links, inputs and widths are in `get_document_schema` for dashboards and `get_guide(topic)` with `dashboards`. To review a dashboard, run the same steps against it.

## 1. Brief first

Agree the brief with the builder, then put it as a comment at the top of the YAML. The portal keeps comments, so the next builder sees why the page exists. If nobody can fill it in, build nothing.

```yaml
# Audience:   Team leads
# When:       Start of each week
# Question:   Which repositories are failing CI, and is that getting better?
# Decision:   Which repositories each team fixes this week
# Next step:  Open the failing set from a stat; work down the table
# Population: Active repositories with CI
kind: Dashboard
metadata:
  identifier: ci-health
  title: CI Health
  description: Which active repositories fail CI, and whether that's improving.
spec:
  inputs:
    team:
      title: Team
      type: relation
      relation: team
      multiple: true
  queries:
    withCI:
      blueprint: repository
      filter:
        and:
          - {property: ci, op: exists}
          - {property: lastActivityAt, op: within, value: 90d}
          - {property: owner, op: in, values: $input.team}
    failing:
      blueprint: repository
      filter:
        and:
          - {property: ci, op: eq, value: failed}
          - {property: lastActivityAt, op: within, value: 90d}
          - {property: owner, op: in, values: $input.team}
    runs:
      blueprint: pipeline
      filter: {property: repository.owner, op: in, values: $input.team}
  widgets:
    passing:
      type: stat
      title: CI Passing
      description: Default branch's latest pipeline passed. Active repositories with CI.
      value: {query: withCI, share: {property: ci, op: eq, value: success}}
      link: {query: withCI, filter: {not: {property: ci, op: eq, value: success}}}
    failedRuns:
      type: trend
      title: Failed Pipelines per Day
      description: Last 30 days.
      query: runs
      date: triggeredAt
      measure: {filter: {property: status, op: eq, value: failed}}
      link: {query: runs, filter: {property: status, op: eq, value: failed}, group: true}
      width: 9
    readiness:
      type: scorecard
      title: Readiness
      scorecard: readiness
      query: withCI
      link: {path: "/catalog/repository?view=scorecard-readiness"}
      width: 12
    worst:
      type: table
      title: Failing CI
      description: Longest without activity first.
      query: failing
      columns:
        - path: owner
        - path: lastActivityAt
      sort: lastActivityAt
      limit: 15
      link: {query: failing}
```

Audience is a role, never "everyone". Decision is what changes after looking; if nothing does, write a report instead. Population is a filter: every share is over it. Home doesn't show `metadata.description`; builders and `get_dashboard` read it, so what viewers must know goes in widget titles, descriptions or a markdown line.

## 2. Pick the reader, then the place

- **Someone who checks now and then to steer**: a few shares, the tier spread, where the gaps are. Each number links to a page that explains it.
- **Someone who acts on it**: a breakdown and a short work list, worst first.
- **One team looking at its own things**: a tab on the team blueprint's entity page, filtered to the entity, never a dashboard copied per team.

Then place it, taking the first that fits: a team view is an entity tab; the same question and cadence as a dashboard the reader already opens is a section there (a markdown heading and two to four widgets, at most three sections a page); detail needed only when a number looks bad is a detail dashboard linked from that number; 4 widgets or fewer is a section on the dashboard that reader opens most, and if they have none, ask the builder whether it's worth a page yet; anything else is its own dashboard. Group Home by responsibility, such as "CI health", never by data source; each group opens on an overview linking to its detail dashboards.

## 3. Test every candidate number

List the numbers the question could use, with the property behind each (`get_catalog`). Keep one only if it passes:

- **Decision**: would the reader act differently if it doubled? "Total repositories" fails.
- **Variance**: does it differ across teams or time? A share at 100% everywhere fails.
- **Duplication**: a count beside its own share fails one of the two.
- **Base**: is the denominator the entities the rule applies to? "CI passing" over all repositories counts those without CI as failing; over `withCI` it doesn't.
- **Window**: a running total only grows. "Failed pipelines, last 30 days" passes; "failed pipelines ever" fails.
- **Exception**: show or link the side that needs work: "12 failing", not "188 passing".
- **Depth**: per-check rates belong on the scorecard; per-entity values on an entity tab.

Prefer shares to counts, so teams of different sizes compare on one scale. Compare a team's delivery numbers, such as deploy frequency, with its own past, never in a ranking of teams: a ranking becomes a target and gets gamed. Grouping by team is fine for standards, where a lagging team has a gap to fix.

## 4. Shape and budget

Headline stats first, most important top left; then the breakdown; then the work list, one table per list of things to act on. Each budget is a default with a reason; exceed one only when the brief needs it, and say why.

- **About 12 widgets, split past 20**: it must be read at a glance, on one or two screens.
- **At most 4 headline stats**: with more, nothing is the headline.
- **At most 4 inputs**: each one multiplies the views to check and explain.
- **Tables: 1 or 2, 15 rows or fewer, worst first**: a work list, not an export; link the full list.
- **Description: 2 sentences, under 250 characters**: a summary, not the method.

Pick widgets by question: one number, a stat; tier spread, a scorecard widget, never its checks rebuilt as stats; a status or few groups, a split or donut; many groups or a measure per group, a bar; a value per day, a trend; what to act on, a table; which group lags on which standard, a matrix. Use an input, not one widget per team or cluster; an input narrows only the queries that compare with it, as every query above does.

## 5. Link every number to its entities

- A share opens the entities that didn't pass: its query, narrowed by the share's condition negated, as CI Passing above does.
- Bars, donuts, splits and trends open each group's or day's entities only with a query link set to `group: true`, as the trend above has.
- A scorecard widget links only when given one: a path link to its results on the blueprint's catalog page, as above.
- A table links its full list; each row opens the entity, or its row link.
- A matrix takes no link: its rows and cells open their own entities. To reach a work list from it, put a linked table beside it.

## 6. Write and check

Titles are short Title Case nouns with no units or "%"; descriptions are one plain sentence, plus the window or an unusual base; hyphens, not dashes; one icon and colour per concept. Name queries after populations and reuse them.

Then `validate_document`, `save_draft` and `preview_dashboard`, with inputs set too. Count against the budget, and check that every widget that takes a link has one. Five-second test: does the headline row answer the question? Click test: does the worst number open a list you could start on? Hand back the brief, the numbers kept and cut with reasons, a row sketch, the YAML, and any portal gap you hit.
