package releases

import "testing"

// With a per-user and a per-machine copy of one package, the Apps row reads
// the copy that holds the app's name: the higher version, the machine copy
// at equal versions. Two copies of one kind stay an error.
func TestInstalledReadsTheCopyHoldingTheName(t *testing.T) {
	for _, tc := range []struct {
		name   string
		copies []installedCopy
		want   int
		fails  bool
	}{
		{"one copy", []installedCopy{{version: "0.9.1.24"}}, 0, false},
		{"newer per-user copy", []installedCopy{{"0.9.1.24", "1"}, {"0.9.1.25", "0"}}, 1, false},
		{"equal versions", []installedCopy{{"0.9.1.25", "0"}, {"0.9.1.25", "1"}}, 1, false},
		{"newer machine copy", []installedCopy{{"0.9.1.26", "1"}, {"0.9.1.25", "0"}}, 0, false},
		{"two machine copies", []installedCopy{{"0.9.1.26", "1"}, {"0.9.1.25", "1"}}, 0, true},
	} {
		got, err := holdingCopy(tc.copies)
		if (err != nil) != tc.fails || !tc.fails && got != tc.want {
			t.Errorf("%s: %d %v, want %d fails=%v", tc.name, got, err, tc.want, tc.fails)
		}
	}
}
