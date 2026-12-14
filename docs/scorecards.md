# Scorecards

A scorecard rates one blueprint's entities on a ladder of tiers. Readiness might ask bronze repositories to have an owner, silver ones to pass CI, and gold ones to be active lately. Others might cover security (no critical vulnerabilities, scanning on) or operations (an on-call team, a runbook).

## Writing One

```yaml
kind: Scorecard
metadata:
  identifier: readiness
  title: Readiness
spec:
  blueprint: repository
  filter:
    not:
      property: topics
      op: contains
      value: experimental
  tiers:
    - name: bronze
      title: Bronze
      color: orange
      criteria:
        hasOwner:
          title: Has an Owner
          check:
            property: owner
            op: exists
          fix: Move the project into its team's subgroup.
    - name: silver
      criteria:
        ciPasses:
          when:
            property: ci
            op: exists
          check:
            property: ci
            op: eq
            value: success
```

- **Blueprints › (blueprint) › Scorecards › New Scorecard**.
- `spec.filter` scores only the entities that match. It can't use `$me`, as there's no viewer.
- Tiers go lowest first. An entity reaches a tier by passing its checks and every lower tier's.
- Check identifiers are unique across all tiers.
- `check` is a filter: entities it matches pass. [Dashboards](dashboards.md#filters) lists the operators.
- `when` limits a check to the entities it matches; the rest skip it.
- `pending: true` marks a check that waits for data, such as a property a later feature adds. It isn't run, and it counts for no tier and against none. The entity's page shows it as Waiting for Data. Remove the line when the data is there.
- A pending check's `when` still applies: entities it doesn't match skip the check. While the `when` names a property the blueprint doesn't have yet, the check waits for every entity.
- A tier with pending checks is reached only when at least one of its checks passed, so a tier never shows on checks that didn't run. A tier with only skipped checks is reached as before.
- `fix` shows beside a failing check on the entity's page.
- Logic a filter can't express goes in a computed property on the blueprint, which a check then reads.
- What depends on other entities, such as a repository's latest release, goes in a [rollup](blueprints.md#rollups), which a check then reads:

  ```yaml
  spec:
    blueprint: repository
    tiers:
      - name: bronze
        criteria:
          hasVersion:
            check: {property: versionCount, op: gt, value: 0}
          releasedRecently:
            when: {property: topics, op: contains, value: "lifecycle::active"}
            check: {property: latestReleaseAt, op: within, value: 90d}
          latestReleaseShipsArtifact:
            when: {property: latestReleaseAt, op: exists}
            check: {property: latestReleaseShipsArtifact, op: eq, value: true}
  ```

## Example Checks

```yaml
criteria:
  hasOwner:
    title: Has an Owner
    check:
      property: owner
      op: exists
  ciPasses:
    title: CI Passes
    check:
      property: ci
      op: eq
      value: success
  active:
    title: Active in the Last 90 Days
    check:
      property: lastActivityAt
      op: within
      value: 90d
  covered:
    title: Coverage of 80% or More
    check:
      property: coverage
      op: gte
      value: 80
  noCriticals:
    title: No Critical Vulnerabilities
    check:
      property: criticalVulnerabilities
      op: eq
      value: 0
  teamOnCall:
    title: Team Has On-Call
    check:
      property: owner.onCall
      op: exists
  protected:
    title: Default Branch Protected
    when:  # only production repositories
      property: tier
      op: eq
      value: production
    check:
      property: defaultBranchProtected
      op: eq
      value: true
```

## When It Runs

- Shortly after publishing the scorecard or its blueprint.
- Shortly after the rollups, and computed properties reading them, that its checks read change.
- Periodically, hourly by default.
- On demand: **(scorecard) › Evaluate Now**.

## Reading Results

- `_scorecards.<scorecard>` on the blueprint reads an entity's tier.
- After a dot: `score` (percent of applicable checks passed), `passed`, `failed`, `skipped`, `pending`, `failing`, or `checks.<id>` (`passed`, `failed`, `skipped` or `pending`).
- A property with `type: scorecard` names the result and adds it as a catalog column:

  ```yaml
  properties:
    readiness:
      type: scorecard
      scorecard: readiness
  ```

- Then `readiness` is the tier and `readiness.checks.hasOwner` a check, in filters, columns, other scorecards and widgets.
- A `scorecard` widget shows how entities spread across the tiers. See [Dashboards](dashboards.md).
