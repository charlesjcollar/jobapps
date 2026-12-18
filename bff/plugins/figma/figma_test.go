package figma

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

const (
	hubs        = "San Francisco, CA • New York, NY • United States"
	remoteUS    = "This is a full time role that can be held from one of our US hubs or remotely in the United States."
	remoteEast  = "This is a full-time role that can be held from our New York hub or remotely within the Eastern US time zone."
	remoteCoast = "This is a full time role that can be held from our NYC hub or remotely on the East Coast of the United States."
	remoteUK    = "This is a full time role that can be held from our London hub or remotely in the UK."
	officeOnly  = "This is a full time role in our San Francisco or New York hub."
)

func TestCheck(t *testing.T) {
	cases := []struct {
		j          greenhouse.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		// Titles.
		{job("Software Engineer - Example Platform", hubs), remoteUS, ""},
		{job("Software Engineer - Full Stack", hubs), remoteUS, ""},
		{job("Software Engineer - C++", hubs), remoteUS, ""},
		{job("Senior Software Engineer, Example", hubs), remoteUS, ""},
		{job("Software Engineer Intern (Summer 2027)", hubs), remoteUS, `"Intern"`},
		{job("PhD Intern, Software Engineer - Example (2027)", hubs), remoteUS, "doesn't start"},
		{job("Manager, Software Engineering - Example", hubs), remoteUS, "doesn't start"},
		{job("AI Engineer", hubs), remoteUS, "doesn't start"},
		{job("Security Engineer", hubs), remoteUS, "doesn't start"},
		{job("Software Engineer - Example Frontend", hubs), remoteUS, `"Frontend"`},

		// Remote in the US, from the location or the description.
		{job("Software Engineer", hubs), "", ""},
		{job("Software Engineer", "New York, NY • United States"), "", ""},
		{job("Software Engineer", "New York, NY; San Francisco, CA"), remoteUS, ""},
		{job("Software Engineer", "New York, NY"), remoteEast, ""},
		{job("Software Engineer", "New York, NY"), remoteCoast, ""},
		{job("Software Engineer", "San Francisco, CA • New York, NY"), officeOnly, "not remote"},
		{job("Software Engineer", "London, England"), remoteUK, "not remote"},
		{job("Software Engineer", "Austin, United States, Texas"), officeOnly, "not remote"},

		// Years.
		{job("Software Engineer", hubs), "5+ years of professional software engineering experience", ""},
		{job("Software Engineer", hubs), "8+ years of software engineering experience", "8+ years"},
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
		if r.URL.Path != "/v1/boards/figma/jobs" || r.URL.Query().Get("content") != "true" {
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
	if a.CompanyName != "Figma" || a.PostingID != "9900001" || a.JobTitle != "Software Engineer - Example Platform" ||
		a.Link != "https://job-boards.greenhouse.io/figma/jobs/9900001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != hubs {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$150,000 – $350,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-06" {
		t.Errorf("posted = %v", a.PostedDate)
	}

	// Remote within the Eastern US time zone, though only New York is listed.
	if b := jobs[1]; b.PostingID != "9900002" || b.SalaryRange != nil {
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
	if e.company != "Figma" {
		t.Errorf("checked company %q, want Figma", e.company)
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
