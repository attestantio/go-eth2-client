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
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	nethttp "net/http"
	"strings"

	client "github.com/attestantio/go-eth2-client"
	"github.com/attestantio/go-eth2-client/api"
	"github.com/attestantio/go-eth2-client/spec"
	"github.com/attestantio/go-eth2-client/spec/gloas"
)

type builderPreferencesList []*gloas.BuilderPreferencesEntry

// MarshalSSZ encodes the list as an SSZ list of variable-size elements: a
// 4-byte offset per element, then the elements' own encodings.
func (p builderPreferencesList) MarshalSSZ() ([]byte, error) {
	offsets := make([]byte, 0, 4*len(p))
	offset := 4 * len(p)
	for _, entry := range p {
		size := entry.SizeSSZ()
		if size < 0 {
			return nil, errors.New("builder preferences entry is too large to encode")
		}
		offsets = binary.LittleEndian.AppendUint32(offsets, uint32(offset))
		offset += size
	}

	// offset is now the size of the whole body.
	body := append(make([]byte, 0, offset), offsets...)
	for _, entry := range p {
		var err error
		if body, err = entry.MarshalSSZTo(body); err != nil {
			return nil, err
		}
	}

	return body, nil
}

// SubmitBuilderPreferences submits builder preferences, which the node forwards
// to each entry's builder.  When the node answers 400 with failures, the
// returned error wraps an *api.IndexedError as well as the *api.Error.  It holds
// only the failures that decode with an index within opts.Entries, so every
// Index is safe to use on opts.Entries, and counts the others in Dropped.  It
// lists each failed entry at most once: a repeated index keeps its first
// failure, and the repeat is not counted in Dropped because its entry is
// already listed.  If none qualifies there is no *api.IndexedError, and the raw body is always on
// the *api.Error.  A node that does not serve the endpoint returns an
// *api.Error with status 404 and no *api.IndexedError.
func (s *Service) SubmitBuilderPreferences(ctx context.Context, opts *api.SubmitBuilderPreferencesOpts) error {
	if opts == nil {
		return client.ErrNoOptions
	}

	// Invalid entries fail as ErrInvalidOptions so that multi does not fail over.
	// beacon-APIs makes a zero-length url (types/gloas/builder_preferences_entry.yaml)
	// and zero-length auth data (types/gloas/request_auth.yaml) invalid.
	for i, entry := range opts.Entries {
		if entry == nil {
			return errors.Join(fmt.Errorf("builder preferences entry %d is nil", i), client.ErrInvalidOptions)
		}
		if err := validateBuilderURLAndAuth(entry.URL, entry.Auth); err != nil {
			return errors.Join(fmt.Errorf("builder preferences entry %d %w", i, err), client.ErrInvalidOptions)
		}
	}

	// The limit is checked after the entries because it may need a spec fetch.
	// beacon-APIs (apis/validator/builder_preferences.yaml) bounds the request at
	// MAX_BUILDER_ENTRIES * (MIN_SEED_LOOKAHEAD + 1) * SLOTS_PER_EPOCH, 4096 on
	// mainnet.  proposerPreferencesLimit returns the lookahead length, and the
	// comparison divides so the product cannot overflow.
	if (uint64(len(opts.Entries))+gloas.MaxBuilderEntries-1)/gloas.MaxBuilderEntries > s.proposerPreferencesLimit(ctx) {
		return errors.Join(errors.New("too many builder preferences entries"), client.ErrInvalidOptions)
	}

	// Options are checked first so that invalid options never fail over in multi,
	// whatever the state of the node.
	if err := s.assertIsSynced(ctx); err != nil {
		return err
	}

	requestEntries := builderPreferencesList(opts.Entries)
	if requestEntries == nil {
		requestEntries = builderPreferencesList{}
	}
	body, contentType, err := s.marshalRequestBody(ctx, requestEntries)
	if err != nil {
		return err
	}

	response, err := s.post(ctx,
		"/eth/v1/validator/builder_preferences",
		"",
		&opts.Common,
		bytes.NewReader(body),
		contentType,
		map[string]string{"Eth-Consensus-Version": strings.ToLower(spec.DataVersionGloas.String())},
	)
	if err != nil {
		var apiErr *api.Error
		if errors.As(err, &apiErr) && apiErr.StatusCode == nethttp.StatusBadRequest {
			if indexedErr := decodeIndexedError(apiErr.Data, len(opts.Entries)); indexedErr != nil {
				return errors.Join(errors.New("failed to submit builder preferences"), indexedErr, err)
			}
		}

		return errors.Join(errors.New("failed to submit builder preferences"), err)
	}
	if response.statusCode != nethttp.StatusOK {
		return errors.Join(
			errors.New("failed to submit builder preferences"),
			fmt.Errorf("unexpected status code %d", response.statusCode),
		)
	}

	return nil
}

// decodeIndexedError decodes an IndexedErrorMessage body, keeping the first
// failure for each index within the submitted list, so that callers can index
// their entries with it, and counting failures outside it as dropped.  It
// returns nil if no failure is usable.
func decodeIndexedError(data []byte, entryCount int) *api.IndexedError {
	// A body that is not an IndexedErrorMessage leaves no failures.
	var decoded api.IndexedError
	_ = json.Unmarshal(data, &decoded)

	indexedErr := &api.IndexedError{Message: decoded.Message, Dropped: decoded.Dropped}
	listed := make(map[int]struct{}, len(decoded.Failures))
	for _, failure := range decoded.Failures {
		if failure.Index < 0 || failure.Index >= entryCount {
			indexedErr.Dropped++

			continue
		}
		if _, exists := listed[failure.Index]; !exists {
			listed[failure.Index] = struct{}{}
			indexedErr.Failures = append(indexedErr.Failures, failure)
		}
	}
	if len(indexedErr.Failures) == 0 {
		return nil
	}

	return indexedErr
}
