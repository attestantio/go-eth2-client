// Copyright © 2025 Attestant Limited.
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package gloas_test

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/attestantio/go-eth2-client/spec/altair"
	"github.com/attestantio/go-eth2-client/spec/capella"
	"github.com/attestantio/go-eth2-client/spec/electra"
	"github.com/attestantio/go-eth2-client/spec/gloas"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/goccy/go-yaml"
	"github.com/golang/snappy"
	clone "github.com/huandu/go-clone/generic"
	dynssz "github.com/pk910/dynamic-ssz"
	"github.com/pk910/dynamic-ssz/sszutils"
	require "github.com/stretchr/testify/require"
	specyaml "gopkg.in/yaml.v3"
)

// TestConsensusSpec tests the types against the Ethereum consensus spec tests.
func TestConsensusSpec(t *testing.T) {
	if os.Getenv("CONSENSUS_SPEC_TESTS_DIR") == "" {
		t.Skip("CONSENSUS_SPEC_TESTS_DIR not supplied, not running spec tests")
	}

	tests := []struct {
		name      string
		s         any
		yamlValue any
	}{
		{
			name: "AggregateAndProof",
			s:    &gloas.AggregateAndProof{},
		},
		{
			name: "Attestation",
			s:    &gloas.Attestation{},
		},
		{
			name: "AttestationData",
			s:    &phase0.AttestationData{},
		},
		{
			name: "AttesterSlashing",
			s:    &gloas.AttesterSlashing{},
		},
		{
			name: "BeaconBlock",
			s:    &gloas.BeaconBlock{},
		},
		{
			name: "BeaconBlockBody",
			s:    &gloas.BeaconBlockBody{},
		},
		{
			name: "BeaconBlockHeader",
			s:    &phase0.BeaconBlockHeader{},
		},
		{
			name: "BeaconState",
			s:    &gloas.BeaconState{},
		},
		{
			name: "BLSToExecutionChange",
			s:    &capella.BLSToExecutionChange{},
		},
		{
			name: "Builder",
			s:    &gloas.Builder{},
		},
		{
			name: "BuilderDepositRequest",
			s:    &gloas.BuilderDepositRequest{},
		},
		{
			name: "BuilderExitRequest",
			s:    &gloas.BuilderExitRequest{},
		},
		{
			name: "BuilderPendingPayment",
			s:    &gloas.BuilderPendingPayment{},
		},
		{
			name: "BuilderPendingWithdrawal",
			s:    &gloas.BuilderPendingWithdrawal{},
		},
		{
			name: "Checkpoint",
			s:    &phase0.Checkpoint{},
		},
		{
			name: "ConsolidationRequest",
			s:    &electra.ConsolidationRequest{},
		},
		{
			name: "ContributionAndProof",
			s:    &altair.ContributionAndProof{},
		},
		{
			name: "Deposit",
			s:    &phase0.Deposit{},
		},
		{
			name: "DepositData",
			s:    &phase0.DepositData{},
		},
		{
			name: "DepositMessage",
			s:    &phase0.DepositMessage{},
		},
		{
			name: "DepositRequest",
			s:    &electra.DepositRequest{},
		},
		{
			name: "Eth1Data",
			s:    &phase0.ETH1Data{},
		},
		{
			name: "ExecutionPayload",
			s:    &gloas.ExecutionPayload{},
		},
		{
			name: "ExecutionPayloadBid",
			s:    &gloas.ExecutionPayloadBid{},
		},
		{
			name: "ExecutionPayloadEnvelope",
			s:    &gloas.ExecutionPayloadEnvelope{},
		},
		{
			name: "ExecutionRequests",
			s:    &gloas.ExecutionRequests{},
		},
		{
			name: "Fork",
			s:    &phase0.Fork{},
		},
		{
			name: "ForkData",
			s:    &phase0.ForkData{},
		},
		{
			name: "HistoricalSummary",
			s:    &capella.HistoricalSummary{},
		},
		{
			name: "IndexedAttestation",
			s:    &gloas.IndexedAttestation{},
		},
		{
			name: "IndexedPayloadAttestation",
			s:    &gloas.IndexedPayloadAttestation{},
		},
		{
			name: "PayloadAttestation",
			s:    &gloas.PayloadAttestation{},
		},
		{
			name: "PayloadAttestationData",
			s:    &gloas.PayloadAttestationData{},
		},
		{
			name: "PayloadAttestationMessage",
			s:    &gloas.PayloadAttestationMessage{},
		},
		{
			name: "PendingConsolidation",
			s:    &electra.PendingConsolidation{},
		},
		{
			name: "PendingDeposit",
			s:    &electra.PendingDeposit{},
		},
		{
			name: "PendingPartialWithdrawal",
			s:    &electra.PendingPartialWithdrawal{},
		},
		{
			name: "ProposerPreferences",
			s:    &gloas.ProposerPreferences{},
		},
		{
			name: "ProposerSlashing",
			s:    &phase0.ProposerSlashing{},
		},
		{
			name: "SignedAggregateAndProof",
			s:    &gloas.SignedAggregateAndProof{},
		},
		{
			name: "SignedBeaconBlock",
			s:    &gloas.SignedBeaconBlock{},
		},
		{
			name: "SignedBeaconBlockHeader",
			s:    &phase0.SignedBeaconBlockHeader{},
		},
		{
			name: "SignedBLSToExecutionChange",
			s:    &capella.SignedBLSToExecutionChange{},
		},
		{
			name: "SignedContributionAndProof",
			s:    &altair.SignedContributionAndProof{},
		},
		{
			name: "SignedExecutionPayloadBid",
			s:    &gloas.SignedExecutionPayloadBid{},
		},
		{
			name: "SignedExecutionPayloadEnvelope",
			s:    &gloas.SignedExecutionPayloadEnvelope{},
		},
		{
			name: "SignedProposerPreferences",
			s:    &gloas.SignedProposerPreferences{},
		},
		{
			name: "SignedVoluntaryExit",
			s:    &phase0.SignedVoluntaryExit{},
		},
		{
			name: "SingleAttestation",
			s:    &electra.SingleAttestation{},
		},
		{
			name: "SyncAggregate",
			s:    &altair.SyncAggregate{},
		},
		{
			name:      "SyncAggregatorSelectionData",
			s:         &altair.SyncAggregatorSelectionData{},
			yamlValue: &syncAggregatorSelectionDataVector{},
		},
		{
			name: "SyncCommittee",
			s:    &altair.SyncCommittee{},
		},
		{
			name: "SyncCommitteeContribution",
			s:    &altair.SyncCommitteeContribution{},
		},
		{
			name: "SyncCommitteeMessage",
			s:    &altair.SyncCommitteeMessage{},
		},
		{
			name: "Validator",
			s:    &phase0.Validator{},
		},
		{
			name: "VoluntaryExit",
			s:    &phase0.VoluntaryExit{},
		},
		{
			name: "Withdrawal",
			s:    &capella.Withdrawal{},
		},
		{
			name: "WithdrawalRequest",
			s:    &electra.WithdrawalRequest{},
		},
	}

	baseDir := filepath.Join(os.Getenv("CONSENSUS_SPEC_TESTS_DIR"), "tests", "mainnet", "gloas", "ssz_static")
	for _, test := range tests {
		dir := filepath.Join(baseDir, test.name, "ssz_random")
		cases := 0
		err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			if path == dir {
				// Only interested in subdirectories.
				return nil
			}
			if info.IsDir() {
				cases++
				t.Run(fmt.Sprintf("%s/%s", test.name, info.Name()), func(t *testing.T) {
					yamlValue := test.s
					if test.yamlValue != nil {
						yamlValue = test.yamlValue
					}
					s1 := clone.Clone(yamlValue)
					// Obtain the struct from the YAML.
					specYAML, err := os.ReadFile(filepath.Join(path, "value.yaml"))
					require.NoError(t, err)
					var vector specyaml.Node
					require.NoError(t, specyaml.Unmarshal(specYAML, &vector))
					blockVectorFlow(&vector)
					specYAML, err = specyaml.Marshal(&vector)
					require.NoError(t, err)
					require.NoError(t, yaml.Unmarshal(specYAML, s1))
					// Confirm we can return to the YAML.
					remarshalledSpecYAML, err := yaml.Marshal(s1)
					require.NoError(t, err)
					require.YAMLEq(t, testYAMLFormat(specYAML), testYAMLFormat(remarshalledSpecYAML))

					// Obtain the struct from the SSZ.
					s2 := clone.Clone(test.s)
					compressedSpecSSZ, err := os.ReadFile(filepath.Join(path, "serialized.ssz_snappy"))
					require.NoError(t, err)
					var specSSZ []byte
					specSSZ, err = snappy.Decode(specSSZ, compressedSpecSSZ)
					require.NoError(t, err)
					require.NoError(t, s2.(sszutils.FastsszUnmarshaler).UnmarshalSSZ(specSSZ))
					// Confirm we can return to the SSZ.
					remarshalledSpecSSZ, err := s2.(sszutils.FastsszMarshaler).MarshalSSZ()
					require.NoError(t, err)
					require.Equal(t, specSSZ, remarshalledSpecSSZ)

					// Obtain the hash tree root from the YAML.
					specYAMLRoot, err := os.ReadFile(filepath.Join(path, "roots.yaml"))
					require.NoError(t, err)
					// Confirm we calculate the same root.
					generatedRootBytes, err := s2.(sszutils.FastsszHashRoot).HashTreeRoot()
					require.NoError(t, err)
					generatedRoot := fmt.Sprintf("{root: '%#x'}\n", string(generatedRootBytes[:]))
					require.YAMLEq(t, string(specYAMLRoot), generatedRoot)

					// Confirm the merkle tree hashes to the same root, as proofs are generated from it.
					tree, err := dynssz.GetGlobalDynSsz().GetTree(s2)
					require.NoError(t, err)
					require.Equal(t, generatedRootBytes[:], tree.Hash())
				})
			}

			return nil
		})
		if err != nil {
			t.Error(err)
		} else if cases == 0 {
			t.Errorf("No vector cases for %s", test.name)
		}
		testConsensusSpecLimits(t, baseDir, test.name, test.s)
	}
}

func testConsensusSpecLimits(t *testing.T, baseDir string, name string, target any) {
	t.Helper()

	dir := filepath.Join(baseDir, name, "ssz_limit")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Error(err)
		return
	}
	if len(entries) == 0 {
		t.Errorf("No vector cases in %s", dir)
		return
	}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if !entry.IsDir() {
			t.Errorf("Not a vector case directory: %s", path)
			continue
		}

		// Report setup errors outside the codec subtest and keep checking later fixtures.
		serialized, expectedRoot, err := readConsensusSpecLimitFixture(path)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}

		t.Run(name+"/ssz_limit/"+entry.Name(), func(t *testing.T) {
			value := clone.Clone(target)
			err := value.(sszutils.FastsszUnmarshaler).UnmarshalSSZ(serialized)
			if expectedRoot == nil {
				require.Error(t, err, "decoder accepted an over-limit SSZ value")
				return
			}
			require.NoError(t, err)
			reencoded, err := value.(sszutils.FastsszMarshaler).MarshalSSZ()
			require.NoError(t, err)
			require.Equal(t, serialized, reencoded)
			root, err := value.(sszutils.FastsszHashRoot).HashTreeRoot()
			require.NoError(t, err)
			require.Equal(t, expectedRoot, root[:])
		})
	}
}

// readConsensusSpecLimitFixture returns a nil root for a vector the decoder should reject.
func readConsensusSpecLimitFixture(path string) ([]byte, []byte, error) {
	var meta struct {
		Valid *bool `yaml:"valid"`
	}
	metaYAML, err := os.ReadFile(filepath.Join(path, "meta.yaml"))
	if err == nil {
		if err := specyaml.Unmarshal(metaYAML, &meta); err != nil {
			return nil, nil, fmt.Errorf("meta.yaml: %w", err)
		}
		if meta.Valid == nil {
			return nil, nil, fmt.Errorf("meta.yaml: missing valid field")
		}
	} else if !os.IsNotExist(err) {
		return nil, nil, err
	}

	compressed, err := os.ReadFile(filepath.Join(path, "serialized.ssz_snappy"))
	if err != nil {
		return nil, nil, err
	}
	serialized, err := snappy.Decode(nil, compressed)
	if err != nil {
		return nil, nil, fmt.Errorf("serialized.ssz_snappy: %w", err)
	}
	if meta.Valid != nil && !*meta.Valid {
		return serialized, nil, nil
	}

	rootsYAML, err := os.ReadFile(filepath.Join(path, "roots.yaml"))
	if err != nil {
		return nil, nil, err
	}
	var roots struct {
		Root string `yaml:"root"`
	}
	if err := specyaml.Unmarshal(rootsYAML, &roots); err != nil {
		return nil, nil, fmt.Errorf("roots.yaml: %w", err)
	}
	hexRoot, prefixed := strings.CutPrefix(roots.Root, "0x")
	root, err := hex.DecodeString(hexRoot)
	if !prefixed || err != nil || len(root) != len(phase0.Root{}) {
		return nil, nil, fmt.Errorf("roots.yaml: expected a 32-byte 0x-prefixed root")
	}
	return serialized, root, nil
}

func TestConsensusSpecRequiresVectorDirectories(t *testing.T) {
	tests := []struct {
		name  string
		empty bool
		err   string
	}{
		{name: "Missing", err: "AggregateAndProof/ssz_random"},
		{name: "Empty", empty: true, err: "No vector cases for AggregateAndProof"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			if test.empty {
				require.NoError(t, os.MkdirAll(filepath.Join(directory,
					"tests/mainnet/gloas/ssz_static/AggregateAndProof/ssz_random"), 0o700))
			}
			t.Setenv("CONSENSUS_SPEC_TESTS_DIR", directory)
			command := exec.Command(os.Args[0], "-test.run=^TestConsensusSpec$", "-test.v")
			output, err := command.CombinedOutput()
			require.Error(t, err, string(output))
			require.Contains(t, string(output), test.err)
			require.Contains(t, string(output), "Attestation/ssz_random")
		})
	}
}

func TestConsensusSpecLimitFixtures(t *testing.T) {
	const fixtureEnv = "CONSENSUS_SPEC_LIMIT_TEST_DIR"
	if baseDir := os.Getenv(fixtureEnv); baseDir != "" {
		testConsensusSpecLimits(t, baseDir, "Checkpoint", &phase0.Checkpoint{})
		return
	}

	// A zero Checkpoint has 40 serialized bytes and the SHA-256 root of two zero chunks.
	const root = "0x" + "f5a5fd42d16a20302798ef6ed309979b43003d2320d9f0e8ea9831a92759fb4b"
	const wrongRoot = "0x" + "0000000000000000000000000000000000000000000000000000000000000000"
	fixtures := []struct {
		name  string
		meta  string
		roots string
		size  int
		want  string
	}{
		{name: "01_single_quote", roots: "root: '" + root + "'\n", size: 40, want: "PASS"},
		{name: "02_missing_root", meta: "valid: true\n", size: 40},
		{name: "03_double_quote", meta: "valid: true\n", roots: "root: \"" + root + "\"\n", size: 40, want: "PASS"},
		{name: "04_wrong_root", roots: "root: '" + wrongRoot + "'\n", size: 40, want: "FAIL"},
		{name: "05_rejected_invalid", meta: "valid: false\n", size: 41, want: "PASS"},
		{name: "06_accepted_invalid", meta: "valid: false\n", size: 40, want: "FAIL"},
		{name: "07_short_root", roots: "root: '" + root[:len(root)-2] + "'\n", size: 40},
	}
	directory := t.TempDir()
	baseDir := filepath.Join(directory, "tests", "mainnet", "gloas", "ssz_static")
	for _, fixture := range fixtures {
		path := filepath.Join(baseDir, "Checkpoint", "ssz_limit", fixture.name)
		require.NoError(t, os.MkdirAll(path, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(path, "serialized.ssz_snappy"), snappy.Encode(nil, make([]byte, fixture.size)), 0o600))
		if fixture.meta != "" {
			require.NoError(t, os.WriteFile(filepath.Join(path, "meta.yaml"), []byte(fixture.meta), 0o600))
		}
		if fixture.roots != "" {
			require.NoError(t, os.WriteFile(filepath.Join(path, "roots.yaml"), []byte(fixture.roots), 0o600))
		}
	}
	t.Setenv("CONSENSUS_SPEC_TESTS_DIR", directory)
	command := exec.Command(os.Args[0], "-test.run=^TestConsensusSpec$", "-test.v")
	output, err := command.CombinedOutput()
	require.Error(t, err, string(output))
	require.Contains(t, string(output), "02_missing_root/roots.yaml")
	require.Contains(t, string(output), "decoder accepted an over-limit SSZ value")
	for _, fixture := range fixtures {
		name := "TestConsensusSpec/Checkpoint/ssz_limit/" + fixture.name
		if fixture.want == "" {
			require.NotContains(t, string(output), "=== RUN   "+name)
		} else {
			require.Contains(t, string(output), "--- "+fixture.want+": "+name)
		}
	}

	// Run only a passing codec case, so the setup errors alone must make the process fail.
	t.Setenv(fixtureEnv, baseDir)
	command = exec.Command(os.Args[0], "-test.run=^TestConsensusSpecLimitFixtures$/^Checkpoint$/^ssz_limit$/^03_double_quote$", "-test.v")
	output, err = command.CombinedOutput()
	require.Error(t, err, string(output))
	require.Contains(t, string(output), "02_missing_root/roots.yaml")
	require.Contains(t, string(output), "07_short_root: roots.yaml: expected a 32-byte 0x-prefixed root")
	require.Contains(t, string(output), "--- PASS: TestConsensusSpecLimitFixtures/Checkpoint/ssz_limit/03_double_quote")
}

func testYAMLFormat(input []byte) string {
	val := make(map[string]any)
	if err := yaml.Unmarshal(input, &val); err != nil {
		panic(err)
	}

	res, err := yaml.MarshalWithOptions(normalizeVectorNumbers(val), yaml.Flow(true))
	if err != nil {
		panic(err)
	}

	replacements := [][][]byte{
		{[]byte(`"`), []byte(`'`)},
		// Field 'extra_data' in ExecutionPayloadHeader/case_1 has a non-standard format, fix here.
		{[]byte(`extra_data: 0,`), []byte(`extra_data: '0x',`)},
	}
	for _, replacement := range replacements {
		res = bytes.ReplaceAll(res, replacement[0], replacement[1])
	}

	return string(bytes.ToLower(res))
}

// The Altair type has no YAML field tag; this fixture shape does not change its public codec.
type syncAggregatorSelectionDataVector struct {
	Slot              phase0.Slot `yaml:"slot"`
	SubcommitteeIndex uint64      `yaml:"subcommittee_index"`
}

func blockVectorFlow(node *specyaml.Node) {
	if node.Kind == specyaml.MappingNode || node.Kind == specyaml.SequenceNode {
		node.Style &^= specyaml.FlowStyle
	}
	for _, child := range node.Content {
		blockVectorFlow(child)
	}
}

func normalizeVectorNumbers(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			v[key] = normalizeVectorNumbers(item)
		}
	case []any:
		for i, item := range v {
			v[i] = normalizeVectorNumbers(item)
		}
	case int, int64, uint, uint64:
		return fmt.Sprint(value)
	}

	return value
}
