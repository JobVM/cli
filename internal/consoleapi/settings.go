// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package consoleapi

// SettingsSpec is the settings of the install.
var SettingsSpec = Spec{Name: "settings", Scope: ScopeRead, Out: Settings{},
	Description: "The settings that the controller got from Terraform, with the Terraform name and a mark when a value is not the default. No secret, no address.",
	Params: []Param{
		{Name: "changed", Type: Boolean, Default: "false", Description: "only the settings that are not the default"},
	}}

// Settings is the result of the feature settings.
type Settings struct {
	Read
	Total   int             `json:"total"`
	Changed int             `json:"not_default"`
	Unknown int             `json:"not_known"`
	Groups  []SettingsGroup `json:"groups"`
	// Other are the names of the variables that have no Terraform variable
	// of their own (controller_extra_env). Their values are not shown.
	Other []string `json:"other_variables"`
}

// SettingsGroup is a group of settings.
type SettingsGroup struct {
	Name     string       `json:"name"`
	Settings []SettingRow `json:"settings"`
}

// Changed is the count of the settings that are not the default.
func (g SettingsGroup) Changed() int {
	n := 0
	for _, s := range g.Settings {
		if s.State == SettingChanged {
			n++
		}
	}
	return n
}

// SettingRow is one setting.
type SettingRow struct {
	Name    string `json:"terraform_name"`
	Text    string `json:"text"`
	Value   string `json:"value"`
	State   string `json:"state"`             // "default", "changed", "computed" or "not_known"
	Default string `json:"default,omitempty"` // with "changed"
	Link    string `json:"page,omitempty"`    // the console page with more of it
}

// The states of a setting.
const (
	SettingDefault  = "default"
	SettingChanged  = "changed"
	SettingComputed = "computed" // the module makes the value from more settings
	SettingUnknown  = "not_known"
)
