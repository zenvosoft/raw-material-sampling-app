package domain

import (
	"slices"
	"testing"
	"time"
)

func TestPlanSize(t *testing.T) {
	table := Plan{Kind: PlanTable, Table: "8, 2, 0\n25, 3, 0\n150, 8, 1\nmore, 13, 2"}
	cases := []struct {
		plan         Plan
		n            int64
		open, accept int64
	}{
		{Plan{Kind: PlanAll}, 7, 7, 0},
		{Plan{Kind: PlanRoot, Factor: 1, Plus: 1}, 40, 8, 0}, // 1 + 6.32
		{Plan{Kind: PlanRoot, Factor: 1, Plus: 1}, 9, 4, 0},  // exactly 4
		{Plan{Kind: PlanRoot, Factor: 0.4}, 25, 2, 0},        // exactly 2
		{Plan{Kind: PlanRoot, Factor: 1, Plus: 1}, 1, 1, 0},
		{Plan{Kind: PlanFixed, Count: 5}, 3, 3, 0},
		{Plan{Kind: PlanPercent, Percent: 10}, 41, 5, 0},
		{table, 8, 2, 0},
		{table, 9, 3, 0},
		{table, 1, 1, 0},
		{table, 151, 13, 2},
	}
	for _, c := range cases {
		if open, accept := c.plan.Size(c.n); open != c.open || accept != c.accept {
			t.Errorf("%s of %d: got %d, %d want %d, %d", c.plan.Kind, c.n, open, accept, c.open, c.accept)
		}
	}
}

func TestTableErrors(t *testing.T) {
	for _, bad := range []string{"", "8, 2", "8, 2, 0", "8, 0, 0\nmore, 2, 0", "8, 2, 2\nmore, 3, 0", "8, 2, 0\n8, 3, 0\nmore, 4, 0", "x, 2, 0\nmore, 4, 0"} {
		if _, err := parseTable(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestNumbers(t *testing.T) {
	got, err := ParseNumbers("f", "9, 3 7-8,3", 10)
	if err != nil || !slices.Equal(got, []int64{3, 7, 8, 9}) || numbers(got) != "3, 7-9" {
		t.Fatal(got, err, numbers(got))
	}
	for _, bad := range []string{"0", "11", "5-3", "a"} {
		if _, err := ParseNumbers("f", bad, 10); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

func TestPickLeavesOutExcluded(t *testing.T) {
	seen := map[int64]bool{}
	for range 300 {
		list := pick(6, 2, []int64{2, 5})
		if len(list) != 2 || list[0] == list[1] || slices.Contains(list, 2) || slices.Contains(list, 5) {
			t.Fatal(list)
		}
		seen[list[0]], seen[list[1]] = true, true
	}
	if len(seen) != 4 {
		t.Errorf("only %d of 4 containers were ever drawn", len(seen))
	}
}

func TestNeedEach(t *testing.T) {
	tests := []JobTest{
		{Own: true, Spec: Spec{Scope: ScopeEach, Amount: 1}},
		{Own: true, Spec: Spec{Scope: ScopeComposite, Amount: 20}},
		{Own: false, Spec: Spec{Scope: ScopeComposite, Amount: 500}},
	}
	if got := needEach(tests, 100, 8); got != 16 { // 1 + 120/8
		t.Error(got)
	}
	if got := needEach(tests, 100, 7); got != 18.2 { // 1 + 17.142…
		t.Error(got)
	}
}

func TestEvaluateCounted(t *testing.T) {
	job := Job{Status: JobTesting, Accept: 1}
	draws := []Draw{{Container: 1}, {Container: 2}, {Container: 3}, {Container: 9, State: DrawReplaced}}
	test := JobTest{Own: true, Spec: Spec{Kind: KindCheck, Scope: ScopeEach, Counted: true}}
	results := []Result{{Container: 1, OK: true}, {Container: 2}, {Container: 3, OK: true}}
	if v := evaluate(job, []JobTest{test}, draws, results); !v.CanRelease || v.Lines[0].State != LineCounted {
		t.Errorf("one failure of three is accepted: %+v", v)
	}
	results[2].OK = false
	if v := evaluate(job, []JobTest{test}, draws, results); v.CanRelease || !v.CanCondition {
		t.Errorf("two failures are too many: %+v", v)
	}
	test.Critical = true
	if v := evaluate(job, []JobTest{test}, draws, results); v.CanCondition {
		t.Error("a critical failure allows only rejection")
	}
}

func TestEvaluateCertificate(t *testing.T) {
	job := Job{Status: JobTesting}
	test := JobTest{Own: true, COASet: true, COAValue: 99.5, Spec: Spec{Kind: KindNumber, HasMin: true, Min: 98, COA: true, COATol: 0.5}}
	v := evaluate(job, []JobTest{test}, nil, []Result{{Value: 98.9, OK: true}})
	if !v.CanRelease || v.Disagree != 1 {
		t.Errorf("passes, but does not confirm the certificate: %+v", v)
	}
	test.Own, test.COAValue = false, 97
	if v := evaluate(job, []JobTest{test}, nil, nil); v.CanRelease || v.Lines[0].State != LineCOABad {
		t.Errorf("a certificate outside our limits is no pass: %+v", v)
	}
}

func TestLevel(t *testing.T) {
	now := time.Now()
	m := Material{QualifyLots: 3, FullEvery: 5, GapMonths: 12}
	h := history{streak: 3, sinceFull: 0, last: now.AddDate(0, -1, 0)}
	check := func(want string, m Material, state string, h history) {
		t.Helper()
		if got, why := level(m, state, h, now); got != want {
			t.Errorf("got %s (%s), want %s", got, why, want)
		}
	}
	check(LevelReduced, m, SourceApproved, h)
	check(LevelFull, m, SourceTrial, h)
	check(LevelFull, m, SourceApproved, history{streak: 2, last: now})
	check(LevelReduced, m, SourceApproved, history{streak: 6, sinceFull: 3, last: now})
	check(LevelFull, m, SourceApproved, history{streak: 7, sinceFull: 4, last: now})
	check(LevelFull, m, SourceApproved, history{streak: 9, last: now.AddDate(-2, 0, 0)})
	check(LevelFull, Material{}, SourceApproved, h)
}
