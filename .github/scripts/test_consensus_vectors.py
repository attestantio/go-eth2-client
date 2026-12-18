from contextlib import chdir, redirect_stdout
import hashlib
import io
import json
import os
import re
import subprocess
import sys
from pathlib import Path
import tarfile
import tempfile
import textwrap
import unittest
from unittest import mock

from consensus_vectors import EXCLUDED_TYPES, validate_inputs, fetch_release, version_key, extract_vectors, covered_cases, classify_result, select_asset, verify_digest, go_test_environment, run_vectors


class ConsensusVectorsTest(unittest.TestCase):
    def test_rejects_invalid_release_or_fork(self):
        validate_inputs('v1.7.0-beta.2', 'gloas')
        validate_inputs('v1.8.0-preview.2+spec.1', 'gloas')
        validate_inputs('1.8.0', 'gloas')
        validate_inputs('latest', 'gloas')
        for tag, fork in [('latest-beta', 'gloas'), ('v1.7.0-beta.2', '../gloas'),
                          ('v1.7.0;echo bad', 'gloas'), ('v1.7.0', ''), ('v0.1', 'gloas'),
                          ('v1.7.01', 'gloas'), ('v1.7.0-beta.01', 'gloas')]:
            with self.subTest(tag=tag, fork=fork), self.assertRaises(ValueError):
                validate_inputs(tag, fork)

    def test_semver_precedence(self):
        ascending = ['v1.7.0-alpha', 'v1.7.0-alpha.1', 'v1.7.0-alpha.beta', 'v1.7.0-beta',
                     'v1.7.0-beta.2', 'v1.7.0-beta.10', 'v1.7.0-rc.1', 'v1.7.0',
                     'v1.9.0', 'v1.10.0-alpha.1', 'v2.0.0-0']
        self.assertEqual(sorted(reversed(ascending), key=version_key), ascending)
        self.assertEqual(version_key('v1.7.0+first'), version_key('v1.7.0+second'))

    def test_latest_ignores_unpublished_and_non_semver_releases(self):
        pages = [[{'tag_name': 'v99.0.0', 'draft': True, 'published_at': '2026-12-18T00:00:00Z'},
                  {'tag_name': 'v99.0.1', 'draft': False, 'published_at': None},
                  {'tag_name': 'v0.1', 'draft': False, 'published_at': '2019-01-01T00:00:00Z'}]]
        with mock.patch('consensus_vectors.subprocess.check_output', return_value=json.dumps(pages)):
            with self.assertRaisesRegex(ValueError, 'No published consensus-spec release'):
                fetch_release('latest')

    def test_extracts_only_the_selected_forks_static_vectors(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / 'vectors.tar.gz'
            with tarfile.open(archive, 'w:gz') as tar:
                for fork in ['gloas', 'fulu']:
                    for path in ['', 'BeaconState/', 'BeaconState/ssz_random/', 'BeaconState/ssz_random/case_0/']:
                        member = tarfile.TarInfo(f'tests/mainnet/{fork}/ssz_static/{path}')
                        member.type = tarfile.DIRTYPE
                        tar.addfile(member)
                    for name in ['value.yaml', 'roots.yaml', 'serialized.ssz_snappy']:
                        member = tarfile.TarInfo(f'tests/mainnet/{fork}/ssz_static/BeaconState/ssz_random/case_0/{name}')
                        member.size = 6
                        tar.addfile(member, io.BytesIO(b'vector'))
            destination = root / 'extracted'
            self.assertEqual(extract_vectors(archive, 'gloas', destination), {'TestConsensusSpec/BeaconState/case_0'})
            self.assertEqual(len(list(destination.rglob('*.*'))), 3)
            self.assertFalse((destination / 'tests/mainnet/fulu').exists())
            self.assertEqual((destination / 'tests/mainnet/gloas/ssz_static/BeaconState/ssz_random/case_0/value.yaml').read_bytes(), b'vector')

    def test_extracts_limit_cases_without_a_value_fixture(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / 'vectors.tar.gz'
            with tarfile.open(archive, 'w:gz') as tar:
                for suite, case, files in [
                    ('ssz_random', 'case_0', ['value.yaml', 'roots.yaml', 'serialized.ssz_snappy']),
                    ('ssz_limit', 'case_0', ['meta.yaml', 'roots.yaml', 'serialized.ssz_snappy']),
                    ('ssz_limit', 'case_1', ['meta.yaml', 'serialized.ssz_snappy']),
                    ('ssz_limit', 'case_2', ['roots.yaml', 'serialized.ssz_snappy']),
                ]:
                    for file in files:
                        tar.addfile(tarfile.TarInfo(f'tests/mainnet/gloas/ssz_static/Attestation/{suite}/{case}/{file}'))
            self.assertEqual(extract_vectors(archive, 'gloas', root / 'extracted'), {
                'TestConsensusSpec/Attestation/case_0',
                'TestConsensusSpec/Attestation/ssz_limit/case_0',
                'TestConsensusSpec/Attestation/ssz_limit/case_1',
                'TestConsensusSpec/Attestation/ssz_limit/case_2',
            })

    def test_limit_cases_without_metadata_require_roots(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / 'vectors.tar.gz'
            with tarfile.open(archive, 'w:gz') as tar:
                tar.addfile(tarfile.TarInfo('tests/mainnet/gloas/ssz_static/Attestation/ssz_limit/at_limit/serialized.ssz_snappy'))
            with self.assertRaisesRegex(ValueError, r'Incomplete vector case .*ssz_limit/at_limit: missing .*roots.yaml'):
                extract_vectors(archive, 'gloas', root / 'extracted')

    def test_rejects_empty_case_directories_even_with_other_complete_cases(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            archive = root / 'vectors.tar.gz'
            with tarfile.open(archive, 'w:gz') as tar:
                for name in ['value.yaml', 'roots.yaml', 'serialized.ssz_snappy']:
                    tar.addfile(tarfile.TarInfo(f'tests/mainnet/gloas/ssz_static/Fork/ssz_random/case_0/{name}'))
                empty = tarfile.TarInfo('tests/mainnet/gloas/ssz_static/Fork/ssz_random/case_9/')
                empty.type = tarfile.DIRTYPE
                tar.addfile(empty)
            with self.assertRaisesRegex(ValueError, 'Incomplete vector case TestConsensusSpec/Fork/case_9'):
                extract_vectors(archive, 'gloas', root / 'extracted')

    def test_rejects_type_and_suite_directories_without_cases(self):
        for path in ['FutureContainer/', 'FutureContainer/ssz_random/', 'Fork/ssz_other/']:
            with self.subTest(path=path), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                archive = root / 'vectors.tar.gz'
                with tarfile.open(archive, 'w:gz') as tar:
                    for name in ['value.yaml', 'roots.yaml', 'serialized.ssz_snappy']:
                        tar.addfile(tarfile.TarInfo(f'tests/mainnet/gloas/ssz_static/Fork/ssz_random/case_0/{name}'))
                    empty = tarfile.TarInfo(f'tests/mainnet/gloas/ssz_static/{path}')
                    empty.type = tarfile.DIRTYPE
                    tar.addfile(empty)
                with self.assertRaises(ValueError):
                    extract_vectors(archive, 'gloas', root / 'extracted')

    def test_rejects_unrecognized_empty_case_directory_layouts(self):
        for case in ['Fork/ssz_other/case_0', 'Fork/ssz_random/case 0', 'Fork/ssz_random/case_0/nested']:
            with self.subTest(case=case), tempfile.TemporaryDirectory() as directory:
                archive = Path(directory) / 'vectors.tar.gz'
                with tarfile.open(archive, 'w:gz') as tar:
                    member = tarfile.TarInfo(f'tests/mainnet/gloas/ssz_static/{case}/')
                    member.type = tarfile.DIRTYPE
                    tar.addfile(member)
                with self.assertRaisesRegex(ValueError, 'Unrecognized vector case layout'):
                    extract_vectors(archive, 'gloas', Path(directory) / 'extracted')

    def test_rejects_missing_vectors_traversal_and_links(self):
        for name, kind in [
            ('tests/mainnet/fulu/ssz_static/value.yaml', tarfile.REGTYPE),
            ('tests/mainnet/gloas/ssz_static/../../escape', tarfile.REGTYPE),
            ('tests/mainnet/gloas/ssz_static/link', tarfile.SYMTYPE),
            ('tests/mainnet/gloas/ssz_static/link', tarfile.LNKTYPE),
        ]:
            with self.subTest(name=name, kind=kind), tempfile.TemporaryDirectory() as directory:
                archive = Path(directory) / 'vectors.tar.gz'
                with tarfile.open(archive, 'w:gz') as tar:
                    member = tarfile.TarInfo(name)
                    member.type = kind
                    member.linkname = '/etc/passwd' if kind != tarfile.REGTYPE else ''
                    tar.addfile(member)
                with self.assertRaises(ValueError):
                    extract_vectors(archive, 'gloas', Path(directory) / 'extracted')

    def test_rejects_incomplete_or_unrecognized_case_layouts(self):
        for case, files in [
            ('Fork/ssz_random/case_0', ['value.yaml']),
            ('Fork/ssz_other/case_0', ['value.yaml', 'roots.yaml', 'serialized.ssz_snappy']),
            ('Fork/ssz_random/case 0', ['value.yaml', 'roots.yaml', 'serialized.ssz_snappy']),
        ]:
            with self.subTest(case=case), tempfile.TemporaryDirectory() as directory:
                archive = Path(directory) / 'vectors.tar.gz'
                with tarfile.open(archive, 'w:gz') as tar:
                    for name in files:
                        tar.addfile(tarfile.TarInfo(f'tests/mainnet/gloas/ssz_static/{case}/{name}'))
                with self.assertRaises(ValueError):
                    extract_vectors(archive, 'gloas', Path(directory) / 'extracted')

    def test_classifies_json_terminal_events_not_printed_test_output(self):
        for code, statuses, expected in [
            (0, [('pass', 'TestConsensusSpec/Fork/case_0'), ('pass', 'TestConsensusSpec'), ('pass', '')], 'pass'),
            (1, [('fail', 'TestConsensusSpec/Fork/case_0'), ('fail', 'TestConsensusSpec'), ('fail', '')], 'fail'),
            (0, [('skip', 'TestConsensusSpec'), ('pass', '')], 'not-run'),
            (0, [('pass', 'TestConsensusSpec'), ('pass', '')], 'not-run'),
            (1, [('fail', '')], 'not-run'),
            (1, [('pass', 'TestConsensusSpec/Fork/case_0'), ('fail', 'TestConsensusSpec'), ('fail', '')], 'not-run'),
            (1, [('fail', 'TestConsensusSpec/Fork/case_0'), ('skip', 'TestConsensusSpec/Fork/case_1'),
                 ('fail', 'TestConsensusSpec'), ('fail', '')], 'fail'),
            (0, [('pass', 'TestConsensusSpec/Fork/case_0'), ('skip', 'TestConsensusSpec/Fork/case_1'),
                 ('pass', 'TestConsensusSpec'), ('pass', '')], 'not-run'),
            (0, [('pass', 'TestConsensusSpec/Fork/case_0'), ('pass', 'TestConsensusSpec')], 'not-run'),
            (0, [('output', 'TestConsensusSpec'), ('pass', 'TestConsensusSpec'), ('pass', '')], 'not-run'),
        ]:
            log = '\n'.join(json.dumps({'Package': 'gloas', 'Action': action, 'Test': name,
                                       'Output': '--- PASS: TestConsensusSpec/Fork/case_0'})
                            for action, name in statuses)
            with self.subTest(code=code, statuses=statuses):
                self.assertEqual(classify_result(code, log, {'TestConsensusSpec/Fork/case_0'}), expected)
        self.assertEqual(classify_result(0, 'malformed JSON', {'TestConsensusSpec/Fork/case_0'}), 'not-run')

    def test_limit_cases_count_as_executed_and_can_fail(self):
        random_case = 'TestConsensusSpec/Attestation/case_0'
        limit_case = 'TestConsensusSpec/Attestation/ssz_limit/over_limit'
        for action, exit_code in [('pass', 0), ('fail', 1)]:
            events = [{'Package': 'gloas', 'Action': status, 'Test': name} for name, status in [
                (random_case, 'pass'), (limit_case, action), ('TestConsensusSpec', action), ('', action),
            ]]
            with self.subTest(action=action):
                self.assertEqual(classify_result(exit_code, '\n'.join(map(json.dumps, events)), {random_case, limit_case}), action)

    def test_limit_setup_failure_preserves_later_codec_results(self):
        missing = 'TestConsensusSpec/Checkpoint/ssz_limit/at_limit'
        later = 'TestConsensusSpec/Checkpoint/ssz_limit/over_limit'
        for action, verdict in [('pass', 'not-run'), ('fail', 'fail')]:
            events = [{'Package': 'gloas', 'Action': status, 'Test': name} for name, status in [
                (later, action), ('TestConsensusSpec', 'fail'), ('', 'fail'),
            ]]
            with self.subTest(action=action):
                self.assertEqual(classify_result(1, '\n'.join(map(json.dumps, events)), {missing, later}), verdict)

    def test_pass_requires_every_inventory_case_exactly_once(self):
        case = 'TestConsensusSpec/Fork/case_0'
        for executed, inventory in [
            ([case], {case, 'TestConsensusSpec/FutureContainer/case_0'}),
            ([case], {case, 'TestConsensusSpec/AggregationBits/ssz_limit/over_limit'}),
            ([case], {'TestConsensusSpec/RenamedFork/case_0'}),
            ([case, case], {case}),
            ([case, 'TestConsensusSpec/Unexpected/case_0'], {case}),
            ([case], set()),
        ]:
            events = [{'Package': 'gloas', 'Action': 'pass', 'Test': name}
                      for name in [*executed, 'TestConsensusSpec', '']]
            log = '\n'.join(map(json.dumps, events))
            with self.subTest(executed=executed, inventory=inventory):
                self.assertEqual(classify_result(0, log, inventory), 'not-run')

    def test_only_declared_exclusions_are_removed_from_required_coverage(self):
        excluded_types = {'DataColumnSidecar', 'DataColumnsByRootIdentifier', 'Eth1Block',
                          'LightClientBootstrap', 'LightClientFinalityUpdate', 'LightClientHeader',
                          'LightClientOptimisticUpdate', 'LightClientUpdate', 'MatrixEntry',
                          'NewPayloadRequest', 'PartialDataColumnGroupID', 'PartialDataColumnPartsMetadata',
                          'PartialDataColumnSidecar', 'PowBlock', 'SigningData'}
        self.assertEqual(EXCLUDED_TYPES, {'gloas': excluded_types})
        included = {'TestConsensusSpec/Fork/case_0', 'TestConsensusSpec/FutureContainer/case_0'}
        all_cases = included | {f'TestConsensusSpec/{name}/case_0' for name in excluded_types}
        output = io.StringIO()
        with redirect_stdout(output):
            self.assertEqual(covered_cases(all_cases, 'gloas'), included)
        self.assertIn('15 excluded cases', output.getvalue())
        for name in excluded_types:
            self.assertIn(name, output.getvalue())
        self.assertEqual(covered_cases(all_cases, 'fulu'), all_cases)
        self.assertEqual(len(all_cases), 17)

    def test_invalid_or_cross_package_events_cannot_prove_execution(self):
        case = 'TestConsensusSpec/Fork/case_0'
        for events in [
            [None], [[]],
            [{'Action': 'pass', 'Test': name} for name in [case, 'TestConsensusSpec', '']],
            [{'Package': 'gloas', 'Action': 'pass', 'Test': 123}],
            [{'Package': 'other', 'Action': 'pass', 'Test': case},
             {'Package': 'gloas', 'Action': 'pass', 'Test': 'TestConsensusSpec'},
             {'Package': 'gloas', 'Action': 'pass'}],
        ]:
            with self.subTest(events=events):
                self.assertEqual(classify_result(0, '\n'.join(map(json.dumps, events)), {case}), 'not-run')

    def test_requires_mainnet_asset_with_published_checksum_and_official_url(self):
        asset = {'name': 'mainnet.tar.gz', 'digest': 'sha256:' + 'a' * 64,
                 'browser_download_url': 'https://github.com/ethereum/consensus-specs/releases/download/v1.7.0-beta.2/mainnet.tar.gz'}
        self.assertEqual(select_asset({'assets': [asset]}), asset)
        for assets in [[], [{**asset, 'digest': None}], [{**asset, 'browser_download_url': 'https://example.com/archive'}]]:
            with self.subTest(assets=assets), self.assertRaises(ValueError):
                select_asset({'assets': assets})

    def test_compares_archive_bytes_with_upstreams_digest(self):
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / 'archive'
            archive.write_bytes(b'release vector bytes')
            digest = 'sha256:' + hashlib.sha256(archive.read_bytes()).hexdigest()
            verify_digest(archive, digest)
            archive.write_bytes(b'corrupted bytes')
            with self.assertRaisesRegex(ValueError, 'checksum mismatch'):
                verify_digest(archive, digest)

    def test_test_process_gets_vectors_but_no_github_credentials_or_output_file(self):
        environment = {'PATH': '/usr/bin', 'GH_TOKEN': 'secret', 'GITHUB_TOKEN': 'secret',
                       'ACTIONS_RUNTIME_TOKEN': 'secret', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN': 'secret',
                       'GITHUB_OUTPUT': '/tmp/output', 'GITHUB_ENV': '/tmp/env', 'GITHUB_PATH': '/tmp/path',
                       'GITHUB_STEP_SUMMARY': '/tmp/summary', 'GITHUB_STATE': '/tmp/state'}
        result = go_test_environment(environment, Path('/tmp/vectors'))
        self.assertEqual(result, {'PATH': '/usr/bin', 'CONSENSUS_SPEC_TESTS_DIR': str(Path('/tmp/vectors').resolve())})
        self.assertIn('GH_TOKEN', environment)

    def test_go_command_diagnostics_do_not_enter_the_json_stream(self):
        with tempfile.TemporaryDirectory() as directory, chdir(directory):
            Path('go.mod').write_text('module example.com/target\n\ngo 1.20\n')
            Path('spec/gloas').mkdir(parents=True)
            process = run_vectors('gloas', Path(directory) / 'vectors')
            self.assertNotEqual(process.returncode, 0)
            self.assertIsInstance(process.stderr, str)
            self.assertIn('matched no packages', process.stderr)
            self.assertNotIn('matched no packages', process.stdout)
            self.assertEqual(classify_result(process.returncode, process.stdout, set()), 'not-run')

    def test_cli_bounds_download_attempts_and_reports_transfer_failure_as_not_run(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'spec/gloas').mkdir(parents=True)
            release = {'assets': [{'name': 'mainnet.tar.gz', 'digest': 'sha256:' + 'a' * 64,
                                   'browser_download_url': 'https://github.com/ethereum/consensus-specs/releases/download/v1.7.0-beta.4/mainnet.tar.gz'}]}
            gh = root / 'gh'
            gh.write_text('#!/bin/sh\n[ "$*" = "api repos/ethereum/consensus-specs/releases/tags/v1.7.0-beta.4" ] || exit 1\n'
                          'printf \'%s\\n\' \'' + json.dumps(release) + '\'\n')
            gh.chmod(0o700)
            curl = root / 'curl'
            curl.write_text('#!/bin/sh\nprintf \'%s\\n\' "$@" > "$CURL_ARGUMENTS"\nexit 28\n')
            curl.chmod(0o700)
            output = root / 'output'
            arguments = root / 'arguments'
            process = subprocess.run([sys.executable, str(Path(__file__).resolve().with_name('consensus_vectors.py')),
                                      'v1.7.0-beta.4', 'gloas', str(root / 'vectors')],
                                     cwd=root, capture_output=True, text=True,
                                     env={**os.environ, 'PATH': str(root) + os.pathsep + os.environ['PATH'],
                                          'GITHUB_OUTPUT': str(output), 'CURL_ARGUMENTS': str(arguments)})
            self.assertNotEqual(process.returncode, 0)
            self.assertIn('Vector result: not-run', process.stdout)
            self.assertFalse(output.exists())
            args = arguments.read_text().splitlines()
            for option, value in [('--connect-timeout', '30'), ('--speed-limit', '1024'),
                                  ('--speed-time', '60'), ('--retry-max-time', '300'), ('--retry', '3')]:
                self.assertIn(option, args)
                self.assertEqual(args[args.index(option) + 1], value)
            self.assertIn('--retry-all-errors', args)
            self.assertNotIn('--max-time', args)

    def test_cli_checks_download_digest_before_testing_and_filters_the_test_environment(self):
        probe = ['GH_TOKEN', 'GITHUB_TOKEN', 'ACTIONS_RUNTIME_TOKEN', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN',
                 'GITHUB_OUTPUT', 'GITHUB_ENV', 'GITHUB_PATH', 'GITHUB_STEP_SUMMARY', 'GITHUB_STATE']
        for tag, valid_digest, has_asset in [('v1.7.0', False, True), ('v1.7.0', True, True),
                                             ('v1.8.0-beta.10', True, True), ('v1.8.0-beta.10', True, False),
                                             ('1.8.0-beta.10', True, True)]:
            with self.subTest(tag=tag, valid_digest=valid_digest, has_asset=has_asset), tempfile.TemporaryDirectory() as directory:
                root = Path(directory)
                (root / 'spec/gloas').mkdir(parents=True)
                archive = root / 'source.tar.gz'
                with tarfile.open(archive, 'w:gz') as tar:
                    for name in ['value.yaml', 'roots.yaml', 'serialized.ssz_snappy']:
                        tar.addfile(tarfile.TarInfo(f'tests/mainnet/gloas/ssz_static/Fork/ssz_random/case_0/{name}'))
                archive_digest = hashlib.sha256(archive.read_bytes()).hexdigest()
                digest = archive_digest if valid_digest else '0' * 64
                asset = {'name': 'mainnet.tar.gz', 'digest': 'sha256:' + digest,
                         'browser_download_url': f'https://github.com/ethereum/consensus-specs/releases/download/{tag}/mainnet.tar.gz'}
                release = {'tag_name': tag, 'draft': False, 'prerelease': '-' in tag,
                           'published_at': '2026-12-17T22:41:42Z', 'assets': [asset] if has_asset else []}
                older_tag = 'v1.7.0' if '-' in tag else 'v1.6.30'
                older = {**release, 'tag_name': older_tag, 'prerelease': False, 'published_at': '2026-12-18T22:41:42Z',
                         'assets': [{**asset, 'digest': 'sha256:' + archive_digest,
                                     'browser_download_url': asset['browser_download_url'].replace(tag, older_tag)}]}
                lower_pre = 'v1.8.0-beta.9' if '-' in tag else 'v1.7.0-rc.10'
                pages = [[older, {**older, 'tag_name': lower_pre, 'prerelease': True},
                          {**older, 'tag_name': 'v99.0.0', 'draft': True}], [release]]
                gh = root / 'gh'
                gh.write_text('#!/bin/sh\n[ "$*" = "api --paginate --slurp repos/ethereum/consensus-specs/releases?per_page=100" ] || exit 1\n'
                              'printf \'%s\\n\' \'' + json.dumps(pages) + '\'\n')
                gh.chmod(0o700)
                curl = root / 'curl'
                curl.write_text('#!/bin/sh\nwhile [ "$#" -gt 0 ]; do\n'
                                'if [ "$1" = --output ]; then cp "$SOURCE_ARCHIVE" "$2"; exit 0; fi\nshift\ndone\nexit 1\n')
                curl.chmod(0o700)
                events = '\n'.join(json.dumps({'Package': 'fixture', 'Action': 'pass', 'Test': name})
                                   for name in ['TestConsensusSpec/Fork/case_0', 'TestConsensusSpec', ''])
                go = root / 'go'
                go.write_text('#!/usr/bin/env python3\nimport json, os\nfrom pathlib import Path\n'
                              + f'probe = {probe!r}\n'
                              + 'Path(os.environ["GO_OBSERVED"]).write_text(json.dumps({key: os.environ.get(key) for key in probe}))\n'
                              + f'print({events!r})\n')
                go.chmod(0o700)
                output, observed = root / 'output', root / 'observed'
                process = subprocess.run([sys.executable, str(Path(__file__).resolve().with_name('consensus_vectors.py')),
                                          'latest', 'gloas', str(root / 'vectors')],
                                         cwd=root, capture_output=True, text=True,
                                         env={**os.environ, **{key: 'synthetic' for key in probe},
                                              'PATH': str(root) + os.pathsep + os.environ['PATH'],
                                              'GITHUB_OUTPUT': str(output), 'SOURCE_ARCHIVE': str(archive),
                                              'GO_OBSERVED': str(observed)})
                self.assertFalse(output.exists())
                self.assertIn(f'Checking {tag} for gloas', process.stdout)
                if valid_digest and has_asset:
                    self.assertEqual(process.returncode, 0, process.stderr)
                    self.assertEqual(json.loads(observed.read_text()), {key: None for key in probe})
                    self.assertIn(f'Verified {tag} sha256:{digest}', process.stdout)
                    self.assertIn('Vector result: pass', process.stdout)
                else:
                    self.assertNotEqual(process.returncode, 0)
                    error = 'checksum mismatch' if has_asset else 'Release has no mainnet.tar.gz asset'
                    self.assertIn(error, process.stderr)
                    self.assertFalse(observed.exists())
                    self.assertIn('Vector result: not-run', process.stdout)

    def test_cli_rejects_invalid_inputs_and_reports_no_conformance_result(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / 'output'
            process = subprocess.run([sys.executable, str(Path(__file__).with_name('consensus_vectors.py')),
                                      'latest-beta', 'gloas', directory], capture_output=True, text=True,
                                     env={**os.environ, 'GITHUB_OUTPUT': str(output)})
            self.assertNotEqual(process.returncode, 0)
            self.assertIn('Invalid consensus-spec release tag', process.stderr)
            self.assertIn('Vector result: not-run', process.stdout)
            self.assertFalse(output.exists())


class WorkflowPolicyTest(unittest.TestCase):
    workflows = Path(__file__).resolve().parents[1] / 'workflows'

    def test_vector_workflow_runs_on_pr_events_and_manual_dispatch(self):
        workflow = (self.workflows / 'consensus-spec-vectors.yml').read_text()
        on = re.search(r'^on:[ \t]*(.*)\n((?:[ \t]+[^\n]*\n)*)', workflow, re.MULTILINE)
        self.assertIsNotNone(on)
        flow, block = on.groups()
        if flow:
            self.assertRegex(flow, r'^\[.*\]$')
            triggers = {event.strip() for event in flow[1:-1].split(',')}
        else:
            triggers = {line.strip().removesuffix(':') for line in block.splitlines() if line.strip()}
        self.assertEqual(triggers, {'pull_request', 'workflow_dispatch'})
        concurrency = workflow.split('\nconcurrency:\n', 1)[1].split('\n\n', 1)[0]
        self.assertIn("cancel-in-progress: ${{ github.event_name == 'pull_request' }}", concurrency)
        self.assertIn("group: ${{ github.workflow }}-${{ github.event_name == 'pull_request' "
                      "&& format('pr-{0}', github.event.pull_request.number) || github.run_id }}", concurrency)

    def test_vector_workflow_uses_same_module_toolchain_as_ordinary_tests(self):
        majors = []
        for filename in ['test.yml', 'consensus-spec-vectors.yml']:
            workflow = (self.workflows / filename).read_text()
            pin = re.search(r'^ +- uses: actions/setup-go@[a-f0-9]{40} # v(\d+)[^\n]*', workflow, re.MULTILINE)
            self.assertIsNotNone(pin, filename)
            majors.append(pin.group(1))
            self.assertLess(workflow.index('actions/checkout@'), pin.start(), filename)
            step = workflow[pin.end():].split('\n      - ', 1)[0] + '\n'
            inputs = re.search(r'(?m)^( +)with:[ \t]*\n((?:\1 +[^\n]*\n|[ \t]*\n)*)', step)
            self.assertIsNotNone(inputs, filename)
            self.assertRegex(inputs.group(2), r'(?m)^ +go-version-file:[ \t]+go\.mod[ \t]*$')
            self.assertNotRegex(inputs.group(2), r'(?m)^ +go-version:')
        self.assertEqual(majors[0], majors[1])

    def test_go_version_updater_accepts_module_toolchain_in_test_workflow(self):
        workflow = (self.workflows / 'update-go-version.yml').read_text()
        step = workflow.split('        id: check-versions\n', 1)[1].split('\n      - ', 1)[0]
        script = textwrap.dedent(step.split('        run: |\n', 1)[1])
        script = script.replace('${{ steps.fetch-version.outputs.short_version }}', '1.25')
        script = script.replace('${{ steps.fetch-version.outputs.toolchain_version }}', 'go1.25.2')
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            workflows = root / '.github/workflows'
            workflows.mkdir(parents=True)
            (root / 'go.mod').write_text('module example.com/fixture\n\ngo 1.25\ntoolchain go1.25.2\n')
            (workflows / 'golangci-lint.yml').write_text('go-version: "1.25"\n')
            (workflows / 'test.yml').write_text((self.workflows / 'test.yml').read_text())
            process = subprocess.run(['bash', '-e', '-c', script], cwd=root, capture_output=True, text=True,
                                     env={**os.environ, 'GITHUB_OUTPUT': 'output'})
            self.assertEqual(process.returncode, 0, process.stdout + process.stderr)
            self.assertIn('needs_update=false', (root / 'output').read_text().splitlines())


if __name__ == '__main__':
    unittest.main()
