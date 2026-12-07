package okta

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/greenhouse"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

func job(title, location string, offices ...string) greenhouse.Job {
	var j greenhouse.Job
	j.Title = title
	j.Location.Name = location
	for _, o := range offices {
		j.Offices = append(j.Offices, struct {
			Name     string `json:"name"`
			Location string `json:"location"`
		}{Name: o})
	}
	return j
}

const sf = "San Francisco, California"

func TestCheck(t *testing.T) {
	cases := []struct {
		j          greenhouse.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		// US remote offices and locations.
		{job("Senior Software Engineer - Core Infrastructure", sf, "Oregon Remote"), "", ""},
		{job("Senior Software Engineer", sf, "US Remote West Coast"), "", ""},
		{job("Senior Software Engineer", sf, "US Remote East Coast"), "", ""},
		{job("Senior Software Engineer", sf, "Washington, D.C. Remote"), "", ""},
		{job("Senior Software Engineer", sf, "New York Remote"), "", ""},
		{job("Senior Software Engineer", "Michigan Remote", "Detroit"), "", ""},
		{job("Senior Software Engineer", "Bellevue, WA, United States; California Remote; Colorado Remote", "Bellevue"), "", ""},

		// Not remote, or remote outside the US.
		{job("Senior Software Engineer", "San Francisco, CA, United States", "San Francisco"), "", "no allowed remote"},
		{job("Senior Software Engineer", "Dublin", "Ireland Remote"), "", "no allowed remote"},
		{job("Senior Software Engineer", "Toronto, ON, Canada", "Canada Remote"), "", "no allowed remote"},
		{job("Senior Software Engineer", "Bengaluru", "India Remote"), "", "no allowed remote"},
		{job("Senior Software Engineer", "Montevideo", "Uruguay Remote"), "", "no allowed remote"},

		// Titles.
		{job("Software Engineer II, Platform Infrastructure", sf, "Oregon Remote"), "", ""},
		{job("Senior Backend Engineer, Identity", sf, "Oregon Remote"), "", ""},
		{job("Senior Full-Stack Engineer, Builder Platform", sf, "Oregon Remote"), "", ""},
		{job("Senior Software Engineer, Frontend Platform", sf, "Oregon Remote"), "", `"Frontend"`},
		{job("Senior Software Engineer - Android", sf, "Oregon Remote"), "", `"Android"`},
		{job("Software Engineer (Contract)", sf, "Oregon Remote"), "", `"Contract"`},
		{job("Staff Software Engineer (TS/SCI)", sf, "Virginia Remote"), "", "doesn't start"},
		{job("Senior Software Engineer in Test, Federal", sf, "Oregon Remote"), "", `"in Test"`},
		{job("Senior Solutions Engineer, Okta", sf, "Illinois Remote"), "", "doesn't start"},
		{job("Senior Site Reliability Engineer", sf, "Oregon Remote"), "", "doesn't start"},

		// Years of experience.
		{job("Senior Software Engineer", sf, "Oregon Remote"), "6+ years of professional experience", ""},
		{job("Senior Software Engineer", sf, "Oregon Remote"), "7+ years of professional experience", "7+ years"},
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
		if r.URL.Path != "/v1/boards/okta/jobs" || r.URL.Query().Get("content") != "true" {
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
	if a.CompanyName != "Okta" || a.PostingID != "9300001" || a.JobTitle != "Senior Software Engineer - Example Infrastructure" ||
		a.Link != "https://www.okta.com/company/careers/opportunity/9300001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-09-24" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	// The remote office, not the hub city in the location field.
	if a.Location == nil || *a.Location != "Oregon Remote" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$160,000 – $220,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}

	// Every remote place it's open to, without the non-remote one.
	b := jobs[1]
	if b.Location == nil || *b.Location != "California Remote; Texas Remote; US Remote West Coast" {
		t.Errorf("job 2 location = %v", b.Location)
	}
	if b.SalaryRange != nil {
		t.Errorf("job 2 salary = %q, want none", *b.SalaryRange)
	}
}

// recordingExpirer returns fixed saved jobs and records what gets expired.
type recordingExpirer struct {
	saved   []store.Job
	company string
	expired []int64
}

func (e *recordingExpirer) CompanyJobs(_ context.Context, company string, _ []string) ([]store.Job, error) {
	e.company = company
	return e.saved, nil
}

func (e *recordingExpirer) MarkExpired(_ context.Context, ids []int64, _ []string) ([]store.Job, error) {
	e.expired = append(e.expired, ids...)
	return make([]store.Job, len(ids)), nil
}

func TestScanExpiresMissingPostings(t *testing.T) {
	e := &recordingExpirer{saved: []store.Job{
		{ID: 1, PostingID: "9300001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "9300003", Status: "INTERESTED"},    // listed but filtered out: still open
		{ID: 3, PostingID: "9200000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Okta" {
		t.Errorf("checked company %q, want Okta", e.company)
	}
	if len(e.expired) != 1 || e.expired[0] != 3 {
		t.Errorf("expired %v, want [3]", e.expired)
	}
}

func TestScanErrors(t *testing.T) {
	for _, c := range []struct {
		name, body, wantErr string
		status              int
	}{
		{"server error", "oops", "500", 500},
		{"no jobs field", `{"postings": []}`, `no "jobs" field`, 200},
		{"not json", "<html>", "greenhouse", 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			e := &recordingExpirer{saved: []store.Job{{ID: 1, PostingID: "9200000", Status: "NEW"}}}
			jobs, err := New(srv.URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e))
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("err = %v, want it to mention %q", err, c.wantErr)
			}
			if len(jobs) != 0 || len(e.expired) != 0 {
				t.Errorf("jobs=%d expired=%v, want none", len(jobs), e.expired)
			}
		})
	}
}
