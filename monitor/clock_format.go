package main

import (
	"html"
	"log"
	"strings"
	"sync"
)

// clockFormat is how the person's system writes a date and a time. The
// patterns use Windows' tokens (dddd, d, MMMM, yyyy, HH, h, mm, ss, tt). An
// empty pattern leaves the page to the system's own Intl setting for
// Locale. Hour12 is "1" or "0" when the system forces a 12- or 24-hour
// clock, "" when it does not say.
type clockFormat struct {
	Locale    string
	LongDate  string
	ShortDate string
	ShortTime string
	LongTime  string
	Hour12    string
}

// systemClockFormat reads the person's format on every page load, so a
// changed regional setting shows at the next page. Tests replace it.
var systemClockFormat = readSystemClockFormat

var clockFormatLogged sync.Once

// clockFormatAttributes is the format as attributes of the page's <html>
// element, which the shared oaDayText and oaTimeText read.
func clockFormatAttributes() string {
	f := systemClockFormat()
	if f.Locale == "" && f.LongDate == "" && f.ShortTime == "" {
		clockFormatLogged.Do(func() { log.Printf("panel: the system's date and time format is unreadable; pages use the browser's") })
	}
	attr := func(name, value string) string {
		if value == "" {
			return ""
		}
		return ` data-` + name + `="` + html.EscapeString(value) + `"`
	}
	return attr("locale", f.Locale) + attr("long-date", f.LongDate) + attr("short-date", f.ShortDate) +
		attr("short-time", f.ShortTime) + attr("long-time", f.LongTime) + attr("hour12", f.Hour12)
}

// localeTag turns a POSIX or Apple locale such as "en_GB.UTF-8" into the
// BCP 47 tag "en-GB".
func localeTag(v string) string {
	for _, cut := range []string{".", "@"} {
		if i := strings.Index(v, cut); i >= 0 {
			v = v[:i]
		}
	}
	return strings.ReplaceAll(v, "_", "-")
}
