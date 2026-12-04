// SPDX-License-Identifier: AGPL-3.0-only

package core

import (
	"log/slog"
	"net/http"

	"github.com/Kobayashi-classmate/Cairn/internal/api"
	"github.com/Kobayashi-classmate/Cairn/internal/entry"
)

// Chain is cairn-web's handler around next (the API and the web UI), the
// one cmd/cairn-web serves and the tests use, so that the order cannot
// differ between them. From the outside in:
//
//   - the client resolver (Settings.Clients): every request's client is
//     found first, under the trusted-proxy settings, so that the gate's
//     Basic Auth and token checks, and everything behind them, see the
//     client behind a trusted proxy. It writes nothing to the answer and
//     logs nothing, and only parses, so it neither changes the gate's
//     answers to requests that did not come through the entry nor needs
//     a recovery of its own;
//   - api.Recover: a panic in the panel's handlers becomes a logged 500;
//     the gate recovers from its own panics while it decides, with the
//     unentered answer (see entry.Gate.Handler);
//   - the entry gate: an answer to a request that did not come through
//     the entry has nothing of the panel's; the gate puts the panel's
//     security headers on the others itself (entry.Gate.SetHeaders).
func Chain(clients *api.ClientResolver, gate *entry.Gate, log *slog.Logger, next http.Handler) http.Handler {
	return clients.Handler(api.Recover(log, gate.Handler(next)))
}
