package domain

import (
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"zenvosoft.com/raw-material-sampling-app/internal/platform/audit"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/store"
)

// LotRow is a lot with its material and supplier.
type LotRow struct {
	Lot      Lot
	Material Material
	Supplier Supplier
}

func (s *Service) lotRow(tx *store.Tx, l Lot) (LotRow, error) {
	m, err := s.materials.Get(tx, l.MaterialID)
	if err != nil {
		return LotRow{}, err
	}
	sup, err := s.suppliers.Get(tx, l.SupplierID)
	return LotRow{l, m, sup}, err
}

// Usable is the answer for production: may this lot be used today?
func (r LotRow) Usable() bool { ok, _ := r.Lot.Usable(time.Now()); return ok }

// UseText says why the lot may or may not be used.
func (r LotRow) UseText() string { _, why := r.Lot.Usable(time.Now()); return why }

// Lots lists lots, newest first. The state "unusable" selects released lots
// whose expiry or retest date has passed.
func (s *Service) Lots(q, state string) ([]LotRow, error) {
	q = strings.ToLower(q)
	var out []LotRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, l := range s.lots.List(tx, nil) {
			row, err := s.lotRow(tx, l)
			if err != nil {
				return err
			}
			released := l.Status == LotReleased || l.Status == LotConditional
			if state == "unusable" && (!released || row.Usable()) || state != "" && state != "unusable" && l.Status != state {
				continue
			}
			text := strings.ToLower(strings.Join([]string{l.Number(), l.SupplierLot, l.Order, l.Place, row.Material.Label(), row.Supplier.Label()}, " "))
			if strings.Contains(text, q) {
				out = append(out, row)
			}
		}
		return nil
	})
	slices.Reverse(out)
	return out, err
}

// LotView is everything shown on a lot page.
type LotView struct {
	LotRow
	Source  Source
	Jobs    []Job // newest first
	Level   string
	Why     string
	Open    int64
	History []audit.Entry
}

// LotDetail loads a lot page.
func (s *Service) LotDetail(id int64) (LotView, error) {
	var v LotView
	err := s.db.View(func(tx *store.Tx) error {
		l, err := s.lots.Get(tx, id)
		if err != nil {
			return err
		}
		if v.LotRow, err = s.lotRow(tx, l); err != nil {
			return err
		}
		v.Source, _ = s.source(tx, l.MaterialID, l.SupplierID)
		v.Jobs = s.jobs.List(tx, func(j Job) bool { return j.LotID == id })
		slices.Reverse(v.Jobs)
		if l.Status == LotExpected {
			v.Level, v.Why = level(v.Material, v.Source.State, s.history(tx, l.MaterialID, l.SupplierID), now())
			p, err := s.plans.Get(tx, v.Material.PlanID)
			if err != nil {
				return err
			}
			v.Open, _ = p.Size(l.Containers)
		}
		v.History = s.log.For(tx, "lot", id)
		return nil
	})
	return v, err
}

// LotByNumber finds a lot by the number on its label.
func (s *Service) LotByNumber(number string) (LotRow, error) {
	var row LotRow
	err := s.db.View(func(tx *store.Tx) error {
		l, ok := s.lots.First(tx, func(l Lot) bool { return same(l.Number(), number) })
		if !ok {
			return store.ErrNotFound
		}
		var err error
		row, err = s.lotRow(tx, l)
		return err
	})
	return row, err
}

// JobByNumber finds a job by its sample number.
func (s *Service) JobByNumber(number string) (Job, error) {
	var j Job
	err := s.db.View(func(tx *store.Tx) error {
		var ok bool
		if j, ok = s.jobs.First(tx, func(j Job) bool { return same(j.Number(), number) }); !ok {
			return store.ErrNotFound
		}
		return nil
	})
	return j, err
}

// JobRow is a job in a list.
type JobRow struct {
	Job Job
	LotRow
	Verdict Verdict
	Left    int // containers still to sample
}

func (s *Service) jobRow(tx *store.Tx, j Job) (JobRow, error) {
	l, err := s.lots.Get(tx, j.LotID)
	if err != nil {
		return JobRow{}, err
	}
	row, err := s.lotRow(tx, l)
	if err != nil {
		return JobRow{}, err
	}
	out := JobRow{Job: j, LotRow: row}
	if j.Status != JobDone {
		out.Verdict = s.verdict(tx, j)
		out.Left = s.draws.Count(tx, func(d Draw) bool { return d.JobID == j.ID && d.State == DrawTodo })
	}
	return out, nil
}

// Jobs lists jobs: open ones by due time first, then decided ones, newest
// first. The states "ready" and "mine" select what waits for a decision and
// what is assigned to a person.
func (s *Service) Jobs(q, state, person string) ([]JobRow, error) {
	q = strings.ToLower(q)
	var out []JobRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, j := range s.jobs.List(tx, nil) {
			switch state {
			case "", "ready":
			case "mine":
				if j.Status != JobOpen || !same(j.Assigned, person) {
					continue
				}
			default:
				if j.Status != state {
					continue
				}
			}
			row, err := s.jobRow(tx, j)
			if err != nil {
				return err
			}
			if state == "ready" && (j.Status != JobTesting || row.Verdict.Waiting > 0) {
				continue
			}
			text := strings.ToLower(strings.Join([]string{j.Number(), row.Lot.Number(), row.Lot.SupplierLot, row.Material.Label(), row.Supplier.Label(), j.Assigned}, " "))
			if strings.Contains(text, q) {
				out = append(out, row)
			}
		}
		return nil
	})
	sort.SliceStable(out, func(i, k int) bool {
		a, b := out[i].Job, out[k].Job
		if (a.Status == JobDone) != (b.Status == JobDone) {
			return b.Status == JobDone
		}
		if a.Status == JobDone {
			return a.ID > b.ID
		}
		return a.Due.Before(b.Due)
	})
	return out, err
}

// JobView is everything shown on a job page.
type JobView struct {
	JobRow
	Draws    []Draw
	Involved []string
	Composed float64 // sum of the samples taken
	History  []audit.Entry
}

// Barred reports whether a person took part and therefore cannot decide.
func (v JobView) Barred(person string) bool { return slices.Contains(v.Involved, person) }

// NeedsCOA reports whether the job compares the certificate.
func (v JobView) NeedsCOA() bool {
	return slices.ContainsFunc(v.Verdict.Lines, func(l Line) bool { return l.Test.COA })
}

// Todo lists chosen containers that are not sampled yet.
func (v JobView) Todo() []Draw {
	var out []Draw
	for _, d := range v.Draws {
		if d.State == DrawTodo {
			out = append(out, d)
		}
	}
	return out
}

// JobDetail loads a job page.
func (s *Service) JobDetail(id int64) (JobView, error) {
	var v JobView
	err := s.db.View(func(tx *store.Tx) error {
		j, err := s.jobs.Get(tx, id)
		if err != nil {
			return err
		}
		if v.JobRow, err = s.jobRow(tx, j); err != nil {
			return err
		}
		v.Verdict = s.verdict(tx, j)
		v.Draws = s.drawsOf(tx, id)
		for _, d := range v.Draws {
			v.Composed += d.Amount
		}
		v.Involved = s.involved(tx, id)
		v.History = s.log.For(tx, "job", id)
		return nil
	})
	return v, err
}

// Board is the overview of the day.
type Board struct {
	ToSample  []JobRow
	Testing   []JobRow
	Ready     []JobRow
	Expected  []LotRow // due today or late
	Soon      []LotRow // released, with retest or expiry in the warning period or past
	Late      int
	Blocked   int // lots in quarantine
	WarnDays  int64
	NoTests   []Material
	RetainDue int
}

// Board loads the overview of the day.
func (s *Service) Board() (Board, error) {
	var b Board
	err := s.db.View(func(tx *store.Tx) error {
		set := s.rules(tx)
		b.WarnDays = set.WarnDays
		for _, j := range s.jobs.List(tx, nil) {
			if j.Kept() && now().After(j.RetainUntil) {
				b.RetainDue++
			}
			if j.Status == JobDone {
				continue
			}
			row, err := s.jobRow(tx, j)
			if err != nil {
				return err
			}
			switch {
			case j.Status == JobOpen:
				b.ToSample = append(b.ToSample, row)
				if j.Late() {
					b.Late++
				}
			case row.Verdict.Waiting == 0:
				b.Ready = append(b.Ready, row)
			default:
				b.Testing = append(b.Testing, row)
			}
		}
		sort.SliceStable(b.ToSample, func(i, k int) bool { return b.ToSample[i].Job.Due.Before(b.ToSample[k].Job.Due) })
		tomorrow := Day(time.Now()).AddDate(0, 0, 1)
		limit := tomorrow.AddDate(0, 0, int(set.WarnDays))
		for _, l := range s.lots.List(tx, nil) {
			if l.Status == LotQuarantine {
				b.Blocked++
			}
			due := l.Status == LotExpected && l.Expected.Before(tomorrow)
			released := l.Status == LotReleased || l.Status == LotConditional
			soon := released && (!l.Retest.IsZero() && l.Retest.Before(limit) || !l.Expiry.IsZero() && l.Expiry.Before(limit))
			if !due && !soon {
				continue
			}
			row, err := s.lotRow(tx, l)
			if err != nil {
				return err
			}
			if due {
				b.Expected = append(b.Expected, row)
			} else {
				b.Soon = append(b.Soon, row)
			}
		}
		b.NoTests = s.materials.List(tx, func(m Material) bool {
			return m.Active && s.tests.Count(tx, func(t Test) bool { return t.MaterialID == m.ID }) == 0
		})
		return nil
	})
	return b, err
}

// DayLoad is the sampling work of one day.
type DayLoad struct {
	Day        time.Time
	Jobs       []JobRow
	Lots       []LotRow // announced
	Containers int64
	Minutes    float64
	Share      float64 // minutes / available minutes x 100
}

// Workload plans the sampling work for the coming days. Work that is late
// and deliveries that did not come yet count for today.
// Minutes = lots x setup + containers to open x minutes per container.
func (s *Service) Workload(days int) ([]DayLoad, Settings, error) {
	out := make([]DayLoad, days)
	today := Day(time.Now())
	for i := range out {
		out[i].Day = today.AddDate(0, 0, i)
	}
	var set Settings
	err := s.db.View(func(tx *store.Tx) error {
		set = s.rules(tx)
		slot := func(t time.Time) *DayLoad {
			d := Day(t)
			for i := range out {
				if !d.After(out[i].Day) {
					return &out[i]
				}
			}
			return nil
		}
		for _, j := range s.jobs.List(tx, func(j Job) bool { return j.Status == JobOpen }) {
			d := slot(j.Due)
			if d == nil {
				continue
			}
			row, err := s.jobRow(tx, j)
			if err != nil {
				return err
			}
			d.Jobs = append(d.Jobs, row)
			d.Containers += int64(row.Left)
			d.Minutes += set.SetupMinutes + float64(row.Left)*set.EachMinutes
		}
		for _, l := range s.lots.List(tx, func(l Lot) bool { return l.Status == LotExpected }) {
			d := slot(l.Expected.Add(time.Duration(set.DueHours) * time.Hour))
			if d == nil {
				continue
			}
			row, err := s.lotRow(tx, l)
			if err != nil {
				return err
			}
			p, err := s.plans.Get(tx, row.Material.PlanID)
			if err != nil {
				return err
			}
			open, _ := p.Size(l.Containers)
			d.Lots = append(d.Lots, row)
			d.Containers += open
			d.Minutes += set.SetupMinutes + float64(open)*set.EachMinutes
		}
		for i := range out {
			if set.DayMinutes > 0 {
				out[i].Share = out[i].Minutes / set.DayMinutes * 100
			}
		}
		return nil
	})
	return out, set, err
}

// Retains lists retained samples: in storage by date, or removed ones.
func (s *Service) Retains(q, state string) ([]JobRow, error) {
	q = strings.ToLower(q)
	var out []JobRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, j := range s.jobs.List(tx, func(j Job) bool { return j.RetainAmount > 0 && !j.SampledAt.IsZero() }) {
			due := now().After(j.RetainUntil)
			if state == "gone" && j.Kept() || state != "gone" && !j.Kept() || state == "due" && !due {
				continue
			}
			row, err := s.jobRow(tx, j)
			if err != nil {
				return err
			}
			if strings.Contains(strings.ToLower(strings.Join([]string{j.Number(), row.Lot.Number(), row.Lot.SupplierLot, row.Material.Label(), j.RetainPlace}, " ")), q) {
				out = append(out, row)
			}
		}
		return nil
	})
	sort.SliceStable(out, func(i, k int) bool { return out[i].Job.RetainUntil.Before(out[k].Job.RetainUntil) })
	return out, err
}

// SupplierScore is the record of one supplier in a period.
type SupplierScore struct {
	Supplier    Supplier
	Lots        int
	Released    int
	Conditional int
	Rejected    int
	Unconfirmed int // released, but the certificate was not confirmed
	Damaged     int // lots with damaged containers
}

// Accepted is lots released without condition ÷ decided lots x 100.
func (r SupplierScore) Accepted() float64 { return share(r.Released, r.Lots) }

func share(part, whole int) float64 {
	if whole == 0 {
		return 0
	}
	return float64(part) / float64(whole) * 100
}

// Count is a label with a number.
type Count struct {
	Label string
	N     int
}

// Report sums up the arrivals decided in a period.
type Report struct {
	Lots         int
	Released     int
	Hours        float64 // mean time from arrival to decision
	Sampled      float64 // mean time from arrival to the last sample
	Suppliers    []SupplierScore
	Failures     []Count
	Done, Spared int // tests done here and accepted from certificates
}

// Accepted is lots released without condition ÷ decided lots x 100.
func (r Report) Accepted() float64 { return share(r.Released, r.Lots) }

// SparedShare is tests accepted from certificates ÷ all tests x 100.
func (r Report) SparedShare() float64 { return share(r.Spared, r.Done+r.Spared) }

// Report covers first decisions of arrivals from (included) to (excluded).
func (s *Service) Report(from, to time.Time) (Report, error) {
	var r Report
	err := s.db.View(func(tx *store.Tx) error {
		scores := map[int64]*SupplierScore{}
		failures := map[string]int{}
		waited := 0
		for _, j := range s.jobs.List(tx, func(j Job) bool {
			return j.Reason == ReasonArrival && j.Status == JobDone
		}) {
			decided := j.DecidedAt
			if decided.Before(from) || !decided.Before(to) {
				continue
			}
			l, err := s.lots.Get(tx, j.LotID)
			if err != nil {
				return err
			}
			row, err := s.lotRow(tx, l)
			if err != nil {
				return err
			}
			sc := scores[l.SupplierID]
			if sc == nil {
				sc = &SupplierScore{Supplier: row.Supplier}
				scores[l.SupplierID] = sc
			}
			r.Lots++
			sc.Lots++
			v := s.verdict(tx, j)
			switch j.Outcome {
			case LotReleased:
				r.Released++
				sc.Released++
				if v.Disagree > 0 {
					sc.Unconfirmed++
				}
			case LotConditional:
				sc.Conditional++
			case LotRejected:
				sc.Rejected++
			}
			if len(l.Damaged) > 0 {
				sc.Damaged++
			}
			r.Hours += decided.Sub(l.Arrived).Hours()
			if !j.SampledAt.IsZero() {
				r.Sampled += j.SampledAt.Sub(l.Arrived).Hours()
				waited++
			}
			for _, line := range v.Lines {
				if line.Test.Own {
					r.Done++
				} else {
					r.Spared++
				}
				if line.Bad() {
					failures[row.Material.Code+": "+line.Test.Name]++
				}
			}
		}
		if r.Lots > 0 {
			r.Hours /= float64(r.Lots)
		}
		if waited > 0 {
			r.Sampled /= float64(waited)
		}
		for _, sc := range scores {
			r.Suppliers = append(r.Suppliers, *sc)
		}
		for k, n := range failures {
			r.Failures = append(r.Failures, Count{k, n})
		}
		return nil
	})
	sort.Slice(r.Suppliers, func(i, k int) bool { return r.Suppliers[i].Supplier.Code < r.Suppliers[k].Supplier.Code })
	sort.Slice(r.Failures, func(i, k int) bool {
		a, b := r.Failures[i], r.Failures[k]
		return a.N > b.N || a.N == b.N && a.Label < b.Label
	})
	return r, err
}

// TrendPoint is one lot in a trend.
type TrendPoint struct {
	Row       LotRow
	Job       Job
	Mean      float64
	Low, High float64
	COA       float64
	COASet    bool
	Own       bool
	At        time.Time
}

// Trend follows one test of a material over its lots.
type Trend struct {
	Material Material
	Tests    []string
	Spec     Spec
	Points   []TrendPoint
	N        int // lots tested here
	Mean, SD float64
}

// Trend loads the lots of a material for one number test, oldest first.
// The standard deviation is that of a sample (n - 1).
func (s *Service) Trend(materialID int64, name string) (Trend, error) {
	var t Trend
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if t.Material, err = s.materials.Get(tx, materialID); err != nil {
			return err
		}
		for _, x := range s.testsOf(tx, materialID) {
			if !x.Number() {
				continue
			}
			t.Tests = append(t.Tests, x.Name)
			if name == "" || same(name, x.Name) {
				t.Spec, name = x.Spec, x.Name
			}
		}
		if t.Spec.Name == "" {
			return nil
		}
		for _, j := range s.jobs.List(tx, func(j Job) bool { return j.Status != JobOpen }) {
			l, err := s.lots.Get(tx, j.LotID)
			if err != nil {
				return err
			}
			if l.MaterialID != materialID {
				continue
			}
			row, err := s.lotRow(tx, l)
			if err != nil {
				return err
			}
			for _, line := range s.verdict(tx, j).Lines {
				if !same(line.Test.Name, t.Spec.Name) || !line.Test.Number() || len(line.Results) == 0 && !line.Test.COASet {
					continue
				}
				t.Points = append(t.Points, TrendPoint{Row: row, Job: j, Mean: line.Mean, Low: line.Low, High: line.High,
					COA: line.Test.COAValue, COASet: line.Test.COASet, Own: len(line.Results) > 0, At: j.SampledAt})
			}
		}
		sum := 0.0
		for _, p := range t.Points {
			if p.Own {
				t.N++
				sum += p.Mean
			}
		}
		if t.N > 0 {
			t.Mean = sum / float64(t.N)
		}
		if t.N > 1 {
			sq := 0.0
			for _, p := range t.Points {
				if p.Own {
					sq += (p.Mean - t.Mean) * (p.Mean - t.Mean)
				}
			}
			t.SD = math.Sqrt(sq / float64(t.N-1))
		}
		return nil
	})
	return t, err
}

// ResultRow is one result with everything needed for an export.
type ResultRow struct {
	Row    LotRow
	Job    Job
	Test   JobTest
	Result Result
}

// ResultRows lists all results of a material, or of every material for 0.
func (s *Service) ResultRows(materialID int64) ([]ResultRow, error) {
	var out []ResultRow
	err := s.db.View(func(tx *store.Tx) error {
		for _, r := range s.results.List(tx, nil) {
			j, err := s.jobs.Get(tx, r.JobID)
			if err != nil {
				return err
			}
			l, err := s.lots.Get(tx, j.LotID)
			if err != nil {
				return err
			}
			if materialID != 0 && l.MaterialID != materialID {
				continue
			}
			row, err := s.lotRow(tx, l)
			if err != nil {
				return err
			}
			t, err := s.jobTests.Get(tx, r.TestID)
			if err != nil {
				return err
			}
			out = append(out, ResultRow{row, j, t, r})
		}
		return nil
	})
	return out, err
}

// FindIDs resolves the codes that another system uses.
func (s *Service) FindIDs(material, supplier string) (materialID, supplierID int64, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		if m, ok := s.materials.First(tx, func(m Material) bool { return same(m.Code, material) }); ok {
			materialID = m.ID
		}
		if v, ok := s.suppliers.First(tx, func(v Supplier) bool { return same(v.Code, supplier) }); ok {
			supplierID = v.ID
		}
		return nil
	})
	return materialID, supplierID, err
}
