"""Exercise the real publication shell with fake external services."""
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parent / 'publish-refresh.sh'
STUB = r'''
import json, os, pathlib, sys
name = pathlib.Path(sys.argv[0]).name
args = sys.argv[1:]
with open('commands.jsonl', 'a') as f:
    f.write(json.dumps([name, args, os.environ.get('SECURITY_MONITOR_ONLY')]) + '\n')
if name == 'docker':
    if args[:2] == ['buildx', 'build']:
        pathlib.Path(args[args.index('--metadata-file') + 1]).write_text('{"containerimage.digest":"sha256:test"}')
if name == 'bash' and 'smoke.sh' in args[0] and os.environ.get('FAIL_SMOKE') == 'true':
    sys.exit(1)
if name == 'bash' and 'scan.sh' in args[0] and os.environ.get('FAIL_SCAN') == 'true':
    sys.exit(1)
if name == 'cosign' and os.environ.get('FAIL_SIGN') == 'true':
    sys.exit(1)
if name == 'gh' and args[0] == 'api' and '/releases/latest' in args[1]:
    print(os.environ.get('LATEST', 'v1.4.2'))
if name == 'gh' and '--method' in args and os.environ.get('REF_EXISTS') == 'true':
    sys.exit(1)
if name == 'python3':
    pathlib.Path('refresh-notes.md').write_text('Security refresh notes')
'''


class PublicationTests(unittest.TestCase):
    def execute(self, **extra):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            bin_dir = root / 'bin'
            bin_dir.mkdir()
            for name in ('docker', 'gh', 'cosign', 'bash', 'python3'):
                tool = bin_dir / name
                tool.write_text(f'#!{sys.executable}\n' + STUB)
                tool.chmod(0o755)
            env = {**os.environ, 'PATH': f'{bin_dir}:' + os.environ['PATH'],
                   'BASE_TAG': 'v1.4.2', 'REVISION_TAG': 'v1.4.2-r1', 'COMMIT': 'abc',
                   'GITHUB_REPOSITORY': 'owner/repo', 'GITHUB_SERVER_URL': 'https://github.com',
                   'GITHUB_RUN_ID': '123', 'GITHUB_RUN_ATTEMPT': '1',
                   'GITHUB_STEP_SUMMARY': str(root / 'summary'),
                   'SECURITY_MONITOR_ONLY': 'true', **extra}
            result = subprocess.run(['/bin/bash', str(SCRIPT)], cwd=root, env=env, capture_output=True, text=True)
            log = root / 'commands.jsonl'
            import json
            commands = [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []
            return result, commands

    def test_success_builds_only_amd64_before_publication(self):
        result, calls = self.execute()
        self.assertEqual(result.returncode, 0, result.stderr)
        builds = [args for name, args, _ in calls if name == 'docker' and args[:2] == ['buildx', 'build']]
        self.assertEqual([args[args.index('--platform') + 1] for args in builds], ['linux/amd64'])
        for args in builds:
            self.assertIn('--no-cache', args)
            self.assertIn('MOBIUS_VERSION=v1.4.2', args)
            self.assertEqual(args[-1], 'release-source')
        scans = [i for i, (name, args, strict) in enumerate(calls) if name == 'bash' and 'scan.sh' in args[0]]
        self.assertEqual(len(scans), 1)
        ref = 'ghcr.io/owner/repo@sha256:test'
        self.assertEqual(calls[scans[0]][1][-3:], [ref, 'reports/amd64', 'linux/amd64'])
        sign = next(i for i, (name, args, _) in enumerate(calls) if name == 'cosign' and args[-1] == ref)
        self.assertGreater(sign, scans[0])
        promote = [args for name, args, _ in calls if name == 'docker' and args[:3] == ['buildx', 'imagetools', 'create']]
        self.assertEqual([args[-1] for args in promote], [ref])
        self.assertTrue(all(strict == 'false' for _, _, strict in calls))
        reserve = next(i for i, (name, args, _) in enumerate(calls) if name == 'gh' and '--method' in args)
        self.assertGreater(reserve, sign)
        release = [args for name, args, _ in calls if name == 'gh' and args[:2] == ['release', 'create']]
        self.assertIn('--latest=false', release[0])
        self.assertIn('--verify-tag', release[0])

    def test_legacy_override_cannot_enable_arm64(self):
        result, calls = self.execute(IMAGE_ARCHES='amd64 arm64')
        self.assertEqual(result.returncode, 0, result.stderr)
        scans = [args[-1] for name, args, _ in calls if name == 'bash' and 'scan.sh' in args[0]]
        self.assertEqual(scans, ['linux/amd64'])

    def test_failed_gates_and_existing_refs_never_promote(self):
        for failure in ({'FAIL_SMOKE': 'true'}, {'FAIL_SCAN': 'true'}, {'FAIL_SIGN': 'true'},
                        {'LATEST': 'v1.4.3'}, {'REF_EXISTS': 'true'}):
            with self.subTest(failure=failure):
                result, calls = self.execute(**failure)
                self.assertNotEqual(result.returncode, 0)
                for name, args, _ in calls:
                    self.assertFalse(name == 'gh' and args[:2] == ['release', 'create'])
                    if name == 'docker' and args[:3] == ['buildx', 'imagetools', 'create']:
                        self.assertNotIn('ghcr.io/owner/repo:v1.4.2-r1', args)
