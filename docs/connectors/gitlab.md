# GitLab

Reads your GitLab groups and projects, and what happens in them.

```yaml
kind: Connection
metadata:
  identifier: gitlab
  title: GitLab
spec:
  connector:
    type: gitlab
    config:
      url: https://gitlab.example.com     # default https://gitlab.com
      token:
        env: GP_SECRET_GITLAB_TOKEN
      groups:         # and/or projects, by full path
        - acme
      excludeArchived: true
  sync:
    interval: 15m
```

- The token needs `read_api` and Reporter on what it reads; `api` and Maintainer for [webhooks](../syncing.md#fresh-between-syncs).

For example, to keep each project's pipelines:

```yaml
sources:
  - connection: gitlab
    resource: pipelines
    mode: upsert
    entity:
      identifier: .id
      title: ._project + " " + .ref  # "acme/payments/api main"
      properties:
        repository: ._project
        status: .status  # success, failed, running...
        triggeredAt: .created_at
```

## Resources

- Read in full each sync: `groups`, `members`, `projects`, `tags`, `releases`, `environments`.
- Read as they change, per project: `merge_requests`, `issues`, `pipelines`, `jobs`, `job_attempts`, `deployments`.
- `runners`: those jobs ran on.

## How Far Back

- `tags` and `releases` are read in full on every sync, with no time window. Between syncs, [webhooks](../syncing.md#fresh-between-syncs) keep them current: a tag event reads its tag again, and a release event its release and its tag.
- `merge_requests`, `issues`, `pipelines` with `jobs`, `job_attempts` and `runners`, and `deployments` are read as they change: each sync reads what changed in each project since the last one.
- A project's first sync reads those back only as far as the blueprints they fill keep rows, as [Keeping History in Check](../syncing.md#keeping-history-in-check) sets, and open merge requests and issues however old.
- A release scheduled for the future has `upcoming_release: true` until it's read again after its date: by the first sync after it, or sooner if someone edits it.

## Fields Worth Knowing

- Everything in a project: `_project`, its full path. `members`: `_group`.
- `projects`:
  - `_defaultBranch` (with `protected`), `_latestPipeline` (such as `._latestPipeline.status`), `_ciConfig` (CI lint: `valid`, `errors`, `jobs`...), `_files` (paths at the root and in `.gitlab/`).
  - `_mergeChecks`: `pipelineMustSucceed`, `discussionsMustBeResolved`.
  - `_vulnerabilities`: counts by severity, `byScanner`, `oldestCriticalAt`, `oldestHighAt`.
  - `_dependencies`: `count`, `osPackages`, `malware`, `licenses`.
- `environments`: `_lastDeployment`, `_protection` (see [Protected Environments](#protected-environments)).
- `jobs` (latest attempt per job) and `job_attempts` (every attempt): `_attempt`, `_attempts`, `_failedAttempts`, `_retried`, `_flaky`, `_queuedAt`, `_waitSeconds`, `_stageWaitSeconds`, `_manual`, `_playWaitSeconds`, `_playedBy`.
- `deployments`: `_approvalRequired`, `_approvals`, `_approvedAt`, `_approvalSeconds`, `_waitSeconds`.
- `runners`: `_title`, `_groups`, `_projects`, `_url`, `_lastJobAt`.

## Protected Environments

Protection is read only when a source on `environments` maps `_protection`. Otherwise environments have no `_protection`, and syncs, events and the integration's check don't ask GitLab for it.

Each environment's `_protection` is what protects it:

- A list of GitLab's protected environment objects, each with `deploy_access_levels`, `required_approval_count` and `approval_rules`: the project's own for the environment, then each group's above it for the environment's tier. GitLab enforces them all.
- `[]`: nothing protects it.
- `null`: GitLab refused one of the lists, so what protects it isn't known.

Reading protection takes GitLab Premium or Ultimate, and Maintainer on the project. A group's list may take a higher role there, such as Owner; where GitLab refuses it, every environment beneath that group has a `null` `_protection`. Each sync warns of the projects and groups GitLab refused, without failing, and the integration's check warns of the project it checks.

GitLab sends no event when protection changes, so it's current as of the last sync, or the last deployment to the environment.

Which environments count as production, and how much protection is enough, is the blueprint's call. Here a production environment GitLab refused to say about skips the check, and an unprotected one fails it:

```yaml
kind: Blueprint
metadata:
  identifier: environment
  title: Environment
spec:
  properties:
    tier:
      type: string
    protection:
      type: array
      items:
        type: object
    requiredApprovals:  # the most any protection asks for; empty when not known
      type: integer
      compute: >-
        .protection | if . == null then null
        else map([.required_approval_count // 0, ((.approval_rules // []) | map(.required_approvals) | add // 0)] | max) | max // 0 end
  sources:
    - connection: gitlab
      resource: environments
      entity:
        identifier: ._project + "/" + .name
        properties:
          tier: .tier
          protection: ._protection
```

```yaml
kind: Scorecard
metadata:
  identifier: deploy-safety
  title: Deploy Safety
spec:
  blueprint: environment
  tiers:
    - name: safe
      criteria:
        productionApproval:
          title: Production Requires Approval
          when:
            and:
              - property: tier
                op: eq
                value: production
              - property: requiredApprovals
                op: exists
          check:
            property: requiredApprovals
            op: gte
            value: 1
```
