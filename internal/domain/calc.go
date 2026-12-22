package domain

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/raw-material-sampling-app/internal/platform/fault"
)

func trim(v float64) string {
	return strconv.FormatFloat(math.Round(v*1e6)/1e6, 'f', -1, 64)
}

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }

// Day is midnight of the local day that contains t.
func Day(t time.Time) time.Time {
	l := t.Local()
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, time.Local)
}

// Today is midnight of the current local day.
func Today() time.Time { return Day(time.Now()) }

type tableRow struct{ upTo, open, accept int64 }

// parseTable reads the lines "up to, open, accept" of a table plan. The lot
// sizes must rise; "more" as lot size stands for everything above.
func parseTable(text string) ([]tableRow, error) {
	var rows []tableRow
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cells := strings.Split(line, ",")
		if len(cells) != 3 {
			return nil, fault.Invalid("table", "Line %d must have three values: lot size up to, containers to open, failures accepted.", i+1)
		}
		var v [3]int64
		for k, c := range cells {
			c = strings.TrimSpace(c)
			if k == 0 && strings.EqualFold(c, "more") {
				v[0] = math.MaxInt64
				continue
			}
			n, err := strconv.ParseInt(c, 10, 64)
			if err != nil || n < 0 || n > 1_000_000 {
				return nil, fault.Invalid("table", "Line %d: %q is not a whole number.", i+1, c)
			}
			v[k] = n
		}
		r := tableRow{v[0], v[1], v[2]}
		if r.open < 1 || r.accept >= r.open {
			return nil, fault.Invalid("table", "Line %d: open at least one container and accept fewer failures than that.", i+1)
		}
		if len(rows) > 0 && r.upTo <= rows[len(rows)-1].upTo {
			return nil, fault.Invalid("table", "Line %d: lot sizes must rise from line to line.", i+1)
		}
		rows = append(rows, r)
	}
	if len(rows) == 0 || rows[len(rows)-1].upTo != math.MaxInt64 {
		return nil, fault.Invalid("table", "The last line must start with the word more, so that every lot size has an answer.")
	}
	return rows, nil
}

// ParseNumbers reads container numbers such as "3, 7-9".
func ParseNumbers(field, text string, top int64) ([]int64, error) {
	seen := map[int64]bool{}
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\r' }) {
		a, b, isRange := strings.Cut(part, "-")
		if !isRange {
			b = a
		}
		from, err1 := strconv.ParseInt(a, 10, 64)
		to, err2 := strconv.ParseInt(b, 10, 64)
		if err1 != nil || err2 != nil || from < 1 || to < from {
			return nil, fault.Invalid(field, "Write container numbers like 3, 7-9. %q is not clear.", part)
		}
		if to > top {
			return nil, fault.Invalid(field, "Container %d does not exist. The lot has %d.", to, top)
		}
		for n := from; n <= to; n++ {
			seen[n] = true
		}
	}
	out := make([]int64, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

// numbers writes container numbers with ranges: 3, 7-9.
func numbers(list []int64) string {
	var parts []string
	for i := 0; i < len(list); {
		k := i
		for k+1 < len(list) && list[k+1] == list[k]+1 {
			k++
		}
		switch {
		case k == i:
			parts = append(parts, strconv.FormatInt(list[i], 10))
		default:
			parts = append(parts, fmt.Sprintf("%d-%d", list[i], list[k]))
		}
		i = k + 1
	}
	return strings.Join(parts, ", ")
}

// pick chooses count container numbers from 1 to n at random, without the
// excluded ones. Every remaining container has the same chance.
func pick(n, count int64, excluded []int64) []int64 {
	pool := make([]int64, 0, n)
	for i := int64(1); i <= n; i++ {
		if !slices.Contains(excluded, i) {
			pool = append(pool, i)
		}
	}
	rand.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	out := pool[:min(count, int64(len(pool)))]
	slices.Sort(out)
	return out
}

// needEach is the amount in gram to take from every opened container:
// its own tests plus its share of the composite tests and the retained
// sample, rounded up to 0.1 g.
func needEach(tests []JobTest, retain float64, open int64) float64 {
	if open < 1 {
		return 0
	}
	own, shared := 0.0, retain
	for _, t := range tests {
		switch {
		case !t.Own:
		case t.Each():
			own += t.Amount
		default:
			shared += t.Amount
		}
	}
	return math.Ceil((own+shared/float64(open))*10-1e-6) / 10
}

// States of a line in the evaluation.
const (
	LineOpen    = "open"
	LineOK      = "ok"
	LineFailed  = "failed"
	LineCounted = "counted" // failures, but not more than the acceptance number
	LineCOA     = "coa"     // accepted from the certificate
	LineCOABad  = "coabad"  // certificate outside our limits
	LineCOAOpen = "coaopen" // certificate value missing
)

// Line is the evaluation of one test of a job.
type Line struct {
	Test       JobTest
	Results    []Result // valid ones, by container
	Void       []Result
	Missing    []int64 // containers without a result; 0 = composite
	Fails      int64
	Mean       float64
	Low, High  float64
	State      string
	Difference float64 // own mean - certificate
	Compared   bool
	Disagrees  bool
}

// MissingText lists what still needs a result.
func (l Line) MissingText() string {
	if len(l.Missing) == 1 && l.Missing[0] == 0 {
		return "composite"
	}
	return "containers " + numbers(l.Missing)
}

// Bad reports whether the line prevents an ordinary release.
func (l Line) Bad() bool { return l.State == LineFailed || l.State == LineCOABad }

// Waiting reports whether something is still to be entered.
func (l Line) Waiting() bool { return l.State == LineOpen || l.State == LineCOAOpen }

// Verdict is the evaluation of a whole job.
type Verdict struct {
	Lines        []Line
	Waiting      int
	Bad          int
	CriticalBad  bool
	Disagree     int
	Text         string
	CanRelease   bool
	CanCondition bool
}

// evaluate applies the rules to the results of a job.
//
//   - A number passes inside the limits, limits included.
//   - A test done on every container fails when more containers fail than the
//     acceptance number allows. Without "counted" the acceptance number is zero.
//   - A test that is not done here is accepted when the certificate value is
//     inside our own limits.
//   - The certificate is confirmed when |own mean - certificate| is not larger
//     than the allowed difference.
func evaluate(job Job, tests []JobTest, draws []Draw, results []Result) Verdict {
	var opened []int64
	for _, d := range draws {
		if d.State != DrawReplaced {
			opened = append(opened, d.Container)
		}
	}
	slices.Sort(opened)
	var v Verdict
	for _, t := range tests {
		l := Line{Test: t}
		byContainer := map[int64]Result{}
		for _, r := range results {
			if r.TestID != t.ID {
				continue
			}
			if r.VoidBy != "" {
				l.Void = append(l.Void, r)
				continue
			}
			byContainer[r.Container] = r
		}
		if t.Own {
			wanted := []int64{0}
			if t.Each() {
				wanted = opened
			}
			sum := 0.0
			for _, c := range wanted {
				r, ok := byContainer[c]
				if !ok {
					l.Missing = append(l.Missing, c)
					continue
				}
				if len(l.Results) == 0 {
					l.Low, l.High = r.Value, r.Value
				}
				l.Low, l.High = min(l.Low, r.Value), max(l.High, r.Value)
				sum += r.Value
				l.Results = append(l.Results, r)
				if !r.OK {
					l.Fails++
				}
			}
			if len(l.Results) > 0 {
				l.Mean = sum / float64(len(l.Results))
			}
			accept := int64(0)
			if t.Counted {
				accept = job.Accept
			}
			switch {
			case l.Fails > accept:
				l.State = LineFailed
			case len(l.Missing) > 0:
				l.State = LineOpen
			case l.Fails > 0:
				l.State = LineCounted
			default:
				l.State = LineOK
			}
			if t.COASet && t.Number() && t.COATol > 0 && len(l.Results) > 0 && len(l.Missing) == 0 {
				l.Compared, l.Difference = true, l.Mean-t.COAValue
				l.Disagrees = math.Abs(l.Difference) > t.COATol+1e-9
			}
			if t.COA && !t.COASet && l.State == LineOK {
				l.State = LineCOAOpen
			}
			if t.COASet && !t.COAOK() && !l.Bad() {
				l.State = LineCOABad
			}
		} else {
			switch {
			case !t.COASet:
				l.State = LineCOAOpen
			case t.COAOK():
				l.State = LineCOA
			default:
				l.State = LineCOABad
			}
		}
		if l.Waiting() {
			v.Waiting++
		}
		if l.Bad() {
			v.Bad++
			v.CriticalBad = v.CriticalBad || t.Critical
		}
		if l.Disagrees {
			v.Disagree++
		}
		v.Lines = append(v.Lines, l)
	}
	switch {
	case v.CriticalBad:
		v.Text = "A critical test failed. The lot can only be rejected."
	case v.Bad > 0 && v.Waiting > 0:
		v.Text = fmt.Sprintf("%d of %d tests failed, %d still open.", v.Bad, len(tests), v.Waiting)
	case v.Bad > 0:
		v.Text = fmt.Sprintf("%d of %d tests failed. Reject the lot, or release it with a condition and a deviation number.", v.Bad, len(tests))
	case v.Waiting > 0:
		v.Text = fmt.Sprintf("%d of %d tests are not complete.", v.Waiting, len(tests))
	case v.Disagree > 0:
		v.Text = "All tests passed, but the certificate of the supplier was not confirmed. Reduced testing starts again from zero."
	default:
		v.Text = "All tests passed."
	}
	sampled := job.Status == JobTesting
	v.CanRelease = sampled && v.Waiting == 0 && v.Bad == 0
	v.CanCondition = sampled && v.Waiting == 0 && v.Bad > 0 && !v.CriticalBad
	return v
}

// history is what decides between full and reduced testing.
type history struct {
	streak    int64 // clean lots in a row, newest backwards
	sinceFull int64 // arrivals after the last one with full testing
	last      time.Time
}

// level decides how much of the specification is tested on a new arrival.
func level(m Material, sourceState string, h history, now time.Time) (string, string) {
	switch {
	case m.QualifyLots == 0:
		return LevelFull, "Every lot of this material is tested in full."
	case sourceState != SourceApproved:
		return LevelFull, "The supplier is not approved for this material."
	case h.streak < m.QualifyLots:
		return LevelFull, fmt.Sprintf("%d of %d clean lots in a row.", h.streak, m.QualifyLots)
	case m.GapMonths > 0 && h.last.AddDate(0, int(m.GapMonths), 0).Before(now):
		return LevelFull, fmt.Sprintf("No lot for more than %d months.", m.GapMonths)
	case m.FullEvery > 0 && h.sinceFull+1 >= m.FullEvery:
		return LevelFull, fmt.Sprintf("Every %s lot is tested in full.", ordinal(m.FullEvery))
	}
	return LevelReduced, fmt.Sprintf("Clean lots in a row: %d.", h.streak)
}

func ordinal(n int64) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.FormatInt(n, 10) + suffix
}
