package main

import (
	"fmt"
	"html"
	"log/slog"
	"strings"
	"sync"
	"time"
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
		clockFormatLogged.Do(func() {
			slog.Warn("the system's date and time format is unreadable; pages use the browser's", "component", "panel")
		})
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

// clockDateTimeText writes t as the person's system writes a short date and
// a time, as the pages' oaDateTimeText does. A format the system does not
// give falls back to year-month-day and a 24-hour time.
func clockDateTimeText(t time.Time) string {
	f := systemClockFormat()
	if f.ShortDate == "" || f.ShortTime == "" {
		return t.Format("2006-01-02 15:04")
	}
	return clockPattern(t, f.ShortDate) + " " + clockPattern(t, f.ShortTime)
}

// clockPattern writes t with Windows' date and time tokens; text in single
// quotes and any other character is written as it stands.
func clockPattern(t time.Time, pattern string) string {
	var b strings.Builder
	for i := 0; i < len(pattern); {
		c := pattern[i]
		if c == '\'' {
			end := strings.IndexByte(pattern[i+1:], '\'')
			if end < 0 {
				b.WriteString(pattern[i+1:])
				break
			}
			b.WriteString(pattern[i+1 : i+1+end])
			i += end + 2
			continue
		}
		n := 1
		for i+n < len(pattern) && pattern[i+n] == c {
			n++
		}
		i += n
		hour12 := t.Hour() % 12
		if hour12 == 0 {
			hour12 = 12
		}
		pad := func(v int) string {
			if n >= 2 {
				return fmt.Sprintf("%02d", v)
			}
			return fmt.Sprint(v)
		}
		switch c {
		case 'y':
			if n <= 2 {
				b.WriteString(fmt.Sprintf("%02d", t.Year()%100))
			} else {
				b.WriteString(fmt.Sprintf("%04d", t.Year()))
			}
		case 'M':
			switch {
			case n >= 4:
				b.WriteString(t.Month().String())
			case n == 3:
				b.WriteString(t.Month().String()[:3])
			default:
				b.WriteString(pad(int(t.Month())))
			}
		case 'd':
			switch {
			case n >= 4:
				b.WriteString(t.Weekday().String())
			case n == 3:
				b.WriteString(t.Weekday().String()[:3])
			default:
				b.WriteString(pad(t.Day()))
			}
		case 'H':
			b.WriteString(pad(t.Hour()))
		case 'h':
			b.WriteString(pad(hour12))
		case 'm':
			b.WriteString(pad(t.Minute()))
		case 's':
			b.WriteString(pad(t.Second()))
		case 't':
			ampm := "AM"
			if t.Hour() >= 12 {
				ampm = "PM"
			}
			b.WriteString(ampm[:min(n, 2)])
		default:
			b.WriteString(strings.Repeat(string(c), n))
		}
	}
	return b.String()
}
