// SPDX-License-Identifier: AGPL-3.0-only

package secset

// The panel's security settings. Adding one takes exactly this:
//
//  1. Its definition here: a key constant ("security.<name>") and an entry
//     in PanelDefs with its kind, group, default (what the behaviour was
//     before, so that an upgrade changes nothing) and the range (Min/Max)
//     or Options no value outside of which can lock the administrator
//     out; a rule in PanelRules if it must fit another setting. A new
//     group gets a Group constant.
//  2. Its texts in both of the web UI's locales (settings.json):
//     settings.security.items.<name>.label and .hint, for a choice
//     .options.<option> for each option, for a new group
//     settings.security.groups.<group>. TestEverySettingHasItsTexts
//     enforces them.
//  3. Reading it where it applies, through the registry (the panel's
//     core.Settings.Security(), or a value derived from it such as
//     core.Settings.Lifetimes()): never as a constant.
//
// Nothing else: the API, the settings page, the audit log, the
// notification, cairn security list and cairn security defaults take
// every setting from the registry.

// Groups, in the order the settings page shows them.
const (
	GroupSessions = "sessions"
)

// The access group: how the panel meets whoever reaches its port.
const (
	GroupAccess = "access"
	// UnenteredResponse is how the panel answers a request that did not
	// come through its secret entry path (internal/entry: Unentered).
	// Its options are entry.Styles, the default first.
	UnenteredResponse = "security.unentered_response"
)

// Keys.
const (
	// SessionIdle is how long a session lasts without a request.
	SessionIdle = "security.session_idle"
	// SessionAbsolute is the longest a sign-in lasts, however busy.
	SessionAbsolute = "security.session_absolute"
	// StepUpWindow is how long a re-authentication (step-up) lasts.
	StepUpWindow = "security.step_up_window"
)

// Bounds chosen so that no value locks the administrator out: a session
// always lasts long enough to change the setting back.
const (
	minute = 60
	hour   = 60 * minute
	day    = 24 * hour
)

// PanelDefs are the definitions of the panel's settings. The defaults are
// what the constants were before the settings existed.
func PanelDefs() []Def {
	return []Def{
		{Key: SessionIdle, Kind: KindDuration, Group: GroupSessions, Default: "7200", Min: 5 * minute, Max: day},
		{Key: SessionAbsolute, Kind: KindDuration, Group: GroupSessions, Default: "43200", Min: hour, Max: 7 * day},
		{Key: StepUpWindow, Kind: KindDuration, Group: GroupSessions, Default: "600", Min: minute, Max: hour},
		// Not the answer from before the setting ("plain"): the owner
		// decided that upgrades hide the panel at once (P2 plan 4.9).
		{Key: UnenteredResponse, Kind: KindEnum, Group: GroupAccess, Default: "nginx", Options: []string{"nginx", "plain", "close"}},
	}
}

// PanelRules are the conditions between the panel's settings.
func PanelRules() []Rule {
	return []Rule{
		// A session cannot be let idle for longer than it lasts at all.
		func(v Values) error {
			if v.Duration(SessionIdle) > v.Duration(SessionAbsolute) {
				return &Error{Key: SessionIdle, Rule: RuleConflict, Other: SessionAbsolute}
			}
			return nil
		},
	}
}

// Panel builds the panel's registry.
func Panel() *Registry { return Must(PanelDefs(), PanelRules()...) }
