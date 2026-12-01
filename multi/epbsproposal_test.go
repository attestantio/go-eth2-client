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

package multi_test

import (
	"context"
	"errors"
	"testing"

	consensusclient "github.com/attestantio/go-eth2-client"
	"github.com/attestantio/go-eth2-client/api"
	"github.com/attestantio/go-eth2-client/mock"
	"github.com/attestantio/go-eth2-client/multi"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestEPBSProposalDoesNotFailOverOnInvalidOptions ensures that invalid or
// missing options, such as a builder config with two entries sharing both URL
// and authorization data, neither fail over nor deactivate a client.
func TestEPBSProposalDoesNotFailOverOnInvalidOptions(t *testing.T) {
	for _, test := range []struct {
		name string
		opts *api.EPBSProposalOpts
		err  error
	}{
		{name: "InvalidOptions", opts: &api.EPBSProposalOpts{}, err: consensusclient.ErrInvalidOptions},
		{name: "NoOptions", err: consensusclient.ErrNoOptions},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()

			calls := map[string]int{}
			newClient := func(name string) *mock.Service {
				client, err := mock.New(ctx, mock.WithName(name))
				require.NoError(t, err)
				client.EPBSProposalFunc = func(_ context.Context, opts *api.EPBSProposalOpts) (*api.Response[*api.VersionedEPBSProposal], error) {
					calls[name]++
					if opts == nil {
						return nil, consensusclient.ErrNoOptions
					}

					return nil, errors.Join(errors.New("builder 1 has the same URL and authorization data as builder 0"), consensusclient.ErrInvalidOptions)
				}

				return client
			}

			multiClient, err := multi.New(ctx,
				multi.WithLogLevel(zerolog.Disabled),
				multi.WithClients([]consensusclient.Service{newClient("mock 1"), newClient("mock 2")}),
			)
			require.NoError(t, err)

			_, err = multiClient.(consensusclient.EPBSProposalProvider).EPBSProposal(ctx, test.opts)
			require.ErrorIs(t, err, test.err)
			require.Equal(t, map[string]int{"mock 1": 1}, calls)
			// The first client is still active, so it remains the multi client's address.
			require.Equal(t, "mock 1", multiClient.Address())
		})
	}
}
