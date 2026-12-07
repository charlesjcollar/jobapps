package wikimedia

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

func TestCheck(t *testing.T) {
	cases := []struct {
		j          greenhouse.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		// Titles kept.
		{job("Senior Software Engineer, Example Platform", "Remote"), "", ""},
		{job("Senior Backend Software Engineer", "Remote"), "", ""},
		{job("Full Stack Engineer", "Remote"), "", ""},

		// Titles dropped.
		{job("Senior Software Engineer (Security)", "Remote"), "", `"Security"`},
		{job("Senior Software Engineer, Frontend", "Remote"), "", `"Frontend"`},
		{job("Senior Software Engineer, Android (Contract)", "Remote"), "", `"Android"`},
		{job("Software Engineer, iOS", "Remote"), "", `"iOS"`},
		{job("Senior Software Engineer, Mobile Apps", "Remote"), "", `"Mobile"`},
		{job("Software Engineer, Example Apps (Contract)", "Remote"), "", `"Contract"`},
		{job("Senior Software Engineer - Contractor", "Remote"), "", `"Contractor"`},
		{job("Staff Site Reliability Engineer", "Remote"), "", "doesn't start"},
		{job("Senior Site Reliability Engineer", "Remote"), "", "doesn't start"},
		{job("Group Product Manager, Example Data", "Remote"), "", "doesn't start"},

		// Locations: remote anywhere or in the US.
		{job("Senior Software Engineer", "Remote (Worldwide)"), "", ""},
		{job("Senior Software Engineer", "Remote - United States"), "", ""},
		{job("Senior Software Engineer", "San Francisco, CA", "Remote - US"), "", ""},
		{job("Senior Software Engineer", "Remote - Europe"), "", "no allowed remote location"},
		{job("Senior Software Engineer", "Remote, India"), "", "no allowed remote location"},
		{job("Senior Software Engineer", "San Francisco, CA"), "", "no allowed remote location"},

		// Years of experience.
		{job("Senior Software Engineer", "Remote"), "6+ years of experience as a software engineer", ""},
		{job("Senior Software Engineer", "Remote"), "Bachelor's and 8+ years related professional experience", "8+ years"},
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
		if r.URL.Path != "/v1/boards/wikimedia/jobs" || r.URL.Query().Get("content") != "true" {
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
	if a.CompanyName != "Wikimedia Foundation" || a.PostingID != "9400001" ||
		a.JobTitle != "Senior Software Engineer, Example Platform" ||
		a.Link != "https://job-boards.greenhouse.io/wikimedia/jobs/9400001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-17" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if a.Location == nil || *a.Location != "Remote" {
		t.Errorf("location = %v", a.Location)
	}
	// The US range, with "US$" and spaces; the $15 donation isn't a range.
	if a.SalaryRange == nil || *a.SalaryRange != "$116,633 – $181,243" {
		t.Errorf("salary = %v", a.SalaryRange)
	}

	// An hourly contract rate isn't saved as a salary.
	if b := jobs[1]; b.PostingID != "9400002" || b.SalaryRange != nil {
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
		{ID: 1, PostingID: "9400001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "9400004", Status: "INTERESTED"},    // listed but filtered out: still open
		{ID: 3, PostingID: "9000000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Wikimedia Foundation" {
		t.Errorf("checked company %q, want Wikimedia Foundation", e.company)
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
