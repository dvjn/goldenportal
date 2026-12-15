# Design scorecards

A scorecard defines "good" for one kind of entity and tells each owner what to do next. Look first: `list_documents` for scorecards and `get_scorecard` on those over the same blueprint, and add to one on the same theme before starting another. `get_catalog` shows the properties checks can read.

## Pass or fail about one entity, with a fix

Each check is a standard one owner can meet, titled as the standard, with a fix naming the setting, file or step. Order tiers by what to do first: the lowest holds the non-negotiables. Scope a check to the entities it applies to, so the rest skip it rather than fail.

```yaml
kind: Scorecard
metadata:
  identifier: readiness
  title: Readiness
  description: What every active repository needs before a service relies on it.
spec:
  blueprint: repository
  tiers:
    - name: bronze
      title: Bronze
      criteria:
        hasOwner:
          title: Has an Owner
          check: {property: owner, op: exists}
          fix: Move the project into its team's group.
        ciPasses:
          title: CI Passes
          when: {property: ci, op: exists}
          check: {property: ci, op: eq, value: success}
          fix: Fix the failing job on the default branch.
    - name: silver
      title: Silver
      criteria:
        active:
          title: Active in the Last 90 Days
          check: {property: lastActivityAt, op: within, value: 90d}
          fix: Archive the project if nobody works on it.
```

Logic a filter can't express goes in a computed property the check reads; values from related entities go in a rollup. A check that waits for a property not there yet can be marked pending until it is.

## Rates and trends belong on dashboards

A check is about one entity now. A rate over time describes a group.

- Before: a check "Pipeline failure rate under 10% over 30 days".
- After: a dashboard bar of failure share per repository over the last 30 days, and, if a standard is needed, a check on one entity's state: "CI Passes".

Leave out a check nobody can pass yet, such as one needing a tool that doesn't exist; add it when it does. A dated push is an initiative, a scorecard plus a date and owners to remind; the scorecard itself stays timeless.

## Read the results

Results arrive shortly after publishing: `get_scorecard` says while it's still evaluating, and `evaluate_scorecard` runs one now.

- **Most entities fail a check**: a process or tooling gap, not discipline. Suggest the template or default that fixes it for everyone. "CI Passes fails on 70%: the shared CI template has a broken job."
- **Every entity passes**: it says nothing today. Keep it only if slipping back would matter.
- **Most entities skip**: the scope is too narrow, or the property is often empty.

Show the result on the entity page, and as a scorecard widget on the dashboard of those who push for it (design-dashboards.md).
