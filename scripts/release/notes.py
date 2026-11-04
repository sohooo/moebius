"""Generate useful release notes even for direct commits without pull requests."""
import os
import re
import subprocess
import sys


def git(*args):
    return subprocess.check_output(['git', *args], text=True).strip()


def notes(tag, repo):
    if not re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', tag):
        raise ValueError('Expected an application semver tag')
    tags = git('tag', '--merged', tag, '--sort=-version:refname').splitlines()
    version = lambda value: tuple(map(int, value[1:].split('.')))
    previous = next((t for t in tags if re.fullmatch(r'v[0-9]+\.[0-9]+\.[0-9]+', t)
                     and version(t) < version(tag)), None)
    commits = git('log', '--reverse', '--no-merges', '--format=%H%x09%s',
                  f'{previous}..{tag}' if previous else tag).splitlines()
    lines = [f'## Changes in {tag}', '']
    for commit in commits:
        sha, subject = commit.split('\t', 1)
        lines.append(f'- {subject} ([{sha[:7]}](https://github.com/{repo}/commit/{sha}))')
    if not commits:
        lines.append('- Rebuilt release artifacts; no application commits since the previous release.')
    if previous:
        lines += ['', f'[Full changelog](https://github.com/{repo}/compare/{previous}...{tag})']
    lines += ['', '## Downloads', '',
              '- CLI archives: Linux and macOS, amd64 and arm64.',
              f'- Container: `ghcr.io/{repo}:{tag}` (linux/amd64 and linux/arm64).',
              '- Checksums, CycloneDX SBOMs, and a Sigstore checksum-signature bundle accompany the archives.',
              '- Release binaries and container images passed vulnerability gates; the container index is signed.', '']
    return '\n'.join(lines)


if __name__ == '__main__':
    print(notes(sys.argv[1], os.environ.get('GITHUB_REPOSITORY', 'sohooo/moebius')))
