package main

import "testing"

// The router's family titles come from the engine packages' offers. The
// Q4 and Q6 files of Qwen4 35B share one family, which keeps the title of
// the offer named as the family.
func TestRouterFamilyTitlesComeFromThePackagesOffers(t *testing.T) {
	titles := engineFamilyTitles()
	for family, want := range map[string]string{
		"qwen4-35b-a3b":         "Qwen4 35B",
		"qwen4-35b-a3b-heretic": "Qwen4 35B Heretic",
		"qwen3.6-35b-a3b":       "Qwen3.6 35B",
		"unknown-family":        "",
	} {
		if got := titles(family); got != want {
			t.Errorf("%s reads %q, want %q", family, got, want)
		}
	}
}
