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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	client "github.com/attestantio/go-eth2-client"
	"github.com/attestantio/go-eth2-client/api"
	apiv1gloas "github.com/attestantio/go-eth2-client/api/v1/gloas"
	"github.com/attestantio/go-eth2-client/spec"
	"github.com/attestantio/go-eth2-client/spec/gloas"
	"github.com/attestantio/go-eth2-client/spec/phase0"
	dynssz "github.com/pk910/dynamic-ssz"
	"go.opentelemetry.io/otel"
)

// maxProposalValueDigits bounds the length of a reported value before it is
// parsed.  The total supply of ether is under 10^27 wei, so 40 digits leaves
// generous room for any real value while keeping a hostile one cheap to reject.
const maxProposalValueDigits = 40

// maxEPBSResponseSize bounds the SSZ bodies of the ePBS fetch endpoints, which
// pass it through epbsResponseLimit.  Those bodies are an execution payload envelope or a
// payload-attestation datum or pool, so 64MiB is orders of magnitude above any
// legitimate response while capping a hostile or runaway one.  Block production
// is the one ePBS endpoint whose response can be far larger, and it passes its
// own limit below rather than raising this one for everybody.
const maxEPBSResponseSize = 64 * 1024 * 1024

// maxEPBSJSONResponseSize covers the same responses as JSON, whose hex costs
// slightly over two bytes per SSZ byte.  Like the proposal pair below, it is a
// marginally tighter bound on the data than its SSZ counterpart.
const maxEPBSJSONResponseSize = 2 * maxEPBSResponseSize

// maxEPBSProposalResponseSize bounds a full SSZ payload-included block
// production response.  It is an allocation budget, not the protocol's static
// maximum: readResponseBody has to buffer a body without a declared length in
// full before it can reject it, so a limit derived from the pinned Gloas worst
// case -- 4096 128KiB blobs plus 33,554,432 KZG proofs, upwards of 2GiB -- is
// one the process cannot survive reaching, and admitting a body just under it
// is no better.  Every live preset proposes orders of magnitude below this.  A
// legitimate response refused here fails loudly with the limit in the message,
// so a future preset that genuinely outgrows it needs this raised deliberately;
// TestEPBSResponseLimits holds the ceiling it must respect.
const maxEPBSProposalResponseSize = 256 * 1024 * 1024

// maxEPBSProposalJSONResponseSize covers the same response as JSON, whose hex
// costs slightly over two bytes per SSZ byte.  It is therefore a marginally
// tighter bound on the payload than its SSZ counterpart rather than an equal
// one, which the headroom above makes immaterial.
const maxEPBSProposalJSONResponseSize = 512 * 1024 * 1024

var (
	epbsResponseLimit         = responseLimit{ssz: maxEPBSResponseSize, json: maxEPBSJSONResponseSize}
	epbsProposalResponseLimit = responseLimit{ssz: maxEPBSProposalResponseSize, json: maxEPBSProposalJSONResponseSize}
)

// EPBSProposal fetches a potential ePBS beacon block for signing.
func (s *Service) EPBSProposal(ctx context.Context,
	opts *api.EPBSProposalOpts,
) (
	*api.Response[*api.VersionedEPBSProposal],
	error,
) {
	ctx, span := otel.Tracer("attestantio.go-eth2-client.http").Start(ctx, "EPBSProposal")
	defer span.End()

	if err := s.assertIsSynced(ctx); err != nil {
		return nil, err
	}

	query, err := epbsProposalQuery(opts)
	if err != nil {
		return nil, err
	}

	if err := validateBuilderConfig(opts.BuilderConfig, opts.Slot); err != nil {
		return nil, err
	}

	body, contentType, err := s.marshalRequestBody(ctx, opts.BuilderConfig)
	if err != nil {
		return nil, err
	}

	endpoint := fmt.Sprintf("/eth/v4/validator/blocks/%d", opts.Slot)
	headers := map[string]string{
		"Accept":                contentType.MediaType(),
		"Eth-Consensus-Version": spec.DataVersionGloas.String(),
	}

	httpResponse, err := s.postWithResponseLimit(
		ctx,
		endpoint,
		query,
		&opts.Common,
		bytes.NewReader(body),
		contentType,
		headers,
		epbsProposalResponseLimit,
	)
	if err != nil {
		return nil, errors.Join(errors.New("failed to request epbs beacon block proposal"), err)
	}
	if err := populateConsensusVersionFromHeaders(httpResponse); err != nil {
		return nil, err
	}

	response, err := s.epbsProposalFromResponse(ctx, httpResponse)
	if err != nil {
		return nil, err
	}

	if err := s.assertEPBSProposalMatchesRequest(response.Data, opts); err != nil {
		return nil, err
	}
	builderURL := headerValue(httpResponse.headers, "Eth-Builder-Url")
	selfBuildIndex, err := s.builderIndexSelfBuild(ctx)
	if err != nil {
		return nil, err
	}
	if err := validateEPBSProposalExecutionValue(
		response.Data, opts.BuilderConfig, builderURL, selfBuildIndex, response.Metadata,
	); err != nil {
		return nil, err
	}

	return response, nil
}

// assertEPBSProposalMatchesRequest checks the returned proposal matches the request.
func (s *Service) assertEPBSProposalMatchesRequest(proposal *api.VersionedEPBSProposal,
	opts *api.EPBSProposalOpts,
) error {
	blockSlot, err := proposal.Slot()
	if err != nil {
		return err
	}

	if blockSlot != opts.Slot {
		return errors.Join(
			fmt.Errorf("epbs beacon block proposal for slot %d; expected %d", blockSlot, opts.Slot),
			client.ErrInconsistentResult,
		)
	}

	// A node must not include a payload that was not requested.
	if proposal.ExecutionPayloadIncluded && !*opts.IncludePayload {
		return errors.Join(
			fmt.Errorf("epbs beacon block proposal has execution payload included %t; expected %t",
				proposal.ExecutionPayloadIncluded, *opts.IncludePayload),
			client.ErrInconsistentResult,
		)
	}

	// Only check the RANDAO reveal if we are not connected to DVT middleware,
	// as the returned values will be decided by the middleware.
	if s.connectedToDVTMiddleware {
		return nil
	}

	blockRandaoReveal, err := proposal.RandaoReveal()
	if err != nil {
		return err
	}

	if !bytes.Equal(blockRandaoReveal[:], opts.RandaoReveal[:]) {
		return errors.Join(
			fmt.Errorf("epbs beacon block proposal has RANDAO reveal %#x; expected %#x",
				blockRandaoReveal[:], opts.RandaoReveal[:]),
			client.ErrInconsistentResult,
		)
	}

	return nil
}

// staticBuilderIndexSelfBuild is the mainnet value of the BUILDER_INDEX_SELF_BUILD
// spec constant, the bid builder index that marks a proposer self-build.  It is
// a configurable spec value rather than a fixed sentinel, so a custom preset can
// move it; builderIndexSelfBuild reads it from the node in that case.  The value
// itself is defined once, in the spec package.
const staticBuilderIndexSelfBuild = gloas.BuilderIndexSelfBuild

// builderIndexSelfBuild returns the builder index that marks a self-built bid.
func (s *Service) builderIndexSelfBuild(ctx context.Context) (gloas.BuilderIndex, error) {
	if !s.customSpecSupport {
		return staticBuilderIndexSelfBuild, nil
	}

	response, err := s.Spec(ctx, &api.SpecOpts{})
	if err != nil {
		return 0, err
	}

	// BUILDER_INDEX_SELF_BUILD arrived with Gloas, so a node on an earlier
	// release does not serve it.  Absence is not an error: fall back to the
	// mainnet value, which is what such a node is using anyway.
	raw, exists := response.Data["BUILDER_INDEX_SELF_BUILD"]
	if !exists {
		return staticBuilderIndexSelfBuild, nil
	}
	value, isCorrectType := raw.(uint64)
	if !isCorrectType {
		return 0, ErrIncorrectType
	}

	return gloas.BuilderIndex(value), nil
}

// validateEPBSProposalExecutionValue checks the bid a proposal commits to against
// the policy that was requested, and checks the execution value the node reported
// against the bid that is signed in the block.
//
// Every bid except a self-build is checked against a minimum, so neither the
// Eth-Builder-Url header nor the execution payment can switch the check off.  A
// bid whose URL names entries is held to each of their minimums and caps; any
// other bid is held to the config-wide minimum, with its payment counted up to
// the largest cap in the config.  Counting at that cap means an unattributed
// payment can lift a bid over the floor although no configured cap is known to
// cover its builder.  The bid carries a builder index rather than a public key,
// so an entry's builder_pubkeys cannot be checked here.
//
// The node chooses Eth-Builder-Url, so it chooses which entries' minimums apply.
// beacon-APIs applies the top-level min_bid to p2p bids and an entry's min_bid
// to the bid its own request returns, and an entry's may sit below the top-level
// one.  A node that labels a p2p bid with the URL of one such entry holds the bid
// to that entry's lower minimum.
//
// Except for a self-build's, a reported value that cannot be checked against the
// signed bid is cleared --
// from the typed field and from the response metadata alike -- so a caller
// ranking proposals never treats an unverified number as a verified one.
func validateEPBSProposalExecutionValue(proposal *api.VersionedEPBSProposal,
	config *gloas.BuilderConfig,
	builderURL string,
	selfBuildIndex gloas.BuilderIndex,
	metadata map[string]any,
) error {
	bid, err := proposal.ExecutionPayloadBid()
	if err != nil {
		return errors.Join(err, client.ErrInconsistentResult)
	}

	// The bid checks below run whether or not the node sent a value header.
	// They are statements about the block, and the header is the node's to
	// omit, so gating them on it would let a node skip them by leaving it out.
	if bid.BuilderIndex == selfBuildIndex {
		if bid.Value != 0 {
			return errors.Join(errors.New("self-built execution payload bid has non-zero value"), client.ErrInconsistentResult)
		}

		// A self-build's bid commits to no value, so nothing in the block can
		// confirm or contradict the reported one, and that figure is the only
		// signal of what the block is worth.  It is kept unchecked: clearing it
		// would rank every self-built proposal at its consensus value alone.
		return nil
	}

	// The bid has to clear every policy.  With no entry to attribute the bid
	// to, that is the config-wide floor with the most permissive cap the config
	// allows.  Entries sharing the returned URL each apply in full, so one
	// entry's floor is never paired with another's cap.
	//
	// The reported value is checkable against the bid when the URL names
	// exactly one entry, whose cap valuePaymentCap holds, or when there is no
	// execution payment and so no cap to resolve.
	policies := []bidPolicy{{minBid: config.MinBid, maxPayment: maxConfiguredExecutionPayment(config)}}
	checkable := bid.ExecutionPayment == 0
	valuePaymentCap := phase0.Gwei(0)
	if builderURL != "" {
		// The header is the node's to choose, so a URL that names no entry
		// leaves the bid on the config-wide policy rather than unchecked.
		if entries := builderEntriesForURL(config, builderURL); len(entries) > 0 {
			policies = make([]bidPolicy, 0, len(entries))
			for _, entry := range entries {
				policies = append(policies, bidPolicy{minBid: entry.MinBid, maxPayment: entry.MaxExecutionPayment})
			}
			if len(entries) == 1 {
				checkable = true
				valuePaymentCap = entries[0].MaxExecutionPayment
			}
		}
	}

	value := new(big.Int).SetUint64(uint64(bid.Value))
	for _, policy := range policies {
		payment := min(bid.ExecutionPayment, policy.maxPayment)
		total := new(big.Int).Add(value, new(big.Int).SetUint64(uint64(payment)))
		if total.Cmp(new(big.Int).SetUint64(uint64(policy.minBid))) < 0 {
			return errors.Join(errors.New("execution payload bid below minimum"), client.ErrInconsistentResult)
		}
	}

	if !checkable {
		clearExecutionValue(proposal, metadata)

		return nil
	}

	// beacon-APIs calls the reported value "the total value of the builder bid"
	// without saying whether the execution payment is part of that total.
	// Prysm reports the bid value alone; the wording equally admits value plus
	// the payment the proposer actually collects.  Both ends of that bracket
	// are bound to the signed bid, so a value inside it is accepted rather than
	// failing the proposal over a reading of an ambiguous sentence.
	payment := min(bid.ExecutionPayment, valuePaymentCap)
	gwei := big.NewInt(1_000_000_000)
	low := new(big.Int).Mul(value, gwei)
	high := new(big.Int).Add(value, new(big.Int).SetUint64(uint64(payment)))
	high.Mul(high, gwei)
	mismatch := errors.Join(errors.New("execution payload value does not match bid"), client.ErrInconsistentResult)
	outsideBid := func(reported *big.Int) bool {
		return reported.Cmp(low) < 0 || reported.Cmp(high) > 0
	}
	if proposal.ExecutionValue != nil && outsideBid(proposal.ExecutionValue) {
		return mismatch
	}

	// The node may send the value as a header, a JSON body key, or both, and
	// Metadata passes every copy on, so each copy it sends is held to the range
	// on its own.  Either may be absent.  Checking only one would let a node
	// hand callers an out-of-range figure through the other.
	for key, raw := range metadata {
		if !isExecutionValueKey(key) {
			continue
		}
		text, isString := raw.(string)
		if !isString {
			return errors.Join(fmt.Errorf("%s is not a string", key), client.ErrInconsistentResult)
		}
		reported, err := parseProposalValue(key, text)
		if err != nil {
			return errors.Join(err, client.ErrInconsistentResult)
		}
		if outsideBid(reported) {
			return mismatch
		}
	}

	return nil
}

// bidPolicy is a floor a bid has to clear and the cap its execution payment
// counts up to.
type bidPolicy struct {
	minBid     phase0.Gwei
	maxPayment phase0.Gwei
}

// clearExecutionValue withholds an execution value that could not be checked
// against the signed bid.  The response metadata holds every response header and,
// for JSON, every top-level body key, so dropping the typed field alone would leave
// the same unverified number reachable through Metadata with nothing marking it
// unchecked.
func clearExecutionValue(proposal *api.VersionedEPBSProposal, metadata map[string]any) {
	proposal.ExecutionValue = nil

	for key := range metadata {
		if isExecutionValueKey(key) {
			delete(metadata, key)
		}
	}
}

// isExecutionValueKey reports whether a Metadata key holds a copy of the
// reported execution value: the header or the JSON body key, in any case.
// Metadata merges both, so a body key can carry either name.
func isExecutionValueKey(key string) bool {
	return strings.EqualFold(key, "Eth-Execution-Payload-Value") || strings.EqualFold(key, "execution_payload_value")
}

// maxConfiguredExecutionPayment returns the largest execution payment any entry
// in the config permits, which is an upper bound on what the proposer can collect
// from a bid that cannot be attributed to one of them.  It is 0 when no builders
// are configured, since then no payment is permitted at all.
func maxConfiguredExecutionPayment(config *gloas.BuilderConfig) phase0.Gwei {
	maximum := phase0.Gwei(0)
	for _, entry := range config.Builders {
		if entry != nil && entry.MaxExecutionPayment > maximum {
			maximum = entry.MaxExecutionPayment
		}
	}

	return maximum
}

// builderEntriesForURL returns the entries the returned Eth-Builder-Url names:
// those whose URL matches it exactly or once both are normalised, because
// Lighthouse returns the URL re-serialised from a parsed form and so returns
// the same string for entries that differ only in that form.
func builderEntriesForURL(config *gloas.BuilderConfig, builderURL string) []*gloas.BuilderEntry {
	normalized, valid := normalizedBuilderURL(builderURL)

	var entries []*gloas.BuilderEntry
	for _, entry := range config.Builders {
		if entry == nil {
			continue
		}
		entryURL := string(entry.URL)
		if entryURL == builderURL {
			entries = append(entries, entry)

			continue
		}
		if candidate, isValid := normalizedBuilderURL(entryURL); valid && isValid && candidate == normalized {
			entries = append(entries, entry)
		}
	}

	return entries
}

// normalizedBuilderURL lowercases the scheme and host, drops the scheme's
// default port and writes an empty path as a slash, which is the form
// Lighthouse returns.  Path, query, fragment and userinfo are compared as they
// are, except that Go's serialiser drops an empty fragment.
func normalizedBuilderURL(builderURL string) (string, bool) {
	parsed, err := url.Parse(builderURL)
	if err != nil || parsed.Host == "" {
		return "", false
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Host = strings.TrimSuffix(parsed.Host, map[string]string{"http": ":80", "https": ":443"}[parsed.Scheme])
	if parsed.Path == "" {
		parsed.Path = "/"
	}

	return parsed.String(), true
}

func headerValue(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}

	return ""
}

// epbsProposalQuery validates the options and builds the endpoint's query
// string.  Both required parameters are checked here, before anything reaches
// the network.
func epbsProposalQuery(opts *api.EPBSProposalOpts) (string, error) {
	if opts == nil {
		return "", client.ErrNoOptions
	}

	if opts.Slot == 0 {
		return "", errors.Join(errors.New("no slot specified"), client.ErrInvalidOptions)
	}

	// The spec marks include_payload required with no default, and the two
	// modes are not interchangeable: false constrains the block to being
	// published through the node that produced it.  There is no safe value to
	// assume, so an unset one is refused.
	if opts.IncludePayload == nil {
		return "", errors.Join(errors.New("no payload inclusion specified"), client.ErrInvalidOptions)
	}

	query := fmt.Sprintf("randao_reveal=%#x&graffiti=%#x&include_payload=%t",
		opts.RandaoReveal, opts.Graffiti, *opts.IncludePayload)

	if opts.SkipRandaoVerification {
		if !opts.RandaoReveal.IsInfinity() {
			return "", errors.Join(
				errors.New("randao reveal must be point at infinity if skip randao verification is set"),
				client.ErrInvalidOptions,
			)
		}

		query += "&skip_randao_verification"
	}

	return query, nil
}

func validateBuilderConfig(config *gloas.BuilderConfig, slot phase0.Slot) error {
	if config == nil {
		return errors.Join(errors.New("no builder config supplied"), client.ErrInvalidOptions)
	}
	// An empty builders list is a legitimate request -- it solicits no builder
	// bids, leaving only p2p ones -- so only the endpoint's maximum is enforced
	// here.  A nil slice says the same thing as an empty one and encodes
	// identically in both JSON and SSZ, so it is accepted too.
	if len(config.Builders) > gloas.MaxBuilderEntries {
		return errors.Join(errors.New("too many builders supplied"), client.ErrInvalidOptions)
	}

	for i, builder := range config.Builders {
		if builder == nil {
			return errors.Join(fmt.Errorf("builder %d missing", i), client.ErrInvalidOptions)
		}
		if err := validateBuilderURLAndAuth(builder.URL, builder.Auth); err != nil {
			return errors.Join(fmt.Errorf("builder %d %w", i, err), client.ErrInvalidOptions)
		}
		auth := builder.Auth
		// The authorization slot is verified by the builder rather than by the
		// beacon node, so a stale one is not rejected anywhere on the request
		// path: the node forwards it, the builder declines to bid, and the
		// proposal succeeds on a p2p or local build with no error raised.
		// Refusing it here is the only point at which the caller learns.
		if auth.Message.Slot != slot {
			return errors.Join(
				fmt.Errorf("builder %d has authorization for slot %d, not %d", i, auth.Message.Slot, slot),
				client.ErrInvalidOptions,
			)
		}
		if len(builder.BuilderPubkeys) > 64 {
			return errors.Join(fmt.Errorf("builder %d has too many public keys", i), client.ErrInvalidOptions)
		}
		// beacon-APIs lets entries share a url, but not both a url and auth data.
		// It gives no URL equivalence for this rule, so URLs are compared as
		// supplied; a builder bid whose URL normalises to both applies both.
		for j, earlier := range config.Builders[:i] {
			if bytes.Equal(earlier.URL, builder.URL) && bytes.Equal(earlier.Auth.Message.Data, auth.Message.Data) {
				return errors.Join(
					fmt.Errorf("builder %d has the same URL and authorization data as builder %d", i, j),
					client.ErrInvalidOptions,
				)
			}
		}
	}

	return nil
}

// validateBuilderURLAndAuth checks the URL and authorization shared by builder
// config and builder preferences entries, so a nil error means auth and
// auth.Message are set.  The caller names the entry and adds
// client.ErrInvalidOptions.
func validateBuilderURLAndAuth(url []byte, auth *gloas.SignedBuilderRequestAuth) error {
	if len(url) == 0 || len(url) > gloas.MaxBuilderURLSize {
		return fmt.Errorf("URL length %d is invalid", len(url))
	}
	// JSON encoding would replace invalid bytes, so JSON and SSZ would send
	// different URLs.
	if !utf8.Valid(url) {
		return errors.New("URL is not valid UTF-8")
	}
	// SSZ marshaling substitutes zero values for nil, which would submit an
	// unsigned authorization.
	if auth == nil || auth.Message == nil {
		return errors.New("has no authorization")
	}
	if len(auth.Message.Data) == 0 || len(auth.Message.Data) > gloas.MaxBuilderAuthDataSize {
		return fmt.Errorf("authorization data length %d is invalid", len(auth.Message.Data))
	}

	return nil
}

func populateConsensusVersionFromHeaders(res *httpResponse) error {
	for key, value := range res.headers {
		if !strings.EqualFold(key, "Eth-Consensus-Version") {
			continue
		}

		if err := res.consensusVersion.UnmarshalJSON(fmt.Appendf(nil, "%q", value)); err != nil {
			return errors.Join(errors.New("failed to parse consensus version"), err)
		}

		return nil
	}

	return errors.New("no Eth-Consensus-Version header in epbs proposal response")
}

// epbsProposalFromResponse decodes a fetched ePBS block-production response.
// It is separate from the fetch so that the paths a live node will not produce
// on demand remain testable without one.
func (s *Service) epbsProposalFromResponse(ctx context.Context,
	res *httpResponse,
) (
	*api.Response[*api.VersionedEPBSProposal],
	error,
) {
	if res.consensusVersion != spec.DataVersionGloas {
		return nil, fmt.Errorf("epbs proposal not available for version %s", res.consensusVersion)
	}

	proposal := &api.VersionedEPBSProposal{
		Version: res.consensusVersion,
	}
	metadata := metadataFromHeaders(res.headers)

	if err := populateEPBSProposalValuesFromHeaders(proposal, res.headers); err != nil {
		return nil, err
	}

	// Custom presets require a request-scoped codec.  The same codec that
	// decodes the proposal has to compute its body root below: the generated
	// HashTreeRoot methods inline mainnet preset sizes and are wrong on any
	// other preset, and that applies just as much to a JSON-decoded proposal
	// as to an SSZ-decoded one.
	ds, err := s.dynSSZForRequest(ctx)
	if err != nil {
		return nil, err
	}

	switch res.contentType {
	case ContentTypeSSZ:
		included, err := epbsPayloadIncludedFromHeaders(res.headers)
		if err != nil {
			return nil, err
		}

		proposal.ExecutionPayloadIncluded = included

		if included {
			proposal.GloasContents = &apiv1gloas.BlockContents{}
			err = ds.UnmarshalSSZ(proposal.GloasContents, res.body)
		} else {
			proposal.Gloas = &gloas.BeaconBlock{}
			err = ds.UnmarshalSSZ(proposal.Gloas, res.body)
		}

		if err != nil {
			return nil, errors.Join(
				fmt.Errorf("failed to decode %s SSZ epbs proposal", res.consensusVersion),
				err,
			)
		}
	case ContentTypeJSON:
		jsonMetadata, err := decodeEPBSProposalJSON(res.body, proposal)
		if err != nil {
			return nil, errors.Join(
				fmt.Errorf("failed to decode %s JSON epbs proposal", res.consensusVersion),
				err,
			)
		}

		maps.Copy(metadata, jsonMetadata)
	default:
		return nil, fmt.Errorf("unhandled content type %v", res.contentType)
	}

	// Neither an absent data key nor an explicit null leaves a proposal behind.
	// Returning success here would hand back a value whose every accessor
	// errors, discovered only by whichever the caller reaches first.
	if proposal.IsEmpty() {
		return nil, fmt.Errorf("no %s epbs proposal in response", res.consensusVersion)
	}

	block := proposal.Gloas
	if proposal.ExecutionPayloadIncluded && proposal.GloasContents != nil {
		block = proposal.GloasContents.Block
	}

	if block == nil || block.Body == nil {
		return nil, fmt.Errorf("no %s beacon block body in response", res.consensusVersion)
	}
	if block.Body.SignedExecutionPayloadBid == nil || block.Body.SignedExecutionPayloadBid.Message == nil {
		return nil, errors.Join(errors.New("no execution payload bid in epbs proposal response"), client.ErrInconsistentResult)
	}

	builderIndex := block.Body.SignedExecutionPayloadBid.Message.BuilderIndex
	proposal.BuilderIndex = &builderIndex

	// This is the one place BeaconBlockBodyRoot is set: ds is the codec that
	// decoded the block above, so this is the only spec-aware root available.
	// Every downstream consumer -- BodyRoot(), Root() and the guard below --
	// relies on this being correct rather than falling back to the generated,
	// mainnet-baked Body.HashTreeRoot().
	bodyRootRaw, err := ds.HashTreeRoot(block.Body)
	if err != nil {
		return nil, errors.Join(errors.New("failed to compute epbs proposal body root"), err)
	}

	bodyRoot := phase0.Root(bodyRootRaw)
	proposal.BeaconBlockBodyRoot = &bodyRoot

	if proposal.ExecutionPayloadIncluded {
		if err := assertIncludedEPBSProposalEnvelopeMatchesBlock(proposal, ds); err != nil {
			return nil, err
		}
	}

	return &api.Response[*api.VersionedEPBSProposal]{
		Data:     proposal,
		Metadata: metadata,
	}, nil
}

// populateEPBSProposalValuesFromHeaders reads the value components from response headers.
func populateEPBSProposalValuesFromHeaders(proposal *api.VersionedEPBSProposal,
	headers map[string]string,
) error {
	for k, v := range headers {
		var target **big.Int

		switch {
		case strings.EqualFold(k, "Eth-Consensus-Block-Value"):
			target = &proposal.ConsensusValue
		case strings.EqualFold(k, "Eth-Execution-Payload-Value"):
			target = &proposal.ExecutionValue
		default:
			continue
		}

		value, err := parseProposalValue("proposal header "+k, v)
		if err != nil {
			return err
		}

		*target = value
	}

	return nil
}

// parseProposalValue parses a value in wei that the node reported, named by
// name in any error.
func parseProposalValue(name string, v string) (*big.Int, error) {
	// Bound the input before parsing it.  big.Int.SetString is quadratic in the
	// length of its input, and the node chooses that length: a multi-megabyte
	// value can take minutes to parse, and it is parsed after the request's own
	// deadline has been released, so no caller timeout interrupts it.  A block's
	// worth of wei needs 30 digits at the very most, well inside this.
	if len(v) > maxProposalValueDigits {
		return nil, fmt.Errorf("%s is %d characters long; more than the %d a value can need",
			name, len(v), maxProposalValueDigits)
	}

	value, isValid := new(big.Int).SetString(v, 10)
	if !isValid {
		return nil, fmt.Errorf("%s %s not a valid integer", name, v)
	}

	if value.Sign() < 0 {
		return nil, fmt.Errorf("%s %s is negative", name, v)
	}

	return value, nil
}

// epbsPayloadIncludedFromHeaders reads the payload-inclusion flag from the
// Eth-Execution-Payload-Included response header, which is the only place it
// appears when the body is SSZ.  A missing or malformed value is an error
// rather than a default: it selects which container the body holds, so guessing
// would decode block contents as a bare block and discard the envelope, blobs
// and proofs the caller needs to publish.
func epbsPayloadIncludedFromHeaders(headers map[string]string) (bool, error) {
	for k, v := range headers {
		if !strings.EqualFold(k, "Eth-Execution-Payload-Included") {
			continue
		}

		included, err := strconv.ParseBool(v)
		if err != nil {
			// Report the header's name but not its value.  Its length is the
			// node's to choose, so echoing it puts however many megabytes the
			// node felt like sending into an error string and then into a log.
			return false, errors.New("proposal header Eth-Execution-Payload-Included is not a valid boolean")
		}

		return included, nil
	}

	return false, errors.New("no Eth-Execution-Payload-Included header in epbs proposal response")
}

// decodeEPBSProposalJSON reads the payload-inclusion flag from a JSON response
// body and decodes the data into the container it selects.  The flag selects
// which of the two containers the data field carries, so it has to be read
// before the data itself can be decoded.
func decodeEPBSProposalJSON(body []byte, proposal *api.VersionedEPBSProposal) (map[string]any, error) {
	response := make(map[string]json.RawMessage)
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, errors.Join(errors.New("failed to parse epbs proposal response"), err)
	}

	raw, exists := response["execution_payload_included"]
	if !exists {
		return nil, errors.New("no execution_payload_included in epbs proposal response")
	}
	var included *bool
	if err := json.Unmarshal(raw, &included); err != nil {
		return nil, errors.Join(errors.New("failed to unmarshal execution_payload_included"), err)
	}
	if included == nil {
		return nil, errors.New("execution_payload_included cannot be null")
	}
	proposal.ExecutionPayloadIncluded = *included

	data, exists := response["data"]
	if !exists || string(data) == "null" {
		return nil, fmt.Errorf("no %s epbs proposal in response", proposal.Version)
	}
	if proposal.ExecutionPayloadIncluded {
		proposal.GloasContents = new(apiv1gloas.BlockContents)
		if err := json.Unmarshal(data, proposal.GloasContents); err != nil {
			return nil, errors.Join(errors.New("failed to unmarshal data"), err)
		}
	} else {
		proposal.Gloas = new(gloas.BeaconBlock)
		if err := json.Unmarshal(data, proposal.Gloas); err != nil {
			return nil, errors.Join(errors.New("failed to unmarshal data"), err)
		}
	}

	metadata := make(map[string]any, len(response))
	for key, raw := range response {
		if key == "data" {
			continue
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, errors.Join(fmt.Errorf("failed to unmarshal metadata %s", key), err)
		}
		metadata[key] = value
	}

	return metadata, nil
}

// assertIncludedEPBSProposalEnvelopeMatchesBlock checks that the execution
// payload envelope that travelled with a proposal is for the block it
// travelled with.  It uses proposal.Root() rather than
// proposal.GloasContents.Block.HashTreeRoot(): the latter is the generated,
// mainnet-baked hasher this package's body-root fix exists to avoid, so
// calling it here would let the exact bug back in through the guard meant to
// catch it.  Root() shares its computation with every other consumer of the
// block root, so the guard and a proposer's signature cannot disagree.
func assertIncludedEPBSProposalEnvelopeMatchesBlock(proposal *api.VersionedEPBSProposal, ds *dynssz.DynSsz) error {
	contents := proposal.GloasContents
	if contents == nil || contents.Block == nil || contents.ExecutionPayloadEnvelope == nil {
		return errors.New("no block contents in epbs proposal response")
	}

	blockRoot, err := proposal.Root()
	if err != nil {
		return errors.Join(errors.New("failed to hash epbs proposal block"), err)
	}
	if contents.ExecutionPayloadEnvelope.BeaconBlockRoot != blockRoot {
		return errors.Join(errors.New("execution payload envelope is for a different block"), client.ErrInconsistentResult)
	}
	envelope := contents.ExecutionPayloadEnvelope
	bid := contents.Block.Body.SignedExecutionPayloadBid.Message
	if envelope.BuilderIndex != bid.BuilderIndex {
		return errors.Join(errors.New("execution payload envelope builder index does not match bid"), client.ErrInconsistentResult)
	}
	if envelope.Payload == nil || envelope.Payload.BlockHash != bid.BlockHash {
		return errors.Join(errors.New("execution payload block hash does not match bid"), client.ErrInconsistentResult)
	}
	if envelope.ParentBeaconBlockRoot != bid.ParentBlockRoot {
		return errors.Join(errors.New("execution payload envelope parent root does not match bid"), client.ErrInconsistentResult)
	}
	if contents.ExecutionPayloadEnvelope.ExecutionRequests == nil {
		return errors.Join(errors.New("execution payload envelope has no execution requests"), client.ErrInconsistentResult)
	}
	executionRequestsRoot, err := ds.HashTreeRoot(contents.ExecutionPayloadEnvelope.ExecutionRequests)
	if err != nil {
		return errors.Join(errors.New("failed to hash execution payload envelope requests"), err)
	}
	if phase0.Root(executionRequestsRoot) != contents.Block.Body.SignedExecutionPayloadBid.Message.ExecutionRequestsRoot {
		return errors.Join(errors.New("execution payload envelope requests do not match bid"), client.ErrInconsistentResult)
	}

	return nil
}
