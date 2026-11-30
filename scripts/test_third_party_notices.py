import json
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
from unittest import mock
import zipfile

import scripts.third_party_notices as notices
import unittest

ROOT = Path(__file__).resolve().parents[1]
SCRIPT = ROOT / 'scripts' / 'third_party_notices.py'


class NoticePackagingTest(unittest.TestCase):
    def test_go_output_uses_utf8_on_windows_and_rejects_invalid_bytes(self):
        output = 'module: café\n'
        with mock.patch.object(notices.subprocess, 'run', return_value=subprocess.CompletedProcess(
            ['go'], 0, output.encode('utf-8'), b'',
        )):
            self.assertEqual(notices.go('version'), output)
        with mock.patch.object(notices.subprocess, 'run', return_value=subprocess.CompletedProcess(
            ['go'], 0, b'\xff', b'',
        )):
            with self.assertRaises(UnicodeDecodeError):
                notices.go('version')

    def test_ci_uploads_notices_and_checks_them_before_upload(self):
        workflow = (ROOT / '.github' / 'workflows' / 'ci.yml').read_text()
        self.assertIn('scripts/third_party_notices.py', workflow)
        self.assertIn('THIRD_PARTY_NOTICES.txt', workflow)
        self.assertIn('test -s THIRD_PARTY_NOTICES.txt', workflow)
        self.assertIn('gofmt -l main.go internal/clockoli internal/activitystore', workflow)
        self.assertIn('go test ./internal/clockoli ./internal/activitystore', workflow)

    def test_generation_is_repeatable_and_failure_does_not_publish_partial_output(self):
        with tempfile.TemporaryDirectory() as temp:
            output = Path(temp) / 'notices.txt'
            command = [sys.executable, str(SCRIPT), '--output', str(output)]
            first = subprocess.run(command, cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(first.returncode, 0, first.stderr)
            content = output.read_bytes()
            checksum = (ROOT / 'go.sum').read_bytes()
            self.assertIn(b'github.com/juju/mutex', content)
            self.assertIn(b'github.com/juju/errors', content)
            self.assertIn(b'LICENSE-3RD-PARTY.md', content)
            self.assertIn(b'NOTICE-CLOCKOLI', content)
            self.assertIn(b'Copyright (c) 2026 Clockoli contributors.', content)
            self.assertIn(b'----- zstd/internal/xxhash/LICENSE.txt -----', content)
            self.assertIn(b'----- internal/snapref/LICENSE -----', content)
            self.assertIn(b'licenses/GPL-3.0.txt', content)
            second = subprocess.run(command, cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(second.returncode, 0, second.stderr)
            self.assertEqual(content, output.read_bytes())
            self.assertEqual(checksum, (ROOT / 'go.sum').read_bytes())

    def test_nested_notices_are_included_once_without_testdata(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            (root / 'go.mod').write_text('module example.org/main\n')
            (root / 'go.sum').write_text('example.org/dependency v1 h1:fixture\n')
            (root / 'licenses').mkdir()
            shutil.copyfile(ROOT / 'licenses' / 'GPL-3.0.txt', root / 'licenses' / 'GPL-3.0.txt')
            module = root / 'dependency'
            (module / 'internal' / 'widget').mkdir(parents=True)
            (module / 'testdata').mkdir()
            (module / 'LICENSE').write_text('ROOT NOTICE\n')
            (module / 'internal' / 'widget' / 'LICENSE.txt').write_text('NESTED MIT NOTICE\n')
            (module / 'internal' / 'widget' / 'COPYING').write_text('ROOT NOTICE\n')
            (module / 'testdata' / 'LICENSE').write_text('TEST FIXTURE ONLY\n')
            main = {'Path': 'example.org/main', 'Main': True}
            dependency = {'Path': 'example.org/dependency', 'Version': 'v1', 'Dir': str(module)}

            def fake_go(*args):
                if '-m' in args:
                    return '\n'.join(json.dumps(x) for x in (main, dependency))
                if '-deps' in args:
                    return json.dumps({'ImportPath': 'example.org/dependency/internal/widget', 'Module': dependency})
                return ''

            with mock.patch.object(notices, 'ROOT', root), mock.patch.object(notices, 'go', side_effect=fake_go):
                text = notices.inventory()
            self.assertIn('----- internal/widget/LICENSE.txt -----\nNESTED MIT NOTICE', text)
            self.assertIn('internal/widget/COPYING', text)
            self.assertEqual(text.count('ROOT NOTICE'), 1)
            self.assertNotIn('TEST FIXTURE ONLY', text)

    def test_local_archive_matches_workflow_files_and_contents(self):
        workflow = (ROOT / '.github' / 'workflows' / 'ci.yml').read_text()
        self.assertIn('binary: clockoli\n', workflow)
        self.assertIn('binary: clockoli.exe\n', workflow)
        upload = workflow.split('actions/upload-artifact@', 1)[1]
        paths = upload.split('path: |', 1)[1].split('if-no-files-found:', 1)[0].splitlines()
        self.assertEqual({p.strip() for p in paths if p.strip()},
                         {'${{ matrix.binary }}', 'LICENSE', 'UPSTREAM.txt',
                          'THIRD_PARTY_NOTICES.txt', 'licenses/GPL-3.0.txt',
                          'SOURCE_AVAILABILITY.txt', 'SQLITE_FORK_SOURCE.tar.gz'})
        self.assertIn('git archive --format=tar.gz', workflow)
        self.assertIn('third_party/modernc-sqlite', workflow)
        source_help = (ROOT / 'SOURCE_AVAILABILITY.txt').read_text()
        self.assertIn('github.com/hashicorp/golang-lru/tree/v2.0.7', source_help)
        self.assertIn('SQLITE_FORK_SOURCE.tar.gz', source_help)
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            notices_path = root / 'THIRD_PARTY_NOTICES.txt'
            run = subprocess.run([sys.executable, str(SCRIPT), '--output', str(notices_path)],
                                 cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(run.returncode, 0, run.stderr)
            binary = 'clockoli.exe' if sys.platform == 'win32' else 'clockoli'
            built = root / binary
            run = subprocess.run(['go', 'build', '-trimpath', '-o', str(built), '.'],
                                 cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(run.returncode, 0, run.stderr)
            fork_archive = root / 'SQLITE_FORK_SOURCE.tar.gz'
            with tarfile.open(fork_archive, 'w:gz') as tar:
                tar.add(ROOT / 'third_party/modernc-sqlite', arcname='third_party/modernc-sqlite')
            with tarfile.open(fork_archive) as tar:
                self.assertTrue({'third_party/modernc-sqlite/LICENSE',
                                 'third_party/modernc-sqlite/LICENSE-3RD-PARTY.md',
                                 'third_party/modernc-sqlite/NOTICE-CLOCKOLI'} <= set(tar.getnames()))
            archive = root / 'local-artifact.zip'
            members = {binary: built.read_bytes(),
                       'LICENSE': (ROOT / 'LICENSE').read_bytes(),
                       'UPSTREAM.txt': (ROOT / 'UPSTREAM.txt').read_bytes(),
                       'THIRD_PARTY_NOTICES.txt': notices_path.read_bytes(),
                       'licenses/GPL-3.0.txt': (ROOT / 'licenses' / 'GPL-3.0.txt').read_bytes(),
                       'SOURCE_AVAILABILITY.txt': (ROOT / 'SOURCE_AVAILABILITY.txt').read_bytes(),
                       'SQLITE_FORK_SOURCE.tar.gz': fork_archive.read_bytes()}
            with zipfile.ZipFile(archive, 'w') as zipped:
                for name, data in members.items():
                    zipped.writestr(name, data)
            with zipfile.ZipFile(archive) as zipped:
                self.assertEqual(set(zipped.namelist()), set(members))
                for name, expected in members.items():
                    self.assertEqual(zipped.read(name), expected)
                self.assertIn(b'GNU GENERAL PUBLIC LICENSE', zipped.read('licenses/GPL-3.0.txt'))
                self.assertIn(b'Version 3, 29 June 2007', zipped.read('licenses/GPL-3.0.txt'))
                self.assertIn(b'internal/snapref/LICENSE', zipped.read('THIRD_PARTY_NOTICES.txt'))
                self.assertIn(b'NOTICE-CLOCKOLI', zipped.read('THIRD_PARTY_NOTICES.txt'))

    def test_missing_license_fails_and_removes_stale_output(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            (root / 'go.mod').write_text('module example.org/main\n')
            (root / 'go.sum').write_text('example.org/dependency v1 h1:fixture\n')
            (root / 'licenses').mkdir()
            shutil.copyfile(ROOT / 'licenses' / 'GPL-3.0.txt', root / 'licenses' / 'GPL-3.0.txt')
            module = root / 'dependency'
            module.mkdir()
            output = root / 'notices.txt'
            output.write_text('stale')
            main = {'Path': 'example.org/main', 'Main': True}
            dependency = {'Path': 'example.org/dependency', 'Version': 'v1', 'Dir': str(module)}

            def fake_go(*args):
                if '-m' in args:
                    return '\n'.join(json.dumps(x) for x in (main, dependency))
                if '-deps' in args:
                    return json.dumps({'ImportPath': 'example.org/dependency/pkg', 'Module': dependency})
                return ''

            with mock.patch.object(notices, 'ROOT', root), mock.patch.object(notices, 'go', side_effect=fake_go), mock.patch.object(sys, 'argv', ['notices', '--output', str(output)]):
                self.assertEqual(notices.main(), 1)
            self.assertFalse(output.exists())

    def test_missing_gpl_text_fails_and_removes_stale_output(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            output = root / 'notices.txt'
            output.write_text('stale')
            with mock.patch.object(notices, 'ROOT', root), mock.patch.object(sys, 'argv', ['notices', '--output', str(output)]):
                self.assertEqual(notices.main(), 1)
            self.assertFalse(output.exists())


if __name__ == '__main__':
    unittest.main()
