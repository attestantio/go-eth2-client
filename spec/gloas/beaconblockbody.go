// Copyright © 2026 Attestant Limited.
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

package gloas

import (
	"fmt"

	"github.com/attestantio/go-eth2-client/spec/altair"
	"github.com/attestantio/go-eth2-client/spec/capella"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/goccy/go-yaml"
)

// BeaconBlockBody represents the body of a beacon block for EIP-7732.
//
// Deposits is the only limited list without an ssz-max. The spec limits it to
// 0, so it must be empty, but dynamic-ssz v1.4.0 reads a limit of 0 as no limit
// and the list is not checked. dynamic-ssz v1.5.0 adds ssz-max:"empty" for such
// a list (https://github.com/pk910/dynamic-ssz/pull/313).
type BeaconBlockBody struct {
	RANDAOReveal              phase0.BLSSignature                   `ssz-index:"0"                               ssz-size:"96"`
	ETH1Data                  *phase0.ETH1Data                      `ssz-index:"1"`
	Graffiti                  [32]byte                              `ssz-index:"2"                               ssz-size:"32"`
	ProposerSlashings         []*phase0.ProposerSlashing            `dynssz-max:"MAX_PROPOSER_SLASHINGS"         ssz-index:"3"               ssz-max:"16" ssz-type:"progressive-list"`
	AttesterSlashings         []*AttesterSlashing                   `dynssz-max:"MAX_ATTESTER_SLASHINGS_ELECTRA" ssz-index:"4"               ssz-max:"1"  ssz-type:"progressive-list"`
	Attestations              []*Attestation                        `dynssz-max:"MAX_ATTESTATIONS_ELECTRA"       ssz-index:"5"               ssz-max:"8"  ssz-type:"progressive-list"`
	Deposits                  []*phase0.Deposit                     `ssz-index:"6"                               ssz-type:"progressive-list"` // No ssz-max: see the type comment.
	VoluntaryExits            []*phase0.SignedVoluntaryExit         `dynssz-max:"MAX_VOLUNTARY_EXITS"            ssz-index:"7"               ssz-max:"16" ssz-type:"progressive-list"`
	SyncAggregate             *altair.SyncAggregate                 `ssz-index:"8"`
	BLSToExecutionChanges     []*capella.SignedBLSToExecutionChange `dynssz-max:"MAX_BLS_TO_EXECUTION_CHANGES"   ssz-index:"9"               ssz-max:"16" ssz-type:"progressive-list"`
	SignedExecutionPayloadBid *SignedExecutionPayloadBid            `ssz-index:"10"`
	PayloadAttestations       []*PayloadAttestation                 `dynssz-max:"MAX_PAYLOAD_ATTESTATIONS"       ssz-index:"11"              ssz-max:"4"  ssz-type:"progressive-list"`
	ParentExecutionRequests   *ExecutionRequests                    `ssz-index:"12"`
}

// String returns a string version of the structure.
func (b *BeaconBlockBody) String() string {
	data, err := yaml.Marshal(b)
	if err != nil {
		return fmt.Sprintf("ERR: %v", err)
	}

	return string(data)
}
