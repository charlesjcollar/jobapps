package circleci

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

func job(title, location string) greenhouse.Job {
	var j greenhouse.Job
	j.Title = title
	j.Location.Name = location
	return j
}

const remoteNA = "Canada (Remote), United States (Remote)"

func TestCheck(t *testing.T) {
	cases := []struct {
		j          greenhouse.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		// Titles.
		{job("Software Engineer", remoteNA), "", ""},
		{job("Senior Software Engineer, Example", remoteNA), "", ""},
		{job("Staff Software Engineer ", remoteNA), "", "doesn't start"},
		{job("Software Engineer, Staff Example", remoteNA), "", `"Staff"`},
		{job("Engineering Manager, Example", remoteNA), "", "doesn't start"},
		{job("Senior Support Engineer", remoteNA), "", "doesn't start"},
		{job("Software Engineer, Frontend", remoteNA), "", `"Frontend"`},

		// Remote in the US, from the location's choices.
		{job("Software Engineer", "Canada (Remote), United States (Remote), United Kingdom (Remote) Example City, Mexico - Hybrid"), "", ""},
		{job("Software Engineer", "Remote, US OR Remote, Canada"), "", ""},
		{job("Software Engineer", "Remote, Canada (EST) OR Remote, US (EST) OR Remote, UK"), "", ""},
		{job("Software Engineer", "Canada (Remote) or United States (Remote) or Example City, Mexico (Hybrid)"), "", ""},
		{job("Software Engineer", "Remote (USA)"), "", ""},
		{job("Software Engineer", "Remote; Remote United States"), "", ""},
		{job("Software Engineer", "Remote, United States"), "", ""},
		{job("Software Engineer", "San Francisco"), "", "not remote"},
		{job("Software Engineer", "San Francisco, CA"), "", "not remote"},
		{job("Software Engineer", "Remote - Japan"), "", "not remote"},
		{job("Software Engineer", "Remote, Canada OR San Francisco, US"), "", "not remote"},
		{job("Software Engineer", "Remote"), "", "not remote"},

		// Years.
		{job("Software Engineer", remoteNA), "5+ years of production full-stack experience", ""},
		{job("Software Engineer", remoteNA), "8+ years of production engineering experience", "8+ years"},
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

func TestUSPay(t *testing.T) {
	cases := []struct{ text, want string }{
		{"Canada Base Pay Range\n$150,000 — $200,000 CAD\nUS SF Bay Area (Metro Zone 3)\n$180,000 — $250,000 USD\nUS Metro Zone 2\n$170,000 — $240,000 USD\nUS General\n$160,000 — $220,000 USD", "$160,000 – $250,000"},
		{"United States Base Pay Range\n$68,000 — $92,250 USD", "$68,000 – $92,250"},
		{"Canada Base Pay Range\n$150,000 — $200,000 CAD", ""},
		{"United Kingdom Base Pay Range\n£90,000 — £120,000 GBP", ""},
		{"US General\n$220,000 — $160,000 USD", ""}, // mistyped
		{"No pay listed.", ""},
	}
	for _, c := range cases {
		if got := USPay(c.text); got != c.want {
			t.Errorf("USPay(%q) = %q, want %q", c.text, got, c.want)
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
		if r.URL.Path != "/v1/boards/circleci/jobs" || r.URL.Query().Get("content") != "true" {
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
	if a.CompanyName != "CircleCI" || a.PostingID != "9900001" || a.JobTitle != "Senior Software Engineer, Example" ||
		a.Link != "https://circleci.com/careers/jobs/9900001/" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Canada (Remote), United States (Remote), United Kingdom (Remote) Example City, Mexico - Hybrid" {
		t.Errorf("location = %v", a.Location)
	}
	// The US zones, not the Canadian range listed first.
	if a.SalaryRange == nil || *a.SalaryRange != "$160,000 – $250,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-06" {
		t.Errorf("posted = %v", a.PostedDate)
	}

	b := jobs[1]
	if b.PostingID != "9900002" || b.SalaryRange == nil || *b.SalaryRange != "$130,000 – $180,000" {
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
		{ID: 1, PostingID: "9900001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "9900003", Status: "INTERESTED"},    // listed but filtered out
		{ID: 3, PostingID: "9000000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "CircleCI" {
		t.Errorf("checked company %q, want CircleCI", e.company)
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
		{"bad json", "{oops", "", 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			e := &recordingExpirer{saved: []store.Job{{ID: 1, PostingID: "x", Status: "NEW"}}}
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
