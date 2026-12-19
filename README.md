# møbius

`møbius` ("möbius") is a small Go CLI for GitOps repositories that manage Kubernetes clusters with ArgoCD.

It renders the effective Helm-based cluster configuration at:
- the merge-base with the target branch
- the current merge request state

Then it compares both rendered results chart by chart and resource by resource, so reviewers can see what the merge request would actually change in the cluster.

For GitLab CE monorepos, [set up cluster owner approvals](docs/ownership.md) to require review only for paths the author does not own.

> The name comes from *StarCraft*: the Moebius Foundation was a formerly legitimate research group focused on archaeology. It explored sites created by a race older than the protoss, including Research Site KL-2.

## Installation

Install the CLI locally with Go:

```bash
go install github.com/sohooo/moebius/cmd/mobius@latest
```

Install a pinned version:

```bash
go install github.com/sohooo/moebius/cmd/mobius@vX.Y.Z
```

This requires a local Go toolchain.

- local `go install` produces a `mobius` binary
- the published container image provides both `mobius` and the Unicode alias `møbius`
- GitLab CI examples below use the container image and the `møbius` alias

Print the installed build metadata:

```bash
mobius version
```

## Quickstart

Start with the full documentation hub: [docs/index.md](docs/index.md).

Run a local diff:

```bash
mobius diff --cluster kube-bravo
```

Render markdown output for copy/paste into a merge request:

```bash
mobius diff --cluster kube-bravo --output-format markdown
```

Inspect discovered clusters before diffing:

```bash
mobius clusters
```

Run a fast local preflight:

```bash
mobius doctor
```

If GitLab CI variables or GitLab tokens are present in your environment, `mobius doctor` also runs live GitLab publish-readiness checks.

Add `møbius comment` to a GitLab MR pipeline:

```yaml
mobius-diff:
  stage: test
  image: ghcr.io/sohooo/moebius:vX.Y.Z
  variables:
    GIT_DEPTH: "0"
    GITLAB_API_TOKEN: "${MOBIUS_GITLAB_API_TOKEN}"
  script:
    - git fetch origin "${CI_MERGE_REQUEST_TARGET_BRANCH_NAME}:${CI_MERGE_REQUEST_TARGET_BRANCH_NAME}"
    - |
      møbius comment \
        --base-ref "${CI_MERGE_REQUEST_TARGET_BRANCH_NAME}" \
        --output-dir .mobius-out
  artifacts:
    when: always
    paths:
      - .mobius-out/
```

This is the recommended production path:
- use a dedicated GitLab API token that can update merge request descriptions
- fetch the MR target branch explicitly
- keep `.mobius-out/` as the canonical debug surface

Detailed pipeline setup is in the [GitLab CI guide](docs/gitlab-ci.md).

For cluster ownership checks, see [architecture and decisions](docs/authorization-plan.md#architecture-and-decisions).
`mobius authorize --publish` puts approval status at the top of the MR description
and explains missing approvals in one comment. A trusted `mobius recheck` job
responds to approval, withdrawal and ownership policy webhooks.

For a repository that contains a single Helm chart instead of a cluster apps layout, use chart mode:

```bash
mobius diff --chart-path . --values-files values.yaml,values-ci.yaml
```

Chart mode compares the chart rendered at the merge-base with the current commit. It auto-detects a root `Chart.yaml` when no cluster layout is present, defaults to `values.yaml` if it exists, and publishes the same MR report format through `mobius comment`.

See the [documentation index](docs/index.md) to choose between cluster repository mode and single-chart mode.

Base ref behavior:
- `--base-ref` wins when set explicitly
- otherwise `møbius` tries `origin/HEAD`, then `main`, then `master`

## Documentation

Use [docs/index.md](docs/index.md) as the single entry point for setup, configuration, report interpretation, troubleshooting, releases, schema bundles, and sample outputs.

## What `møbius` Does

For each selected cluster, `møbius`:

1. loads layout configuration from built-in defaults, optional `config.yaml`, optional `MOBIUS_CONFIG_YAML`, optional `MOBIUS_APPS_FILES`, and targeted CLI overrides
2. resolves the merge-base with the configured base ref
3. renders each release with the Helm Go SDK
4. splits the rendered output into individual Kubernetes resources
5. compares baseline and current resources semantically and as raw text
6. validates current rendered resources offline using structural checks, embedded schemas, rendered CRD schemas, and semantic validators
7. renders the result as terminal output, markdown, or a GitLab MR description report

```mermaid
flowchart TD
    A["Load config"] --> B["Select clusters"]
    B --> C["Resolve merge-base"]
    C --> D["Build baseline workspace"]
    C --> E["Use current worktree"]
    D --> F["Load apps files"]
    E --> F
    F --> G["Render Helm releases"]
    G --> H["Split into resources"]
    H --> I["Compare baseline vs current"]
    I --> J["Terminal diff"]
    I --> K["Markdown report"]
    I --> L["GitLab MR comment"]
```

For single-chart repositories, `møbius` uses a synthetic `chart` cluster and one synthetic release so the same diff, validation, artifact, and GitLab report machinery applies.

## Releases and Updates

### Application releases

Maintainers verify changes with `make schema-verify verify vulncheck`, then create
and push a semver tag such as `vX.Y.Z`. The release workflow tests and scans the
artifacts before publishing:

- CLI archives for Linux and macOS on amd64 and arm64, with checksums, SBOMs and a checksum-signature bundle.
- A signed container image at `ghcr.io/sohooo/moebius:vX.Y.Z` for Linux amd64 only.
- A [GitHub release](https://github.com/sohooo/moebius/releases) with commit summaries, a full changelog link and download details.

On Apple Silicon, use the native macOS arm64 CLI. The [GitLab CE lab](dev/gitlab/README.md)
builds its own local Linux arm64 image from source.

The CLI can also be installed with
`go install github.com/sohooo/moebius/cmd/mobius@vX.Y.Z`.

### Automatic container security updates

Daily monitoring scans the latest application release's newest published container
revision. When Trivy finds HIGH/CRITICAL OS vulnerabilities with available fixes,
the security workflow rebuilds the released source with fresh stable Alpine
packages. Source verification, smoke tests and strict vulnerability scans must
pass before the Linux amd64 image is signed and published.

Successful refreshes receive a new tag: `vX.Y.Z-r1`, then `vX.Y.Z-r2`, and so on.
Previous tags remain unchanged. Each refresh gets a GitHub release describing the
addressed advisories, source commit and image digest. It does not replace the
application release marked **Latest**, change Go dependencies or republish CLI
archives. The binary still reports application version `vX.Y.Z`.

**Update your deployment's pinned image tag or digest to adopt a refresh.** For
example, use `ghcr.io/sohooo/moebius:vX.Y.Z-r1` once that revision is published.
Existing deployments do not switch automatically.

Failed refreshes alert without publishing an approved revision. Identical findings
are deduplicated while attempt history is available; changed findings or available
fixes can trigger another attempt. To explicitly retry unchanged findings:

```bash
gh workflow run security.yml --ref master -f retry_refresh=true
```

Monitoring also rebuilds current source weekly as a separate check; that weekly
build is not published. Unchanged findings remain visible in scan reports, with
weekly reminders, so a green monitoring run does not necessarily mean the image
has no vulnerabilities.

### Dependency updates

When the Renovate GitHub App is enabled, it proposes Go, Docker, GitHub Actions and
scanner updates weekly, with a seven-day cooldown and manual review. Automerge is
disabled. Application and Go dependency fixes ship through a new application
release; automatic container refreshes only update OS packages.

See the [release guide](docs/releases.md) for publication, signature verification
and recovery instructions, and the [security policy](SECURITY.md) for supported
versions, update rules and monitoring behavior.
