package duckduckgo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/ashby"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

func posting(title, primary string, secondary ...string) ashby.Job {
	j := ashby.Job{Title: title, Location: primary, WorkplaceType: "Remote", EmploymentType: "FullTime"}
	for _, l := range secondary {
		j.SecondaryLocations = append(j.SecondaryLocations, struct {
			Location string `json:"location"`
		}{l})
	}
	return j
}

func TestCheck(t *testing.T) {
	cases := []struct {
		name       string
		j          ashby.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		// Titles.
		{"senior", posting("Senior Software Engineer, Example", "USA (Remote)"), "", ""},
		{"backend", posting("Senior Backend Engineer", "USA (Remote)"), "", ""},
		{"location in title", posting("Senior Full-Stack Engineer (Remote within USA or Canada)", "USA (Remote)"), "", ""},
		{"staff", posting("Staff Software Engineer", "Remote"), "", "doesn't start"},
		{"staff after a prefix", posting("Software Engineer, Staff", "Remote"), "", `"Staff"`},
		{"staff security", posting("Staff Security Engineer, Example", "Remote"), "", "doesn't start"},
		{"data scientist", posting("Staff Data Scientist", "Remote"), "", "doesn't start"},
		{"frontend", posting("Senior Software Engineer, Frontend", "USA (Remote)"), "", `"Frontend"`},
		{"android", posting("Senior Software Engineer, Android", "USA (Remote)"), "", `"Android"`},

		// Locations.
		{"United States (Remote)", posting("Software Engineer", "United States (Remote)"), "", ""},
		{"Remote listing the US", posting("Software Engineer", "Remote", "Exampleland (Remote)", "USA (Remote)"), "", ""},
		{"Remote with no countries", posting("Software Engineer", "Remote"), "", ""},
		{"Remote without the US", posting("Software Engineer", "Remote", "Exampleland (Remote)", "UK (Remote)"), "", "aren't in the US"},
		{"non-US", posting("Software Engineer", "Remote (non-US)", "Exampleland (Remote)"), "", "aren't in the US"},

		// Workplace and employment type.
		{"hybrid", func() ashby.Job { j := posting("Software Engineer", "USA"); j.WorkplaceType = "Hybrid"; return j }(), "", "workplace type is Hybrid"},
		{"contract", func() ashby.Job {
			j := posting("Software Engineer", "USA (Remote)")
			j.EmploymentType = "Contract"
			return j
		}(), "", `"Contract"`},

		// Years.
		{"5 years", posting("Software Engineer", "USA (Remote)"), " - You have 5+ years of experience in backend development.", ""},
		{"10 years", posting("Software Engineer", "USA (Remote)"), " - You have 10+ years of experience in backend development.", "10+ years"},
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

func TestSalary(t *testing.T) {
	min, max := 150000.0, 150000.0
	withComp := ashby.Job{Compensation: &struct {
		SummaryComponents []ashby.Component `json:"summaryComponents"`
	}{[]ashby.Component{{CompensationType: "Salary", Interval: "1 YEAR", CurrencyCode: "USD", MinValue: &min, MaxValue: &max}}}}

	for _, c := range []struct {
		name string
		j    ashby.Job
		text string
		want string
	}{
		{"US line wins over the field", withComp, "COMPENSATION\n - United States: $200,000 USD\n - Exampleland: E$1 EXD", "$200,000"},
		{"US line with annually", ashby.Job{}, " - United States: $180,500 USD annually", "$180,500"},
		{"US range", ashby.Job{}, "United States: $180,000 - $220,000 USD", "$180,000 – $220,000"},
		{"field when no US line", withComp, "Made-up.", "$150,000"},
		{"none", ashby.Job{}, "annual revenue now exceeds $100m USD", ""},
	} {
		if got := Salary(c.j, c.text); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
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
	fixture, err := os.ReadFile("testdata/board.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/posting-api/job-board/duck-duck-go" {
			http.NotFound(w, r)
			return
		}
		w.Write(fixture)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func id(n int) string { return "00000000-0000-4000-9000-00000000000" + string(rune('0'+n)) }

func TestScan(t *testing.T) {
	jobs, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, j := range jobs {
		got = append(got, j.PostingID[len(j.PostingID)-1:])
	}
	if strings.Join(got, ",") != "1,2" {
		t.Fatalf("kept postings %v, want 1,2", got)
	}

	a := jobs[0]
	if a.CompanyName != "DuckDuckGo" || a.PostingID != id(1) || a.JobTitle != "Senior Software Engineer, Example Search" ||
		a.Link != "https://jobs.ashbyhq.com/duck-duck-go/"+id(1) {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$200,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-12-01" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if b := jobs[1]; b.SalaryRange == nil || *b.SalaryRange != "$170,000" {
		t.Errorf("job 2 salary = %v", b.SalaryRange)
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
		{ID: 1, PostingID: id(1), Status: "NEW"},                                            // listed and kept
		{ID: 2, PostingID: id(3), Status: "INTERESTED"},                                     // listed but filtered out
		{ID: 3, PostingID: id(6), Status: "NEW"},                                            // unlisted: no longer on the board
		{ID: 4, PostingID: "00000000-0000-4000-9000-000000000099", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "DuckDuckGo" {
		t.Errorf("checked company %q, want DuckDuckGo", e.company)
	}
	if len(e.expired) != 2 || e.expired[0] != 3 || e.expired[1] != 4 {
		t.Errorf("expired %v, want [3 4]", e.expired)
	}
}

func TestScanErrors(t *testing.T) {
	for _, c := range []struct {
		name, body, wantErr string
		status              int
	}{
		{"server error", "oops", "500", 500},
		{"no jobs field", `{"apiVersion":"1"}`, `no "jobs" field`, 200},
		{"bad json", "{oops", "ashby board", 200},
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
