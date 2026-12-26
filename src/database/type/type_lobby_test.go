package dbtype

import (
	"testing"
	"time"
)

func TestLobbyExpires(t *testing.T) {
	const made, used = "2026-12-26T10:00:00Z", "2026-12-26T11:00:00Z"
	for name, tc := range map[string]struct{ persist, updated, want string }{
		"since it was used":  {"30", used, "2026-12-26T11:30:00Z"},
		"never used":         {"30", "", "2026-12-26T10:30:00Z"},
		"part of a minute":   {"0.5", used, "2026-12-26T11:00:30Z"},
		"at once":            {"0", used, used},
		"no setting":         {"", used, ""},
		"a negative setting": {"-5", used, ""},
		"no number":          {"NaN", used, ""},
		"for ever":           {"1e300", used, ""},
		"a date of nothing":  {"30", "yesterday", ""},
	} {
		got := Lobby{Date_Created: made, Date_Updated: tc.updated, Lobby_Application: &Application{Lobby_Max_Persist: tc.persist}}.Expires()
		if tc.want == "" != got.IsZero() || tc.want != "" && got.Format(time.RFC3339) != tc.want {
			t.Errorf("%s: %v; want %q", name, got, tc.want)
		}
	}
	if !(Lobby{Date_Created: made}).Expires().IsZero() {
		t.Error("a lobby without a game expires")
	}
}
