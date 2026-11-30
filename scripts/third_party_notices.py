#!/usr/bin/env python3
"""Package target-specific Go notices and verify the actual binary's module graph."""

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
NAMES = re.compile(r'^(?:LICEN[CS]E|COPYING|COPYRIGHT|NOTICE|PATENTS)(?:[._-].*)?$', re.I)


def go(*args):
    result = subprocess.run(['go', *map(str, args)], cwd=ROOT, capture_output=True)
    if result.returncode:
        raise ValueError(f"go {' '.join(map(str, args))} failed: {result.stderr.decode('utf-8', errors='replace').strip()}")
    return result.stdout.decode('utf-8')


def objects(text):
    decoder = json.JSONDecoder()
    while text.strip():
        item, end = decoder.raw_decode(text.lstrip())
        yield item
        text = text.lstrip()[end:]


def reject_juju(modules):
    for module in modules:
        for selected in (module, module.get('Replace', {})):
            if selected.get('Path', '').lower().startswith('github.com/juju/'):
                raise ValueError(f"Juju module in resolved graph: {selected['Path']}")


def module_identity(module):
    replacement = module.get('Replace')
    if replacement:
        return (module['Path'], module['Version'], replacement['Path'], replacement.get('Version', '(devel)'), replacement.get('Sum', ''))
    return (module['Path'], module['Version'], module.get('Sum', ''))


def binary_modules(info):
    main = None
    seen_main = False
    binary = {}
    settings = {}
    pending = None
    for line in info.splitlines():
        fields = line.split('\t')
        if len(fields) < 3 or fields[0] != '':
            continue
        kind = fields[1]
        if kind == 'path':
            main = fields[2]
        elif kind == 'mod':
            if seen_main or len(fields) < 4 or fields[2] != main:
                raise ValueError('binary main module mismatch')
            seen_main = True
        elif kind == 'dep':
            if len(fields) < 4 or fields[2] in binary:
                raise ValueError('malformed or duplicated binary dependency')
            pending = fields[2]
            binary[pending] = (pending, fields[3], fields[4] if len(fields) > 4 else '')
        elif kind == '=>':
            if pending is None or len(fields) < 4:
                raise ValueError('orphan or malformed binary replacement')
            previous = binary[pending]
            binary[pending] = (previous[0], previous[1], fields[2], fields[3], fields[4] if len(fields) > 4 else '')
            pending = None
        elif kind == 'build' and '=' in fields[2]:
            key, value = fields[2].split('=', 1)
            settings[key] = value
    if not main or not seen_main or not settings.get('GOOS') or not settings.get('GOARCH'):
        raise ValueError('binary build metadata absent')
    return main, binary, settings


def verify_graph(resolved, packages, info, main_path, goos, goarch):
    built = set()
    for package in packages:
        if package.get('Error') or package.get('DepsErrors'):
            raise ValueError(f"package graph error: {package.get('ImportPath')}")
        module = package.get('Module')
        if module and not module.get('Main'):
            path = module['Path']
            if path not in resolved or module_identity(module) != module_identity(resolved[path]):
                raise ValueError(f'package module differs from resolved graph: {path}')
            built.add(path)
    if not built:
        raise ValueError('empty external compiled module graph')
    binary_main, metadata, settings = binary_modules(info)
    if binary_main != main_path or settings['GOOS'] != goos or settings['GOARCH'] != goarch:
        raise ValueError('binary target or main module differs from package graph')
    expected = {path: module_identity(resolved[path]) for path in built}
    if metadata != expected:
        raise ValueError(f'compiled graph/build metadata mismatch: missing={sorted(expected.keys() - metadata.keys())}, extra={sorted(metadata.keys() - expected.keys())}, differing={sorted(path for path in expected.keys() & metadata.keys() if expected[path] != metadata[path])}')
    return built


def notice_files(directory):
    files = []
    for parent, dirs, names in os.walk(directory, followlinks=False):
        dirs[:] = sorted(d for d in dirs if d != 'testdata' and not d.startswith('.'))
        for name in names:
            if NAMES.fullmatch(name):
                files.append(Path(parent) / name)
    return sorted(files, key=lambda path: path.relative_to(directory).as_posix())


def render_notices(modules, built):
    result = [
        'Clockoli CLI — third-party Go module notices',
        'Target-specific resolved graph; compiled modules checked against the binary build metadata.',
        'Original upstream notice text; not an automated SPDX classification or legal clearance.',
        '',
    ]
    for module in sorted(modules, key=lambda m: (m['Path'], m['Version'])):
        path, version = module['Path'], module['Version']
        selected = module.get('Replace', module)
        directory = selected.get('Dir')
        if not directory or not Path(directory).is_dir():
            raise ValueError(f'no downloaded module directory for {path}@{version}')
        files = notice_files(Path(directory))
        if not files:
            raise ValueError(f'no license/notice for {path}@{version}')
        replace = f" => {selected['Path']}@{selected.get('Version', '(local)')}" if selected is not module else ''
        result.append(f'===== {path}@{version}{replace} [{"compiled" if path in built else "resolved, not compiled"}] =====')
        seen = {}
        for file in files:
            relative = file.relative_to(directory).as_posix()
            if file.is_symlink() or not file.is_file():
                raise ValueError(f'unsafe notice path for {path}@{version}: {relative}')
            data = file.read_bytes()
            if not data or b'\x00' in data:
                raise ValueError(f'empty or binary notice for {path}@{version}: {relative}')
            text = data.decode('utf-8')
            if data in seen:
                result.extend((f'----- {relative} (identical to {seen[data]}) -----', ''))
            else:
                seen[data] = relative
                result.extend((f'----- {relative} -----', text.rstrip('\n'), ''))
    result.extend((f'Inventory: {len(modules)} resolved modules; {len(built)} compiled modules.', ''))
    return '\n'.join(result)


def generate(binary):
    binary = binary.resolve(strict=True)
    if not binary.is_file():
        raise ValueError('binary is not a file')
    with tempfile.TemporaryDirectory(prefix='clockoli-notices-') as temporary:
        modfile = Path(temporary) / 'inventory.mod'
        shutil.copyfile(ROOT / 'go.mod', modfile)
        shutil.copyfile(ROOT / 'go.sum', modfile.with_suffix('.sum'))
        go('mod', 'download', f'-modfile={modfile}', 'all')
        modules = list(objects(go('list', f'-modfile={modfile}', '-m', '-json', 'all')))
        if not modules or not modules[0].get('Main'):
            raise ValueError('missing main module in resolved graph')
        reject_juju(modules)
        resolved = {module['Path']: module for module in modules[1:]}
        if len(resolved) != len(modules) - 1:
            raise ValueError('duplicate resolved module paths')
        sums = {}
        for line in modfile.with_suffix('.sum').read_text().splitlines():
            fields = line.split()
            if len(fields) != 3:
                raise ValueError('malformed go.sum line')
            sums[(fields[0], fields[1])] = fields[2]
        for module in modules[1:]:
            selected = module.get('Replace', module)
            if selected.get('Version') and (not selected.get('Sum') or sums.get((selected['Path'], selected['Version'])) != selected['Sum']):
                raise ValueError(f"missing or mismatched go.sum entry for {selected['Path']}@{selected['Version']}")
        packages = list(objects(go('list', f'-modfile={modfile}', '-deps', '-json', '.')))
        info = go('version', '-m', binary)
        goos, goarch = go('env', 'GOOS').strip(), go('env', 'GOARCH').strip()
        built = verify_graph(resolved, packages, info, modules[0]['Path'], goos, goarch)
        text = render_notices(modules[1:], built)
        manifest = {
            'binary_sha256': hashlib.sha256(binary.read_bytes()).hexdigest(),
            'target': {'goos': goos, 'goarch': goarch},
            'main_module': modules[0]['Path'],
            'compiled_module_count': len(built),
            'compiled_modules': [dict(path=path, version=resolved[path]['Version'], checksum=resolved[path].get('Sum', ''), replacement=(dict(path=resolved[path]['Replace']['Path'], version=resolved[path]['Replace'].get('Version', '(devel)'), checksum=resolved[path]['Replace'].get('Sum', '')) if resolved[path].get('Replace') else None)) for path in sorted(built)],
            'resolved_module_count': len(resolved),
        }
    return text, json.dumps(manifest, indent=2, sort_keys=True) + '\n'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--binary', required=True, type=Path)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--graph-output', required=True, type=Path)
    args = parser.parse_args()
    if args.output == args.graph_output:
        parser.error('outputs must differ')
    try:
        text, graph = generate(args.binary)
        with args.output.open('w', encoding='utf-8', newline='\n') as output:
            output.write(text)
        with args.graph_output.open('w', encoding='utf-8', newline='\n') as output:
            output.write(graph)
    except (OSError, UnicodeError, ValueError, json.JSONDecodeError) as error:
        args.output.unlink(missing_ok=True)
        args.graph_output.unlink(missing_ok=True)
        print(f'notice inventory failed: {error}', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
