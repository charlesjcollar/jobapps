package murmuration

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
		{"senior", posting("Senior Software Engineer", true, "US"), "", ""},
		{"with team", posting("Software Engineer, Example Data", true, "US"), "", ""},
		{"staff", posting("Staff Software Engineer", true, "US"), "", "doesn't start"},
		{"manager", posting("Manager, Software Engineering", true, "US"), "", "doesn't start"},
		{"senior manager", posting("Senior Manager, Software Engineering", true, "US"), "", "doesn't start"},
		{"open application", posting("Open Application", true, "US"), "", "doesn't start"},
		{"not remote", posting("Software Engineer", false, "US"), "", "not marked remote"},
		{"not US", posting("Software Engineer", true, "CA"), "", "aren't in US"},
		{"part time", func() workable.Job {
			j := posting("Software Engineer", true, "US")
			j.EmploymentType = "Part-time"
			return j
		}(), "", `"Part-time"`},
		{"8 years of experience", posting("Software Engineer", true, "US"), "8+ years of software engineering experience", "8+ years"},
		{"10 years in, no 'experience'", posting("Software Engineer", true, "US"), "What You Bring\n10+ years in software engineering, with a record of delivering;", "10+ years"},
		{"range counts by lower end", posting("Software Engineer", true, "US"), "- 4–8 years building example systems", ""},
		{"6 years", posting("Software Engineer", true, "US"), "6+ years in software engineering", ""},
		{"years mid-sentence ignored", posting("Software Engineer", true, "US"), "Design systems that will serve us for 10 years.", ""},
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
	for text, want := range map[string]string{
		"The starting salary for this position is $190,000. We set compensation using market data.":                                    "$190,000 starting",
		"The salary for this position is $140,000. We set compensation using market data.":                                             "$140,000 starting",
		"The starting salary for this position is $190,000 at the M3 level and $220,000 at the M4 level. We set compensation using x.": "$190,000 – $220,000 starting",
		"Respective starting salaries below:\nExample (P5): $225,000\nWe set compensation using market data.":                          "$225,000 starting",
		"Salary: $150,000 - $180,000 per year":             "$150,000 – $180,000",
		"A home office stipend of $500. No salary listed.": "",
		"Made-up description.":                             "",
	} {
		if got := Salary(text); got != want {
			t.Errorf("Salary(%q) = %q, want %q", text, got, want)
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
		if r.URL.Path != "/api/v1/widget/accounts/murmuration" || r.URL.Query().Get("details") != "true" {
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
	if strings.Join(got, ",") != "EXAMPLE101,EXAMPLE102" {
		t.Fatalf("kept %v, want EXAMPLE101,EXAMPLE102", got)
	}

	a := jobs[0]
	if a.CompanyName != "Murmuration" || a.JobTitle != "Senior Software Engineer" ||
		a.Link != "https://apply.workable.com/murmuration/j/EXAMPLE101" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote, United States" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$180,000 starting" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-03" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if b := jobs[1]; b.SalaryRange == nil || *b.SalaryRange != "$120,000 – $150,000 starting" {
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
		{ID: 1, PostingID: "EXAMPLE101", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "EXAMPLE104", Status: "INTERESTED"},    // listed but filtered out
		{ID: 3, PostingID: "EXAMPLE999", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Murmuration" {
		t.Errorf("checked company %q, want Murmuration", e.company)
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
