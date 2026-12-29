import hashlib
import io
import json
from pathlib import Path
import tarfile
import tempfile
import unittest
from unittest.mock import patch
from image_config_digest import archive_config_digest, image_config_digest, verify_serving_image


class ImageConfigTests(unittest.TestCase):
    def test_config_identity_and_invalid_archives(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'image.tar'
            def write(arch='amd64', tag='fixture', extra=None, untagged=False, layer=None):
                config = json.dumps({'os': 'linux', 'architecture': arch, 'rootfs': {'type': 'layers', 'diff_ids': []}}).encode()
                entries = [('manifest.json', json.dumps([{'RepoTags': None if untagged else [tag], 'Config': 'config.json', 'Layers': [layer] if layer else []}]).encode()), ('config.json', config)]
                if extra: entries.append(extra)
                with tarfile.open(path, 'w') as archive:
                    for name, value in entries:
                        member = tarfile.TarInfo(name); member.size = len(value)
                        archive.addfile(member, io.BytesIO(value))
                return 'sha256:' + hashlib.sha256(config).hexdigest()
            expected = write()
            self.assertEqual(archive_config_digest(path, 'fixture'), expected)
            def export(args, **kwargs):
                Path(args[args.index('--output') + 1]).write_bytes(path.read_bytes())
            with patch('image_config_digest.subprocess.run', side_effect=export):
                self.assertEqual(image_config_digest('fixture'), expected)
            expected = write(untagged=True)
            self.assertEqual(archive_config_digest(path, 'registry/image@sha256:' + 'a' * 64), expected)
            with self.assertRaises(ValueError): archive_config_digest(path, 'fixture')
            write(layer='missing')
            with self.assertRaises(KeyError): archive_config_digest(path, 'fixture')
            for kwargs in [dict(arch='arm64'), dict(tag='other'), dict(extra=('config.json', b'{}')), dict(extra=('../outside', b'x'))]:
                write(**kwargs)
                with self.assertRaises(ValueError): archive_config_digest(path, 'fixture')


    def test_serving_index_provenance_and_platform(self):
        import copy
        root, child, config, attestation = ['sha256:' + c * 64 for c in 'abcd']
        image = 'alive.azurecr.io/alive/notification-api@' + root
        manifest = {'config': {'digest': config}}
        index = {'mediaType': 'application/vnd.oci.image.index.v1+json', 'manifests': [
            {'digest': child, 'platform': {'os': 'linux', 'architecture': 'amd64'}},
            {'digest': attestation, 'platform': {'os': 'unknown', 'architecture': 'unknown'}, 'annotations': {'vnd.docker.reference.type': 'attestation-manifest', 'vnd.docker.reference.digest': child}}]}
        def check(document, expected, child_manifest=manifest):
            with patch('image_config_digest.subprocess.check_output', side_effect=[json.dumps(document).encode(), json.dumps(child_manifest).encode()]):
                verify_serving_image(image, expected)
        check(index, root)
        check(index, config)
        check(manifest, config)
        invalid = []
        wrong = copy.deepcopy(index); wrong['manifests'][0]['platform']['architecture'] = 'arm64'; invalid.append(wrong)
        wrong = copy.deepcopy(index); wrong['manifests'].append(wrong['manifests'][0]); invalid.append(wrong)
        wrong = copy.deepcopy(index); wrong['manifests'][1]['annotations']['vnd.docker.reference.digest'] = root; invalid.append(wrong)
        wrong = copy.deepcopy(index); wrong['manifests'][0]['digest'] = 'bad'; invalid.append(wrong)
        for document in invalid:
            with self.assertRaises(ValueError): check(document, root)
        with self.assertRaises(ValueError): check(index, attestation)
        with self.assertRaises(ValueError): check(index, root, {'manifests': []})
        with self.assertRaises(ValueError): check(index, root, {'config': {'digest': 'bad'}})


if __name__ == '__main__':
    unittest.main()
