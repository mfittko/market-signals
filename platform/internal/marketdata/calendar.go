package marketdata

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"
	_ "time/tzdata" // the sessions need America/New_York on any host

	"github.com/mfittko/market-signals/platform/internal/domain"
)

// specialDays are the holidays (0) and the short days (the hour of the close) of the US exchanges from 2026 to 2029.
// Those from 2027 to 2029 are as listed on https://www.nyse.com/markets/hours-calendars, which no longer lists 2026. New
// Year's Day of 2028 is a Saturday and closes no other day. Each other weekday has a normal session, also
// outside these years. Add the next year when the page lists it.
var specialDays = map[string]int{
	"2026-01-01": 0, "2026-01-19": 0, "2026-02-16": 0, "2026-04-03": 0, "2026-05-25": 0, "2026-06-19": 0, "2026-07-03": 0,
	"2026-09-07": 0, "2026-11-26": 0, "2026-11-27": 13, "2026-12-24": 13, "2026-12-25": 0,

	"2027-01-01": 0, "2027-01-18": 0, "2027-02-15": 0, "2027-03-26": 0, "2027-05-31": 0, "2027-06-18": 0, "2027-07-05": 0,
	"2027-09-06": 0, "2027-11-25": 0, "2027-11-26": 13, "2027-12-24": 0,

	"2028-01-17": 0, "2028-02-21": 0, "2028-04-14": 0, "2028-05-29": 0, "2028-06-19": 0, "2028-07-03": 13, "2028-07-04": 0,
	"2028-09-04": 0, "2028-11-23": 0, "2028-11-24": 13, "2028-12-25": 0,

	"2029-01-01": 0, "2029-01-15": 0, "2029-02-19": 0, "2029-03-30": 0, "2029-05-28": 0, "2029-06-19": 0, "2029-07-03": 13,
	"2029-07-04": 0, "2029-09-03": 0, "2029-11-22": 0, "2029-11-23": 13, "2029-12-24": 13, "2029-12-25": 0,
}

var newYork = func() *time.Location {
	l, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err) // the zone data is part of the program
	}
	return l
}()

// session returns the regular session on the New York date of t. It is false for a day without one.
func session(t time.Time) (open, end time.Time, ok bool) {
	y, m, d := t.In(newYork).Date()
	open = time.Date(y, m, d, 9, 30, 0, 0, newYork)
	hour, special := specialDays[open.Format(time.DateOnly)]
	if !special {
		hour = 16
	}
	if day := open.Weekday(); hour == 0 || day == time.Saturday || day == time.Sunday {
		return time.Time{}, time.Time{}, false
	}
	return open, time.Date(y, m, d, hour, 0, 0, 0, newYork), true
}

// nightBefore is the last moment of the New York date before the one of t, and dayAfter the first moment of the next date.
func nightBefore(t time.Time) time.Time {
	y, m, d := t.In(newYork).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, newYork).Add(-1)
}

func dayAfter(t time.Time) time.Time {
	y, m, d := t.In(newYork).Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, newYork)
}

// hasSessions reports whether the calendar holds for kind. Coins trade always.
func hasSessions(kind string) bool { return kind == "etf" || kind == "stock" }

// marketOpen reports whether an instrument of a new source trades at t.
func marketOpen(kind string, t time.Time) bool {
	open, end, ok := session(t)
	return !hasSessions(kind) || ok && !t.Before(open) && t.Before(end)
}

// lastSession is the newest session that ended by t.
func lastSession(t time.Time) (open, end time.Time) {
	for {
		if open, end, ok := session(t); ok && !end.After(t) {
			return open, end
		}
		t = nightBefore(t)
	}
}

// barsBack is the start of the oldest of the newest n session bars that ended by t.
func barsBack(kind string, bar time.Duration, n int, t time.Time) time.Time {
	if !hasSessions(kind) {
		return t.Truncate(bar).Add(-time.Duration(n) * bar)
	}
	open, _, _ := session(t)
	end := t
	if !marketOpen(kind, t) {
		open, end = lastSession(t)
	}
	for {
		full := int(end.Sub(open) / bar)
		if n <= full {
			return open.Add(time.Duration(full-n) * bar)
		}
		n -= full
		open, end = lastSession(open)
	}
}

// nextBarEnd is the first end of a session bar after t.
func nextBarEnd(kind string, bar time.Duration, t time.Time) time.Time {
	for hasSessions(kind) {
		if open, end, ok := session(t); ok && t.Before(end) {
			if t.Before(open) {
				t = open
			}
			break
		}
		t = dayAfter(t)
	}
	return t.Truncate(bar).Add(bar)
}

// correctionTime is how long after a close the keeper reads the last bars of the session once more.
const correctionTime = 15 * time.Minute

// barsDue reports whether a source can have something at the time to that it did not have at the time asked: a newer bar
// of the session, or the corrections after a close. Both times are without the delay of the source.
func barsDue(kind string, bar time.Duration, asked, to time.Time) bool {
	// after the clock went back, asked lies in the future and would hold back each request until then
	if asked.After(to) || !nextBarEnd(kind, bar, asked).After(to) {
		return true
	}
	if !hasSessions(kind) {
		return false
	}
	_, end := lastSession(to)
	last := end.Add(correctionTime)
	return asked.Before(last) && !to.Before(last)
}

// CalendarEnds returns the last day of the last listed year, and whether now is within the 60 days before its end or later.
func CalendarEnds(now time.Time) (last time.Time, soon bool) {
	year := slices.Max(slices.Collect(maps.Keys(specialDays)))[:4]
	last, err := time.ParseInLocation(time.DateOnly, year+"-12-31", newYork)
	if err != nil {
		panic(err) // the dates are part of the program
	}
	return last, !now.Before(dayAfter(last).AddDate(0, 0, -60))
}

// inSession reports whether the bar that starts at t lies fully inside a session.
func inSession(kind string, bar time.Duration, t time.Time) bool {
	return marketOpen(kind, t) && marketOpen(kind, t.Add(bar-1))
}

// SessionOpen returns the open of the session that holds the whole bar of a fund or a stock that starts at start. It is
// false when no session does.
func SessionOpen(bar time.Duration, start time.Time) (open time.Time, ok bool) {
	open, _, _ = session(start)
	return open, inSession("etf", bar, start)
}

// EndsSession reports whether the bar of a fund or a stock that starts at start ends with its session, so that nobody can
// trade at its close any more.
func EndsSession(bar time.Duration, start time.Time) bool {
	_, end, ok := session(start)
	return ok && !start.Add(bar).Before(end)
}

// ErrNoTimeframe marks a timeframe that the kind of an instrument never has.
var ErrNoTimeframe = errors.New("has no timeframe")

// Timeframes are all timeframes of a fund or a stock, shortest first. A clock hour would mix two sessions. Each other kind
// has no fixed list and gets nil.
func Timeframes(kind string) []string {
	if !hasSessions(kind) {
		return nil
	}
	return []string{"M1", "M5", "M15", "M30"}
}

// barLength is the length of a timeframe that a new source has for kind.
func barLength(kind, granularity string) (time.Duration, error) {
	bar, err := domain.GranularityDuration(granularity)
	if err != nil {
		return 0, err
	}
	if frames := Timeframes(kind); frames != nil {
		if !slices.Contains(frames, granularity) {
			return 0, fmt.Errorf("the kind %s %w %s; choose M1, M5, M15 or M30", kind, ErrNoTimeframe, granularity)
		}
	} else if granularity[0] == 'M' && bar >= time.Hour || bar >= 24*time.Hour {
		return 0, fmt.Errorf("the kind %s %w %s; choose M1 to M59 or H1 to H23", kind, ErrNoTimeframe, granularity)
	}
	return bar, nil
}
