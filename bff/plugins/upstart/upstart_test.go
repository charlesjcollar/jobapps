package upstart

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

const remoteUS = "United States | Remote"

func TestCheck(t *testing.T) {
	cases := []struct {
		j          greenhouse.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		// Titles kept.
		{job("Senior Software Engineer, Home Lending", remoteUS), "", ""},
		{job("Senior Software Engineer - Machine Learning Platform", remoteUS), "", ""},
		{job("Software Engineer II, Delivery", remoteUS), "", ""},
		{job("Software Engineer, Upstart Bank", remoteUS), "", ""},
		{job("Senior Backend Software Engineer, Personal Loans", remoteUS), "", ""},
		{job("Backend Engineer, Payments", remoteUS), "", ""},
		{job("Senior Full Stack Engineer", remoteUS), "", ""},
		{job("Sr. Software Engineer, Identity", remoteUS), "", ""},

		// Frontend-only roles are skipped, however they're written.
		{job("Senior Frontend Software Engineer, Personal Loans", remoteUS), "", "doesn't start"},
		{job("Frontend Software Engineer, Personal Loans", remoteUS), "", "doesn't start"},
		{job("Senior Software Engineer, Frontend", remoteUS), "", `"Frontend"`},
		{job("Software Engineer, Front-End Platform", remoteUS), "", `"Front-End"`},
		{job("Software Engineer (Front End)", remoteUS), "", `"Front End"`},
		{job("Senior Software Engineer, iOS", remoteUS), "", `"iOS"`},
		{job("Software Engineer, Mobile Platform", remoteUS), "", `"Mobile"`},
		{job("Software Engineer (Contract)", remoteUS), "", `"Contract"`},

		// Other titles dropped.
		{job("Principal Software Engineer, Core Pricing", remoteUS), "", "doesn't start"},
		{job("Senior Software Engineer, Staff Level", remoteUS), "", `"Staff"`},
		{job("Senior Enterprise Security Engineer", remoteUS), "", "doesn't start"},
		{job("Sr. Manager, Software Engineering", remoteUS), "", "doesn't start"},
		{job("Senior Data Platform Engineer", remoteUS), "", "doesn't start"},
		{job("Senior Privacy Engineer", remoteUS), "", "doesn't start"},

		// Locations.
		{job("Senior Software Engineer", "Austin, TX, USA; United States | Remote"), "", ""},
		{job("Senior Software Engineer", "Hybrid", "Remote - United States, Canada"), "", ""},
		{job("Senior Software Engineer", "Burlingame, CA, USA; Columbus, OH, USA", "Burlingame, CA"), "", "no location is remote"},
		{job("Senior Software Engineer", "Canada | Remote", "Remote - Canada"), "", "no location is remote"},
		{job("Senior Software Engineer", "Columbus, OH, USA; Canada | Remote"), "", "no location is remote"},

		// Years of experience.
		{job("Senior Software Engineer", remoteUS), "and 6 years of professional software engineering experience", ""},
		{job("Senior Software Engineer", remoteUS), "and 7 years of professional software engineering experience", "7+ years"},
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
		if r.URL.Path != "/v1/boards/upstart/jobs" || r.URL.Query().Get("content") != "true" {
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
	if a.CompanyName != "Upstart" || a.PostingID != "9100001" || a.JobTitle != "Senior Backend Software Engineer, Example Loans" ||
		a.Link != "https://careers.upstart.com/en-US/jobs/9100001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-10-27" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if a.Location == nil || *a.Location != remoteUS {
		t.Errorf("location = %v", a.Location)
	}
	// The US range, not the Canada one after it.
	if a.SalaryRange == nil || *a.SalaryRange != "$160,000 – $220,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}

	if b := jobs[1]; b.PostingID != "9100002" || b.SalaryRange != nil {
		t.Errorf("job 2 = %+v", b)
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
		{ID: 1, PostingID: "9100001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "9100003", Status: "INTERESTED"},    // listed but filtered out: still open
		{ID: 3, PostingID: "9000000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Upstart" {
		t.Errorf("checked company %q, want Upstart", e.company)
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
			e := &recordingExpirer{saved: []store.Job{{ID: 1, PostingID: "9000000", Status: "NEW"}}}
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
