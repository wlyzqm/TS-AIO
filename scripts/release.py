#!/usr/bin/env python3
"""Build portable amd64 bundles. Python, Go and npm are build-time tools only."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import urllib.request
import zipfile

ROOT = Path(__file__).resolve().parent.parent
CACHE = ROOT / '.cache/release-tools'
DIST = ROOT / 'dist'


def digest(path):
    with path.open('rb') as f:
        return hashlib.file_digest(f, 'sha256').hexdigest()


def download(asset):
    CACHE.mkdir(parents=True, exist_ok=True)
    path = CACHE / (asset['sha256'] + '-' + asset['url'].rsplit('/', 1)[1])
    if path.exists() and digest(path) == asset['sha256']:
        return path
    partial = path.with_name(path.name + '.partial')
    print('Downloading', asset['url'], flush=True)
    try:
        with urllib.request.urlopen(asset['url'], timeout=60) as source, partial.open('wb') as out:
            size = 0
            while chunk := source.read(1024 * 1024):
                size += len(chunk)
                if size > 256 * 1024 * 1024:
                    raise ValueError('Tool archive exceeds 256 MiB')
                out.write(chunk)
        if digest(partial) != asset['sha256']:
            raise ValueError('SHA-256 mismatch: ' + asset['url'])
        partial.replace(path)
    finally:
        partial.unlink(missing_ok=True)
    return path


def run(args, **kwargs):
    subprocess.run(args, cwd=ROOT, check=True, **kwargs)


def unpack_tool(archive, name, target, dest):
    """Copy two exact regular members, never archive-controlled output paths."""
    windows = target.startswith('windows')
    suffix = '.exe' if windows else ''
    if name == 'yt-dlp':
        shutil.copyfile(archive, dest / 'tools' / (name + suffix))
    else:
        filename = archive.name[65:]
        root = filename.removesuffix('.tar.xz').removesuffix('.zip')
        member = ('node.exe' if windows else 'bin/node') if name == 'node' else 'bin/ffmpeg' + suffix
        license_name = 'LICENSE' if name == 'node' else 'LICENSE.txt'
        wanted = {root + '/' + member: dest / 'tools' / (name + suffix),
                  root + '/' + license_name: dest / 'licenses' / (name + '-LICENSE.txt')}
        if filename.endswith('.zip'):
            with zipfile.ZipFile(archive) as source:
                for key, output in wanted.items():
                    entry = source.getinfo(key)
                    if entry.is_dir() or (entry.external_attr >> 16) & 0o170000 == 0o120000:
                        raise ValueError('Expected regular archive member: ' + key)
                    with source.open(entry) as inp, output.open('wb') as out:
                        shutil.copyfileobj(inp, out, 1024 * 1024)
        else:
            with tarfile.open(archive, 'r|xz') as source:
                for entry in source:
                    if entry.name not in wanted:
                        continue
                    if not entry.isfile():
                        raise ValueError('Expected regular archive member: ' + entry.name)
                    with source.extractfile(entry) as inp, wanted.pop(entry.name).open('wb') as out:
                        shutil.copyfileobj(inp, out, 1024 * 1024)
                    if not wanted:
                        break
            if wanted:
                raise ValueError('Missing archive members: ' + ', '.join(wanted))
    (dest / 'tools' / (name + suffix)).chmod(0o755)


def notices(dest, env, targets):
    # Preserve module/package notices, including licenses in nested source folders.
    seen = set()
    for target in targets:
        build_env = {**env, 'CGO_ENABLED': '0', 'GOOS': target.split('-')[0], 'GOARCH': 'amd64'}
        output = subprocess.check_output(['go', 'list', '-deps', '-json', './cmd/ts-aio'], cwd=ROOT, env=build_env, text=True)
        decoder = json.JSONDecoder()
        while output.strip():
            package, end = decoder.raw_decode(output.lstrip())
            output = output.lstrip()[end:]
            module = package.get('Module')
            if not module or module.get('Main') or module['Path'] in seen:
                continue
            seen.add(module['Path'])
            directory = module.get('Replace', module).get('Dir')
            if not directory:
                raise ValueError('Missing module source: ' + module['Path'])
            copy_notices(Path(directory), dest / 'go' / module['Path'])
    copy_notices(ROOT / 'web/node_modules', dest / 'frontend')
    goroot = subprocess.check_output(['go', 'env', 'GOROOT'], cwd=ROOT, env=env, text=True).strip()
    shutil.copyfile(Path(goroot) / 'LICENSE', dest / 'go-LICENSE.txt')


def copy_notices(source, dest):
    for directory, _, files in os.walk(source):
        for name in files:
            if not name.upper().startswith(('LICENSE', 'LICENCE', 'COPYING', 'NOTICE', 'COPYRIGHT', 'AUTHORS')):
                continue
            path = Path(directory) / name
            if path.is_symlink():
                continue
            out = dest / path.relative_to(source)
            out.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(path, out)


def source_bundle():
    path = DIST / 'ts-aio-preview-source.tar.gz'
    partial = path.with_suffix('.partial')
    allowed = ['LICENSE', 'README.md', 'THIRD_PARTY.md', 'go.mod', 'go.sum',
               'cmd', 'internal', 'third_party', 'web', 'scripts', 'docs']
    def include(info):
        if any(part in {'research', '.cache', 'data', 'node_modules', '.git', '__pycache__'} for part in Path(info.name).parts):
            return None
        if info.issym() or info.islnk():
            return None
        info.uid = info.gid = 0
        info.uname = info.gname = ''
        return info
    with tarfile.open(partial, 'w:gz', compresslevel=1) as out:
        for name in allowed:
            out.add(ROOT / name, arcname='ts-aio-source/' + name, filter=include)
    partial.replace(path)
    return path


def bundle(target, lock, staging, env, common_notices):
    name = 'ts-aio-preview-' + target
    dest = staging / name
    (dest / 'tools').mkdir(parents=True)
    shutil.copytree(common_notices, dest / 'licenses')
    for tool, asset in lock[target].items():
        unpack_tool(download(asset), tool, target, dest)
    for filename in ['LICENSE', 'README.md', 'THIRD_PARTY.md']:
        shutil.copyfile(ROOT / filename, dest / filename)
    shutil.copyfile(ROOT / 'docs/portable.md', dest / 'START-HERE.md')
    (dest / 'tools-manifest.json').write_text(json.dumps({**lock[target], 'licenses': lock['licenses']}, indent=2) + '\n')
    windows = target.startswith('windows')
    binary = 'ts-aio.exe' if windows else 'ts-aio'
    build_env = {**env, 'CGO_ENABLED': '0', 'GOOS': 'windows' if windows else 'linux', 'GOARCH': 'amd64'}
    print('Building', target, flush=True)
    run(['go', 'build', '-trimpath', '-ldflags=-s -w', '-o', str(dest / binary), './cmd/ts-aio'], env=build_env)
    if windows:
        (dest / 'start.cmd').write_bytes(b'@echo off\r\ncd /d "%~dp0"\r\nts-aio.exe %*\r\nset "result=%errorlevel%"\r\nif not "%result%"=="0" pause\r\nexit /b %result%\r\n')
    else:
        launcher = dest / 'start.sh'
        launcher.write_text('#!/bin/sh\nset -eu\ncd -- "$(dirname -- "$0")"\nexec ./ts-aio "$@"\n')
        launcher.chmod(0o755)
    (dest / 'SHA256SUMS').write_text(''.join(digest(p) + '  ' + p.relative_to(dest).as_posix() + '\n'
        for p in sorted(dest.rglob('*')) if p.is_file()))
    archive = DIST / (name + ('.zip' if windows else '.tar.gz'))
    partial = archive.with_suffix('.partial')
    print('Packing', archive.name, flush=True)
    if windows:
        with zipfile.ZipFile(partial, 'w', zipfile.ZIP_DEFLATED, compresslevel=1) as out:
            for path in sorted(dest.rglob('*')):
                if path.is_file():
                    out.write(path, path.relative_to(staging).as_posix())
    else:
        def modes(info):
            executable = info.isdir() or info.name.endswith(('/ts-aio', '/start.sh')) or '/tools/' in info.name
            info.mode = 0o755 if executable else 0o644
            return info
        with tarfile.open(partial, 'w:gz', compresslevel=1) as out:
            out.add(dest, arcname=name, filter=modes)
    partial.replace(archive)
    return archive


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--target', choices=['linux-amd64', 'windows-amd64', 'all'], default='all')
    parser.add_argument('--skip-web-build', action='store_true', help='Reuse an already built web/dist')
    parser.add_argument('--download-only', action='store_true')
    args = parser.parse_args()
    lock = json.loads((ROOT / 'scripts/release-tools.json').read_text())
    targets = ['linux-amd64', 'windows-amd64'] if args.target == 'all' else [args.target]
    if args.download_only:
        for target in targets:
            for asset in lock[target].values():
                print(download(asset), flush=True)
        for asset in lock['licenses'].values():
            print(download(asset), flush=True)
        return
    env = os.environ.copy()
    env.setdefault('GOMAXPROCS', '1')
    env.setdefault('GOMEMLIMIT', '384MiB')
    if not args.skip_web_build:
        npm = shutil.which('npm')
        if not npm:
            raise SystemExit('npm is required on the build machine')
        npm_command = ['cmd', '/d', '/c', 'npm'] if os.name == 'nt' else [npm]
        run([*npm_command, 'ci', '--prefix', 'web', '--no-audit', '--no-fund'])
        run([*npm_command, 'run', 'build', '--prefix', 'web'])
    if not (ROOT / 'web/dist/index.html').is_file():
        raise SystemExit('Missing frontend build: web/dist/index.html')
    run(['go', 'mod', 'download'], env=env)
    CACHE.mkdir(parents=True, exist_ok=True)
    DIST.mkdir(exist_ok=True)
    artifacts = []
    with tempfile.TemporaryDirectory(prefix='release-', dir=ROOT / '.cache') as temp:
        staging = Path(temp)
        common = staging / 'licenses'
        common.mkdir()
        notices(common, env, targets)
        for name, asset in lock['licenses'].items():
            shutil.copyfile(download(asset), common / name)
        for target in targets:
            artifacts.append(bundle(target, lock, staging, env, common))
    artifacts.append(source_bundle())
    # Only list artifacts built by this invocation; never bless stale other targets.
    sums = DIST / ('SHA256SUMS' if args.target == 'all' else 'SHA256SUMS-' + args.target)
    sums.write_text(''.join(digest(path) + '  ' + path.name + '\n' for path in artifacts))
    for path in artifacts:
        print(path, path.stat().st_size, 'bytes', flush=True)


if __name__ == '__main__':
    main()
