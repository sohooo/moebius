# Set up cluster ownership on GitLab CE

[Documentation](index.md) · [Architecture and decisions](authorization-plan.md) · [Local GitLab lab](../dev/gitlab/README.md)

Keep one GitOps repository and require a successful ownership check for each MR.
An author who owns every changed path needs no extra approval. For a mixed
change, one eligible owner must cover each remaining scope. An existing
administrator can override all scopes. The Helm report and validation jobs
still run independently.

**Decide whether the trust model fits first.** Anyone with merge permission
can merge a green MR. Author ownership covers other people's pushes to that
MR. Withdrawal takes effect asynchronously and a missed webhook can leave
a green job in place. Keep merges restricted to Maintainers if you need
immediate revocation or cannot trust everyone who can update an owner's branch.

## 1. Prepare two projects

Use møbius v1.5.0 or later. Start with a disposable project on your deployed
GitLab version. The [local lab](../dev/gitlab/README.md) exercises CE 19.7.0.

| Example | What to replace | Where it is used |
| --- | --- | --- |
| `https://gitlab.example.com/api/v4` | Your GitLab API root | Both CLI jobs and webhook URLs |
| `123` | GitOps project ID | Both commands use `--project-id 123` |
| `42` | Trusted CI project ID | Webhook destination only |
| `platform/ci-policy` | Trusted CI project path | External CI configuration |
| `main` | Protected branch in each project | GitOps target in both commands, trusted branch in CI configuration and webhook URL |

Protect both branches. Keep the GitOps project on Maintainer-only merges
during the pilot. Prevent direct and force pushes, require successful
pipelines, reject skipped pipelines and use fast-forward merges without
automatic rebases. Restrict CI variable overrides and changes to the trusted
configuration. Give pipeline users read access to that configuration.

## 2. Bootstrap the policy

Save this as `owners.yaml` in the GitOps root. Replace the sample identities
with exact GitLab usernames or full group paths, without a leading `@`.
Use a group you control for administrative overrides.

```yaml
version: 1
admins: [cloud-platform]
scopes:
  - name: bravo
    paths: [clusters/bravo/**]
    owners: [paul, teams/bravo]
  - name: charlie
    paths: [clusters/charlie/**]
    owners: [teams/charlie]
```

The last matching rule wins per path. Unmatched paths and the policy itself
require an existing administrator. Include shared files deliberately.
See the [glob rules and examples](authorization-plan.md#2-define-the-repository-policy).

Supply a read API token as `GITLAB_API_TOKEN` through your secret manager.
From the repository root, verify that each name resolves to the intended
user or group, including private groups.

```sh
mobius authorize --gitlab-base-url https://gitlab.example.com/api/v4 --check-policy
```

Review the printed IDs and merge the policy through your existing trusted
process **before** enabling the required job. The gate reads policy from the
protected target. A proposal cannot grant itself access.

## 3. Install the two jobs

Use the [two CI definitions](authorization-plan.md#5-configure-gitlab-ce).
Replace the image in both with a verified digest of
`ghcr.io/sohooo/moebius:v1.5.0` or a trusted mirror. Published images require a Linux amd64
runner. For arm64, use a native CLI archive or the [local lab](../dev/gitlab/README.md).

1. In the trusted project, put the MR job in `ci/gitops.yml`. Move the
   existing validation and report configuration there too. Use the same
   per-MR resource group for `mobius comment` and `mobius-authorize`.
   In the GitOps project's **Settings → CI/CD → General pipelines**, set
   **CI/CD configuration file** to `ci/gitops.yml@platform/ci-policy:main`.
   This replaces the previous entry point.
2. In the trusted project's own `.gitlab-ci.yml`, install `mobius-recheck`.
   Its `--job` must match the required MR job name. Keep the protected
   default branch and trigger-only rule.

| Job context | Secret | Required access |
| --- | --- | --- |
| GitOps MR | `GITLAB_API_TOKEN` | Read repository, MRs, approvals, users and all referenced groups and memberships |
| GitOps MR | `MOBIUS_PUBLISH_TOKEN` | Edit the MR description and manage the publisher's notes |
| GitOps MR | `CI_JOB_TOKEN` | Runner-provided current job credential. Leave unchanged |
| Trusted dispatcher | Separate `GITLAB_API_TOKEN` | Read GitOps MRs and jobs, retry jobs and create MR pipelines |

Keep the dispatcher credential protected in the trusted project. Use
separate service accounts. Limit MR credentials to the trusted job with
isolated runners, no inherited artifacts or caches, and trusted secret
delivery. Protected variables may be unavailable to ordinary MR branches.
Do not expose a write token to source-controlled scripts to work around that.

## 4. Connect events

In the trusted project create a pipeline trigger token for a service account
allowed to run pipelines on its protected branch. Configure two webhooks in
the GitOps project's **Settings → Webhooks**. Use separate trigger tokens
for distinct URLs, one for **Merge request events** and one for **Push events**
filtered to the exact target branch. Keep TLS verification on. For each
hook replace `TOKEN` with its corresponding secret.

```text
https://gitlab.example.com/api/v4/projects/42/ref/main/trigger/pipeline?token=TOKEN
```

Keep these URLs secret. Leave pipeline events off. The dispatcher reads
GitLab's `TRIGGER_PAYLOAD` file and checks live MR state.

## 5. Prove the gate before delegating merges

| Try in a disposable MR | Expected result |
| --- | --- |
| Paul changes only `clusters/bravo/apps.yaml` | Green without an extra approval |
| Add `clusters/charlie/apps.yaml` | Red with Charlie pending at the top of the description |
| A Charlie owner approves | New authorization job in the same pipeline, same note, report preserved |
| Withdraw the approval | Retry runs and turns red. Verify Developer merge rejection during and after the retry in a sandbox |
| Reapprove, then push another Charlie edit | Previous explicit approval no longer counts |
| Propose adding Paul to admins | Existing admin required even if Paul approves his own change |

Before enabling Developer merges, run the [rollout checks](authorization-plan.md#7-end-to-end-acceptance-and-rollout)
on your instance. Check the actual required job and merge permissions.
The MR text is informational.

## Recover a stalled check

- **No retry** — Inspect webhook deliveries, the trusted trigger pipeline
  and its job log. Check outbound access, branch filter, trigger account
  and job name. After fixing delivery, retry the current MR authorization job.
- **Unexpected owner or stale approval** — Inspect the matched paths in
  the note and `.mobius-out/authorization.json`. Check group visibility,
  expiration, and rule order. Withdraw and approve again on the current head.
- **Job fails before publication** — Check current job access, token delivery,
  protected target and full history (`GIT_DEPTH: "0"`). For configuration or
  image changes create a fresh MR pipeline. Job retries reuse the old definition.
- **Membership changed or delivery was lost** — Recheck affected open MRs
  manually. For rollback, restrict merges to Maintainers first, then disable
  the hooks and restore the previous pipeline configuration.
