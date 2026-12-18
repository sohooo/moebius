"""Resolve published image revisions and plan deduplicated OS-package refreshes."""
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys

from monitor import image_arches, load_previous, trivy_findings

SEMVER = re.compile(r'v[0-9]+\.[0-9]+\.[0-9]+')


def gh(endpoint):
    return json.loads(subprocess.check_output(['gh', 'api', endpoint]))


def releases(repo):
    pages = json.loads(subprocess.check_output([
        'gh', 'api', '--paginate', '--slurp', f'repos/{repo}/releases?per_page=100']))
    return [release for page in pages for release in page]


def select(base, entries):
    if not SEMVER.fullmatch(base):
        raise ValueError('Latest application release must be vX.Y.Z')
    pattern = re.compile(re.escape(base) + r'-r([1-9][0-9]*)')
    revisions = [(int(m[1]), r) for r in entries
                 if (m := pattern.fullmatch(r['tag_name']))]
    published = [(n, r) for n, r in revisions if not r['draft'] and not r['prerelease']]
    current = max(published, default=(0, {'tag_name': base}), key=lambda r: r[0])[1]['tag_name']
    next_tag = f'{base}-r{max((n for n, _ in revisions), default=0) + 1}'
    return current, next_tag


def findings(root, base=None):
    result = {}
    for arch in image_arches(base):
        report = json.loads((root / f'published-image-{arch}' / 'image.json').read_text())
        trivy_findings(report)  # Fail closed on unsupported/incomplete scans.
        os_results = [r for r in report['Results'] if r.get('Class') == 'os-pkgs']
        if not os_results:
            raise ValueError('Missing OS package scan')
        result[arch] = sorted({json.dumps({
            'id': v['VulnerabilityID'], 'package': v['PkgName'],
            'installed': v['InstalledVersion'], 'fixed': v.get('FixedVersion', ''),
            'severity': v['Severity'],
        }, sort_keys=True) for r in os_results for v in (r.get('Vulnerabilities') or [])
            if v['Severity'] in ('HIGH', 'CRITICAL')})
    return result


def plan(base, image_ref, scanned, previous, retry=False):
    fingerprint = hashlib.sha256(json.dumps([base, image_ref, scanned], sort_keys=True).encode()).hexdigest()
    fixable = any(json.loads(v)['fixed'] for values in scanned.values() for v in values)
    attempted = (previous or {}).get('attempted', [])
    run = fixable and (retry or fingerprint not in attempted)
    state = {'attempted': sorted(set(attempted) | ({fingerprint} if run else set()))}
    return run, state


def outputs(**values):
    with open(os.environ['GITHUB_OUTPUT'], 'a') as f:
        for key, value in values.items():
            f.write(f'{key}={value}\n')


def main():
    repo = os.environ['GITHUB_REPOSITORY']
    if sys.argv[1] == 'resolve':
        base = gh(f'repos/{repo}/releases/latest')['tag_name']
        entries = releases(repo)
        # Reserved refs survive a failed publication and must never be reused.
        pages = json.loads(subprocess.check_output([
            'gh', 'api', '--paginate', '--slurp', f'repos/{repo}/git/matching-refs/tags/{base}-r?per_page=100']))
        refs = [ref for page in pages for ref in page]
        entries += [{'tag_name': ref['ref'].removeprefix('refs/tags/'),
                     'draft': True, 'prerelease': False} for ref in refs]
        current, revision = select(base, entries)
        outputs(arches=json.dumps(image_arches(base)), base=base, current=current, revision=revision)
    elif sys.argv[1] == 'plan':
        root = Path('reports')
        refs = [(root / f'published-image-{a}' / 'scanned-image.txt').read_text()
                for a in image_arches(os.environ['BASE_TAG'])]
        if len(set(refs)) != 1:
            raise ValueError('Architectures scanned different images')
        scanned = findings(root, os.environ['BASE_TAG'])
        previous = load_previous(repo, os.environ['GITHUB_RUN_ID'], 'security-refresh-state')
        run, state = plan(os.environ['BASE_TAG'], refs[0], scanned, previous,
                          os.environ.get('RETRY_REFRESH') == 'true')
        Path('refresh-state').mkdir(exist_ok=True)
        Path('refresh-state/state.json').write_text(json.dumps(state) + '\n')
        Path('refresh-state/findings.json').write_text(json.dumps(scanned) + '\n')
        outputs(refresh=str(run).lower())
        print('OS package refresh requested' if run else 'No new fixable OS findings to rebuild')
    elif sys.argv[1] == 'notes':
        base, revision = os.environ['BASE_TAG'], os.environ['REVISION_TAG']
        scanned = json.loads(Path('refresh-state/findings.json').read_text())
        lines = [f'## Container security refresh: {revision}', '',
                 f'Rebuilt application **{base}** from commit `{os.environ["COMMIT"]}` with fresh stable Alpine packages.',
                 'Application source and Go dependency versions are unchanged. CLI archives remain on the application release.', '',
                 '### Addressed findings', '']
        for item in sorted(set().union(*map(set, scanned.values()))):
            v = json.loads(item)
            lines.append(f'- {v["id"]}: `{v["package"]}` {v["installed"]}; scanner-listed fix: {v["fixed"] or "unavailable"}.')
        platforms = ' and '.join('linux/' + a for a in image_arches(base))
        lines += ['', f'{platforms} passed smoke tests and strict HIGH/CRITICAL vulnerability gates.',
                  'The image index is signed; per-architecture SBOM/provenance attestations are attached to the image.', '',
                  f'Image: `ghcr.io/{repo}:{revision}`', '',
                  f'Immutable reference: `{Path("reports/image-digest.txt").read_text().strip()}`', '',
                  f'[Application release](https://github.com/{repo}/releases/tag/{base})',
                  f'[Build and scan reports](https://github.com/{repo}/actions/runs/{os.environ["GITHUB_RUN_ID"]})', '',
                  'Existing image tags are unchanged. Update your pinned tag or digest to adopt this refresh.', '']
        Path('refresh-notes.md').write_text('\n'.join(lines))
    else:
        raise ValueError('Unknown command')


if __name__ == '__main__':
    main()
