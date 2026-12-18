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

package http

import (
	"testing"

	"github.com/attestantio/go-eth2-client/spec/gloas"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/stretchr/testify/require"
)

// requestSlot is the slot the configs below are validated against.  It is
// non-zero so that the per-entry slot check is genuinely exercised: a zero
// authorization slot matching a zero request slot would assert nothing.
const requestSlot = phase0.Slot(123)

func validBuilderConfigForValidation() *gloas.BuilderConfig {
	return &gloas.BuilderConfig{
		Builders: []*gloas.BuilderEntry{{
			URL: []byte("https://builder.example"),
			Auth: &gloas.SignedBuilderRequestAuth{
				Message:   &gloas.BuilderRequestAuth{Data: []byte{0x01}, Slot: requestSlot},
				Signature: phase0.BLSSignature{0x02},
			},
		}},
	}
}

func TestValidateBuilderConfig(t *testing.T) {
	tooManyBuilders := make([]*gloas.BuilderEntry, 65)
	tooManyPubkeys := validBuilderConfigForValidation()
	tooManyPubkeys.Builders[0].BuilderPubkeys = make([]phase0.BLSPubKey, 65)

	tests := []struct {
		name   string
		config *gloas.BuilderConfig
		err    string
	}{
		{
			name:   "Valid",
			config: validBuilderConfigForValidation(),
		},
		{
			name: "MissingConfig",
			err:  "no builder config supplied",
		},
		{
			// An empty builders list solicits no builder bids and leaves only
			// p2p ones, which the endpoint documents as a valid request.
			name:   "BuildersOmitted",
			config: &gloas.BuilderConfig{},
		},
		{
			name:   "TooManyBuilders",
			config: &gloas.BuilderConfig{Builders: tooManyBuilders},
			err:    "too many builders supplied",
		},
		{
			name:   "MissingBuilder",
			config: &gloas.BuilderConfig{Builders: []*gloas.BuilderEntry{nil}},
			err:    "builder 0 missing",
		},
		{
			name: "InvalidURL",
			config: func() *gloas.BuilderConfig {
				config := validBuilderConfigForValidation()
				config.Builders[0].URL = []byte{0xff}
				return config
			}(),
			err: "builder 0 URL is not valid UTF-8",
		},
		{
			name: "MissingAuthorization",
			config: func() *gloas.BuilderConfig {
				config := validBuilderConfigForValidation()
				config.Builders[0].Auth = nil
				return config
			}(),
			err: "builder 0 has no authorization",
		},
		{
			name: "EmptyAuthorizationData",
			config: func() *gloas.BuilderConfig {
				config := validBuilderConfigForValidation()
				config.Builders[0].Auth.Message.Data = []byte{}
				return config
			}(),
			err: "builder 0 authorization data length 0 is invalid",
		},
		{
			// The authorization slot sits inside the signed message and is
			// verified by the builder, not the beacon node.  A stale one --
			// an auth object cached across slots -- costs that builder's bid
			// every slot with no error anywhere in the stack, so the request
			// is refused here instead.
			name: "AuthorizationForWrongSlot",
			config: func() *gloas.BuilderConfig {
				config := validBuilderConfigForValidation()
				config.Builders[0].Auth.Message.Slot = requestSlot - 1

				return config
			}(),
			err: "builder 0 has authorization for slot 122, not 123",
		},
		{
			name:   "TooManyPubkeys",
			config: tooManyPubkeys,
			err:    "builder 0 has too many public keys",
		},
		{
			// beacon-APIs lets entries share a url with different auth data,
			// but no two may share both.
			name: "SharedURLWithDifferentAuthorizationData",
			config: func() *gloas.BuilderConfig {
				config := validBuilderConfigForValidation()
				second := *config.Builders[0]
				second.Auth = &gloas.SignedBuilderRequestAuth{
					Message: &gloas.BuilderRequestAuth{Data: []byte{0x03}, Slot: requestSlot},
				}
				config.Builders = append(config.Builders, &second)

				return config
			}(),
		},
		{
			// Vouch's default auth data is the builder's hostname, so entries
			// for two paths on one host carry the same data.
			name: "SameAuthorizationDataWithDifferentURL",
			config: func() *gloas.BuilderConfig {
				config := validBuilderConfigForValidation()
				second := *config.Builders[0]
				second.URL = []byte("https://builder.example/v2")
				config.Builders = append(config.Builders, &second)

				return config
			}(),
		},
		{
			name: "SharedURLAndAuthorizationData",
			config: func() *gloas.BuilderConfig {
				config := validBuilderConfigForValidation()
				second := *config.Builders[0]
				second.Auth = &gloas.SignedBuilderRequestAuth{
					Message: &gloas.BuilderRequestAuth{Data: []byte{0x01}, Slot: requestSlot},
				}
				config.Builders = append(config.Builders, &second)

				return config
			}(),
			err: "builder 1 has the same URL and authorization data as builder 0",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateBuilderConfig(test.config, requestSlot)
			if test.err == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, test.err)
			}
		})
	}
}
