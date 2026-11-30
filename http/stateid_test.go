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

package http_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	client "github.com/attestantio/go-eth2-client"
	eth2http "github.com/attestantio/go-eth2-client/http"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

func TestEpochFromStateIDCheckpoints(t *testing.T) {
	ctx := context.Background()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/eth/v1/node/version":
			fmt.Fprint(w, `{"data":{"version":"stub"}}`)
		case "/eth/v1/node/syncing":
			fmt.Fprint(w, `{"data":{"head_slot":"640","sync_distance":"0","is_syncing":false,"is_optimistic":false}}`)
		case "/eth/v1/config/spec":
			fmt.Fprint(w, `{"data":{"SLOTS_PER_EPOCH":"32"}}`)
		case "/eth/v1/beacon/states/justified/finality_checkpoints",
			"/eth/v1/beacon/states/finalized/finality_checkpoints":
			root := phase0.Root{0x01}.String()
			fmt.Fprintf(w, `{"data":{"previous_justified":{"epoch":"18","root":"%s"},"current_justified":{"epoch":"19","root":"%s"},"finalized":{"epoch":"17","root":"%s"}}}`,
				root, root, root)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	service, err := eth2http.New(ctx,
		eth2http.WithAddress(server.URL),
		eth2http.WithLogLevel(zerolog.Disabled),
	)
	require.NoError(t, err)

	provider, supported := service.(client.EpochFromStateIDProvider)
	require.True(t, supported)

	tests := []struct {
		name    string
		stateID string
		epoch   phase0.Epoch
	}{
		{
			name:    "Genesis",
			stateID: "genesis",
			epoch:   0,
		},
		{
			name:    "Slot",
			stateID: "100",
			epoch:   3,
		},
		{
			name:    "Justified",
			stateID: "justified",
			epoch:   19,
		},
		{
			name:    "Finalized",
			stateID: "finalized",
			epoch:   17,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			epoch, err := provider.EpochFromStateID(ctx, test.stateID)
			require.NoError(t, err)
			require.Equal(t, test.epoch, epoch)
		})
	}
}
