// SPDX-License-Identifier: AGPL-3.0-only

package helperapi

import (
	"encoding/json"
	"regexp"

	"github.com/Kobayashi-classmate/Cairn/internal/sources"
)

// Operations are long-running privileged actions (installing packages,
// refreshing package indexes, ...). Starting one returns an OpRef at once;
// the helper runs it in the background, keeps its state and log on disk, and
// the caller follows it with ActionOpGet. Only actions registered as
// operations in the helper's fixed table can be started; there is no generic
// "run this" operation.
const (
	ActionOpGet    = "op.get"
	ActionOpCancel = "op.cancel"
)

// Operation states. An operation that was queued or running when the helper
// stopped is marked interrupted when it starts again.
const (
	OpQueued      = "queued"
	OpRunning     = "running"
	OpSucceeded   = "succeeded"
	OpFailed      = "failed"
	OpCanceled    = "canceled"
	OpInterrupted = "interrupted"
)

// Operation error codes.
const (
	CodeOpNotFound      = "op.not_found"
	CodeOpNotCancelable = "op.not_cancelable"
	CodeOpInterrupted   = "op.interrupted"
	CodeOpCanceled      = "op.canceled"
	CodeOpFailed        = "op.failed"
)

// OpDone reports whether state is final.
func OpDone(state string) bool {
	switch state {
	case OpSucceeded, OpFailed, OpCanceled, OpInterrupted:
		return true
	}
	return false
}

// OpRef identifies a started operation.
type OpRef struct {
	ID string `json:"id"`
}

// Op is the state of an operation.
type Op struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"` // the action that started it
	State      string `json:"state"`
	CreatedAt  int64  `json:"createdAt"`
	StartedAt  int64  `json:"startedAt,omitempty"`
	FinishedAt int64  `json:"finishedAt,omitempty"`
	// WaitingFor names the locks a queued operation is waiting for.
	WaitingFor []string `json:"waitingFor,omitempty"`
	// Cancelable tells whether op.cancel would currently be accepted.
	Cancelable bool `json:"cancelable"`
	// Error is set for failed, canceled and interrupted operations.
	Error *Error `json:"error,omitempty"`
	// Result is the operation's typed result, when it has one.
	Result json.RawMessage `json:"result,omitempty"`
	// Caller who started it (audit).
	User string `json:"user,omitempty"`
}

var opIDPattern = regexp.MustCompile(`^[0-9a-f]{24}$`)

// ValidOpID reports whether s has the shape of an operation ID.
func ValidOpID(s string) bool { return opIDPattern.MatchString(s) }

// MaxOpLogChunk is the most log bytes one op.get returns.
const MaxOpLogChunk = 256 << 10

// OpGetRequest asks for an operation's state and its log from Offset on.
type OpGetRequest struct {
	ID     string `json:"id"`
	Offset int64  `json:"offset"`
}

// Validate implements the helper's request validation hook.
func (r OpGetRequest) Validate() error {
	if !ValidOpID(r.ID) || r.Offset < 0 {
		return &Error{Code: CodeInvalidRequest}
	}
	return nil
}

// OpGetResponse carries the state and the next log chunk. Offset is where
// the next request should continue; LogSize is the log's current length.
type OpGetResponse struct {
	Op      Op     `json:"op"`
	Log     string `json:"log"`
	Offset  int64  `json:"offset"`
	LogSize int64  `json:"logSize"`
}

// OpCancelRequest asks to cancel an operation.
type OpCancelRequest struct {
	ID string `json:"id"`
}

// Validate implements the helper's request validation hook.
func (r OpCancelRequest) Validate() error {
	if !ValidOpID(r.ID) {
		return &Error{Code: CodeInvalidRequest}
	}
	return nil
}

// ActionPkgRefresh refreshes the system package indexes (apt-get update or
// dnf makecache). It is an operation and takes the package manager lock.
const ActionPkgRefresh = "pkg.refresh"

// Software actions. The web process names only a catalog entry and a version
// line; the helper resolves packages, repository, signing key and pinned
// fingerprint from its own copy of the catalog, so a compromised web process
// cannot install arbitrary packages or add arbitrary repositories.
const (
	ActionPkgStatus  = "pkg.status"  // synchronous: what is installed
	ActionPkgInstall = "pkg.install" // operation
	ActionPkgRemove  = "pkg.remove"  // operation; configuration and data are kept
)

// Software error codes.
const (
	CodePkgNotAvailable    = "pkg.not_available"
	CodePkgNotInstalled    = "pkg.not_installed"
	CodePkgKeyDownload     = "pkg.key_download_failed"
	CodePkgKeyMismatch     = "pkg.key_mismatch"
	CodePkgStreamConflict  = "pkg.stream_conflict"
	CodePkgVersionUnknown  = "pkg.version_unknown"
	CodePkgVersionMismatch = "pkg.version_mismatch"
	CodePkgServiceFailed   = "pkg.service_failed"
	// CodePkgSourceUnknown: the requested source is not a candidate of the
	// line's selectable slot (or not allowed by the policy), or the line
	// takes no choice of source (a vendor repository).
	CodePkgSourceUnknown = "pkg.source_unknown"
	// CodePkgSourceUnusable: no allowed source serves the official file of
	// a runtime, or the system source chosen for an install fails its check
	// again at install time (params: source, reason: status | older |
	// https_required | mirror_layout | no_entry | mixed | update_failed).
	CodePkgSourceUnusable = "pkg.source_unusable"
	// CodePkgConflict: two lines of one install need different versions of
	// the same package.
	CodePkgConflict = "pkg.conflict"
	// CodePkgRepoUnreachable: the package indexes of a repository could not
	// be downloaded, so its versions are unknown.
	CodePkgRepoUnreachable = "pkg.repo_unreachable"
	// CodePkgOriginUnknown: the line is not offered from the requested
	// origin on this system.
	CodePkgOriginUnknown = "pkg.origin_unknown"
	// CodePkgOtherLine: the software has one line at a time and another
	// one (param installed) is installed; it has to be removed first.
	CodePkgOtherLine = "pkg.other_line"
	// CodePkgOtherOrigin: the line is installed from another origin (param
	// installed); it has to be removed before it comes from this one.
	CodePkgOtherOrigin = "pkg.other_origin"
	// CodePkgConflictsWith: software that cannot run next to this one
	// (param other) is installed, or asked for in the same install set.
	CodePkgConflictsWith = "pkg.conflicts_with"
	// CodePkgDataNewer: the line's data directory (param path) was last
	// used by a newer version (params product, version), which an older
	// server cannot read.
	CodePkgDataNewer = "pkg.data_newer"
	// CodePkgDataOther: the line's data directory (param path) holds
	// another product's data (params product, version).
	CodePkgDataOther = "pkg.data_other"
	// CodePkgRepairFailed: an earlier transaction was left interrupted,
	// and finishing it (param command) failed (param detail); the
	// transaction asked for did not run.
	CodePkgRepairFailed = "pkg.repair_failed"
	// CodePkgUnmetDepends: apt could not resolve the dependencies of the
	// packages to install, so it installed nothing; when it named one, a
	// package (param package) needs another in a version (param depends)
	// other than the one apt was going to install (param got).
	CodePkgUnmetDepends = "pkg.unmet_depends"
	// CodePkgInstallRemoves: the package manager would remove installed
	// packages (param packages) to install or upgrade what was asked for,
	// so nothing was installed; no install or update the panel runs
	// removes packages. When a line was being installed, params software
	// and line name it; a PHP extension, a system library or the system's
	// updates have neither.
	CodePkgInstallRemoves = "pkg.install_removes"
)

var (
	softwareIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	linePattern       = regexp.MustCompile(`^[0-9][0-9.]{0,15}$`)
)

// SoftwareRequest names a catalog entry and one of its lines.
type SoftwareRequest struct {
	Software string `json:"software"`
	Line     string `json:"line"`
	// Source is the source chosen for an install, a candidate ID of the
	// line's selectable slot (see ProbeResult): of its runtime download, or
	// of the system's main repositories for a system line, which the
	// install then uses for its own transaction only. Empty picks the
	// recommended runtime download and leaves the system's repositories as
	// configured. Policy restricts the candidates.
	Source string `json:"source,omitempty"`
	Policy string `json:"policy,omitempty"`
	// Origin picks which of the line's sources to install from: "system",
	// a vendor repository ID or a download provider (catalog.SourceInfo).
	// Empty is the line's default source. Everything that acts on an
	// installed line finds its origin by itself.
	Origin string `json:"origin,omitempty"`
}

// Download source policies.
const (
	PolicyRecommended = ""         // the fastest source that matches the official one
	PolicyOfficial    = "official" // official addresses only
)

var sourceIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)

// Validate implements the helper's request validation hook.
func (r SoftwareRequest) Validate() error {
	if !softwareIDPattern.MatchString(r.Software) || !linePattern.MatchString(r.Line) {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "software", "rule": "catalog"}}
	}
	if r.Source != "" && !sourceIDPattern.MatchString(r.Source) {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "source", "rule": "id"}}
	}
	if r.Origin != "" && !sourceIDPattern.MatchString(r.Origin) {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "origin", "rule": "id"}}
	}
	if r.Policy != PolicyRecommended && r.Policy != PolicyOfficial {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "policy", "rule": "oneof"}}
	}
	return nil
}

// ActionPkgInstallSet installs several lines as one operation (the
// first-login wizard): the lines from the package manager in one
// transaction, the prebuilt runtimes downloading meanwhile.
const ActionPkgInstallSet = "pkg.install_set"

// InstallSetRequest names the lines of a pkg.install_set operation. The
// lines from the system repositories share one transaction, so those that
// name a source must name the same one (checked by the helper, which knows
// the lines' methods).
type InstallSetRequest struct {
	Items []SoftwareRequest `json:"items"`
}

// Validate implements the helper's request validation hook.
func (r InstallSetRequest) Validate() error {
	if len(r.Items) == 0 || len(r.Items) > MaxProbeItems {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "items", "rule": "count"}}
	}
	seen := map[string]bool{}
	for _, it := range r.Items {
		if err := it.Validate(); err != nil {
			return err
		}
		if seen[it.Software+" "+it.Line] {
			return &Error{Code: "validation.invalid", Params: map[string]any{"field": "items", "rule": "unique"}}
		}
		seen[it.Software+" "+it.Line] = true
	}
	return nil
}

// InstallSetItem is how one line of a pkg.install_set operation ended:
// with its result, or with its error.
type InstallSetItem struct {
	Software string         `json:"software"`
	Line     string         `json:"line"`
	Result   *InstallResult `json:"result,omitempty"`
	Error    *Error         `json:"error,omitempty"`
}

// InstallSetResult is the result of pkg.install_set; the operation succeeds
// even when some lines failed, which their items say.
type InstallSetResult struct {
	Items []InstallSetItem `json:"items"`
}

// ActionPkgProbe checks the download sources of lines before they are
// installed (synchronous, a few seconds).
const ActionPkgProbe = "pkg.probe"

// MaxProbeItems caps the lines of one probe.
const MaxProbeItems = 16

// ProbeRequest names the lines to probe the sources of.
type ProbeRequest struct {
	Items  []SoftwareRequest `json:"items"`
	Policy string            `json:"policy,omitempty"`
}

// Validate implements the helper's request validation hook.
func (r ProbeRequest) Validate() error {
	if len(r.Items) == 0 || len(r.Items) > MaxProbeItems {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "items", "rule": "count"}}
	}
	for _, it := range r.Items {
		if err := it.Validate(); err != nil {
			return err
		}
	}
	if r.Policy != PolicyRecommended && r.Policy != PolicyOfficial {
		return &Error{Code: "validation.invalid", Params: map[string]any{"field": "policy", "rule": "oneof"}}
	}
	return nil
}

// Source slot kinds.
const (
	SlotRuntime = "runtime" // a prebuilt runtime download (selectable)
	SlotRepo    = "repo"    // a vendor repository
	SlotSystem  = "system"  // the system repositories
)

// Source slot warnings.
const (
	WarnInUseBehind        = "in_use_behind"        // the source in use is older than the official one
	WarnInUseUnusable      = "in_use_unusable"      // the source in use did not answer or lacks the index
	WarnOfficialUnverified = "official_unreachable" // the official source could not be compared with
	WarnNoEligible         = "no_eligible"          // no candidate serves the official file
)

// SourceSlot is one place the install downloads from, with its candidates.
// A probe returns, per line, only the slot it is installed from. Runtime
// slots and the system:main slot of an install probe are selectable: a
// runtime downloads from the chosen candidate, a package transaction uses
// a private copy of the system's source configuration pointing at it, the
// system's own staying as it is. Vendor repositories have only their
// official address. The Host page's slots (system:main and
// system:security) are selectable for switching the system's sources.
type SourceSlot struct {
	// ID is "runtime:<software>:<line>", "repo:<repo>" or "system:<role>".
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Software []string `json:"software"` // the probed entries that use it
	Repo     string   `json:"repo,omitempty"`
	Role     string   `json:"role,omitempty"` // system: main | security
	// Version, File and Size (bytes, 0 if unknown) describe the exact
	// download of a runtime slot; Suites the compared suites of an apt slot.
	Version string   `json:"version,omitempty"`
	File    string   `json:"file,omitempty"`
	Size    int64    `json:"size,omitempty"`
	Suites  []string `json:"suites,omitempty"`

	Selectable bool `json:"selectable"`
	// Selected is the preselected candidate ID: the fastest eligible one for
	// a runtime; for the install probe's system:main slot the one in use
	// while it is eligible and allowed, otherwise the fastest eligible one;
	// for the Host page the one in use.
	Selected string `json:"selected,omitempty"`
	Warning  string `json:"warning,omitempty"`
	// Error is set when the slot could not be probed at all (for example the
	// official metadata of a runtime did not answer).
	Error      *Error              `json:"error,omitempty"`
	Candidates []sources.Candidate `json:"candidates"`
}

// PackageEstimate is what the package manager would download for the
// probed lines, from its current indexes.
type PackageEstimate struct {
	// Known is false when the package manager could not tell (no indexes
	// yet), and when lines were left out (Partial) and nothing else was
	// counted; Bytes and Packages are then 0.
	Known    bool  `json:"known"`
	Bytes    int64 `json:"bytes"`
	Packages int   `json:"packages"`
	// Partial is true when lines from repositories not added yet are left
	// out of the estimate: a known estimate is then a lower bound.
	Partial bool `json:"partial,omitempty"`
}

// ProbeResult is the result of pkg.probe.
type ProbeResult struct {
	Slots []SourceSlot `json:"slots"`
	// Packages estimates the package manager download of the probed lines
	// (nil when none of them uses it).
	Packages *PackageEstimate `json:"packages,omitempty"`
	// Plan says, per probed line, what installing it will do.
	Plan []LinePlan `json:"plan"`
	// Took is the probe time in milliseconds.
	Took int64 `json:"took"`
}

// InstalledPackage is a package with its exact installed version.
type InstalledPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// InstallResult is the result of a pkg.install operation.
type InstallResult struct {
	Software string             `json:"software"`
	Line     string             `json:"line"`
	Method   string             `json:"method"`
	Repo     string             `json:"repo,omitempty"`
	Origin   string             `json:"origin,omitempty"`
	Packages []InstalledPackage `json:"packages"`
	// Services were enabled and started (false without systemd).
	Services        []string `json:"services,omitempty"`
	ServicesStarted bool     `json:"servicesStarted"`
	// Anonymous is set for a MariaDB or MySQL line installed on a data
	// directory that held no accounts before: the anonymous accounts its
	// packages made, dropped once the server ran.
	Anonymous *AnonymousCleanup `json:"anonymous,omitempty"`
}

// AnonymousCleanup is what became of the anonymous accounts (the empty
// user name) of a MariaDB or MySQL server the panel has just installed.
// Accounts are written as in SQL, the empty name as two quotes followed by
// @'localhost'.
type AnonymousCleanup struct {
	// Found are the anonymous accounts the server had; Dropped those that
	// are gone, Left those still there.
	Found   []string `json:"found"`
	Dropped []string `json:"dropped"`
	Left    []string `json:"left,omitempty"`
	// Error is why some or all could not be dropped (or looked for). The
	// line is installed all the same.
	Error *Error `json:"error,omitempty"`
}

// SoftwareStatus lists the installed lines: software -> line -> packages.
type SoftwareStatus struct {
	Installed map[string]map[string][]InstalledPackage `json:"installed"`
	// Origins says where each installed line came from: software -> line
	// -> origin (catalog.SourceInfo).
	Origins map[string]map[string]string `json:"origins,omitempty"`
	// Services maps the systemd services of the installed lines to their
	// ActiveState ("active", "inactive", "failed", "activating", ...).
	// Services systemd does not know are left out; nil without systemd.
	Services map[string]string `json:"services,omitempty"`
	// Reloadable lists the services of Services that can reload.
	Reloadable []string `json:"reloadable,omitempty"`
}
