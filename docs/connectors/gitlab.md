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
- `protected_environments`: each project's protected environments, with `deploy_access_levels`, `required_approval_count` and `approval_rules`. They need GitLab Premium or Ultimate, and Maintainer on the project. Where GitLab refuses them, syncs keep those read before without refreshing them, the project's `_unreadable` lists them, and each sync's run warns of it, without failing; the integration's check warns too. GitLab sends no event when they change, so they're current as of the last sync.

## Fields Worth Knowing

- Everything in a project: `_project`, its full path. `members`: `_group`.
- `projects`:
  - `_defaultBranch` (with `protected`), `_latestPipeline` (such as `._latestPipeline.status`), `_ciConfig` (CI lint: `valid`, `errors`, `jobs`...), `_files` (paths at the root and in `.gitlab/`).
  - `_mergeChecks`: `pipelineMustSucceed`, `discussionsMustBeResolved`.
  - `_unreadable`: the paid resources the integration reads that GitLab refuses this project for want of the tier or the role, such as `protected_environments`; empty when none. It tells "couldn't read" from "has none".
  - `_vulnerabilities`: counts by severity, `byScanner`, `oldestCriticalAt`, `oldestHighAt`.
  - `_dependencies`: `count`, `osPackages`, `malware`, `licenses`.
- `environments`: `_lastDeployment`.
- `jobs` (latest attempt per job) and `job_attempts` (every attempt): `_attempt`, `_attempts`, `_failedAttempts`, `_retried`, `_flaky`, `_queuedAt`, `_waitSeconds`, `_stageWaitSeconds`, `_manual`, `_playWaitSeconds`, `_playedBy`.
- `deployments`: `_approvalRequired`, `_approvals`, `_approvedAt`, `_approvalSeconds`, `_waitSeconds`.
- `runners`: `_title`, `_groups`, `_projects`, `_url`, `_lastJobAt`.

## Protected Environments

An environment's protection, read through a relation, so a production environment without any fails its check. While GitLab refuses a project's protected environments, those read before are kept without being refreshed, and the `when` below skips that project's environments through its `_unreadable`. Which environments count as production is the blueprint's call:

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
    project:
      relation: repository
    protection:
      relation: protected-environment
  sources:
    - connection: gitlab
      resource: environments
      entity:
        identifier: ._project + "/" + .name
        properties:
          name: .name
          project: ._project
          protection: ._project + "/" + .name
---
kind: Blueprint
metadata:
  identifier: repository
  title: Repository
spec:
  properties:
    unreadable:
      type: array
  sources:
    - connection: gitlab
      resource: projects
      entity:
        identifier: .path_with_namespace
        properties:
          unreadable: ._unreadable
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
          when:  # production, where GitLab lets the token read its protection
            and:
              - property: name
                op: eq
                value: production
              - not:
                  property: project.unreadable
                  op: contains
                  value: protected_environments
          check:  # an unprotected environment has no protection to match
            property: protection.requiredApprovals
            op: gte
            value: 1
```
