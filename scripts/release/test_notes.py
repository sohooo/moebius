import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from notes import notes


class NotesTests(unittest.TestCase):
    def test_direct_commits_and_revision_tags(self):
        previous = os.getcwd()
        with tempfile.TemporaryDirectory() as directory:
            try:
                os.chdir(directory)
                def git(*args):
                    subprocess.run(['git', *args], check=True, capture_output=True)
                git('init')
                git('config', 'user.email', 'test@example.com')
                git('config', 'user.name', 'Test')
                git('commit', '--allow-empty', '-m', 'Initial application')
                git('tag', 'v1.0.0')
                git('tag', 'v1.0.0-r9')
                git('commit', '--allow-empty', '-m', 'fix: correct output')
                git('tag', 'v1.0.1')
                body = notes('v1.0.1', 'owner/repo')
                self.assertIn('fix: correct output', body)
                self.assertNotIn('Initial application', body)
                self.assertIn('compare/v1.0.0...v1.0.1', body)
                self.assertNotIn('-r9', body)
                self.assertIn('Linux and macOS, amd64 and arm64', body)
                self.assertIn('linux/amd64 only', body)
                self.assertNotIn('linux/arm64', body)
                self.assertIn('Initial application', notes('v1.0.0', 'owner/repo'))
            finally:
                os.chdir(previous)
