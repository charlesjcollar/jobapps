package facet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/plugins/shared/workable"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

func posting(title string, remote bool, codes ...string) workable.Job {
	j := workable.Job{Title: title, Telecommuting: remote, EmploymentType: "Full-time"}
	for _, c := range codes {
		j.Locations = append(j.Locations, workable.Location{CountryCode: c, Country: "Example " + c})
	}
	return j
}

func TestCheck(t *testing.T) {
	cases := []struct {
		name       string
		j          workable.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		{"senior", posting("Senior Software Engineer, Example", true, "US"), "", ""},
		{"backend", posting("Backend Engineer", true, "US"), "", ""},
		{"US among others", posting("Software Engineer", true, "CA", "US"), "", ""},
		{"US by name only", workable.Job{Title: "Software Engineer", Telecommuting: true, Country: "United States"}, "", ""},
		{"no employment type", func() workable.Job { j := posting("Software Engineer", true, "US"); j.EmploymentType = ""; return j }(), "", ""},

		{"other title", posting("Financial Planner - Remote", true, "US"), "", "doesn't start"},
		{"staff", posting("Staff Software Engineer", true, "US"), "", "doesn't start"},
		{"frontend", posting("Software Engineer, Frontend", true, "US"), "", `"Frontend"`},
		{"not remote", posting("Software Engineer", false, "US"), "", "not marked remote"},
		{"not US", posting("Software Engineer", true, "CA"), "", "aren't in US"},
		{"no location", posting("Software Engineer", true), "", "aren't in US"},
		{"hidden US", func() workable.Job {
			j := posting("Software Engineer", true, "CA")
			j.Locations = append(j.Locations, workable.Location{CountryCode: "US", Hidden: true})
			return j
		}(), "", "aren't in US"},
		{"part time", func() workable.Job {
			j := posting("Software Engineer", true, "US")
			j.EmploymentType = "Part-time"
			return j
		}(), "", `"Part-time"`},
		{"8 years", posting("Software Engineer", true, "US"), "8+ years of software engineering experience", "8+ years"},
	}
	for _, c := range cases {
		got := Criteria.Check(c.j, c.text)
		if c.wantReject == "" && got != "" {
			t.Errorf("%s: rejected (%s), want kept", c.name, got)
		}
		if c.wantReject != "" && !strings.Contains(got, c.wantReject) {
			t.Errorf("%s: got %q, want rejection containing %q", c.name, got, c.wantReject)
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
	fixture, err := os.ReadFile("testdata/widget.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/widget/accounts/facetwealth" || r.URL.Query().Get("details") != "true" {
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
	var got []string
	for _, j := range jobs {
		got = append(got, j.PostingID)
	}
	if strings.Join(got, ",") != "EXAMPLE001,EXAMPLE002" {
		t.Fatalf("kept %v, want EXAMPLE001,EXAMPLE002", got)
	}

	a := jobs[0]
	if a.CompanyName != "Facet" || a.JobTitle != "Senior Software Engineer, Example Platform" ||
		a.Link != "https://apply.workable.com/facetwealth/j/EXAMPLE001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote, United States" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$150,000 – $180,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-02" {
		t.Errorf("posted = %v", a.PostedDate)
	}

	b := jobs[1]
	if b.Location == nil || *b.Location != "Remote, Toronto, Ontario, Canada; Denver, Colorado, United States" || b.SalaryRange != nil {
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
		{ID: 1, PostingID: "EXAMPLE001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "EXAMPLE003", Status: "INTERESTED"},    // listed but filtered out
		{ID: 3, PostingID: "EXAMPLE999", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Facet" {
		t.Errorf("checked company %q, want Facet", e.company)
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
		{"no jobs field", `{"name":"ExampleCo"}`, `no "jobs" field`, 200},
		{"no shortcode", `{"jobs":[{"title":"Software Engineer"}]}`, "no shortcode", 200},
		{"bad json", "{oops", "workable account", 200},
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
