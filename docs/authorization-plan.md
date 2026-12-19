# GitLab CE ownership checks with `mobius authorize` and `mobius recheck`

[Admin setup](ownership.md) · [Documentation index](index.md) · [Policy](#2-define-the-repository-policy) · [CI setup](#5-configure-gitlab-ce)

Keep the GitOps monorepo. An owner can change their own files without waiting
for review. For every other scope, one owner must approve in GitLab. An existing
administrator can authorize the entire MR. The existing Helm report stays in
the MR description. A managed line at the very top shows the decision, pending
scopes, job and head commit. A separate comment explains who still needs to approve.

## Architecture and decisions

```mermaid
flowchart LR
  A["GitOps MR pipeline"] --> B["mobius authorize"]
  C["Protected owners.yaml and Git trees"] --> B
  D["Live GitLab identities and approvals"] --> B
  B --> E["Required job result"]
  B --> F["MR description and note"]
  G["MR or target push webhook"] --> H["Trusted project trigger"]
  H --> I["mobius recheck"]
  I -->|Retry current gate| B
```

| Decision | Reason and trade-off |
| --- | --- |
| Keep policy in the GitOps repository | Everyone can review the rules. Reading the protected version prevents a proposed grant from authorizing itself. |
| Evaluate Git paths before rendering | Both sides of a rename and files outside the Helm report count. Shared inputs need explicit rules. |
| Resolve bare names on each run | Admins can read the policy without looking up IDs. Renames and name reuse require review. |
| Use GitLab approvals and a required job | No merge service holds merge authority. Revocation depends on webhook processing. |
| Retry only authorization in a separate trusted project | Helm jobs usually run once. The dispatcher's retry credential stays out of MR jobs. |

## What the gate guarantees

The required MR pipeline checks ownership at evaluation time. Anyone with
ordinary branch merge permission can merge once GitLab's checks pass. The
commands never merge or grant branch permissions. This design trusts the MR
creator for all commits on their branch, including pushes by other contributors.
It controls repository paths. Argo CD projects, destinations and shared chart
dependencies still determine deployment isolation.

**Withdrawal is asynchronous.** A green MR may merge before a withdrawal
webhook is processed. A lost event can leave it green indefinitely. Group
membership changes need a separate refresh. If immediate revocation is
mandatory, this pipeline-only design cannot meet that requirement.

## 1. Prove the GitLab CE workflow first

**Local result, 2026-12-19.** The [reproducible lab](../dev/gitlab/README.md)
ran both commands on ARM64 with CE 19.7.0 and Runner 19.7.0. In MR pipeline 147,
the real webhook actions `approved`, `unapproved`, `approved` drove ownership
job retries 192 → 197 → 201 → 205 (failed → passed → failed → passed). Control
job 191 ran once. Developer merge API calls returned HTTP 405 initially,
during the withdrawal retry and after its failure. Reapproval allowed a merge.
The MR still reported `mergeable` immediately after withdrawal. The polling
client saw the retry running 10 seconds later, which does not establish a
bound on revocation latency. In pipeline 165 an ordinary reviewer approved
a proposed self-grant. The gate remained red until the existing administrator
approved. A new push invalidated the approval. A separate protected policy
change turned pipeline 177 from green (job 231) to red (job 242). GitLab
also reported `need_rebase` under fast-forward merging, so the HTTP 405
alone cannot isolate the effect of the ownership gate.
UI, queued auto-merge, concurrent deliveries on
a real instance and the production CE version remain untested.

Use two disposable projects on the deployed CE version, with the same runner,
network restrictions and merge settings as production. Record GitLab and
Runner versions, event actions, pipeline and job IDs, status transitions and
actual merge results. Start with a required job that checks one test owner's
live approval and a second job that records its execution count.

1. Connect the GitOps MR webhook directly to the trusted project's pipeline
   trigger. Confirm that real approval and withdrawal events arrive with the
   project ID, MR IID and action intact. GitLab's [trigger guide](https://docs.gitlab.com/ci/triggers/)
   illustrates pushes and tags. The [trigger endpoint](https://gitlab.com/gitlab-org/gitlab/-/blob/master/lib/api/ci/triggers.rb)
   explicitly rejects pipeline hooks. Exercise MR delivery on the installed version.
2. Approve an initially blocked MR. Retry the failed job through the
   [Jobs API](https://docs.gitlab.com/api/jobs/#retry-a-job). Require a new job ID
   in the same pipeline, a green MR and no rerun of the other job.
3. Withdraw the approval. Retry the **successful** job, hold it running, then
   fail it. Attempt a merge as a Developer during each state using disposable
   MRs. Verify rejection through the UI and API, including queued auto-merge
   where applicable. [Successful jobs are retryable](https://docs.gitlab.com/ci/jobs/#retry-jobs)
   but that alone does not establish when the merge check changes.
4. If retry does not restore blocking, test a [fresh MR pipeline](https://docs.gitlab.com/api/merge_requests/#create-merge-request-pipeline)
   on withdrawal. A dispatcher or branch pipeline alone cannot replace the
   [MR pipeline merge check](https://docs.gitlab.com/user/project/merge_requests/auto_merge/).
   If delivery or blocking fails, retain advisory mode until resolved.

## 2. Define the repository policy

Commit this regular file as `owners.yaml` at the GitOps repository root.

```yaml
version: 1
admins:
  - cloud-platform
scopes:
  - name: platform
    paths:
      - bootstrap/**
      - shared/**
      - charts/**
      - .gitlab/**
      - .gitlab-ci.yml
      - config.yaml
    owners: [cloud-platform]
  - name: kube-bravo
    paths: [clusters/kube-bravo/**]
    owners: [paul, george, beatles]
  - name: kube-charlie
    paths: [clusters/kube-charlie/**]
    owners: [ringo, beatles]
  - name: monitoring
    paths:
      - charts/monitoring/**
      - clusters/*/overrides/monitoring.yaml
    owners: [platform/observability]
```

- Require version 1, nonempty admins, an ordered scopes list, unique nonempty
  names, and nonempty paths and owners per scope. Reject unknown keys, duplicate
  keys, malformed patterns and non-string identities.
- Use bare GitLab usernames or full group paths. Resolve exact names to IDs,
  reject missing or ambiguous identities, and check active users and effective,
  unexpired group membership. Cache within one execution. Never use fuzzy search.
  Review renamed or reused handles because policy names follow current GitLab identities.
- Match case-sensitive repository-relative paths. `*` and `?` stay within one
  component. An interior `**` spans zero or more directories. A trailing
  `a/**` matches descendants of `a` and excludes a regular file named `a`.
  Reject absolute paths, traversal, backslashes, negation and
  unsupported syntax. Quote leading stars in YAML, for example `"**/*.md"`.
- **Last matching scope wins for each path.** Monitoring overrides Bravo for
  `clusters/kube-bravo/overrides/monitoring.yaml`. Collect the union of winning
  scopes. Unmatched paths require an administrator. A first rule with `"**"`
  can provide an explicit default.
- **The root policy always requires an existing administrator**, regardless of
  globs. Apply this to both sides of renames. Reject deletion, moving it away,
  replacing it with a symlink or an invalid proposal, even for admins. Bootstrap
  it under Maintainer-only merge rights before enabling the gate. If the trusted
  policy becomes unreadable, fail closed and use a controlled Maintainer repair.

## 3. Run authorize

Set `GITLAB_API_TOKEN` to a read API credential with visibility into every
referenced group. For `--publish`, provide `MOBIUS_PUBLISH_TOKEN` with API
access to edit the MR description and manage its own notes. Pin the API URL,
numeric GitOps project ID and branch in the trusted job. Use a relative artifact
directory without symlinks or Git metadata. The CLI needs Git and a full
checkout with a trusted origin. Keep the runner's `CI_JOB_TOKEN` intact.
The [current job API](https://docs.gitlab.com/api/jobs/#retrieve-the-current-job)
must identify a running, required job with matching job ID, pipeline ID,
project and commit before the gate can evaluate or publish.

```sh
mobius authorize --gitlab-base-url https://gitlab.example.com/api/v4 --check-policy
mobius authorize --gitlab-base-url https://gitlab.example.com/api/v4 --project-id 123 --base-ref main --publish --output-dir .mobius-out
```

The first command validates local syntax and resolves references against GitLab.
It cannot produce an enforcement result. The second runs in a trusted MR job.

1. Fetch the open MR, actual creator ID, source and target projects, target
   branch, head SHA and current pipeline. Initially support same-project,
   detached MR pipelines targeting the configured protected branch. Fail on
   unsupported contexts, mismatched SHA or untrusted target. Pin the GitLab
   host and expected project in trusted configuration.
2. Fetch the current target tip explicitly on **every retry**. Read the effective
   policy from that commit, never from the merge-base, checkout, artifacts or
   MR-controlled configuration. Compare the unique merge-base with the exact
   MR head using Git trees. Include old and new names, deletions, binary and
   mode-only changes. Reject incomplete history and unsupported tree entries.
   Do not apply cluster filters, render selection or diff ignores.
3. If policy changed, separately parse and validate the proposed head blob.
   Only the current target's admins can authorize this change. Show the policy
   delta, including admin changes. Proposed grants take effect after merge.
4. Satisfy each scope owned by the creator automatically. For remaining scopes
   read [current approvers](https://docs.gitlab.com/api/merge_request_approvals/)
   from `approved_by`. One eligible approver can cover multiple scopes. Ignore
   duplicate IDs. An admin creator or fresh admin approval covers all scopes,
   including unmatched paths. Record administrative overrides and their source.
   An override never suppresses a validation or infrastructure error.
5. Invalidate all explicit approvals on a new revision. Require the latest
   [MR diff version](https://docs.gitlab.com/api/merge_requests/#get-merge-request-diff-versions)
   to match the evaluated head and diff base, and require GitLab's
   `approved_at` to be strictly later than that version's creation time. Ignore
   stale approvals and ask the reviewer to withdraw and approve again. Block
   when required evidence is missing or still processing. Timestamps cannot
   prove which diff someone reviewed. Test rebases, retargeting and repeated
   SHAs before rollout. Avoid destructive approval resets on retries.
6. Recheck the MR head, diff base, protected tip and pipeline. For decisions
   using approvals, compare the diff version ID and live approval records.
   Repeat these checks and verify the author and effective group memberships
   after publication before returning success. These API reads cannot form
   a single atomic snapshot with the merge. A description edit can also race
   a human update. Always use the required job for the actual decision.
   Fail on drift and retry the job if GitLab does not start a new one. Return zero
   only for an allowed enforcement decision. Distinguish pending ownership from
   operational errors in output. Both fail the required job.

### Reviewer output

The first visible line of the MR description summarizes the decision, for example

> **⏳ Approval required · 1/2 scopes authorized · kube-charlie** · Job #46 · `a1b2c3d`

The line links to the job and sits between `<!-- mobius:ownership:start -->`
and `<!-- mobius:ownership:end -->` above the author's text and Helm report.
The last evaluated commit remains visible until the next publication. The command
also updates a single note identified by the publisher ID and
`<!-- mobius:ownership -->`. Only pending owners are mentioned. Neither the
description nor the note provides authorization evidence.

> **Cluster ownership · 1 of 2 scopes authorized**
>
> | Scope | Owners | Result |
> | --- | --- | --- |
> | kube-bravo | paul, george, beatles | Paul owns this change |
> | kube-charlie | ringo, beatles | Waiting for @ringo or @beatles |
>
> Approve in GitLab to trigger another check. Head `a1b2c3d` · Policy on main `f4e5d6c`

The note includes matched paths and rules in a collapsible section, policy validation
and admin override details when applicable. The description links to the job.
With `--output-dir .mobius-out`, the job writes
`.mobius-out/authorization.json` with schema version, project/MR, pipeline/job,
SHAs, policy digest, actor IDs, scope decisions, reasons and evaluation time.
Do not include tokens or webhook bodies. Treat requested publication failures
as job errors with a clear retry instruction.

## 4. Run recheck

Run this short-lived job in the trusted CI project. No merge token, daemon or
custom approval UI is required. Set its own `GITLAB_API_TOKEN` to a bot token
with permission to read MRs, retry jobs and create MR pipelines in the GitOps
project. The dispatcher has no need for the publishing token.

1. Parse the file supplied by `--event` as bounded JSON. Treat it as a wake-up
   signal only. Check the project against a trusted allowlist, validate numeric
   IIDs and use the configured GitLab host. Never follow payload URLs or take
   an approval decision, job ID or API credentials from the event.
2. Handle [MR actions](https://docs.gitlab.com/user/project/integrations/webhook_events/)
   `approval`, `approved`, `unapproval` and `unapproved`. Ignore ordinary updates,
   including Möbius description edits, to avoid loops. Use live MR state to
   skip closed or merged MRs. Recheck reopened MRs and target changes
   onto the configured branch.
3. Find the current MR head pipeline and verify project, source, SHA and MR.
   Page through its jobs, excluding retried attempts. Select the latest current
   `mobius-authorize` execution. Retry a completed success, failure or cancellation
   via `POST /projects/:id/jobs/:job_id/retry`. Log the replacement job ID.
   The normal retry leaves Helm jobs alone and never merges the MR.
4. Serialize dispatches in the trusted project. Coalesce duplicate approval
   deliveries when a newer evaluation already covers the event. Never use an
   event timestamp to suppress a withdrawal. Verify the replacement attempt
   belongs to the expected project, pipeline and SHA and confirm the MR head
   again after dispatch. If the job is
   active, wait with bounded backoff and re-read state before retrying. Never
   drop a withdrawal just because another check is running. On conflict or
   uncertain POST outcome, rediscover the latest attempt before posting again.
   Bound retries, respect rate limits and surface exhausted retries to operators.
   If a job is missing or archived, request one fresh MR pipeline and verify it
   contains the gate. This fallback runs the whole pipeline. A dispatcher
   failure requires operator attention and cannot invalidate a prior green job.
5. Also subscribe to protected target pushes. Compare the old and new
   `owners.yaml` blob IDs using trusted Git data. If changed or uncertain,
   paginate open MRs targeting that branch and recheck each with bounded
   concurrency. Never infer completeness from a truncated push commit list.
   A retry reads the latest policy but reuses the pipeline's job definition.
   Create fresh MR pipelines after changing trusted CI code or the pinned image.

## 5. Configure GitLab CE

**GitOps project.** Protect the target branch. Set direct push to No one,
disable force pushes, restrict Maintainers to trusted operators and enable
Developer merges only after acceptance. Require successful pipelines, reject
skipped pipelines and check overlapping branch rules. Restrict pipeline variable
overrides to trusted operators in both projects, including manual retries.
Use [fast-forward merges](https://docs.gitlab.com/user/project/merge_requests/methods/#fast-forward-merge)
without automatic rebasing so a moving target requires a fresh, up-to-date
head. A detached pipeline checks the source tree. An ordinary merge commit
can apply an edit to a different path after a target-side rename.
Configure the [external CI file](https://docs.gitlab.com/ci/pipelines/settings/)
in project settings as `ci/gitops.yml@platform/ci-policy:main`. Protect that
ref. Keep the existing report and validation jobs in this trusted definition.
Ensure every MR pipeline includes the gate, with no path-based exclusions.
Set `resource_group: "ownership-$CI_MERGE_REQUEST_IID"` on the existing
`mobius comment` job as well. GitLab writes the entire description on update.
The shared resource group serializes the two writers. Use an MR-only workflow
and clear the container entrypoint for GitLab's Docker executor.

Illustrative addition to the external CI file, using the existing test stage.
Replace image placeholders with a released digest. The example assumes
`main` and project 123. Supply those expected values from trusted settings.

```yaml
mobius-authorize:
  stage: test
  image:
    name: registry.example.com/mobius@sha256:REPLACE_ME
    entrypoint: [""]
  rules:
    - if: '$CI_PIPELINE_SOURCE == "merge_request_event"'
  dependencies: []
  cache: []
  allow_failure: false
  resource_group: "ownership-$CI_MERGE_REQUEST_IID"
  variables:
    GIT_DEPTH: "0"
    GIT_SUBMODULE_STRATEGY: none
  script:
    - mobius authorize --gitlab-base-url https://gitlab.example.com/api/v4 --project-id 123 --base-ref main --publish --output-dir .mobius-out
  artifacts:
    when: always
    paths: [.mobius-out/authorization.json]
```

**Trusted CI project.** Its own pipeline definition handles dispatch only on
the protected default branch. The external GitOps file above is separate.

```yaml
mobius-recheck:
  image:
    name: registry.example.com/mobius@sha256:REPLACE_ME
    entrypoint: [""]
  rules:
    - if: '$CI_PIPELINE_SOURCE == "trigger" && $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH'
  resource_group: ownership-dispatch
  variables:
    GIT_STRATEGY: none
  script:
    - mobius recheck --gitlab-base-url https://gitlab.example.com/api/v4 --event "$TRIGGER_PAYLOAD" --project-id 123 --base-ref main --job mobius-authorize
```

Create a pipeline trigger token for each hook in the trusted project. Configure the GitOps
project's MR events and target-branch push events to POST to
`https://gitlab.example.com/api/v4/projects/42/ref/main/trigger/pipeline?token=TOKEN`.
Filter the push hook to the protected branch in GitLab. CE 19.7 can replace
the payload ref with the dispatcher's bare branch name. For bare refs,
`recheck` conservatively checks the policy blobs and always evaluates live MR
state against the configured target. Use project 42 only as an example.
Mask the token, never print the payload,
verify TLS and check the self-managed [outbound allowlist](https://docs.gitlab.com/security/webhooks/).
Do not subscribe to pipeline events.

Keep the retry credential in the trusted project only. Use separate read and
note-publishing credentials for authorization. Keep publishing and retry
accounts out of owner and administrator groups. Confirm group visibility and
job retry permissions with the actual bot accounts. An external CI file does
not make a source branch protected. Verify credential availability on MR
pipelines without exposing privileged tokens to source-controlled commands,
forks, dependencies, caches or artifacts. Use isolated runners and trusted
secret delivery. Monitor webhook failures and dispatcher failures separately.
An operator can rerun the current authorization job after missed events or
membership changes. Consider scheduled reconciliation later.

## 6. Code changes and offline tests

Run `make verify` for the offline suite. Use the following matrix when
extending coverage or qualifying another GitLab version.

| Work package | Implementation | Automated checks |
| --- | --- | --- |
| Policy and decisions | New `internal/authorize` pure evaluator with resolved identities and immutable inputs | Table tests for creator, mixed scopes, one approver covering several scopes, inherited membership, admin overrides, unmatched paths, stale and withdrawn approvals. Fuzz parser and glob boundaries. |
| Git snapshots | Extend `internal/gitrepo` with blob reads and tree changes including modes | Temporary repos covering divergent target, changed policy after branching, self-grant, rename across scopes, binary deletion, mode change, symlink, gitlink, missing objects and ambiguous bases. |
| GitLab adapters | Extend `internal/gitlab` with MR metadata, versions, approvals, identities, membership, notes with authors, pipelines and jobs | Fake HTTP transports for exact lookup, pagination, expired membership, inaccessible groups, malformed responses, 401/403/404/429/5xx, timeouts, changed head and job ID replacement. |
| Commands and output | Route in `internal/cli` and `internal/app` before report building. Ownership publication lives in `internal/authorize`. | CLI exit behavior, unsupported flags, no Helm calls, JSON and Markdown, forged markers, stale writers and preservation of the report. |
| Dispatch | `internal/recheck` with bounded retries | Replay duplicates, reversed events, withdrawal during execution, foreign project, ignored report updates, new head during retry, uncertain POST, missing gate and policy fan-out across pages. |

## 7. End-to-end acceptance and rollout

Run `make lab-up` then `make lab-ownership` on Apple Silicon. The lab uses
disposable projects and asserts GitLab merge eligibility as well as CLI results.
Use the broader acceptance matrix below before enabling production enforcement.

| Scenario | Required outcome |
| --- | --- |
| Creator owns all paths, then adds a foreign path | First pipeline passes automatically. The new head waits for its missing owner. |
| Mixed MR, wrong reviewer, correct reviewer, withdrawal, reapproval | Only eligible current owners count. The same sticky note follows every transition. Only authorization reruns. |
| Push, force-push, rebase or change target after approval | Prior explicit approvals cannot silently satisfy a new revision. Unsupported targets fail closed. Verify timestamp precision and actual CE reset behavior. |
| Author grants themselves admin in the MR | Block until an existing admin authorizes. Invalid policy stays blocked. Verify the proposed policy becomes effective only after merge. |
| Administrator creates or approves a mixed MR | Audit the override. Independent validation failures continue to block. |
| Target policy revokes access on another green MR | Push dispatch re-evaluates that MR using the new target policy. |
| Duplicate events, delayed jobs, lost delivery or API outage | Latest evaluation converges after recovery. No loop, stale note overwrite or silent dispatcher failure. Measure the withdrawal window. |
| Direct push, skipped CI, edited local CI, variable overrides or fork | No bypass or privileged credential exposure. Verify the actual protected branch and runner settings. |

Pilot with Maintainer-only merging and advisory CI. Compare decisions against
real reviews, then require the job before delegating Developer merge rights.
If rollback is needed, restore Maintainer-only merges first, then disable
dispatch and the gate. Keep normal report generation intact.
