import json
import hashlib
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock
import zipfile

import scripts.third_party_notices as notices

ROOT = Path(__file__).resolve().parents[1]


class NoticeTests(unittest.TestCase):
    def test_go_output_is_decoded_as_utf8_independent_of_host_locale(self):
        output = 'module name: café\n'
        with mock.patch.object(notices.subprocess, 'run', return_value=subprocess.CompletedProcess(
            ['go'], 0, output.encode('utf-8'), b'',
        )):
            self.assertEqual(notices.go('version'), output)
        with mock.patch.object(notices.subprocess, 'run', return_value=subprocess.CompletedProcess(
            ['go'], 0, b'\xff', b'',
        )):
            with self.assertRaises(UnicodeDecodeError):
                notices.go('version')

    def test_graph_and_binary_must_match_exactly(self):
        resolved = {'example.org/dep': {'Path': 'example.org/dep', 'Version': 'v1', 'Sum': 'h1:abc'}}
        packages = [{'ImportPath': 'example.org/dep/pkg', 'Module': resolved['example.org/dep']}]
        info = '\tpath\texample.org/main\n\tmod\texample.org/main\t(devel)\t\n\tdep\texample.org/dep\tv1\th1:abc\n\tbuild\tGOOS=darwin\n\tbuild\tGOARCH=arm64\n'
        self.assertEqual(notices.verify_graph(resolved, packages, info, 'example.org/main', 'darwin', 'arm64'), {'example.org/dep'})
        for altered in (info.replace('v1', 'v2'), info.replace('h1:abc', 'h1:wrong'), info.replace('GOOS=darwin', 'GOOS=linux'), info.replace('\tdep\texample.org/dep\tv1\th1:abc\n', '')):
            with self.subTest(altered=altered), self.assertRaises(ValueError):
                notices.verify_graph(resolved, packages, altered, 'example.org/main', 'darwin', 'arm64')
        with self.assertRaises(ValueError):
            notices.verify_graph(resolved, packages + [{'ImportPath': 'example.org/other/pkg', 'Module': {'Path': 'example.org/other', 'Version': 'v1'}}], info, 'example.org/main', 'darwin', 'arm64')

    def test_replacements_require_matching_build_metadata(self):
        replacement = {'Path': 'example.org/fork', 'Version': 'v2', 'Sum': 'h1:fork'}
        module = {'Path': 'example.org/dep', 'Version': 'v1', 'Replace': replacement}
        info = '\tpath\texample.org/main\n\tmod\texample.org/main\t(devel)\t\n\tdep\texample.org/dep\tv1\n\t=>\texample.org/fork\tv2\th1:fork\n\tbuild\tGOOS=darwin\n\tbuild\tGOARCH=arm64\n'
        packages = [{'ImportPath': 'example.org/dep/pkg', 'Module': module}]
        self.assertEqual(notices.verify_graph({'example.org/dep': module}, packages, info, 'example.org/main', 'darwin', 'arm64'), {'example.org/dep'})
        with self.assertRaises(ValueError):
            notices.verify_graph({'example.org/dep': module}, packages, info.replace('h1:fork', 'h1:wrong'), 'example.org/main', 'darwin', 'arm64')
        local = {'Path': 'example.org/dep', 'Version': 'v1', 'Replace': {'Path': './third_party/dep'}}
        local_info = info.replace('example.org/fork\tv2\th1:fork', './third_party/dep\t(devel)')
        self.assertEqual(notices.verify_graph({'example.org/dep': local}, [{'ImportPath': 'example.org/dep/pkg', 'Module': local}], local_info, 'example.org/main', 'darwin', 'arm64'), {'example.org/dep'})

    def test_juju_is_rejected_even_when_not_compiled_or_replaced(self):
        for module in ({'Path': 'github.com/juju/mutex', 'Version': 'v1'}, {'Path': 'example.org/mutex', 'Version': 'v1', 'Replace': {'Path': 'github.com/juju/mutex', 'Version': 'v1'}}):
            with self.subTest(module=module), self.assertRaisesRegex(ValueError, 'Juju'):
                notices.reject_juju([module])

    def test_missing_notice_fails_and_deletes_stale_outputs(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            module_dir = root / 'module'
            module_dir.mkdir()
            output = root / 'THIRD_PARTY_NOTICES.txt'
            graph = root / 'COMPILED_DEPENDENCIES.json'
            output.write_text('stale')
            graph.write_text('stale')
            with self.assertRaisesRegex(ValueError, 'no license/notice'):
                notices.render_notices([{'Path': 'example.org/dep', 'Version': 'v1', 'Dir': str(module_dir)}], {'example.org/dep'})
            with mock.patch.object(notices, 'generate', side_effect=ValueError('no license/notice')), mock.patch.object(sys, 'argv', ['notices', '--binary', 'missing', '--output', str(output), '--graph-output', str(graph)]):
                self.assertEqual(notices.main(), 1)
            self.assertFalse(output.exists())
            self.assertFalse(graph.exists())

    def test_nested_notices_are_deterministic_and_skip_fixtures(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'sub').mkdir()
            (root / 'testdata').mkdir()
            (root / 'LICENSE').write_text('ROOT NOTICE\n')
            (root / 'sub' / 'COPYING').write_text('NESTED NOTICE\n')
            (root / 'sub' / 'COPYRIGHT').write_text('Copyright fixture author\n')
            (root / 'testdata' / 'LICENSE').write_text('FIXTURE\n')
            modules = [{'Path': 'example.org/dep', 'Version': 'v1', 'Dir': str(root)}]
            first = notices.render_notices(modules, {'example.org/dep'})
            self.assertEqual(first, notices.render_notices(modules, {'example.org/dep'}))
            self.assertIn('NESTED NOTICE', first)
            self.assertIn('Copyright fixture author', first)
            self.assertNotIn('FIXTURE', first)

    def test_ci_artifact_inventory_and_native_matrix(self):
        workflow = (ROOT / '.github/workflows/ci.yml').read_text()
        for os_name in ('ubuntu-latest', 'macos-latest', 'macos-26-intel', 'windows-latest'):
            self.assertIn('os: ' + os_name, workflow)
        for arch in ('arm64', 'amd64'):
            self.assertIn(f'artifact: clockoli-macos-{arch}\n            goarch: {arch}', workflow)
        upload = workflow.split('actions/upload-artifact@')[1].split('if-no-files-found:')[0]
        paths = upload.split('path: |')[1].splitlines()
        expected = {'${{ matrix.binary }}', 'LICENSE', 'UPSTREAM.txt', 'THIRD_PARTY_NOTICES.txt', 'COMPILED_DEPENDENCIES.json', 'SOURCE_AVAILABILITY.txt'}
        expected.update({'SQLITE_FORK_SOURCE.tar.gz', 'SHA256SUMS'})
        self.assertEqual({path.strip() for path in paths if path.strip()}, expected)
        source_help = (ROOT / 'SOURCE_AVAILABILITY.txt').read_text()
        self.assertIn('github.com/hashicorp/golang-lru/tree/v2.0.7', source_help)
        self.assertIn('MPL-2.0', source_help)
        self.assertIn('--binary ${{ matrix.binary }}', workflow)
        self.assertIn('go test ./internal/clockoli', workflow)
        self.assertIn('test -s COMPILED_DEPENDENCIES.json', workflow)
        self.assertIn('go test ./internal/clockoli ./internal/activitystore ./internal/activitycollect ./internal/processlock', workflow)
        self.assertIn('go test modernc.org/sqlite', workflow)
        self.assertIn('git -c core.autocrlf=false archive --format=tar.gz --output=SQLITE_FORK_SOURCE.tar.gz HEAD third_party/modernc-sqlite', workflow)
        self.assertNotIn('licenses/GPL-3.0.txt\n', upload)

    def test_committed_fork_archive_contains_exact_source_and_notices(self):
        """Check the same git archive operation CI uses, including file content."""
        with tempfile.TemporaryDirectory() as tmp:
            fork_archive = Path(tmp) / 'SQLITE_FORK_SOURCE.tar.gz'
            result = subprocess.run(['git', '-c', 'core.autocrlf=false', 'archive', '--format=tar.gz', f'--output={fork_archive}',
                                     'HEAD', 'third_party/modernc-sqlite'], cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            tree = subprocess.run(['git', 'ls-tree', '-r', '-z', 'HEAD', '--', 'third_party/modernc-sqlite'],
                                  cwd=ROOT, capture_output=True, check=True).stdout
            committed = {}
            for entry in tree.split(b'\x00'):
                if entry:
                    metadata, path = entry.split(b'\t', 1)
                    mode, kind, oid = metadata.split()
                    self.assertEqual((mode, kind), (b'100644', b'blob'))
                    committed[path.decode()] = oid.decode()
            self.assertTrue(committed)
            with tarfile.open(fork_archive, 'r:gz') as archive:
                files = {item.name: item for item in archive if item.isfile()}
                self.assertEqual(set(files), set(committed))
                for name, item in files.items():
                    source = archive.extractfile(item)
                    if source is None:
                        self.fail(f'missing archived source: {name}')
                    data = source.read()
                    blob = hashlib.sha1(b'blob ' + str(len(data)).encode() + b'\x00' + data).hexdigest()
                    self.assertEqual(blob, committed[name], name)
                for name in ('LICENSE', 'LICENSE-3RD-PARTY.md', 'NOTICE-CLOCKOLI',
                             'opened_identity_unix.go', 'opened_identity_windows.go', 'fcntl.go'):
                    self.assertIn('third_party/modernc-sqlite/' + name, files)
            self.assertIn('SQLITE_FORK_SOURCE.tar.gz', (ROOT / 'SOURCE_AVAILABILITY.txt').read_text())

    def test_real_native_build_and_repeatable_inventory(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            binary = root / 'clockoli'
            build = subprocess.run(['go', 'build', '-trimpath', '-o', str(binary), '.'], cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(build.returncode, 0, build.stderr)
            notice = root / 'THIRD_PARTY_NOTICES.txt'
            graph = root / 'COMPILED_DEPENDENCIES.json'
            command = [sys.executable, str(ROOT / 'scripts/third_party_notices.py'), '--binary', str(binary), '--output', str(notice), '--graph-output', str(graph)]
            for attempt in range(2):
                run = subprocess.run(command, cwd=ROOT, capture_output=True, text=True)
                self.assertEqual(run.returncode, 0, run.stderr)
                if attempt == 0:
                    originals = (notice.read_bytes(), graph.read_bytes())
                else:
                    self.assertEqual(originals, (notice.read_bytes(), graph.read_bytes()))
            self.assertNotIn(b'github.com/juju/', notice.read_bytes())
            self.assertIn(b'----- LICENSE-3RD-PARTY.md -----', notice.read_bytes())
            self.assertIn(b'----- NOTICE-CLOCKOLI -----', notice.read_bytes())
            self.assertIn(b'Copyright (c) 2026 Clockoli contributors.', notice.read_bytes())
            self.assertIn(b'----- internal/snapref/LICENSE -----', notice.read_bytes())
            self.assertIn(b'----- zstd/internal/xxhash/LICENSE.txt -----', notice.read_bytes())
            self.assertNotIn(b'licenses/GPL-3.0.txt', notice.read_bytes())
            manifest = json.loads(graph.read_text())
            self.assertTrue(manifest['compiled_modules'])
            self.assertEqual(manifest['binary_sha256'], notices.hashlib.sha256(binary.read_bytes()).hexdigest())
            self.assertEqual(manifest['main_module'], 'github.com/Clockoli/cli')
            self.assertEqual(manifest['compiled_module_count'], len(manifest['compiled_modules']))
            sqlite = next(module for module in manifest['compiled_modules'] if module['path'] == 'modernc.org/sqlite')
            self.assertEqual(sqlite['replacement']['path'], './third_party/modernc-sqlite')
            fork_archive = root / 'SQLITE_FORK_SOURCE.tar.gz'
            archived = subprocess.run(['git', '-c', 'core.autocrlf=false', 'archive', '--format=tar.gz', f'--output={fork_archive}',
                                       'HEAD', 'third_party/modernc-sqlite'], cwd=ROOT, capture_output=True, text=True)
            self.assertEqual(archived.returncode, 0, archived.stderr)
            members = {binary.name: binary.read_bytes(), 'LICENSE': (ROOT / 'LICENSE').read_bytes(),
                       'UPSTREAM.txt': (ROOT / 'UPSTREAM.txt').read_bytes(),
                       'THIRD_PARTY_NOTICES.txt': notice.read_bytes(),
                       'COMPILED_DEPENDENCIES.json': graph.read_bytes(),
                       'SOURCE_AVAILABILITY.txt': (ROOT / 'SOURCE_AVAILABILITY.txt').read_bytes(),
                       'SQLITE_FORK_SOURCE.tar.gz': fork_archive.read_bytes()}
            archive = root / 'artifact.zip'
            with zipfile.ZipFile(archive, 'w') as zipped:
                for name, data in members.items():
                    zipped.writestr(name, data)
            with zipfile.ZipFile(archive) as zipped:
                self.assertEqual(set(zipped.namelist()), set(members))
                for name, data in members.items():
                    self.assertEqual(zipped.read(name), data)
            self.assertTrue((ROOT / 'LICENSE').read_text().startswith('BSD 3-Clause License'))
            self.assertIn('wakatime/wakatime-cli', (ROOT / 'UPSTREAM.txt').read_text())


if __name__ == '__main__':
    unittest.main()
