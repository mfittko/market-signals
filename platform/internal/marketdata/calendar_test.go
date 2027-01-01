package marketdata

import (
	"testing"
	"time"
)

func utc(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// All times are in UTC. New York is 5 hours behind in winter and 4 hours in summer.
func TestCalendar(t *testing.T) {
	for _, c := range []struct {
		name, at             string
		open                 bool
		last                 string // the end of the last session
		back, backMany, next string // the start of the newest M30 bar and of the 20th before, and the next end of a bar
	}{
		{"before the open", "2026-12-15 14:29:59", false, "2026-12-14 21:00:00", "2026-12-14 20:30:00", "2026-12-11 17:30:00", "2026-12-15 15:00:00"},
		{"the open", "2026-12-15 14:30:00", true, "2026-12-14 21:00:00", "2026-12-14 20:30:00", "2026-12-11 17:30:00", "2026-12-15 15:00:00"},
		{"the end of the first bar", "2026-12-15 15:00:00", true, "2026-12-14 21:00:00", "2026-12-15 14:30:00", "2026-12-11 18:00:00", "2026-12-15 15:30:00"},
		{"the last moment", "2026-12-15 20:59:59", true, "2026-12-14 21:00:00", "2026-12-15 20:00:00", "2026-12-14 17:00:00", "2026-12-15 21:00:00"},
		{"the close", "2026-12-15 21:00:00", false, "2026-12-15 21:00:00", "2026-12-15 20:30:00", "2026-12-14 17:30:00", "2026-12-16 15:00:00"},
		{"a night after midnight in UTC", "2026-12-16 03:00:00", false, "2026-12-15 21:00:00", "2026-12-15 20:30:00", "2026-12-14 17:30:00", "2026-12-16 15:00:00"},
		{"a weekend", "2026-12-20 18:00:00", false, "2026-12-18 21:00:00", "2026-12-18 20:30:00", "2026-12-17 17:30:00", "2026-12-21 15:00:00"},
		{"New Year's Day 2027", "2027-01-01 16:00:00", false, "2026-12-31 21:00:00", "2026-12-31 20:30:00", "2026-12-30 17:30:00", "2027-01-04 15:00:00"},
		{"Thanksgiving", "2026-11-26 16:00:00", false, "2026-11-25 21:00:00", "2026-11-25 20:30:00", "2026-11-24 17:30:00", "2026-11-27 15:00:00"},
		{"before the close of a short day", "2026-11-27 17:59:59", true, "2026-11-25 21:00:00", "2026-11-27 17:00:00", "2026-11-24 20:30:00", "2026-11-27 18:00:00"},
		{"after the close of a short day", "2026-11-27 18:00:00", false, "2026-11-27 18:00:00", "2026-11-27 17:30:00", "2026-11-25 14:30:00", "2026-11-30 15:00:00"},
		{"the first Monday of summer time", "2026-03-09 13:30:00", true, "2026-03-06 21:00:00", "2026-03-06 20:30:00", "2026-03-05 17:30:00", "2026-03-09 14:00:00"},
		{"the last Friday of summer time", "2026-10-30 20:00:00", false, "2026-10-30 20:00:00", "2026-10-30 19:30:00", "2026-10-29 16:30:00", "2026-11-02 15:00:00"},
		{"the first Monday of winter time", "2026-11-02 14:29:59", false, "2026-10-30 20:00:00", "2026-10-30 19:30:00", "2026-10-29 16:30:00", "2026-11-02 15:00:00"},
		{"a weekday after the last listed year", "2030-01-02 16:00:00", true, "2030-01-01 21:00:00", "2030-01-02 15:30:00", "2029-12-31 19:00:00", "2030-01-02 16:30:00"},
	} {
		at := utc(t, c.at)
		if got := marketOpen("etf", at); got != c.open {
			t.Errorf("%s: open %v", c.name, got)
		}
		if _, end := lastSession(at); !end.Equal(utc(t, c.last)) {
			t.Errorf("%s: the last session ended at %s, want %s", c.name, end.UTC(), c.last)
		}
		for n, want := range map[int]string{1: c.back, 20: c.backMany} {
			if got := barsBack("stock", 30*time.Minute, n, at); !got.Equal(utc(t, want)) {
				t.Errorf("%s: %d bars back is %s, want %s", c.name, n, got.UTC(), want)
			}
		}
		if got := nextBarEnd("etf", 30*time.Minute, at); !got.Equal(utc(t, c.next)) {
			t.Errorf("%s: the next bar ends at %s, want %s", c.name, got.UTC(), c.next)
		}
	}
	// a coin trades always
	night := utc(t, "2026-12-20 03:07:00")
	if !marketOpen("crypto", night) || !barsBack("crypto", time.Hour, 2, night).Equal(utc(t, "2026-12-20 01:00:00")) ||
		!nextBarEnd("crypto", time.Hour, night).Equal(utc(t, "2026-12-20 04:00:00")) {
		t.Error("a coin follows the calendar of the exchanges")
	}
}

func TestSessionOpenNeedsTheWholeBarInsideASession(t *testing.T) {
	for at, want := range map[string]bool{
		"2026-12-15 14:25:00": false, "2026-12-15 14:30:00": true, "2026-12-15 20:55:00": true, "2026-12-15 20:57:00": false, "2026-12-15 21:00:00": false,
		"2026-11-27 17:55:00": true, "2026-11-27 18:00:00": false, // a short day
		"2026-12-25 15:00:00": false, "2026-12-20 15:00:00": false,
	} {
		start := utc(t, at)
		open, ok := SessionOpen(5*time.Minute, start)
		if ok != want || ok && !open.Equal(start.Truncate(24*time.Hour).Add(14*time.Hour+30*time.Minute)) {
			t.Errorf("%s: %s, %v, want %v", at, open.UTC(), ok, want)
		}
	}
}

func TestEndsSessionHoldsForTheLastBarOnly(t *testing.T) {
	for _, c := range []struct {
		at   string
		bar  time.Duration
		want bool
	}{
		{"2026-12-15 20:50:00", 5 * time.Minute, false}, {"2026-12-15 20:55:00", 5 * time.Minute, true},
		{"2026-12-15 20:30:00", 15 * time.Minute, false}, {"2026-12-15 20:45:00", 15 * time.Minute, true}, {"2026-12-15 20:30:00", 30 * time.Minute, true},
		{"2026-07-14 19:50:00", 5 * time.Minute, false}, {"2026-07-14 19:55:00", 5 * time.Minute, true}, // summer time
		{"2026-11-27 17:50:00", 5 * time.Minute, false}, {"2026-11-27 17:55:00", 5 * time.Minute, true}, // a short day
		{"2026-12-16 14:30:00", 5 * time.Minute, false}, {"2026-12-25 20:55:00", 5 * time.Minute, false},
	} {
		if got := EndsSession(c.bar, utc(t, c.at)); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.at, c.bar, got, c.want)
		}
	}
}

func TestEachSpecialDayIsAWeekday(t *testing.T) {
	years := map[int]int{}
	for date, hour := range specialDays {
		day, err := time.Parse(time.DateOnly, date)
		if err != nil || day.Weekday() == time.Saturday || day.Weekday() == time.Sunday || hour != 0 && hour != 13 {
			t.Errorf("%s: %s, hour %d, %v", date, day.Weekday(), hour, err)
		}
		if hour == 0 {
			years[day.Year()]++
		}
	}
	// the holiday of New Year 2028 falls on a Saturday
	if len(years) != 4 || years[2026] != 10 || years[2027] != 10 || years[2028] != 9 || years[2029] != 10 {
		t.Errorf("holidays per year: %v", years)
	}
}

func TestTheCalendarEndsWithItsLastListedYear(t *testing.T) {
	for at, want := range map[string]bool{
		"2026-12-31 12:00:00": false,
		// midnight in New York, 60 days before 2030
		"2029-11-02 03:59:59": false,
		"2029-11-02 04:00:00": true,
		"2031-01-01 00:00:00": true,
	} {
		if last, soon := CalendarEnds(utc(t, at)); soon != want || last.Format(time.DateOnly) != "2029-12-31" {
			t.Errorf("%s: %s, %t, want %t", at, last, soon, want)
		}
	}
}

// A coin has no close, so only a newer bar is due. A clock that went back makes a request due at once.
func TestBarsOfACoinAreDueAtNight(t *testing.T) {
	asked := utc(t, "2026-12-15 21:05:00")
	for at, want := range map[string]bool{"2026-12-15 21:04:59": true, "2026-12-15 21:05:00": false, "2026-12-15 21:15:00": false, "2026-12-15 21:59:59": false, "2026-12-15 22:00:00": true} {
		if got := barsDue("crypto", time.Hour, asked, utc(t, at)); got != want {
			t.Errorf("%s: %t", at, got)
		}
	}
}

func TestTimeframesOfANewSource(t *testing.T) {
	for kind, frames := range map[string]map[string]bool{
		"etf":    {"M1": true, "M5": true, "M15": true, "M30": true, "M2": false, "H1": false, "D": false},
		"stock":  {"M30": true, "H4": false},
		"crypto": {"M1": true, "M59": true, "M60": false, "H1": true, "H23": true, "H24": false},
	} {
		for frame, ok := range frames {
			if _, err := barLength(kind, frame); (err == nil) != ok {
				t.Errorf("%s %s: %v", kind, frame, err)
			}
		}
	}
}
