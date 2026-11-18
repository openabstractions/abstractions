package main

import (
	"slices"
	"testing"
)

// The video kind is the provider's word: a line keeps the word it carried,
// and a line without one writes the earlier model host line's word.
func TestModelHostLineKeepsItsVideoKindWord(t *testing.T) {
	for _, c := range []struct{ line, want []string }{
		{[]string{"serve", "--video-kind", "another", "--video-model", "set", "--video-engine", `c:\e\v.exe`},
			[]string{"--video-kind", "another", "--video-model", "set"}},
		{[]string{"serve", "--video-model", "set", "--video-engine", `c:\e\v.exe`},
			[]string{"--video-kind", "sdcpp", "--video-model", "set"}},
	} {
		settings, models := readServeArguments(c.line)
		got := hostArguments(settings, models, nil)
		if i := slices.Index(got, "--video-kind"); i < 0 || !slices.Equal(got[i:i+4], c.want) {
			t.Errorf("%v wrote %v; want %v", c.line, got, c.want)
		}
	}
}
