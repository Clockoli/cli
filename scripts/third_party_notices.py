#!/usr/bin/env python3
"""Produce a deterministic, fail-closed inventory of resolved Go modules.

Runs for the current GOOS/GOARCH. All resolved modules are documented, while
modules reachable from the production root package are marked separately.
"""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
NAMES = re.compile(r'^(?:LICEN[CS]E|COPYING|NOTICE)(?:[._-].*)?$', re.I)
GPL_SHA256 = 'fb981668c18a279e285fc4d83fba1e836cc84dd4daa73c9697d3cfd2d8aca6e0'


def notice_files(directory):
    """Enumerate module-owned notices, omitting fixture trees, in path order."""
    files = []
    for parent, dirs, names in os.walk(directory, followlinks=False):
        dirs[:] = sorted(d for d in dirs if d != 'testdata' and not d.startswith('.'))
        for name in names:
            if NAMES.fullmatch(name):
                files.append(Path(parent) / name)
    return sorted(files, key=lambda p: p.relative_to(directory).as_posix())


def go(*args):
    result = subprocess.run(['go', *args], cwd=ROOT, capture_output=True)
    if result.returncode:
        raise RuntimeError(f"go {' '.join(args)} failed: {result.stderr.decode('utf-8', errors='replace').strip()}")
    return result.stdout.decode('utf-8')


def objects(text):
    decoder = json.JSONDecoder()
    while text.strip():
        text = text.lstrip()
        item, end = decoder.raw_decode(text)
        yield item
        text = text[end:]


def inventory():
    gpl = ROOT / 'licenses' / 'GPL-3.0.txt'
    if hashlib.sha256(gpl.read_bytes()).hexdigest() != GPL_SHA256:
        raise RuntimeError('bundled GPLv3 text differs from the verified SPDX text')
    # A separate modfile lets Go fill missing test/tool checksums without
    # modifying the checkout's go.sum during a read-only packaging step.
    with tempfile.TemporaryDirectory(prefix='clockoli-notices-') as temporary:
        modfile = Path(temporary) / 'inventory.mod'
        shutil.copyfile(ROOT / 'go.mod', modfile)
        shutil.copyfile(ROOT / 'go.sum', modfile.with_suffix('.sum'))
        go('mod', 'download', f'-modfile={modfile}', 'all')
        modules = list(objects(go('list', f'-modfile={modfile}', '-m', '-json', 'all')))
        packages = list(objects(go('list', f'-modfile={modfile}', '-deps', '-json', '.')))
        sum_lines = modfile.with_suffix('.sum').read_text().splitlines()
    if not modules or modules[0].get('Main') is not True:
        raise RuntimeError('missing main module in go list -m all')
    sums = set()
    for line in sum_lines:
        fields = line.split()
        if len(fields) != 3:
            raise RuntimeError('malformed go.sum line')
        sums.add((fields[0], fields[1].removesuffix('/go.mod')))
    built = set()
    for package in packages:
        if package.get('Error') or package.get('DepsErrors'):
            raise RuntimeError(f"package graph error: {package.get('ImportPath')}")
        module = package.get('Module')
        if module and not module.get('Main'):
            built.add(module['Path'])
    known = {m['Path'] for m in modules[1:]}
    if not built <= known:
        raise RuntimeError(f'build graph modules absent from resolved modules: {sorted(built - known)}')
    if not built:
        raise RuntimeError('empty external production module graph')
    result = [
        'Clockoli CLI — third-party Go module notices',
        'Generated from go.mod, go.sum and go list for this build target.',
        'Production = reached by go list -deps -json . on this GOOS/GOARCH.',
        'Other resolved modules may be used only by tests/tools or other targets.',
        'This is an inventory of verbatim upstream notices, not an SPDX or legal audit.',
        'The accompanying GNU GPL Version 3 text is in licenses/GPL-3.0.txt;',
        'its inclusion does not change the application license.',
        '',
    ]
    for module in sorted(modules[1:], key=lambda m: (m['Path'], m['Version'])):
        path, version = module['Path'], module['Version']
        if (path, version) not in sums:
            raise RuntimeError(f'no go.sum entry for {path}@{version}')
        directory = module.get('Dir')
        if not directory or not Path(directory).is_dir():
            raise RuntimeError(f'no downloaded module directory for {path}@{version}')
        licenses = notice_files(Path(directory))
        if not licenses:
            raise RuntimeError(f'no license/notice for {path}@{version}')
        result += [f'===== {path}@{version} [{"production" if path in built else "resolved; not in this production graph"}] =====']
        seen = {}
        for license_file in licenses:
            relative = license_file.relative_to(directory).as_posix()
            if not license_file.is_file() or license_file.is_symlink():
                raise RuntimeError(f'unsafe notice path for {path}@{version}: {relative}')
            data = license_file.read_bytes()
            if not data or b'\x00' in data:
                raise RuntimeError(f'empty or binary notice for {path}@{version}: {relative}')
            text = data.decode('utf-8')
            if data in seen:
                result += [f'----- {relative} (identical to {seen[data]}) -----', '']
            else:
                seen[data] = relative
                result += [f'----- {relative} -----', text.rstrip('\n'), '']
    result += [f'Inventory: {len(modules) - 1} resolved modules; {len(built)} production modules.', '']
    return '\n'.join(result)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', required=True, type=Path)
    args = parser.parse_args()
    try:
        text = inventory()
        # Never leave stale/partial notices after a failed inventory.
        with args.output.open('w', encoding='utf-8', newline='\n') as output:
            output.write(text)
    except (OSError, UnicodeError, ValueError, RuntimeError) as error:
        args.output.unlink(missing_ok=True)
        print(f'notice inventory failed: {error}', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
