package domain

import (
	"encoding/csv"
	"fmt"
	"sort"
	"strings"

	"zenvosoft.com/raw-material-sampling-app/internal/platform/audit"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/fault"
	"zenvosoft.com/raw-material-sampling-app/internal/platform/store"
)

// Service is the entry point to all operations.
type Service struct {
	db        *store.DB
	log       *audit.Log
	settings  *store.Table[Settings, *Settings]
	plans     *store.Table[Plan, *Plan]
	materials *store.Table[Material, *Material]
	tests     *store.Table[Test, *Test]
	suppliers *store.Table[Supplier, *Supplier]
	sources   *store.Table[Source, *Source]
	lots      *store.Table[Lot, *Lot]
	jobs      *store.Table[Job, *Job]
	jobTests  *store.Table[JobTest, *JobTest]
	draws     *store.Table[Draw, *Draw]
	results   *store.Table[Result, *Result]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log,
		settings:  store.NewTable[Settings](db, "settings"),
		plans:     store.NewTable[Plan](db, "plans"),
		materials: store.NewTable[Material](db, "materials"),
		tests:     store.NewTable[Test](db, "tests"),
		suppliers: store.NewTable[Supplier](db, "suppliers"),
		sources:   store.NewTable[Source](db, "sources"),
		lots:      store.NewTable[Lot](db, "lots"),
		jobs:      store.NewTable[Job](db, "jobs"),
		jobTests:  store.NewTable[JobTest](db, "job_tests"),
		draws:     store.NewTable[Draw](db, "draws"),
		results:   store.NewTable[Result](db, "results"),
	}
}

func (s *Service) rules(tx *store.Tx) Settings {
	if v, ok := s.settings.First(tx, nil); ok {
		return v
	}
	return defaults()
}

// Settings returns the rules of the site.
func (s *Service) Settings() (Settings, error) {
	var v Settings
	err := s.db.View(func(tx *store.Tx) error {
		v = s.rules(tx)
		return nil
	})
	return v, err
}

// SaveSettings replaces the rules of the site.
func (s *Service) SaveSettings(actor string, v Settings) error {
	return s.db.Update(func(tx *store.Tx) error {
		var err error
		if old, ok := s.settings.First(tx, nil); ok {
			v.Meta = old.Meta
			err = s.settings.Update(tx, &v)
		} else {
			err = s.settings.Insert(tx, &v)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "settings", v.ID, fmt.Sprintf("Due %d h, day %s min, retained %d months", v.DueHours, trim(v.DayMinutes), v.RetainMonths))
	})
}

// SavePlan adds or changes a sampling plan. Jobs that exist keep the number
// of containers they were planned with.
func (s *Service) SavePlan(actor string, p Plan) (int64, error) {
	switch p.Kind {
	case PlanRoot:
		if p.Factor <= 0 {
			return 0, fault.Invalid("factor", "Enter a factor above zero.")
		}
	case PlanFixed:
		if p.Count < 1 {
			return 0, fault.Invalid("count", "Enter how many containers to open.")
		}
	case PlanPercent:
		if p.Percent <= 0 {
			return 0, fault.Invalid("percent", "Enter a percentage above zero.")
		}
	case PlanTable:
		if _, err := parseTable(p.Table); err != nil {
			return 0, err
		}
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.plans.First(tx, func(x Plan) bool { return x.ID != p.ID && same(x.Code, p.Code) }); dup {
			return fault.Invalid("code", "Plan %s already exists.", p.Code)
		}
		action := "changed"
		var err error
		if p.ID == 0 {
			action, p.Active = "created", true
			err = s.plans.Insert(tx, &p)
		} else {
			old, gerr := s.plans.Get(tx, p.ID)
			if gerr != nil {
				return gerr
			}
			if m, used := s.materials.First(tx, func(m Material) bool { return m.Active && m.PlanID == p.ID }); used && !p.Active {
				return fault.Invalid("active", "Material %s still uses this plan.", m.Code)
			}
			p.Meta = old.Meta
			err = s.plans.Update(tx, &p)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "plan", p.ID, p.Label()+": "+p.Text())
	})
	return p.ID, err
}

// Plans lists sampling plans by code.
func (s *Service) Plans() ([]Plan, error) {
	var out []Plan
	err := s.db.View(func(tx *store.Tx) error {
		out = s.plans.List(tx, nil)
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// Plan returns one sampling plan.
func (s *Service) Plan(id int64) (p Plan, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		p, err = s.plans.Get(tx, id)
		return err
	})
	return p, err
}

// SaveMaterial adds or changes a material.
func (s *Service) SaveMaterial(actor string, m Material) (int64, error) {
	if m.QualifyLots > 0 && m.FullEvery < 2 {
		return 0, fault.Invalid("full_every", "With reduced testing, enter after how many lots a full test is done again: 2 or more.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if err := s.saveMaterial(tx, &m); err != nil {
			return err
		}
		action := "changed"
		if m.Version == 1 {
			action = "created"
		}
		return s.log.Add(tx, actor, action, "material", m.ID, m.Label())
	})
	return m.ID, err
}

func (s *Service) saveMaterial(tx *store.Tx, m *Material) error {
	if _, dup := s.materials.First(tx, func(x Material) bool { return x.ID != m.ID && same(x.Code, m.Code) }); dup {
		return fault.Invalid("code", "Material %s already exists.", m.Code)
	}
	if p, err := s.plans.Get(tx, m.PlanID); err != nil || !p.Active {
		return fault.Invalid("plan_id", "Choose an active sampling plan.")
	}
	if m.ID == 0 {
		m.Active = true
		return s.materials.Insert(tx, m)
	}
	old, err := s.materials.Get(tx, m.ID)
	if err != nil {
		return err
	}
	if m.QualifyLots > 0 {
		if t, bad := s.tests.First(tx, func(t Test) bool { return t.MaterialID == m.ID && !t.Always && !t.COA }); bad {
			return fault.Invalid("qualify_lots", "Test %s would be left out on reduced lots, but the certificate gives no value for it.", t.Name)
		}
	}
	m.Meta = old.Meta
	return s.materials.Update(tx, m)
}

// ImportMaterials reads lines "code, name, unit, plan code" and adds the
// materials. Either all lines are added or none.
func (s *Service) ImportMaterials(actor, text string) (int, error) {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\ufeff")))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	rows, err := r.ReadAll()
	if err != nil {
		return 0, fault.Invalid("text", "The text is not valid CSV: %v", err)
	}
	n := 0
	err = s.db.Update(func(tx *store.Tx) error {
		for i, row := range rows {
			if i == 0 && len(row) > 0 && same(row[0], "code") {
				continue
			}
			if len(row) != 4 {
				return fault.Invalid("text", "Line %d must have four values: code, name, unit, plan.", i+1)
			}
			for k := range row {
				row[k] = strings.TrimSpace(row[k])
			}
			if row[0] == "" || row[1] == "" || row[2] == "" || len([]rune(row[0])) > 30 || len([]rune(row[1])) > 120 || len([]rune(row[2])) > 12 {
				return fault.Invalid("text", "Line %d: code, name or unit is missing or too long.", i+1)
			}
			p, ok := s.plans.First(tx, func(p Plan) bool { return p.Active && same(p.Code, row[3]) })
			if !ok {
				return fault.Invalid("text", "Line %d: there is no active plan %q.", i+1, row[3])
			}
			m := Material{Code: row[0], Name: row[1], Unit: row[2], PlanID: p.ID}
			if err := s.saveMaterial(tx, &m); err != nil {
				return fault.Invalid("text", "Line %d: %v", i+1, err)
			}
			n++
		}
		if n == 0 {
			return fault.Invalid("text", "There is no material in the text.")
		}
		return s.log.Add(tx, actor, "imported", "material", 0, fmt.Sprintf("%d materials", n))
	})
	return n, err
}

// Materials lists materials that match a search.
func (s *Service) Materials(q string) ([]Material, error) {
	q = strings.ToLower(q)
	var out []Material
	err := s.db.View(func(tx *store.Tx) error {
		out = s.materials.List(tx, func(m Material) bool { return strings.Contains(strings.ToLower(m.Label()), q) })
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

func (s *Service) testsOf(tx *store.Tx, materialID int64) []Test {
	list := s.tests.List(tx, func(t Test) bool { return t.MaterialID == materialID })
	sort.SliceStable(list, func(i, j int) bool { return list[i].Position < list[j].Position })
	return list
}

// SaveTest adds or changes a line of the specification.
func (s *Service) SaveTest(actor string, t Test) error {
	if t.Number() {
		t.Expected = ""
		if t.HasMin && t.HasMax && t.Min > t.Max {
			return fault.Invalid("max", "The upper limit is below the lower limit.")
		}
		if t.Critical && !t.HasMin && !t.HasMax {
			return fault.Invalid("critical", "A critical test needs a limit.")
		}
	} else {
		t.HasMin, t.HasMax, t.Min, t.Max, t.Unit, t.COATol = false, false, 0, 0, "", 0
		if t.Expected == "" {
			return fault.Invalid("expected", "Describe what is accepted, for example: white powder, no lumps.")
		}
	}
	if t.Counted && !t.Each() {
		return fault.Invalid("counted", "Only a test on every opened container can be counted.")
	}
	if t.Counted && t.Critical {
		return fault.Invalid("counted", "A critical test allows no failure, so it cannot be counted.")
	}
	if t.COATol > 0 && !t.COA {
		return fault.Invalid("coa_tol", "A difference can be compared only when the certificate gives a value.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		action := "added test"
		if t.ID != 0 {
			old, err := s.tests.Get(tx, t.ID)
			if err != nil {
				return err
			}
			t.Meta, t.MaterialID, action = old.Meta, old.MaterialID, "changed test"
		}
		m, err := s.materials.Get(tx, t.MaterialID)
		if err != nil {
			return err
		}
		if m.QualifyLots > 0 && !t.Always && !t.COA {
			return fault.Invalid("coa", "A test that is left out on reduced lots needs a value on the certificate.")
		}
		if _, dup := s.tests.First(tx, func(x Test) bool { return x.ID != t.ID && x.MaterialID == t.MaterialID && same(x.Name, t.Name) }); dup {
			return fault.Invalid("name", "The material already has a test %s.", t.Name)
		}
		if t.ID == 0 {
			err = s.tests.Insert(tx, &t)
		} else {
			err = s.tests.Update(tx, &t)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "material", m.ID, t.Name+": "+t.Limits())
	})
}

// Test returns one line of a specification with its material.
func (s *Service) Test(id int64) (t Test, m Material, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		if t, err = s.tests.Get(tx, id); err != nil {
			return err
		}
		m, err = s.materials.Get(tx, t.MaterialID)
		return err
	})
	return t, m, err
}

// DeleteTest removes a test from the specification. Jobs keep their copy.
func (s *Service) DeleteTest(actor string, id int64) (int64, error) {
	var material int64
	err := s.db.Update(func(tx *store.Tx) error {
		t, err := s.tests.Get(tx, id)
		if err != nil {
			return err
		}
		material = t.MaterialID
		if err := s.tests.Delete(tx, id); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "removed test", "material", material, t.Name+": "+t.Limits())
	})
	return material, err
}

// SaveSupplier adds or changes a supplier.
func (s *Service) SaveSupplier(actor string, v Supplier) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.suppliers.First(tx, func(x Supplier) bool { return x.ID != v.ID && same(x.Code, v.Code) }); dup {
			return fault.Invalid("code", "Supplier %s already exists.", v.Code)
		}
		action := "changed"
		var err error
		if v.ID == 0 {
			action, v.Active = "created", true
			err = s.suppliers.Insert(tx, &v)
		} else {
			old, gerr := s.suppliers.Get(tx, v.ID)
			if gerr != nil {
				return gerr
			}
			v.Meta = old.Meta
			err = s.suppliers.Update(tx, &v)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "supplier", v.ID, v.Label())
	})
}

// Suppliers lists suppliers by code.
func (s *Service) Suppliers() ([]Supplier, error) {
	var out []Supplier
	err := s.db.View(func(tx *store.Tx) error {
		out = s.suppliers.List(tx, nil)
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, err
}

// Supplier returns one supplier.
func (s *Service) Supplier(id int64) (v Supplier, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		v, err = s.suppliers.Get(tx, id)
		return err
	})
	return v, err
}

func (s *Service) source(tx *store.Tx, materialID, supplierID int64) (Source, bool) {
	return s.sources.First(tx, func(x Source) bool { return x.MaterialID == materialID && x.SupplierID == supplierID })
}

// SaveSource sets the approval of a supplier for a material.
func (s *Service) SaveSource(actor string, v Source) error {
	return s.db.Update(func(tx *store.Tx) error {
		m, err := s.materials.Get(tx, v.MaterialID)
		if err != nil {
			return err
		}
		sup, err := s.suppliers.Get(tx, v.SupplierID)
		if err != nil {
			return fault.Invalid("supplier_id", "Choose a supplier from the list.")
		}
		if v.State == SourceBlocked && v.Note == "" {
			return fault.Invalid("note", "Say why the supplier is blocked.")
		}
		if old, ok := s.source(tx, v.MaterialID, v.SupplierID); ok {
			v.Meta = old.Meta
			err = s.sources.Update(tx, &v)
		} else {
			err = s.sources.Insert(tx, &v)
		}
		if err != nil {
			return err
		}
		detail := sup.Label() + ": " + v.State
		if v.Note != "" {
			detail += ", " + v.Note
		}
		return s.log.Add(tx, actor, "set supplier", "material", m.ID, detail)
	})
}

// history reads the decided and open arrivals of one source.
func (s *Service) history(tx *store.Tx, materialID, supplierID int64) history {
	var h history
	lots := s.lots.List(tx, func(l Lot) bool {
		return l.MaterialID == materialID && l.SupplierID == supplierID && !l.Arrived.IsZero()
	})
	decided := []Lot{}
	for _, l := range lots {
		if l.Decided() {
			decided = append(decided, l)
		}
		if l.Arrived.After(h.last) {
			h.last = l.Arrived
		}
		j, ok := s.jobs.First(tx, func(j Job) bool { return j.LotID == l.ID && j.Reason == ReasonArrival })
		if ok && j.Reduced() {
			h.sinceFull++
		} else if ok {
			h.sinceFull = 0
		}
	}
	sort.SliceStable(decided, func(i, j int) bool { return decided[i].DecidedAt.After(decided[j].DecidedAt) })
	for _, l := range decided {
		if !l.Clean {
			break
		}
		h.streak++
	}
	return h
}

// SourceRow is a supplier of a material with its current testing level.
type SourceRow struct {
	Source   Source
	Supplier Supplier
	Level    string
	Why      string
}

// MaterialView is everything shown on a material page.
type MaterialView struct {
	Material Material
	Plan     Plan
	Tests    []Test
	Sources  []SourceRow
	Lots     []LotRow
	Need     float64 // gram from every container, for the example lot
	Example  int64
	Opened   int64
	History  []audit.Entry
}

// MaterialDetail loads a material page.
func (s *Service) MaterialDetail(id int64) (MaterialView, error) {
	v := MaterialView{Example: 40}
	err := s.db.View(func(tx *store.Tx) error {
		var err error
		if v.Material, err = s.materials.Get(tx, id); err != nil {
			return err
		}
		if v.Plan, err = s.plans.Get(tx, v.Material.PlanID); err != nil {
			return err
		}
		v.Tests = s.testsOf(tx, id)
		v.Opened, _ = v.Plan.Size(v.Example)
		v.Need = needEach(copyTests(v.Tests, LevelFull, ReasonArrival), v.Material.RetainAmount, v.Opened)
		for _, src := range s.sources.List(tx, func(x Source) bool { return x.MaterialID == id }) {
			row := SourceRow{Source: src}
			if row.Supplier, err = s.suppliers.Get(tx, src.SupplierID); err != nil {
				return err
			}
			row.Level, row.Why = level(v.Material, src.State, s.history(tx, id, src.SupplierID), now())
			v.Sources = append(v.Sources, row)
		}
		lots := s.lots.List(tx, func(l Lot) bool { return l.MaterialID == id })
		for i := len(lots) - 1; i >= 0 && len(v.Lots) < 10; i-- {
			row, err := s.lotRow(tx, lots[i])
			if err != nil {
				return err
			}
			v.Lots = append(v.Lots, row)
		}
		v.History = s.log.For(tx, "material", id)
		return nil
	})
	return v, err
}

// copyTests freezes the specification for a job. A retest or repeated
// sampling is always done here, without the certificate of the delivery.
func copyTests(list []Test, lvl, reason string) []JobTest {
	out := make([]JobTest, 0, len(list))
	for _, t := range list {
		c := JobTest{Spec: t.Spec, Own: lvl == LevelFull || t.Always}
		if reason != ReasonArrival {
			c.Own, c.COA = true, false
		}
		out = append(out, c)
	}
	return out
}
