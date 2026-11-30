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

package api

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// IndexedFailure is the failure of one item of a submitted list.
type IndexedFailure struct {
	// Index is the index of the item in the submitted list, as the node sent it.
	// Decoding does not check it against the length of that list.
	Index int `json:"index"`
	// Message describes the failure.
	Message string `json:"message"`
}

// UnmarshalJSON implements json.Unmarshaler.  It accepts the index as a string
// as well as the spec's number, because Teku sends a string.  Either way the
// index must be whole once read as a float64 and fit an int, so 1.0 and 1e0
// decode as 1 while 1.5 fails the decode.  A message that is not a string is
// left empty rather than failing the decode.
func (f *IndexedFailure) UnmarshalJSON(input []byte) error {
	var data struct {
		Index   json.Number     `json:"index"`
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(input, &data); err != nil {
		return err
	}
	index, err := strconv.Atoi(data.Index.String())
	if err != nil {
		// The spec types the index as a number, so a whole float such as 1.0 is
		// valid.  Atoi runs first because a float loses precision above 2^53.
		number, floatErr := strconv.ParseFloat(data.Index.String(), 64)
		// -math.MinInt is exact as a float64, unlike math.MaxInt.
		if floatErr != nil || number != math.Trunc(number) || number < math.MinInt || number >= -math.MinInt {
			return fmt.Errorf("invalid index %s", data.Index)
		}
		index = int(number)
	}
	var message string
	_ = json.Unmarshal(data.Message, &message)

	f.Index = index
	f.Message = message

	return nil
}

// IndexedError is a node's report that some items of a submitted list failed,
// decoded from the beacon API IndexedErrorMessage.  The HTTP status code is on
// the accompanying *Error.
type IndexedError struct {
	Message  string           `json:"message"`
	Failures []IndexedFailure `json:"failures"`
	// Dropped counts the failures the node reported that Failures does not
	// hold.  When it is not zero, an item missing from Failures may also have
	// failed.
	Dropped int `json:"-"`
}

// UnmarshalJSON implements json.Unmarshaler.  It keeps every failure that
// decodes and counts the rest in Dropped, so one malformed failure does not
// discard the others.  A message that is not a string is left empty.  It fails
// if the input is not JSON, is a JSON value other than an object or null, or
// has failures that is neither an array nor null.
func (e *IndexedError) UnmarshalJSON(input []byte) error {
	var data struct {
		Message  json.RawMessage   `json:"message"`
		Failures []json.RawMessage `json:"failures"`
	}
	if err := json.Unmarshal(input, &data); err != nil {
		return err
	}

	var message string
	_ = json.Unmarshal(data.Message, &message)

	failures := make([]IndexedFailure, 0, len(data.Failures))
	for _, raw := range data.Failures {
		var failure IndexedFailure
		if json.Unmarshal(raw, &failure) == nil {
			failures = append(failures, failure)
		}
	}

	e.Message = message
	e.Failures = failures
	e.Dropped = len(data.Failures) - len(failures)

	return nil
}

func (e *IndexedError) Error() string {
	failures := make([]string, 0, len(e.Failures)+1)
	for _, failure := range e.Failures {
		failures = append(failures, fmt.Sprintf("index %d: %s", failure.Index, failure.Message))
	}

	if e.Dropped > 0 {
		failures = append(failures, fmt.Sprintf("%d dropped", e.Dropped))
	}

	return fmt.Sprintf("%s (%s)", e.Message, strings.Join(failures, "; "))
}
