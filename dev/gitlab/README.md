# Local GitLab CE approval experiment

Run from the repository root on Apple Silicon with Colima, Docker Compose v2
and Python 3.11+ (for `tomllib`). The compiled ownership suite also requires the Go toolchain from
[go.mod](../../go.mod). The Python experiment runs without Go. Neither
suite requires Kubernetes or production credentials. The dedicated `mobius`
profile uses 4 CPUs, 8 GiB of RAM and a 35 GiB virtual disk. Commands select
`colima-mobius` explicitly. Colima can reset the active context to `default`
when stopping the VM. Use `docker context use colima-mobius` after startup
if you want to use that context for other Docker commands.

```sh
make lab-up
make lab-doctor
make lab-test
make lab-ownership
make lab-status
make lab-down
```

The first start downloads the images, initializes CE and registers the Docker
Runner. Allow several minutes. Each test creates two private projects and
merges a dummy MR in the new GitOps project. Run one experiment at a time.
Stopping preserves all projects and volumes. Start again with `make lab-up`.

[Local GitLab](http://127.0.0.1:8088) listens on loopback. GitLab-generated
links use `gitlab.test:8088` inside the lab. For browser navigation map
`gitlab.test` to `127.0.0.1` locally. No hosts-file change is needed for API
tests. For interactive access, retrieve the initial root password privately
from `/etc/gitlab/initial_root_password` inside the GitLab container before
GitLab removes it. Automated tests use separate API credentials.

## Isolation and maintenance

For an existing profile, finish any running jobs, then run `make lab-down`
and `make lab-up` once. Colima ignores new startup flags on a running VM.
The profile runs native ARM64 Docker on Apple Virtualization.framework with
Kubernetes, host filesystem sharing, agent forwarding, x86 emulation and
LAN addressing disabled. Docker receives the compiled binary through the
build context. GitLab and Runner data stay in named VM volumes.

Only the runner manager needs the guest Docker socket. Jobs are unprivileged,
cannot gain privileges via setuid, and use only `python:3.13-alpine` or
`mobius-lab:dev`. The lab sets the service limit to zero and disables persistent runner caching.
Job containers still have isolated build and cache directories.
Startup applies these settings to the lab's stock Docker runner. If it finds
a custom runner or unexpected mounts, inspect the configuration instead of
overwriting it. This is a trusted test instance. Jobs share its Docker network
and can reach the internet. Never run untrusted projects or use production
credentials here.

| Command | Behavior |
| --- | --- |
| `make lab-doctor` | Check the profile, Docker endpoint, runtime versions, available disk, loopback access, private state file and runner. Both live suites run this first. |
| `make lab-check` | Run offline maintenance tests without Docker. |
| `make lab-update` | With the lab running and idle, stop Compose services, run `colima update --profile mobius`, restart the same containers and verify readiness. This updates the guest Docker runtime. Host Homebrew packages, Ubuntu system updates and GitLab versions are separate. |
| `make lab-clean` | Preview previously completed test pairs. No deletion by default. |
| `make lab-clean LAB_CLEAN=abcdef` | Replace `abcdef` with one listed suffix to request deletion of both disposable GitLab projects. Checks both IDs, names, visibility and active work before deletion. |
| `make lab-clean LAB_CLEAN=cache` | Prune unused build cache older than seven days on the dedicated lab builder. |

Run one operation at a time. Back up important data before upgrades. Cleanup
keeps the most recent pair, projects from before tracking began, incomplete
runs, groups, users and Docker volumes. Keep `.state.json` with its corresponding
instance. Deletion timing follows the GitLab instance's retention settings.
Use `make lab-down` to release RAM without removing persistent data.

## Version selection

The defaults in [compose.yaml](compose.yaml) are CE `19.7.0-ce.0` and Runner
`alpine-v19.7.0`. Override them with environment variables, for example

```sh
GITLAB_VERSION=19.7.0-ce.0 RUNNER_VERSION=alpine-v19.7.0 make lab-up
```

Choose GitLab CE and Runner tags that publish ARM64 images. Follow GitLab's supported upgrade path
for an existing data volume. Use fresh volumes for downgrades.

## What the experiment does

- Bootstrap a local instance runner, author, reviewer, policy administrator
  and separate read, publication and retry accounts. Allow
  webhooks to reach only the lab host on port 8088 in the local network
  allowlist. Disable signups. The Runner manager uses the VM's Docker socket.
- Configure a protected main branch with fast-forward Developer merges, no direct pushes,
  mandatory pipelines, and an external CI definition from the trusted project.
- Run a control job and a required [ownership fixture](gitops.yml) querying
  live approvals. The fixture pauses for ten seconds to make running retries
  observable. It recognizes one reviewer and implements no ownership policy.
- Deliver real MR webhooks to the trusted project's pipeline trigger.
  [dispatch.py](dispatch.py) filters events and retries the latest ownership
  job through the API. Other MR events can create no-op dispatcher pipelines.
- Verify rejection before approval, mergeability after approval, rejection
  during and after withdrawal processing, and successful merge after another
  approval. Verify one control execution and four ownership attempts in one
  MR pipeline. Inspect the latest project pair with `make lab-status`.

## Test the compiled commands

`make lab-test` retains the Python proof of concept. `make lab-ownership`
cross-compiles the current Go CLI for Linux ARM64, builds a local image,
and runs real `authorize` and `recheck` jobs. It creates private fixtures
and checks group approval, withdrawal, reapproval, a single note, the top
description line and preservation of the author's text and report. It also
tests automatic creator authorization, a proposed self-grant, rejection of a
non-admin approval on the self-grant, an admin override,
a new commit after approval and revocation on a protected target push.
The suite deliberately merges test MRs. It requires no Kubernetes cluster.

The published møbius image targets Linux amd64 only. The lab builds
`mobius-lab:dev` natively inside Colima and never pushes it to GHCR.
Each ownership run pulls the Alpine base and upgrades available packages,
so the build needs network access. Alpine's arm64 repository can lag behind
amd64 security fixes. The lab image does not pass through the release security
gates. Use it only for these disposable local tests.

The lab uses disposable identities, HTTP on a private Docker network and
short-lived tokens. Keep `.state.json` private (ignored, mode 0600). After
seven days run a new test to provision fresh credentials and projects.
Do not use these fixtures on a shared instance. The Python scripts are
deliberately limited to sequential events in the lab. See the
[ownership guide](../../docs/authorization-plan.md) for deployment settings.
