package tekmetric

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
		{job("Senior Software Engineer (Backend)", "United States", "Remote"), "", ""},
		{job("Software Engineer II", "Remote", "Remote"), "", ""},
		{job("Sr. Software Engineer, Example Payments", "Remote", "Remote"), "", ""},
		{job("Full Stack Engineer", "Remote", "Remote"), "", ""},

		// Titles dropped.
		{job("Senior Software Engineer (Frontend)", "Remote", "Remote"), "", `"Frontend"`},
		{job("Senior Software Engineer, Mobile", "Remote", "Remote"), "", `"Mobile"`},
		{job("Software Engineer (Contract)", "Remote", "Remote"), "", `"Contract"`},
		{job("Senior Engineering Manager", "Remote", "Remote"), "", "doesn't start"},
		{job("Senior Machine Learning Engineer", "United States", "Remote"), "", "doesn't start"},
		{job("Site Reliability Engineer", "United States", "Remote"), "", "doesn't start"},

		// Locations. Every posting lists the "Remote" office, so only the
		// location counts.
		{job("Senior Software Engineer", "Remote, US", "Remote"), "", ""},
		{job("Senior Software Engineer", "Remote ", "Remote"), "", ""},
		{job("Senior Software Engineer", "USA", "Remote"), "", ""},
		{job("Senior Software Engineer", "Houston, Texas or Remote", "Headquarters", "Remote"), "", ""},
		{job("Senior Software Engineer", "Remote or Arlington, Virginia", "Remote"), "", ""},
		{job("Senior Software Engineer", "Houston, Texas", "Remote"), "", "isn't remote in the US"},
		{job("Senior Software Engineer", "Remote, Europe", "Remote"), "", "isn't remote in the US"},
		{job("Senior Software Engineer", "Canada", "Remote"), "", "isn't remote in the US"},

		// Years of experience.
		{job("Senior Software Engineer", "Remote", "Remote"), "You have 5+ years software engineering experience", ""},
		{job("Senior Software Engineer", "Remote", "Remote"), "You have 8+ years software engineering experience", "8+ years"},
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
		if r.URL.Path != "/v1/boards/tekmetric/jobs" || r.URL.Query().Get("content") != "true" {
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
	if a.CompanyName != "Tekmetric" || a.PostingID != "9500001" ||
		a.JobTitle != "Senior Software Engineer (Backend)" ||
		a.Link != "https://job-boards.greenhouse.io/tekmetric/jobs/9500001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-08-25" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if a.Location == nil || *a.Location != "United States" {
		t.Errorf("location = %v", a.Location)
	}
	// No pay stated; the $60/month wellness benefit isn't a range.
	if a.SalaryRange != nil {
		t.Errorf("salary = %v", *a.SalaryRange)
	}

	b := jobs[1]
	if b.PostingID != "9500002" || b.Location == nil || *b.Location != "Houston, Texas or Remote" ||
		b.SalaryRange == nil || *b.SalaryRange != "$120,000 – $150,000" {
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
		{ID: 1, PostingID: "9500001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "9500004", Status: "INTERESTED"},    // listed but filtered out: still open
		{ID: 3, PostingID: "9000000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Tekmetric" {
		t.Errorf("checked company %q, want Tekmetric", e.company)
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
