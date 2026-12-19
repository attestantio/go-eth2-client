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
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/attestantio/go-eth2-client/api"
	"github.com/attestantio/go-eth2-client/spec/gloas"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// TestResponseLimitFollowsResponseEncoding checks that GET and POST pick the
// response limit from the encoding the node returned, not the one requested.
func TestResponseLimitFollowsResponseEncoding(t *testing.T) {
	limit := responseLimit{ssz: 4, json: 8}

	tests := []struct {
		name          string
		contentType   string
		contentLength string
		// duplicateType sends the Content-Type header twice.
		duplicateType bool
		body          string
		limit         *responseLimit
		err           string
	}{
		{
			name:        "SSZAtLimit",
			contentType: "application/octet-stream",
			body:        "1234",
		},
		{
			name:        "SSZExceedsLimit",
			contentType: "application/octet-stream",
			body:        "12345",
			err:         "response body exceeds 4 bytes",
		},
		{
			name:        "JSONAboveSSZLimit",
			contentType: "application/json",
			body:        `{"a":1}`,
		},
		{
			name:        "JSONAtLimit",
			contentType: "application/json",
			body:        `{"a":12}`,
		},
		{
			name:        "JSONExceedsLimit",
			contentType: "application/json",
			body:        `{"a":123}`,
			err:         "response body exceeds 8 bytes",
		},
		{
			name:        "JSONWithParametersUsesJSONLimit",
			contentType: "application/json; charset=utf-8",
			body:        `{"a":1}`,
		},
		{
			name:        "MixedCaseJSONUsesJSONLimit",
			contentType: "Application/JSON",
			body:        `{"a":1}`,
		},
		{
			name:        "SSZAboveJSONLimit",
			contentType: "application/octet-stream",
			limit:       &responseLimit{ssz: 8, json: 4},
			body:        "12345",
		},
		{
			// An unlabelled body could be either encoding, so it gets the
			// smaller limit to bound memory.
			name: "MissingContentTypeUsesSmallerLimit",
			body: "12345",
			err:  "response body exceeds 4 bytes",
		},
		{
			name:  "MissingContentTypeUsesSmallerJSONLimit",
			limit: &responseLimit{ssz: 8, json: 4},
			body:  "12345",
			err:   "response body exceeds 4 bytes",
		},
		{
			name:          "DuplicateContentTypeUsesSmallerLimit",
			contentType:   "application/json",
			duplicateType: true,
			body:          "12345",
			err:           "response body exceeds 4 bytes",
		},
		{
			name:        "UnrecognisedContentTypeUsesSmallerLimit",
			contentType: "text/plain",
			body:        "12345",
			err:         "response body exceeds 4 bytes",
		},
		{
			name:  "MissingContentTypeUsesOnlySetLimit",
			limit: &responseLimit{json: 4},
			body:  "12345",
			err:   "response body exceeds 4 bytes",
		},
		{
			name:  "MissingContentTypeUsesOnlySetSSZLimit",
			limit: &responseLimit{ssz: 4},
			body:  "12345",
			err:   "response body exceeds 4 bytes",
		},
		{
			name:  "MissingContentTypeUnboundedWhenZero",
			limit: &responseLimit{},
			body:  `{"a":"` + strings.Repeat("1", 1024) + `"}`,
		},
		{
			// The unbounded read still reports a body cut short.
			name:          "UnboundedTruncatedBody",
			contentType:   "application/octet-stream",
			contentLength: "1000",
			limit:         &responseLimit{},
			body:          "1234",
			err:           "unexpected EOF",
		},
		{
			name:          "DeclaredLengthAtLimit",
			contentType:   "application/octet-stream",
			contentLength: "4",
			body:          "1234",
		},
		{
			// The declared length is rejected before the body is read, so the
			// short body never surfaces as an unexpected EOF.
			name:          "DeclaredLengthExceedsLimit",
			contentType:   "application/octet-stream",
			contentLength: "1000",
			err:           "response body exceeds 4 bytes",
		},
		{
			name:        "UnboundedWhenZero",
			contentType: "application/octet-stream",
			limit:       &responseLimit{},
			body:        strings.Repeat("1", 1024),
		},
	}

	for _, test := range tests {
		handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if test.contentType != "" {
				w.Header().Set("Content-Type", test.contentType)
				if test.duplicateType {
					w.Header().Add("Content-Type", test.contentType)
				}
			} else {
				// Stop net/http sniffing a content type for the body.
				w.Header()["Content-Type"] = nil
			}
			if test.contentLength != "" {
				w.Header().Set("Content-Length", test.contentLength)
			} else {
				// Flushing first sends the body chunked, without a declared
				// length, so the limit is enforced while reading the body.
				w.(http.Flusher).Flush()
			}
			_, _ = w.Write([]byte(test.body))
		})

		testLimit := limit
		if test.limit != nil {
			testLimit = *test.limit
		}

		requests := map[string]func(s *Service) (*httpResponse, error){
			"GET": func(s *Service) (*httpResponse, error) {
				return s.getWithResponseLimit(context.Background(), "/test", "", &api.CommonOpts{}, true, testLimit)
			},
			"POST": func(s *Service) (*httpResponse, error) {
				return s.postWithResponseLimit(context.Background(), "/test", "", &api.CommonOpts{},
					strings.NewReader("{}"), ContentTypeJSON, nil, testLimit)
			},
		}

		for method, request := range requests {
			t.Run(test.name+"/"+method, func(t *testing.T) {
				server := httptest.NewServer(handler)
				t.Cleanup(server.Close)

				base, err := url.Parse(server.URL)
				require.NoError(t, err)
				s := &Service{log: zerolog.Nop(), base: base, client: server.Client(), timeout: time.Second}

				res, err := request(s)
				if test.err != "" {
					require.ErrorContains(t, err, test.err)
				} else {
					require.NoError(t, err)
					require.Equal(t, []byte(test.body), res.body)
				}
			})
		}
	}
}

// TestEPBSResponseLimits pins two properties of every ePBS limit pair.
//
// Survivable: for a body without a declared length, readResponseBody reaches
// its length check only after io.ReadAll has buffered the whole body.  Peak
// allocation is about twice the limit from Go 1.26, and up to about 2.25 times
// on Go 1.25, whose ReadAll grows one buffer by about a quarter at a time.  A
// limit taken from the protocol's theoretical maximum (~2GiB of SSZ, ~5GiB of
// JSON hex) is therefore never reached -- the process dies first -- and a body
// admitted just under one is equally fatal.  The ceiling below is an
// allocation budget, not a protocol bound: every live preset produces a
// payload-included response orders of magnitude smaller, so the proposal JSON
// limit sitting exactly at half the budget is the deliberate ceiling rather
// than a coincidence.  Raising any limit past it is a regression.
//
// One budget for the data: JSON hex costs slightly over two bytes per SSZ
// byte, so a JSON limit below twice its SSZ limit would accept less data when
// a node chooses to answer in JSON.
func TestEPBSResponseLimits(t *testing.T) {
	const maxResponsePeakAllocation = 1024 * 1024 * 1024

	tests := []struct {
		name     string
		limit    responseLimit
		expected responseLimit
	}{
		{
			name:     "Fetch",
			limit:    epbsResponseLimit,
			expected: responseLimit{ssz: 64 * 1024 * 1024, json: 128 * 1024 * 1024},
		},
		{
			name:     "Proposal",
			limit:    epbsProposalResponseLimit,
			expected: responseLimit{ssz: 256 * 1024 * 1024, json: 512 * 1024 * 1024},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.expected, test.limit)
			// Zero would leave the encoding unbounded.
			require.Positive(t, test.limit.ssz)
			require.Positive(t, test.limit.json)
			require.LessOrEqual(t, 2*test.limit.ssz, maxResponsePeakAllocation)
			require.LessOrEqual(t, 2*test.limit.json, maxResponsePeakAllocation)
			require.GreaterOrEqual(t, test.limit.json, 2*test.limit.ssz)
		})
	}
}

// TestResponseContentType pins the one place that reads a response's
// Content-Type, shared by the response limit and by decoding.
func TestResponseContentType(t *testing.T) {
	tests := []struct {
		name     string
		values   []string
		expected ContentType
		err      string
	}{
		{name: "Missing", err: "no content type supplied in response"},
		{name: "PresentWithoutValues", values: []string{}, err: "malformed content type (0 entries)"},
		{name: "Empty", values: []string{""}, err: "no content type supplied"},
		{name: "Repeated", values: []string{"application/json", "application/json"}, err: "malformed content type (2 entries)"},
		{name: "Unrecognised", values: []string{"text/plain"}, err: "unrecognised content type text/plain"},
		{name: "SSZ", values: []string{"application/octet-stream"}, expected: ContentTypeSSZ},
		{name: "JSONWithParameters", values: []string{"application/json; charset=utf-8"}, expected: ContentTypeJSON},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resp := &http.Response{Header: http.Header{}}
			if test.values != nil {
				resp.Header["Content-Type"] = test.values
			}

			contentType, err := responseContentType(resp)
			if test.err != "" {
				require.EqualError(t, err, test.err)
				require.Equal(t, ContentTypeUnknown, contentType)
			} else {
				require.NoError(t, err)
				require.Equal(t, test.expected, contentType)
			}
		})
	}
}

// TestPopulateContentTypeEmptyBody checks that only a missing Content-Type on
// an empty body is accepted as JSON, not any other Content-Type error.
func TestPopulateContentTypeEmptyBody(t *testing.T) {
	res := &httpResponse{}
	require.NoError(t, populateContentType(res, &http.Response{Header: http.Header{}}))
	require.Equal(t, ContentTypeJSON, res.contentType)

	res = &httpResponse{body: []byte("{}")}
	require.EqualError(t, populateContentType(res, &http.Response{Header: http.Header{}}), "no content type supplied in response")

	res = &httpResponse{}
	repeated := http.Header{"Content-Type": {"application/json", "application/json"}}
	require.EqualError(t, populateContentType(res, &http.Response{Header: repeated}), "malformed content type (2 entries)")
}

// recordedRequest is what a declaredLengthService node received.
type recordedRequest struct {
	method           string
	path             string
	query            string
	contentType      string
	accept           string
	consensusVersion string
	body             []byte
	bodyErr          error
}

// declaredLengthService returns a synced service whose node records the request,
// then answers with the given Content-Type and a declared length of declared
// bytes and sends no body.  A length above the limit fails before the body is
// read; one within it fails on the truncated read, so no test body is allocated.
func declaredLengthService(t *testing.T,
	contentType string,
	declared int,
	enforceJSON bool,
) (*Service, <-chan recordedRequest) {
	t.Helper()

	// Buffered and never blocking, so an unexpected extra request cannot hang
	// the server; callers assert exactly one arrived.
	requests := make(chan recordedRequest, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		select {
		case requests <- recordedRequest{
			method:           r.Method,
			path:             r.URL.Path,
			query:            r.URL.RawQuery,
			contentType:      r.Header.Get("Content-Type"),
			accept:           r.Header.Get("Accept"),
			consensusVersion: r.Header.Get("Eth-Consensus-Version"),
			body:             body,
			bodyErr:          err,
		}:
		default:
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", strconv.Itoa(declared))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	base, err := url.Parse(server.URL)
	require.NoError(t, err)

	return &Service{
		log:              zerolog.Nop(),
		base:             base,
		client:           server.Client(),
		timeout:          time.Second,
		enforceJSON:      enforceJSON,
		connectionActive: true,
		connectionSynced: true,
	}, requests
}

// TestEPBSProposalResponseLimit checks the limits EPBSProposal passes: the
// node's SSZ answer is held to 256MiB and its JSON answer to 512MiB, whichever
// encoding was requested.
func TestEPBSProposalResponseLimit(t *testing.T) {
	const (
		sszLimit  = 256 * 1024 * 1024
		jsonLimit = 512 * 1024 * 1024
	)
	includePayload := true
	config := &gloas.BuilderConfig{Builders: []*gloas.BuilderEntry{}}
	sszBody, err := config.MarshalSSZ()
	require.NoError(t, err)
	jsonBody, err := json.Marshal(config)
	require.NoError(t, err)

	tests := []struct {
		name         string
		enforceJSON  bool
		responseType string
		declared     int
		err          string
	}{
		{
			name:         "SSZRequestSSZAnswerAboveSSZLimit",
			responseType: "application/octet-stream",
			declared:     sszLimit + 1,
			err:          "response body exceeds 268435456 bytes",
		},
		{
			name:         "SSZRequestJSONAnswerAboveSSZLimit",
			responseType: "application/json",
			declared:     sszLimit + 1,
			err:          "failed to read POST response\nunexpected EOF",
		},
		{
			name:         "SSZRequestJSONAnswerAboveJSONLimit",
			responseType: "application/json",
			declared:     jsonLimit + 1,
			err:          "response body exceeds 536870912 bytes",
		},
		{
			name:         "JSONRequestSSZAnswerAboveSSZLimit",
			enforceJSON:  true,
			responseType: "application/octet-stream",
			declared:     sszLimit + 1,
			err:          "response body exceeds 268435456 bytes",
		},
		{
			name:         "JSONRequestJSONAnswerAboveJSONLimit",
			enforceJSON:  true,
			responseType: "application/json",
			declared:     jsonLimit + 1,
			err:          "response body exceeds 536870912 bytes",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			s, requests := declaredLengthService(t, test.responseType, test.declared, test.enforceJSON)
			_, err := s.EPBSProposal(context.Background(), &api.EPBSProposalOpts{
				Slot:           60300,
				BuilderConfig:  config,
				IncludePayload: &includePayload,
			})
			require.ErrorContains(t, err, test.err)

			require.Len(t, requests, 1)
			request := <-requests
			require.NoError(t, request.bodyErr)
			require.Equal(t, http.MethodPost, request.method)
			require.Equal(t, "/eth/v4/validator/blocks/60300", request.path)
			query, err := url.ParseQuery(request.query)
			require.NoError(t, err)
			require.Equal(t, []string{"true"}, query["include_payload"])
			require.Equal(t, "gloas", request.consensusVersion)
			if test.enforceJSON {
				require.Equal(t, "application/json", request.contentType)
				require.Equal(t, "application/json", request.accept)
				require.JSONEq(t, string(jsonBody), string(request.body))
			} else {
				require.Equal(t, "application/octet-stream", request.contentType)
				require.Equal(t, "application/octet-stream", request.accept)
				require.Equal(t, sszBody, request.body)
			}
		})
	}
}

// TestEPBSFetchResponseLimits checks the limits the ePBS fetch endpoints pass:
// an SSZ answer is held to 64MiB and a JSON answer to 128MiB.
func TestEPBSFetchResponseLimits(t *testing.T) {
	const (
		sszLimit   = 64 * 1024 * 1024
		jsonLimit  = 128 * 1024 * 1024
		sszOrJSON  = "application/octet-stream;q=1,application/json;q=0.9"
		jsonAccept = "application/json"
	)
	ctx := context.Background()

	endpoints := []struct {
		name   string
		path   string
		query  string
		accept string
		call   func(s *Service) error
	}{
		{
			name:   "ExecutionPayloadEnvelope",
			path:   "/eth/v1/validator/execution_payload_envelopes/60300/0x0100000000000000000000000000000000000000000000000000000000000000",
			accept: sszOrJSON,
			call: func(s *Service) error {
				_, err := s.ExecutionPayloadEnvelope(ctx, &api.ExecutionPayloadEnvelopeOpts{
					Slot:            60300,
					BeaconBlockRoot: phase0.Root{0x01},
				})

				return err
			},
		},
		{
			name:   "SignedExecutionPayloadEnvelope",
			path:   "/eth/v1/beacon/execution_payload_envelopes/head",
			accept: sszOrJSON,
			call: func(s *Service) error {
				_, err := s.SignedExecutionPayloadEnvelope(ctx, &api.SignedExecutionPayloadEnvelopeOpts{Block: "head"})

				return err
			},
		},
		{
			name:   "PayloadAttestationData",
			path:   "/eth/v1/validator/payload_attestation_data",
			query:  "slot=60300",
			accept: sszOrJSON,
			call: func(s *Service) error {
				_, err := s.PayloadAttestationData(ctx, &api.PayloadAttestationDataOpts{Slot: 60300})

				return err
			},
		},
		{
			name:   "PayloadAttestationPool",
			path:   "/eth/v1/beacon/pool/payload_attestations",
			accept: jsonAccept,
			call: func(s *Service) error {
				_, err := s.PayloadAttestationPool(ctx, &api.PayloadAttestationPoolOpts{})

				return err
			},
		},
	}

	answers := []struct {
		name         string
		responseType string
		declared     int
		err          string
	}{
		{name: "SSZAboveSSZLimit", responseType: "application/octet-stream", declared: sszLimit + 1, err: "response body exceeds 67108864 bytes"},
		{name: "JSONAboveSSZLimit", responseType: "application/json", declared: sszLimit + 1, err: "failed to read GET response\nunexpected EOF"},
		{name: "JSONAboveJSONLimit", responseType: "application/json", declared: jsonLimit + 1, err: "response body exceeds 134217728 bytes"},
	}

	for _, endpoint := range endpoints {
		for _, answer := range answers {
			t.Run(endpoint.name+"/"+answer.name, func(t *testing.T) {
				s, requests := declaredLengthService(t, answer.responseType, answer.declared, false)
				require.ErrorContains(t, endpoint.call(s), answer.err)

				require.Len(t, requests, 1)
				request := <-requests
				require.NoError(t, request.bodyErr)
				require.Equal(t, http.MethodGet, request.method)
				require.Equal(t, endpoint.path, request.path)
				require.Equal(t, endpoint.query, request.query)
				require.Equal(t, endpoint.accept, request.accept)
				require.Empty(t, request.body)
			})
		}
	}
}

// TestReadBody checks readBody with and without a declared length.
func TestReadBody(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		size  int64
		limit int
		want  string
		err   string
	}{
		{name: "UnknownLength", body: "12345", size: -1, want: "12345"},
		{name: "DeclaredLength", body: "12345", size: 5, want: "12345"},
		{name: "Empty", body: "", size: 0, want: ""},
		{name: "LongerThanDeclared", body: "1234567", size: 5, want: "1234567"},
		{name: "ShorterThanDeclared", body: "123", size: 5, err: io.ErrUnexpectedEOF.Error()},
		{name: "DeclaredLengthAtLimit", body: "1234", size: 4, limit: 4, want: "1234"},
		{name: "LongerThanDeclaredExceedsLimit", body: "12345", size: 4, limit: 4, err: "response body exceeds 4 bytes"},
		{name: "UnknownLengthExceedsLimit", body: "12345", size: -1, limit: 4, err: "response body exceeds 4 bytes"},
		{name: "DeclaredLengthAboveLimit", body: "12345", size: 5, limit: 4, err: "response body exceeds 4 bytes"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data, err := readBody(strings.NewReader(test.body), test.size, test.limit)
			if test.err != "" {
				require.EqualError(t, err, test.err)

				return
			}
			require.NoError(t, err)
			require.Equal(t, test.want, string(data))
		})
	}
}

// TestReadBodyAllocatesDeclaredLengthOnce checks that a body with a declared
// length is read without growing a buffer: io.ReadAll allocates two to three
// times a large body.
func TestReadBodyAllocatesDeclaredLengthOnce(t *testing.T) {
	const size = 8 << 20
	body := strings.Repeat("x", size)

	allocated := func(declared int64) uint64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		data, err := readBody(io.NopCloser(strings.NewReader(body)), declared, 0)
		runtime.ReadMemStats(&after)
		require.NoError(t, err)
		require.Len(t, data, size)

		return after.TotalAlloc - before.TotalAlloc
	}

	require.Less(t, allocated(size), uint64(size+size/8), "declared length")
	require.Greater(t, allocated(-1), uint64(size+size/2), "unknown length, read by io.ReadAll")
}
