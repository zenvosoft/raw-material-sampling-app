package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/raw-material-sampling-app/internal/platform/fault"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/store"
)

func now() time.Time { return time.Now().UTC() }

// Announce records a delivery that is on its way.
func (s *Service) Announce(actor string, l Lot) (Lot, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		m, _, err := s.checkSource(tx, l.MaterialID, l.SupplierID)
		if err != nil {
			return err
		}
		l.Status = LotExpected
		if err := s.lots.Insert(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "announced", "lot", l.ID, fmt.Sprintf("%s, %d containers, expected %s", m.Label(), l.Containers, l.Expected.Local().Format("2006-01-02")))
	})
	return l, err
}

// checkSource loads material and supplier and refuses a blocked source.
func (s *Service) checkSource(tx *store.Tx, materialID, supplierID int64) (Material, Source, error) {
	m, err := s.materials.Get(tx, materialID)
	if err != nil || !m.Active {
		return m, Source{}, fault.Invalid("material_id", "Choose an active material.")
	}
	sup, err := s.suppliers.Get(tx, supplierID)
	if err != nil || !sup.Active {
		return m, Source{}, fault.Invalid("supplier_id", "Choose an active supplier.")
	}
	src, _ := s.source(tx, materialID, supplierID)
	if src.State == SourceBlocked {
		return m, src, fault.Invalid("supplier_id", "%s is blocked for %s: %s", sup.Name, m.Code, src.Note)
	}
	return m, src, nil
}

// Arrival is what the receiver enters at the dock.
type Arrival struct {
	LotID       int64
	SupplierLot string
	Quantity    float64
	Containers  int64
	Damaged     string
	Expiry      time.Time
	Place       string
	COARef      string
	Again       bool // a second delivery of the same supplier lot
}

// Receive books the arrival of an announced lot, puts it in quarantine and
// plans the sampling. It returns the new job.
func (s *Service) Receive(actor string, a Arrival) (int64, error) {
	damaged, err := ParseNumbers("damaged", a.Damaged, a.Containers)
	if err != nil {
		return 0, err
	}
	if int64(len(damaged)) >= a.Containers {
		return 0, fault.Invalid("damaged", "All containers are damaged. Refuse the delivery and cancel the lot.")
	}
	if !a.Expiry.IsZero() && a.Expiry.Before(Day(now())) {
		return 0, fault.Invalid("expiry", "The lot has already expired. Refuse the delivery and cancel the lot.")
	}
	var job int64
	err = s.db.Update(func(tx *store.Tx) error {
		l, err := s.lots.Get(tx, a.LotID)
		if err != nil {
			return err
		}
		if l.Status != LotExpected {
			return fault.Invalid("", "Lot %s has already been received or cancelled.", l.Number())
		}
		m, src, err := s.checkSource(tx, l.MaterialID, l.SupplierID)
		if err != nil {
			return err
		}
		if old, dup := s.lots.First(tx, func(x Lot) bool {
			return x.ID != l.ID && x.MaterialID == l.MaterialID && x.SupplierID == l.SupplierID && !x.Arrived.IsZero() && same(x.SupplierLot, a.SupplierLot)
		}); dup && !a.Again {
			return fault.Invalid("supplier_lot", "This supplier lot was received before as %s (%s). Tick the box if this is a second delivery.", old.Number(), strings.ToLower(old.StatusText()))
		}
		if s.tests.Count(tx, func(t Test) bool { return t.MaterialID == m.ID }) == 0 {
			return fault.Invalid("", "Material %s has no tests yet. A quality manager must enter the specification first.", m.Code)
		}
		lvl, why := level(m, src.State, s.history(tx, m.ID, l.SupplierID), now())
		l.SupplierLot, l.Quantity, l.Containers, l.Damaged = a.SupplierLot, a.Quantity, a.Containers, damaged
		l.Expiry, l.Place, l.COARef = a.Expiry, a.Place, a.COARef
		l.Status, l.Arrived, l.ReceivedBy = LotQuarantine, now(), actor
		if err := s.lots.Update(tx, &l); err != nil {
			return err
		}
		detail := fmt.Sprintf("%d containers, %s %s, supplier lot %s", l.Containers, trim(l.Quantity), m.Unit, l.SupplierLot)
		if len(damaged) > 0 {
			detail += ", damaged: " + l.DamagedText()
		}
		if err := s.log.Add(tx, actor, "received", "lot", l.ID, detail); err != nil {
			return err
		}
		job, err = s.plan(tx, actor, l, m, Job{Reason: ReasonArrival, Level: lvl, LevelWhy: why, Excluded: damaged})
		return err
	})
	return job, err
}

// plan creates a job: it freezes the specification and draws the containers.
func (s *Service) plan(tx *store.Tx, actor string, l Lot, m Material, j Job) (int64, error) {
	p, err := s.plans.Get(tx, m.PlanID)
	if err != nil {
		return 0, err
	}
	j.LotID, j.Status, j.PlanText = l.ID, JobOpen, p.Label()+": "+p.Text()
	j.Round = int64(s.jobs.Count(tx, func(x Job) bool { return x.LotID == l.ID })) + 1
	j.Eligible = l.Containers - int64(len(j.Excluded))
	j.Open, j.Accept = p.Size(j.Eligible)
	j.RetainAmount = m.RetainAmount
	j.Due = now().Add(time.Duration(s.rules(tx).DueHours) * time.Hour)
	tests := copyTests(s.testsOf(tx, m.ID), j.Level, j.Reason)
	j.NeedEach = needEach(tests, j.RetainAmount, j.Open)
	if err := s.jobs.Insert(tx, &j); err != nil {
		return 0, err
	}
	for _, t := range tests {
		t.JobID = j.ID
		if err := s.jobTests.Insert(tx, &t); err != nil {
			return 0, err
		}
	}
	drawn := pick(l.Containers, j.Open, j.Excluded)
	for _, c := range drawn {
		if err := s.draws.Insert(tx, &Draw{JobID: j.ID, Container: c, State: DrawTodo}); err != nil {
			return 0, err
		}
	}
	return j.ID, s.log.Add(tx, actor, "planned", "job", j.ID, fmt.Sprintf("%s, %s testing (%s) Open %d of %d: containers %s", l.Number(), j.Level, j.LevelWhy, j.Open, j.Eligible, numbers(drawn)))
}

// CancelLot cancels a delivery that did not come or was refused at the dock.
func (s *Service) CancelLot(actor string, id int64, why string) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lots.Get(tx, id)
		if err != nil {
			return err
		}
		if l.Status != LotExpected {
			return fault.Invalid("", "Only an expected delivery can be cancelled. Reject a lot that has been received.")
		}
		l.Status, l.Decision = LotCancelled, why
		if err := s.lots.Update(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cancelled", "lot", id, why)
	})
}

// EditLot corrects the data of a lot. After the decision only the place and
// the order number can change.
func (s *Service) EditLot(actor string, id int64, in Lot) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lots.Get(tx, id)
		if err != nil {
			return err
		}
		if l.Status == LotCancelled {
			return fault.Invalid("", "The lot is cancelled.")
		}
		changed := !same(in.SupplierLot, l.SupplierLot) || in.Quantity != l.Quantity || !Day(in.Expiry).Equal(Day(l.Expiry))
		if l.Decided() && changed {
			return fault.Invalid("", "The lot is decided. Only the place and the order number can still be changed.")
		}
		if l.Status != LotExpected && in.SupplierLot == "" {
			return fault.Invalid("supplier_lot", "Supplier lot is required.")
		}
		detail := fmt.Sprintf("Supplier lot %s to %s, quantity %s to %s, place %s to %s", l.SupplierLot, in.SupplierLot, trim(l.Quantity), trim(in.Quantity), l.Place, in.Place)
		l.SupplierLot, l.Quantity, l.Expiry, l.Place, l.Order = in.SupplierLot, in.Quantity, in.Expiry, in.Place, in.Order
		if err := s.lots.Update(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "lot", id, detail)
	})
}

func (s *Service) openJob(tx *store.Tx, id int64) (Job, Lot, error) {
	j, err := s.jobs.Get(tx, id)
	if err != nil {
		return j, Lot{}, err
	}
	l, err := s.lots.Get(tx, j.LotID)
	if err == nil && j.Status == JobDone {
		err = fault.Invalid("", "%s is decided and can no longer be changed.", j.Number())
	}
	return j, l, err
}

func (s *Service) testsOfJob(tx *store.Tx, id int64) []JobTest {
	return s.jobTests.List(tx, func(t JobTest) bool { return t.JobID == id })
}

func (s *Service) drawsOf(tx *store.Tx, id int64) []Draw {
	list := s.draws.List(tx, func(d Draw) bool { return d.JobID == id })
	slices.SortStableFunc(list, func(a, b Draw) int { return int(a.Container - b.Container) })
	return list
}

// AssignJob says who samples and by when.
func (s *Service) AssignJob(actor string, id int64, person string, due time.Time) error {
	return s.db.Update(func(tx *store.Tx) error {
		j, _, err := s.openJob(tx, id)
		if err != nil {
			return err
		}
		if j.Status != JobOpen {
			return fault.Invalid("", "The sampling is already done.")
		}
		j.Assigned, j.Due = person, due.UTC()
		if err := s.jobs.Update(tx, &j); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "assigned", "job", id, fmt.Sprintf("%s, due %s", person, due.Local().Format("2006-01-02 15:04")))
	})
}

// TestInFull changes a reduced job to full testing before it is sampled.
func (s *Service) TestInFull(actor string, id int64, why string) error {
	return s.db.Update(func(tx *store.Tx) error {
		j, _, err := s.openJob(tx, id)
		if err != nil {
			return err
		}
		if j.Status != JobOpen || !j.Reduced() {
			return fault.Invalid("", "Only a reduced job that is not sampled yet can be changed to full testing.")
		}
		if s.draws.Count(tx, func(d Draw) bool { return d.JobID == id && d.State == DrawTaken }) > 0 {
			return fault.Invalid("", "Sampling has begun with the smaller amount. Finish it, then sample again if needed.")
		}
		tests := s.testsOfJob(tx, id)
		for i := range tests {
			if tests[i].Own {
				continue
			}
			tests[i].Own = true
			if err := s.jobTests.Update(tx, &tests[i]); err != nil {
				return err
			}
		}
		j.Level, j.LevelWhy = LevelFull, "Ordered by "+actor+": "+why
		j.NeedEach = needEach(tests, j.RetainAmount, j.Open)
		if err := s.jobs.Update(tx, &j); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed to full testing", "job", id, why)
	})
}

// Taken is one sampled container.
type Taken struct {
	DrawID  int64
	Amount  float64
	SealBad bool
	Note    string
}

// Sample records samples taken from chosen containers. With the last one the
// job moves on to testing. It returns how many containers are left.
func (s *Service) Sample(actor string, id int64, booth, retainPlace string, list []Taken) (int, error) {
	left := 0
	err := s.db.Update(func(tx *store.Tx) error {
		j, l, err := s.openJob(tx, id)
		if err != nil {
			return err
		}
		if j.Status != JobOpen {
			return fault.Invalid("", "All chosen containers have already been sampled.")
		}
		if len(list) == 0 {
			return fault.Invalid("", "Enter the amount of at least one container.")
		}
		var done []int64
		for _, t := range list {
			d, err := s.draws.Get(tx, t.DrawID)
			if err != nil {
				return err
			}
			field := fmt.Sprintf("amount_%d", d.ID)
			if d.JobID != id || d.State != DrawTodo {
				return fault.Invalid(field, "Container %d has already been sampled or replaced.", d.Container)
			}
			if t.Amount+1e-9 < j.NeedEach {
				return fault.Invalid(field, "Container %d: %s g is not enough. The tests and the retained sample need %s g from every container.", d.Container, trim(t.Amount), trim(j.NeedEach))
			}
			if t.SealBad && t.Note == "" {
				return fault.Invalid(fmt.Sprintf("note_%d", d.ID), "Container %d: describe the seal or the damage.", d.Container)
			}
			d.State, d.Amount, d.SealBad, d.Note, d.By, d.At = DrawTaken, t.Amount, t.SealBad, t.Note, actor, now()
			if err := s.draws.Update(tx, &d); err != nil {
				return err
			}
			done = append(done, d.Container)
		}
		left = s.draws.Count(tx, func(d Draw) bool { return d.JobID == id && d.State == DrawTodo })
		j.Booth = booth
		if retainPlace != "" {
			j.RetainPlace = retainPlace
		}
		if left == 0 {
			if j.RetainAmount > 0 && j.RetainPlace == "" {
				return fault.Invalid("retain_place", "Say where the retained sample is stored.")
			}
			j.Status, j.SampledBy, j.SampledAt = JobTesting, actor, now()
			if j.RetainAmount > 0 {
				from := l.Arrived
				if !l.Expiry.IsZero() {
					from = l.Expiry
				}
				j.RetainUntil = from.AddDate(0, int(s.rules(tx).RetainMonths), 0)
			}
		}
		if err := s.jobs.Update(tx, &j); err != nil {
			return err
		}
		slices.Sort(done)
		return s.log.Add(tx, actor, "sampled", "job", id, fmt.Sprintf("Containers %s in %s, %d left", numbers(done), booth, left))
	})
	return left, err
}

// ReplaceDraw exchanges a container that cannot be sampled for another one,
// drawn at random from those not chosen yet.
func (s *Service) ReplaceDraw(actor string, id int64, why string) (int64, error) {
	var job int64
	err := s.db.Update(func(tx *store.Tx) error {
		d, err := s.draws.Get(tx, id)
		if err != nil {
			return err
		}
		job = d.JobID
		j, l, err := s.openJob(tx, d.JobID)
		if err != nil {
			return err
		}
		if d.State != DrawTodo {
			return fault.Invalid("", "Container %d has already been sampled or replaced.", d.Container)
		}
		used := slices.Clone(j.Excluded)
		for _, x := range s.drawsOf(tx, j.ID) {
			used = append(used, x.Container)
		}
		next := pick(l.Containers, 1, used)
		if len(next) == 0 {
			return fault.Invalid("", "There is no other container left to draw.")
		}
		d.State, d.Note, d.By, d.At = DrawReplaced, why, actor, now()
		if err := s.draws.Update(tx, &d); err != nil {
			return err
		}
		if err := s.draws.Insert(tx, &Draw{JobID: j.ID, Container: next[0], State: DrawTodo}); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "replaced container", "job", j.ID, fmt.Sprintf("%d by %d: %s", d.Container, next[0], why))
	})
	return job, err
}

// COAEntry is one value copied from the supplier's certificate.
type COAEntry struct {
	TestID int64
	Value  float64
	Pass   bool
}

// SaveCOA records the certificate of the supplier.
func (s *Service) SaveCOA(actor string, id int64, reference string, list []COAEntry) error {
	return s.db.Update(func(tx *store.Tx) error {
		j, l, err := s.openJob(tx, id)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return fault.Invalid("", "Enter at least one value from the certificate.")
		}
		moved := l.COARef != reference
		if moved {
			l.COARef = reference
			if err := s.lots.Update(tx, &l); err != nil {
				return err
			}
		}
		var parts []string
		for _, e := range list {
			t, err := s.jobTests.Get(tx, e.TestID)
			if err != nil {
				return err
			}
			if t.JobID != j.ID || !t.COA {
				return fault.Invalid("", "The certificate is not compared for %s.", t.Name)
			}
			before := t.COAText()
			t.COASet, t.COAValue, t.COAPass, t.COABy = true, e.Value, e.Pass, actor
			if before == t.COAText() {
				continue
			}
			if err := s.jobTests.Update(tx, &t); err != nil {
				return err
			}
			text := t.Name + " " + t.COAText()
			if before != "" {
				text += " (was " + before + ")"
			}
			parts = append(parts, text)
		}
		if len(parts) == 0 && !moved {
			return fault.Invalid("", "Nothing was changed.")
		}
		return s.log.Add(tx, actor, "entered certificate", "job", id, reference+": "+strings.Join(parts, ", "))
	})
}

// Reading is one result to record.
type Reading struct {
	TestID    int64
	Container int64
	Value     float64
	Pass      bool
}

// ReadingField is the form field name of a reading.
func ReadingField(testID, container int64) string { return fmt.Sprintf("r_%d_%d", testID, container) }

// Record saves results and returns how many are outside the limits.
func (s *Service) Record(actor string, id int64, instrument, note string, list []Reading) (int, error) {
	bad := 0
	err := s.db.Update(func(tx *store.Tx) error {
		j, _, err := s.openJob(tx, id)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return fault.Invalid("", "Enter at least one result.")
		}
		draws := s.drawsOf(tx, id)
		var parts []string
		for _, in := range list {
			field := ReadingField(in.TestID, in.Container)
			t, err := s.jobTests.Get(tx, in.TestID)
			if err != nil {
				return err
			}
			switch {
			case t.JobID != id || !t.Own:
				return fault.Invalid(field, "%s is not tested on this sample.", t.Name)
			case t.Each() == (in.Container == 0):
				return fault.Invalid(field, "%s belongs to %s.", t.Name, map[bool]string{true: "single containers", false: "the composite"}[t.Each()])
			case t.Each() && !slices.ContainsFunc(draws, func(d Draw) bool { return d.Container == in.Container && d.State == DrawTaken }):
				return fault.Invalid(field, "Container %d has not been sampled.", in.Container)
			case !t.Each() && j.Status != JobTesting:
				return fault.Invalid(field, "The composite exists only after all chosen containers are sampled.")
			}
			if _, dup := s.results.First(tx, func(r Result) bool {
				return r.JobID == id && r.TestID == t.ID && r.Container == in.Container && r.VoidBy == ""
			}); dup {
				return fault.Invalid(field, "%s already has a result for %s.", t.Name, strings.ToLower(containerText(in.Container)))
			}
			r := Result{JobID: id, TestID: t.ID, Container: in.Container, Value: in.Value, OK: in.Pass, Instrument: instrument, Note: note, By: actor}
			text := "fail"
			if t.Number() {
				r.OK, text = t.Within(in.Value), trim(in.Value)
			} else if r.OK {
				r.Value, text = 0, "pass"
			}
			if !r.OK {
				bad++
			}
			if err := s.results.Insert(tx, &r); err != nil {
				return err
			}
			parts = append(parts, fmt.Sprintf("%s %s %s", t.Name, strings.ToLower(r.ContainerText()), text))
		}
		return s.log.Add(tx, actor, "recorded", "job", id, strings.Join(parts, "; "))
	})
	return bad, err
}

// VoidResult takes a wrong entry out of the evaluation. It stays visible.
func (s *Service) VoidResult(actor string, id int64, why string) (int64, error) {
	var job int64
	err := s.db.Update(func(tx *store.Tx) error {
		r, err := s.results.Get(tx, id)
		if err != nil {
			return err
		}
		job = r.JobID
		if _, _, err := s.openJob(tx, r.JobID); err != nil {
			return err
		}
		if r.VoidBy != "" {
			return fault.Invalid("", "The result is already void.")
		}
		if r.By == actor {
			return fault.Invalid("", "Another quality manager must void a result that you entered yourself.")
		}
		t, err := s.jobTests.Get(tx, r.TestID)
		if err != nil {
			return err
		}
		r.VoidBy, r.VoidWhy = actor, why
		if err := s.results.Update(tx, &r); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "voided result", "job", r.JobID, fmt.Sprintf("%s %s %s: %s", t.Name, strings.ToLower(r.ContainerText()), trim(r.Value), why))
	})
	return job, err
}

// involved lists who worked on a job. These people cannot decide it.
func (s *Service) involved(tx *store.Tx, id int64) []string {
	var who []string
	add := func(name string) {
		if name != "" && !slices.Contains(who, name) {
			who = append(who, name)
		}
	}
	for _, d := range s.drawsOf(tx, id) {
		add(d.By)
	}
	for _, r := range s.results.List(tx, func(r Result) bool { return r.JobID == id }) {
		add(r.By)
	}
	for _, t := range s.testsOfJob(tx, id) {
		add(t.COABy)
	}
	return who
}

func (s *Service) verdict(tx *store.Tx, j Job) Verdict {
	return evaluate(j, s.testsOfJob(tx, j.ID), s.drawsOf(tx, j.ID), s.results.List(tx, func(r Result) bool { return r.JobID == j.ID }))
}

// Decide ends a job and sets the state of the lot. outcome is LotReleased,
// LotConditional or LotRejected; the results limit which one is possible.
func (s *Service) Decide(actor string, id int64, outcome, note, reference string) error {
	return s.db.Update(func(tx *store.Tx) error {
		j, l, err := s.openJob(tx, id)
		if err != nil {
			return err
		}
		if slices.Contains(s.involved(tx, id), actor) {
			return fault.Invalid("", "You took part in this sampling or testing. Another quality manager must decide.")
		}
		m, err := s.materials.Get(tx, l.MaterialID)
		if err != nil {
			return err
		}
		v := s.verdict(tx, j)
		switch outcome {
		case LotReleased:
			if !v.CanRelease {
				return fault.Invalid("", "The lot cannot be released. %s", v.Text)
			}
		case LotConditional:
			if !v.CanCondition {
				return fault.Invalid("", "A release with condition is for a complete job with failed tests that are not critical. %s", v.Text)
			}
			if note == "" || reference == "" {
				return fault.Invalid("reference", "Enter the condition and the deviation number.")
			}
		case LotRejected:
			if note == "" {
				return fault.Invalid("note", "Enter the reason for the rejection.")
			}
		default:
			return fault.Invalid("outcome", "Choose a decision.")
		}
		if outcome != LotRejected && !l.Expiry.IsZero() && Day(l.Expiry).Before(Day(now())) {
			return fault.Invalid("", "The lot has expired and can only be rejected.")
		}
		j.Status, j.Outcome, j.DecidedBy, j.DecidedAt, j.Decision = JobDone, outcome, actor, now(), note
		if err := s.jobs.Update(tx, &j); err != nil {
			return err
		}
		l.Status, l.DecidedBy, l.DecidedAt, l.Decision, l.Reference = outcome, actor, now(), note, reference
		// Only the arrival says something about the certificate. A stored lot that
		// fails later still counts against the supplier's record.
		if j.Reason == ReasonArrival {
			l.Clean = outcome == LotReleased && v.Disagree == 0
		} else if outcome != LotReleased {
			l.Clean = false
		}
		l.Retest = time.Time{}
		if outcome != LotRejected && m.RetestMonths > 0 {
			l.Retest = Day(now()).AddDate(0, int(m.RetestMonths), 0)
		}
		if err := s.lots.Update(tx, &l); err != nil {
			return err
		}
		detail := v.Text
		if reference != "" {
			detail += " " + reference
		}
		if note != "" {
			detail += " " + note
		}
		if err := s.log.Add(tx, actor, outcome, "job", j.ID, detail); err != nil {
			return err
		}
		return s.log.Add(tx, actor, outcome, "lot", l.ID, j.Number()+": "+detail)
	})
}

// SampleAgain puts a decided lot back in quarantine and plans a new full
// sampling: a retest of stored material, or a repetition with a reason.
func (s *Service) SampleAgain(actor string, id int64, reason, note, empty string) (int64, error) {
	var job int64
	err := s.db.Update(func(tx *store.Tx) error {
		l, err := s.lots.Get(tx, id)
		if err != nil {
			return err
		}
		if !l.Decided() {
			return fault.Invalid("", "The lot is not decided yet.")
		}
		if reason == ReasonRetest && l.Status == LotRejected {
			return fault.Invalid("reason", "A rejected lot is not retested. Choose sampling again and name the cause.")
		}
		if reason == ReasonRepeat && note == "" {
			return fault.Invalid("note", "Say why the lot is sampled again.")
		}
		excluded, err := ParseNumbers("empty", empty, l.Containers)
		if err != nil {
			return err
		}
		for _, n := range l.Damaged {
			if !slices.Contains(excluded, n) {
				excluded = append(excluded, n)
			}
		}
		slices.Sort(excluded)
		if int64(len(excluded)) >= l.Containers {
			return fault.Invalid("empty", "No container is left to sample.")
		}
		m, err := s.materials.Get(tx, l.MaterialID)
		if err != nil {
			return err
		}
		if s.tests.Count(tx, func(t Test) bool { return t.MaterialID == m.ID }) == 0 {
			return fault.Invalid("", "Material %s has no tests.", m.Code)
		}
		before := l.StatusText()
		l.Status = LotQuarantine
		if err := s.lots.Update(tx, &l); err != nil {
			return err
		}
		if err := s.log.Add(tx, actor, "back to quarantine", "lot", id, before+". "+note); err != nil {
			return err
		}
		job, err = s.plan(tx, actor, l, m, Job{Reason: reason, ReasonNote: note, Level: LevelFull, LevelWhy: "A stored lot is always tested in full.", Excluded: excluded})
		return err
	})
	return job, err
}

// DisposeRetain records that a retained sample was thrown away or used up.
func (s *Service) DisposeRetain(actor string, id int64, note string, early bool) error {
	return s.db.Update(func(tx *store.Tx) error {
		j, err := s.jobs.Get(tx, id)
		if err != nil {
			return err
		}
		if !j.Kept() {
			return fault.Invalid("", "There is no retained sample in storage for %s.", j.Number())
		}
		if now().Before(j.RetainUntil) && !early {
			return fault.Invalid("", "The sample must be kept until %s. Only a quality manager can release it earlier.", j.RetainUntil.Local().Format("2006-01-02"))
		}
		j.RetainGone, j.RetainGoneBy, j.RetainNote = now(), actor, note
		if err := s.jobs.Update(tx, &j); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "removed retained sample", "job", id, note)
	})
}
