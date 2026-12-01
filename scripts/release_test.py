"""Run: python3 -m unittest discover -s scripts -p release_test.py"""
import hashlib
import io
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch
import release


class ReleaseCheck(unittest.TestCase):
    def test_source_bundle(self):
        with tempfile.TemporaryDirectory() as tmp, patch.object(release, 'DIST', Path(tmp)):
            with tarfile.open(release.source_bundle()) as archive:
                paths = [Path(name).relative_to('ts-aio-source') for name in archive.getnames()]
            self.assertIn(Path('cmd/ts-aio/main.go'), paths)
            self.assertIn(Path('docs/research.md'), paths)
            self.assertIn(Path('web/src/App.vue'), paths)
            for path in paths:
                self.assertFalse(set(path.parts) & {'research', '.cache', 'data', 'node_modules', '__pycache__', '.git'})
            self.assertNotIn(Path('config.yaml'), paths)

    def test_verified_download_and_cache(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source = root / 'tool'
            source.write_bytes(b'tool bytes')
            asset = {'url': source.as_uri(), 'sha256': hashlib.sha256(b'tool bytes').hexdigest()}
            with patch.object(release, 'CACHE', root / 'cache'):
                downloaded = release.download(asset)
                source.unlink()
                self.assertEqual(release.download(asset), downloaded)
                source.write_bytes(b'corrupted')
                downloaded.write_bytes(b'corrupted')
                with self.assertRaisesRegex(ValueError, 'SHA-256 mismatch'):
                    release.download(asset)
                self.assertFalse(list((root / 'cache').glob('*.partial')))

    def test_exact_archive_members_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            archive = root / ('a' * 64 + '-ffmpeg.tar.xz')
            def make_archive(symlink=False):
                with tarfile.open(archive, 'w:xz') as out:
                    for name in ['ffmpeg/bin/ffmpeg', 'ffmpeg/LICENSE.txt', '../../escaped']:
                        entry = tarfile.TarInfo(name)
                        if symlink and name.endswith('/ffmpeg'):
                            entry.type = tarfile.SYMTYPE
                            entry.linkname = '../../escaped'
                            out.addfile(entry)
                        else:
                            entry.size = 4
                            out.addfile(entry, io.BytesIO(b'test'))
            dest = root / 'bundle'
            (dest / 'tools').mkdir(parents=True)
            (dest / 'licenses').mkdir()
            make_archive()
            release.unpack_tool(archive, 'ffmpeg', 'linux-amd64', dest)
            self.assertEqual((dest / 'tools/ffmpeg').read_bytes(), b'test')
            self.assertFalse((root / 'escaped').exists())
            make_archive(symlink=True)
            with self.assertRaisesRegex(ValueError, 'Expected regular'):
                release.unpack_tool(archive, 'ffmpeg', 'linux-amd64', dest)


if __name__ == '__main__':
    unittest.main()
