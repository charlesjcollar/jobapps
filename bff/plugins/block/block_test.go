package block

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/greenhouse"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

func job(title, location, function string, remote bool) greenhouse.Job {
	var j greenhouse.Job
	j.Title = title
	j.Location.Name = location
	j.Metadata = append(j.Metadata,
		struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		}{functionField, function},
		struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		}{remoteField, remote},
	)
	return j
}

const us = "Bay Area, CA, United States of America"

func TestCheck(t *testing.T) {
	cases := []struct {
		j          greenhouse.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		{job("Senior Software Engineer, Payments", us, "Software Engineering", true), "", ""},
		{job("Software Engineer, Data Platform", "New York, NY, United States of America", "Software Engineering", true), "", ""},
		{job("Senior Full-Stack Engineer", "Seattle, WA, USA", "Software Engineering", true), "", ""},
		{job("Senior Software Engineer, Android", us, "Software Engineering", true), "", `"Android"`},
		{job("Software Engineer, Front-End", us, "Software Engineering", true), "", `"Front-End"`},
		{job("Software Engineer (Contract)", us, "Software Engineering", true), "", `"Contract"`},

		{job("Senior Software Engineer", us, "Artificial Intelligence", true), "", `function is "Artificial Intelligence"`},
		{job("Senior Software Engineer", us, "Software Engineering", false), "", "not open to remote"},
		{job("Senior Software Engineer", "Toronto, Ontario, Canada", "Software Engineering", true), "", "isn't in"},
		{job("Senior Software Engineer", "Melbourne, Australia", "Software Engineering", true), "", "isn't in"},

		{job("Staff Software Engineer, Banking", us, "Software Engineering", true), "", "doesn't start"},
		{job("Staff iOS Software Engineer", us, "Software Engineering", true), "", "doesn't start"},
		{job("Engineering Manager - Finance", us, "Software Engineering", true), "", "doesn't start"},
		{job("Senior Security Engineer", us, "Software Engineering", true), "", "doesn't start"},
		{job("Senior Software Engineer, Security", us, "Software Engineering", true), "", `"Security"`},
		{job("Software Engineer Intern", us, "Software Engineering", true), "", `"Intern"`},

		{job("Senior Software Engineer", us, "Software Engineering", true), "6+ years of professional experience", ""},
		{job("Senior Software Engineer", us, "Software Engineering", true), "8+ years of professional software engineering experience", "8+ years"},
	}
	for _, c := range cases {
		got := Criteria.Check(c.j, c.text)
		if c.wantReject == "" && got != "" {
			t.Errorf("%q @ %q: rejected (%s), want kept", c.j.Title, c.j.Location.Name, got)
		}
		if c.wantReject != "" && !strings.Contains(got, c.wantReject) {
			t.Errorf("%q @ %q: got %q, want rejection containing %q", c.j.Title, c.j.Location.Name, got, c.wantReject)
		}
	}
}

func fastWeb() *web.Client {
	w := web.New()
	w.MinInterval = 0
	w.BaseBackoff = time.Millisecond
	w.MaxRetries = 1
	return w
}

func fixtureServer(t *testing.T) *httptest.Server {
	t.Helper()
	fixture, err := os.ReadFile("testdata/jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/boards/block/jobs" || r.URL.Query().Get("content") != "true" {
			http.NotFound(w, r)
			return
		}
		w.Write(fixture)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestScan(t *testing.T) {
	jobs, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 {
		for _, j := range jobs {
			t.Logf("kept %s", j.JobTitle)
		}
		t.Fatalf("kept %d jobs, want 2", len(jobs))
	}

	a := jobs[0]
	if a.CompanyName != "Cash App" || a.PostingID != "8000001" || a.JobTitle != "Senior Software Engineer, Example Payments" ||
		a.Link != "https://block.xyz/careers/jobs/8000001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-10-05" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if a.Location == nil || *a.Location != "Remote (US)" {
		t.Errorf("location = %v", a.Location)
	}
	// Lowest US zone minimum to highest maximum; the CAD range is ignored.
	if a.SalaryRange == nil || *a.SalaryRange != "$170,000 – $300,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}

	// No brand: saved as Block. No zone ranges: salary from the description.
	b := jobs[1]
	if b.CompanyName != "Block" || b.PostingID != "8000002" {
		t.Errorf("job 2 = %+v", b)
	}
	if b.SalaryRange == nil || *b.SalaryRange != "$150,000 – $190,000" {
		t.Errorf("job 2 salary = %v", b.SalaryRange)
	}
}

// recordingExpirer returns fixed saved jobs per company and records what gets
// expired and which companies were checked.
type recordingExpirer struct {
	saved   map[string][]store.Job
	checked []string
	expired []int64
}

func (e *recordingExpirer) CompanyJobs(_ context.Context, company string, _ []string) ([]store.Job, error) {
	e.checked = append(e.checked, company)
	return e.saved[company], nil
}

func (e *recordingExpirer) MarkExpired(_ context.Context, ids []int64, _ []string) ([]store.Job, error) {
	e.expired = append(e.expired, ids...)
	return make([]store.Job, len(ids)), nil
}

func TestScanExpiresMissingPostingsForEveryBrand(t *testing.T) {
	e := &recordingExpirer{saved: map[string][]store.Job{
		"Cash App": {
			{ID: 1, PostingID: "8000001", Status: "NEW"},        // listed and kept
			{ID: 2, PostingID: "7999999", Status: "INTERESTED"}, // gone
		},
		"Square": {{ID: 3, PostingID: "8000003", Status: "NEW"}},           // listed but filtered out: still open
		"TIDAL":  {{ID: 4, PostingID: "7999998", Status: "USER_REJECTED"}}, // brand with nothing listed: gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"Block", "Cash App", "Square", "Afterpay", "TIDAL"} {
		if !slices.Contains(e.checked, b) {
			t.Errorf("didn't check %s; checked %v", b, e.checked)
		}
	}
	slices.Sort(e.expired)
	if !slices.Equal(e.expired, []int64{2, 4}) {
		t.Errorf("expired %v, want [2 4]", e.expired)
	}
}

func TestScanErrors(t *testing.T) {
	for _, c := range []struct {
		name, body, wantErr string
		status              int
	}{
		{"server error", "oops", "500", 500},
		{"no jobs field", `{"postings": []}`, `no "jobs" field`, 200},
		{"renamed field", `{"jobs": [{"id": 1, "title": "Software Engineer", "metadata": [{"name": "Function", "value": "Software Engineering"}]}]}`, `"Career Site Function"`, 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			jobs, err := New(srv.URL, fastWeb(), Criteria).Scan(context.Background())
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, c.wantErr)
			}
			if len(jobs) != 0 {
				t.Errorf("jobs=%d, want none", len(jobs))
			}
		})
	}
}
