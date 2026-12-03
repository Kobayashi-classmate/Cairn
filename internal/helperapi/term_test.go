// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"errors"
	"testing"
)

// A terminal's unit runs for the time the panel gives it, within the
// margin and the longest a session can last plus the margin.
func TestTermOpenRequestRuntime(t *testing.T) {
	for runtime, ok := range map[int64]bool{0: false, -1: false, 3599: false, 3600: true, 46800: true, 608400: true, 608401: false} {
		err := TermOpenRequest{User: "alice", Cols: 80, Rows: 24, MaxRuntime: runtime}.Validate()
		var he *Error
		if (err == nil) != ok || (err != nil && (!errors.As(err, &he) || he.Params["field"] != "maxRuntime")) {
			t.Errorf("%d: %v", runtime, err)
		}
	}
}
