import json
from pathlib import Path
import tempfile
import unittest
from refresh import findings, plan, select


class RefreshTests(unittest.TestCase):
    def test_revision_selection_drafts_and_other_releases(self):
        entries = [{'tag_name': tag, 'draft': draft, 'prerelease': pre} for tag, draft, pre in [
            ('v1.4.2-r2', False, False), ('v1.4.2-r10', False, False),
            ('v1.4.2-r11', True, False), ('v1.4.3-r99', False, False),
            ('v1.4.2-r12', False, True)]]
        self.assertEqual(select('v1.4.2', entries), ('v1.4.2-r10', 'v1.4.2-r13'))
        self.assertEqual(select('v1.4.3', []), ('v1.4.3', 'v1.4.3-r1'))
        with self.assertRaises(ValueError):
            select('v1.4.2-r1', entries)

    def test_attempt_dedup_fix_change_digest_change_and_manual_retry(self):
        scanned = {'amd64': [json.dumps({'fixed': '2'})], 'arm64': []}
        run, state = plan('v1.2.3', 'digest1', scanned, None)
        self.assertTrue(run)
        self.assertFalse(plan('v1.2.3', 'digest1', scanned, state)[0])
        self.assertTrue(plan('v1.2.3', 'digest1', scanned, state, retry=True)[0])
        self.assertTrue(plan('v1.2.3', 'digest2', scanned, state)[0])
        self.assertTrue(plan('v1.2.3', 'digest1', {'amd64': [json.dumps({'fixed': '3'})]}, state)[0])
        self.assertFalse(plan('v1.2.3', 'digest1', {'amd64': [json.dumps({'fixed': ''})]}, state)[0])
        self.assertFalse(plan('v1.2.3', 'digest1', {}, state, retry=True)[0])

    def test_only_fixable_high_os_findings_trigger_and_reports_fail_closed(self):
        v = {'VulnerabilityID': 'CVE-test', 'PkgName': 'libcurl',
             'InstalledVersion': '1', 'FixedVersion': '2', 'Severity': 'HIGH'}
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for arch in ('amd64', 'arm64'):
                folder = root / f'published-image-{arch}'
                folder.mkdir()
                report = {'Results': [
                    {'Type': 'gobinary', 'Vulnerabilities': [v]},
                    {'Class': 'os-pkgs', 'Vulnerabilities': [{**v, 'Severity': 'MEDIUM'}]}]}
                (folder / 'image.json').write_text(json.dumps(report))
                if arch == 'amd64':
                    self.assertEqual(findings(root, 'v1.4.8'), {'amd64': []})
                    self.assertEqual(findings(root, 'v1.5.0'), {'amd64': []})
                    for tag in ('v1.4.9', 'v1.5.1'):
                        with self.assertRaises(FileNotFoundError):
                            findings(root, tag)
            self.assertFalse(plan('v1.2.3', 'digest', findings(root), None)[0])
            report['Results'][1]['Vulnerabilities'] = [v, v]
            (folder / 'image.json').write_text(json.dumps(report))
            self.assertTrue(plan('v1.2.3', 'digest', findings(root), None)[0])
            self.assertEqual(len(findings(root)['arm64']), 1)
            (folder / 'image.json').write_text('{"Results": []}')
            with self.assertRaises(ValueError):
                findings(root)
