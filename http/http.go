// Copyright © 2020 - 2026 Attestant Limited.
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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/attestantio/go-eth2-client/api"
	"github.com/attestantio/go-eth2-client/spec"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// defaultUserAgent is sent with requests if no other user agent has been supplied.
const defaultUserAgent = "go-eth2-client/0.30.4"

// post sends an HTTP post request and returns the body.
//
// The response body is not bounded, matching get().  An endpoint that wants a
// bound passes it through postWithResponseLimit, as EPBSProposal does.
func (s *Service) post(ctx context.Context,
	endpoint string,
	query string,
	opts *api.CommonOpts,
	body io.Reader,
	contentType ContentType,
	headers map[string]string,
) (
	*httpResponse,
	error,
) {
	return s.postWithResponseLimit(ctx, endpoint, query, opts, body, contentType, headers, responseLimit{})
}

// postWithResponseLimit sends an HTTP POST request and bounds its response body when requested.
func (s *Service) postWithResponseLimit(ctx context.Context,
	endpoint string,
	query string,
	opts *api.CommonOpts,
	body io.Reader,
	contentType ContentType,
	headers map[string]string,
	limit responseLimit,
) (
	*httpResponse,
	error,
) {
	ctx, span := otel.Tracer("attestantio.go-eth2-client.http").Start(ctx, "post")
	defer span.End()

	// #nosec G404
	log := s.log.With().Str("id", fmt.Sprintf("%02x", rand.Int31())).Str("address", s.address).Str("endpoint", endpoint).Logger()
	if e := log.Trace(); e.Enabled() {
		switch contentType {
		case ContentTypeJSON:
			bodyBytes, err := io.ReadAll(body)
			if err != nil {
				return nil, errors.New("failed to read request body")
			}

			body = bytes.NewReader(bodyBytes)

			e.RawJSON("body", bodyBytes).Msg("POST request")
		default:
			e.Str("content_type", contentType.String()).Msg("POST request")
		}
	}

	callURL := urlForCall(s.base, endpoint, query)
	log.Trace().Str("url", callURL.String()).Msg("URL to POST")
	span.SetAttributes(attribute.String("url", callURL.String()))

	timeout := s.timeout
	if opts.Timeout != 0 {
		timeout = opts.Timeout
	}

	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(opCtx, http.MethodPost, callURL.String(), body)
	if err != nil {
		return nil, errors.Join(errors.New("failed to create POST request"), err)
	}

	s.addExtraHeaders(req)
	req.Header.Set("Content-Type", contentType.MediaType())
	// POST defaults to JSON responses; endpoint headers may negotiate another encoding.
	req.Header.Set("Accept", "application/json")

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", defaultUserAgent)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			// We don't consider context canceled to be a potential connection issue, as the user canceled the context.
		case errors.Is(err, context.DeadlineExceeded):
			// We don't consider context deadline exceeded to be a potential connection issue, as the user selected the deadline.
		default:
			// We consider other errors to be potential connection issues.
			go s.CheckConnectionState(ctx)
		}

		span.SetStatus(codes.Error, err.Error())
		s.monitorPostComplete(ctx, callURL.Path, "failed")

		return nil, errors.Join(errors.New("failed to call POST endpoint"), err)
	}
	defer resp.Body.Close()

	log = log.With().Int("status_code", resp.StatusCode).Logger()

	res := &httpResponse{
		statusCode: resp.StatusCode,
	}
	populateHeaders(res, resp)

	res.body, err = readResponseBody(resp, limit)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			// We don't consider context canceled to be worth logging, as the user canceled the context.
		case errors.Is(err, context.DeadlineExceeded):
			// We don't consider context deadline exceeded to be worth logging, as the user selected the deadline.
		default:
			log.Warn().Err(err).Msg("Failed to read POST response")
		}

		span.SetStatus(codes.Error, err.Error())
		s.monitorPostComplete(ctx, callURL.Path, "failed")

		return nil, errors.Join(errors.New("failed to read POST response"), err)
	}

	if resp.StatusCode == http.StatusNoContent {
		// Nothing returned.  This is not considered an error.
		span.AddEvent("Received empty response")
		log.Trace().Msg("Endpoint returned no content")
		s.monitorPostComplete(ctx, callURL.Path, "succeeded")

		return res, nil
	}

	if err := populateContentType(res, resp); err != nil {
		// For now, assume that unknown type is JSON.
		log.Debug().Err(err).Msg("Failed to obtain content type; assuming JSON")

		res.contentType = ContentTypeJSON
	}

	span.AddEvent("Received response", trace.WithAttributes(
		attribute.Int("size", len(res.body)),
		attribute.String("content-type", res.contentType.String()),
	))

	if res.contentType == ContentTypeJSON {
		if e := log.Trace(); e.Enabled() {
			trimmedResponse := bytes.ReplaceAll(bytes.ReplaceAll(res.body, []byte{0x0a}, []byte{}), []byte{0x0d}, []byte{})
			e.RawJSON("body", trimmedResponse).Msg("POST response")
		}
	}

	statusFamily := statusCodeFamily(resp.StatusCode)
	if statusFamily != 2 {
		s.logBadStatus(ctx, "POST", res, log)

		span.SetStatus(codes.Error, fmt.Sprintf("Status code %d", resp.StatusCode))
		s.monitorPostComplete(ctx, callURL.Path, "failed")

		return nil, &api.Error{
			Method:     http.MethodPost,
			StatusCode: resp.StatusCode,
			Endpoint:   endpoint,
			Data:       res.body,
		}
	}

	s.monitorPostComplete(ctx, callURL.Path, "succeeded")

	return res, nil
}

func (*Service) logBadStatus(_ context.Context,
	method string,
	res *httpResponse,
	log zerolog.Logger,
) {
	if res.contentType == ContentTypeJSON {
		trimmedResponse := bytes.ReplaceAll(bytes.ReplaceAll(res.body, []byte{0x0a}, []byte{}), []byte{0x0d}, []byte{})
		if bytes.HasPrefix(res.body, []byte("{")) {
			log.Debug().Int("status_code", res.statusCode).RawJSON("response", trimmedResponse).Msg(method + " failed")
		} else {
			log.Debug().Int("status_code", res.statusCode).Str("response", string(trimmedResponse)).Msg(method + " failed")
		}
	} else {
		log.Debug().Int("status_code", res.statusCode).Msg(method + " failed")
	}
}

func (s *Service) addExtraHeaders(req *http.Request) {
	for k, v := range s.extraHeaders {
		req.Header.Add(k, v)
	}
}

// responseMetadata returns metadata related to responses.
type responseMetadata struct {
	Version spec.DataVersion `json:"version"`
}

type httpResponse struct {
	statusCode       int
	contentType      ContentType
	headers          map[string]string
	consensusVersion spec.DataVersion
	body             []byte
}

// responseLimit bounds a response body by its encoding.  A body labelled SSZ or
// JSON gets that encoding's limit, and zero leaves it unbounded.  A body with a
// missing, repeated or unrecognised Content-Type gets the smaller non-zero limit,
// so responseLimit{json: 4} bounds an unlabelled body but not one labelled SSZ.
// The node chooses the label, so it can always claim the larger of the two
// limits, or no limit if one encoding is left unbounded; each limit must
// therefore be one the process can survive.
type responseLimit struct {
	ssz  int
	json int
}

func readResponseBody(resp *http.Response, limits responseLimit) ([]byte, error) {
	contentType, _ := responseContentType(resp)

	var limit int
	switch contentType {
	case ContentTypeSSZ:
		limit = limits.ssz
	case ContentTypeJSON:
		limit = limits.json
	default:
		// Decoding treats an unknown type as JSON, but the body could be
		// either encoding, so bound memory by the smaller limit, ignoring an
		// encoding left unbounded.
		limit = min(limits.ssz, limits.json)
		if limit <= 0 {
			limit = max(limits.ssz, limits.json)
		}
	}
	if limit > 0 && resp.ContentLength > int64(limit) {
		return nil, fmt.Errorf("response body exceeds %d bytes", limit)
	}

	return readBody(resp.Body, resp.ContentLength, limit)
}

// maxPreallocation caps the buffer readBody allocates from a declared length
// before any of the body has arrived.  The node controls Content-Length, so
// an unbounded read must not allocate an arbitrary amount on its word alone.
// A longer body is still read, growing the buffer as it arrives.
const maxPreallocation = 1 << 30

// readBody reads r to EOF.  A positive limit fails the read once the body
// exceeds that many bytes.
//
// size is the declared length, or -1 if unknown.  When it is known, within
// limit and at most maxPreallocation, the body is read into one buffer of
// that size.  io.ReadAll instead grows its buffer as data arrives, which for
// a large body such as a beacon state allocates two to three times the body
// and briefly holds two copies.  A body longer than declared is still read
// in full, and a shorter one fails as io.ReadAll would on net/http.
func readBody(r io.Reader, size int64, limit int) ([]byte, error) {
	if limit > 0 {
		r = io.LimitReader(r, int64(limit)+1)
	}

	var data []byte
	var err error
	if size > 0 && size <= maxPreallocation && (limit <= 0 || size <= int64(limit)) {
		data, err = readDeclaredLength(r, size)
	} else {
		data, err = io.ReadAll(r)
	}
	if err != nil {
		return nil, err
	}
	if limit > 0 && len(data) > limit {
		return nil, fmt.Errorf("response body exceeds %d bytes", limit)
	}

	return data, nil
}

// readDeclaredLength reads r to EOF into a buffer of size bytes, the length
// the response declared.
func readDeclaredLength(r io.Reader, size int64) ([]byte, error) {
	buf := make([]byte, size)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	// net/http stops at the declared length, but other readers may not.
	rest, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if len(rest) > 0 {
		return slices.Concat(buf, rest), nil
	}

	return buf, nil
}

// get sends an HTTP get request and returns the response.
func (s *Service) get(ctx context.Context,
	endpoint string,
	query string,
	opts *api.CommonOpts,
	supportsSSZ bool,
) (
	*httpResponse,
	error,
) {
	return s.getWithResponseLimit(ctx, endpoint, query, opts, supportsSSZ, responseLimit{})
}

//nolint:revive
func (s *Service) getWithResponseLimit(ctx context.Context,
	endpoint string,
	query string,
	opts *api.CommonOpts,
	supportsSSZ bool,
	limit responseLimit,
) (
	*httpResponse,
	error,
) {
	ctx, span := otel.Tracer("attestantio.go-eth2-client.http").Start(ctx, "get")
	defer span.End()

	// #nosec G404
	log := s.log.With().Str("id", fmt.Sprintf("%02x", rand.Int31())).Str("address", s.address).Str("endpoint", endpoint).Logger()
	log.Trace().Msg("GET request")

	callURL := urlForCall(s.base, endpoint, query)
	log.Trace().Str("url", callURL.String()).Msg("URL to GET")
	span.SetAttributes(attribute.String("url", callURL.String()))

	timeout := s.timeout
	if opts.Timeout != 0 {
		timeout = opts.Timeout
	}

	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(opCtx, http.MethodGet, callURL.String(), nil)
	if err != nil {
		span.SetStatus(codes.Error, "Failed to create request")

		return nil, errors.Join(errors.New("failed to create GET request"), err)
	}

	s.addExtraHeaders(req)

	if s.enforceJSON || !supportsSSZ {
		// JSON only.
		req.Header.Set("Accept", "application/json")
	} else {
		// Prefer SSZ, JSON if not.
		req.Header.Set("Accept", "application/octet-stream;q=1,application/json;q=0.9")
	}

	resp, err := s.client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			// We don't consider context canceled to be a potential connection issue, as the user canceled the context.
		case errors.Is(err, context.DeadlineExceeded):
			// We don't consider context deadline exceeded to be a potential connection issue, as the user selected the deadline.
		case strings.HasSuffix(callURL.String(), "/node/syncing"):
			// Special case; if we have called the syncing endpoint and it failed then we don't check the connection status, as
			// that calls the syncing endpoint itself and so we find ourselves in an endless loop.
		default:
			// We consider other errors to be potential connection issues.
			go s.CheckConnectionState(ctx)
		}

		span.SetStatus(codes.Error, err.Error())
		s.monitorGetComplete(ctx, callURL.Path, "failed")

		return nil, errors.Join(errors.New("failed to call GET endpoint"), err)
	}
	defer resp.Body.Close()

	log = log.With().Int("status_code", resp.StatusCode).Logger()

	res := &httpResponse{
		statusCode: resp.StatusCode,
	}
	populateHeaders(res, resp)

	// Although it would be more efficient to keep the body as a Reader, that would
	// require the calling function to be aware that it needs to close the body
	// once it is done with it.  To avoid that complexity, we read here and store the
	// body as a byte array.
	res.body, err = readResponseBody(resp, limit)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			// We don't consider context canceled to be worth logging, as the user canceled the context.
		case errors.Is(err, context.DeadlineExceeded):
			// We don't consider context deadline exceeded to be worth logging, as the user selected the deadline.
		default:
			log.Warn().Err(err).Msg("Failed to read GET response")
		}

		span.SetStatus(codes.Error, err.Error())
		s.monitorGetComplete(ctx, callURL.Path, "failed")

		return nil, errors.Join(errors.New("failed to read GET response"), err)
	}

	if resp.StatusCode == http.StatusNoContent {
		// Nothing returned.  This is not considered an error.
		span.AddEvent("Received empty response")
		log.Trace().Msg("Endpoint returned no content")
		s.monitorGetComplete(ctx, callURL.Path, "succeeded")

		return res, nil
	}

	if err := populateContentType(res, resp); err != nil {
		// For now, assume that unknown type is JSON.
		log.Debug().Err(err).Msg("Failed to obtain content type; assuming JSON")

		res.contentType = ContentTypeJSON
	}

	span.AddEvent("Received response", trace.WithAttributes(
		attribute.Int("size", len(res.body)),
		attribute.String("content-type", res.contentType.String()),
	))

	statusFamily := statusCodeFamily(resp.StatusCode)
	if statusFamily != 2 {
		s.logBadStatus(ctx, "GET", res, log)

		span.SetStatus(codes.Error, fmt.Sprintf("Status code %d", resp.StatusCode))
		s.monitorGetComplete(ctx, callURL.Path, "failed")

		return nil, &api.Error{
			Method:     http.MethodGet,
			StatusCode: resp.StatusCode,
			Endpoint:   endpoint,
			Data:       res.body,
		}
	}

	if res.contentType == ContentTypeJSON {
		if e := log.Trace(); e.Enabled() {
			trimmedResponse := bytes.ReplaceAll(bytes.ReplaceAll(res.body, []byte{0x0a}, []byte{}), []byte{0x0d}, []byte{})
			e.RawJSON("body", trimmedResponse).Msg("GET response")
		}
	}

	if err := populateConsensusVersion(res, resp); err != nil {
		return nil, errors.Join(errors.New("failed to parse consensus version"), err)
	}

	s.monitorGetComplete(ctx, callURL.Path, "succeeded")

	return res, nil
}

func populateConsensusVersion(res *httpResponse, resp *http.Response) error {
	res.consensusVersion = spec.DataVersionUnknown

	respConsensusVersions, exists := resp.Header["Eth-Consensus-Version"]
	if !exists {
		// No consensus version supplied in response; obtain it from the body if possible.
		if res.contentType != ContentTypeJSON {
			// Not present here either.  Many responses do not provide this information, so assume
			// this is one of them.
			return nil
		}

		var metadata responseMetadata
		if err := json.Unmarshal(res.body, &metadata); err != nil {
			return errors.Join(errors.New("no consensus version header and failed to parse response"), err)
		}

		res.consensusVersion = metadata.Version

		return nil
	}

	if len(respConsensusVersions) != 1 {
		return fmt.Errorf("malformed consensus version (%d entries)", len(respConsensusVersions))
	}

	if err := res.consensusVersion.UnmarshalJSON(fmt.Appendf(nil, "%q", respConsensusVersions[0])); err != nil {
		return errors.Join(errors.New("failed to parse consensus version"), err)
	}

	return nil
}

func populateHeaders(res *httpResponse, resp *http.Response) {
	res.headers = make(map[string]string, len(resp.Header))
	for k, v := range resp.Header {
		res.headers[k] = strings.Join(v, ";")
	}
}

// errNoContentType is returned by responseContentType when the response has no Content-Type.
var errNoContentType = errors.New("no content type supplied in response")

// responseContentType returns the encoding a response declares.  A missing,
// repeated or unrecognised Content-Type returns ContentTypeUnknown and an error.
func responseContentType(resp *http.Response) (ContentType, error) {
	values, exists := resp.Header["Content-Type"]
	switch {
	case !exists:
		return ContentTypeUnknown, errNoContentType
	case len(values) == 1:
		return ParseFromMediaType(values[0])
	default:
		return ContentTypeUnknown, fmt.Errorf("malformed content type (%d entries)", len(values))
	}
}

func populateContentType(res *httpResponse, resp *http.Response) error {
	var err error

	res.contentType, err = responseContentType(resp)
	if errors.Is(err, errNoContentType) && len(res.body) == 0 {
		// There's no body to decode.  Some servers don't send a content type in this
		// situation, but it doesn't matter anyway; set it to JSON and return.
		res.contentType = ContentTypeJSON

		return nil
	}

	return err
}

func metadataFromHeaders(headers map[string]string) map[string]any {
	metadata := make(map[string]any)
	for k, v := range headers {
		metadata[k] = v
	}

	return metadata
}

// urlForCall patches together a URL for a call.
func urlForCall(base *url.URL,
	endpoint string,
	query string,
) *url.URL {
	callURL := *base

	callURL.Path += endpoint
	if callURL.RawQuery == "" {
		callURL.RawQuery = query
	} else if query != "" {
		callURL.RawQuery = fmt.Sprintf("%s&%s", callURL.RawQuery, query)
	}

	return &callURL
}

func statusCodeFamily(status int) int {
	return status / 100
}
