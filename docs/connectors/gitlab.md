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

- Read in full each sync: `groups`, `members`, `projects`, `tags`, `releases`, `environments`, `protected_environments`.
- Read as they change, per project: `merge_requests`, `issues`, `pipelines`, `jobs`, `job_attempts`, `deployments`.
- `runners`: those jobs ran on.
- `protected_environments`: each project's protected environments, with `deploy_access_levels`, `required_approval_count` and `approval_rules`. They need GitLab Premium or Ultimate, and Maintainer on the project. Where GitLab refuses them, syncs keep those read before without refreshing them, and each sync's run warns of it, without failing; the integration's check warns too. GitLab sends no event when they change, so they're current as of the last sync.

## Fields Worth Knowing

- Everything in a project: `_project`, its full path. `members`: `_group`.
- `projects`:
  - `_defaultBranch` (with `protected`), `_latestPipeline` (such as `._latestPipeline.status`), `_ciConfig` (CI lint: `valid`, `errors`, `jobs`...), `_files` (paths at the root and in `.gitlab/`).
  - `_mergeChecks`: `pipelineMustSucceed`, `discussionsMustBeResolved`.
  - `_vulnerabilities`: counts by severity, `byScanner`, `oldestCriticalAt`, `oldestHighAt`.
  - `_dependencies`: `count`, `osPackages`, `malware`, `licenses`.
- `environments`: `_lastDeployment`.
- `jobs` (latest attempt per job) and `job_attempts` (every attempt): `_attempt`, `_attempts`, `_failedAttempts`, `_retried`, `_flaky`, `_queuedAt`, `_waitSeconds`, `_stageWaitSeconds`, `_manual`, `_playWaitSeconds`, `_playedBy`.
- `deployments`: `_approvalRequired`, `_approvals`, `_approvedAt`, `_approvalSeconds`, `_waitSeconds`.
- `runners`: `_title`, `_groups`, `_projects`, `_url`, `_lastJobAt`.

## Protected Environments

An environment's protection, read through a relation, so a production environment without any fails its check. Which environments count as production is the blueprint's call:

```yaml
kind: Blueprint
metadata:
  identifier: protected-environment
  title: Protected Environment
spec:
  properties:
    requiredApprovals:
      type: integer
  sources:
    - connection: gitlab
      resource: protected_environments
      entity:
        identifier: ._project + "/" + .name  # as environments are
        properties:
          # the legacy count, or the sum of every rule's approvals
          requiredApprovals: '[.required_approval_count // 0, ((.approval_rules // []) | map(.required_approvals) | add // 0)] | max'
---
kind: Blueprint
metadata:
  identifier: environment
  title: Environment
spec:
  properties:
    name:
      type: string
    protection:
      relation: protected-environment
  sources:
    - connection: gitlab
      resource: environments
      entity:
        identifier: ._project + "/" + .name
        properties:
          name: .name
          protection: ._project + "/" + .name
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
            property: name
            op: eq
            value: production
          check:  # an unprotected environment has no protection to match
            property: protection.requiredApprovals
            op: gte
            value: 1
```
