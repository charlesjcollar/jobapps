package acorns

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

func withType(j ashby.Job, workplace string) ashby.Job {
	j.WorkplaceType = workplace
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
		{"full-stack with team", posting("Senior Full-Stack Software Engineer, Example Team", "Remote"), "", ""},
		{"sr. software engineer", posting("Sr. Software Engineer, Example", "Remote"), "", ""},
		{"backend", posting("Senior Backend Engineer", "Remote"), "", ""},
		{"engineering manager", posting("Engineering Manager, Example", "Remote"), "", "doesn't start"},
		{"martech", posting("Sr. Martech Engineer, Example", "Remote"), "", "doesn't start"},
		{"mobile", posting("Sr. Software Engineer, Mobile", "Remote"), "", `"Mobile"`},
		{"staff", posting("Software Engineer, Staff", "Remote"), "", `"Staff"`},
		{"frontend", posting("Software Engineer, Frontend", "Remote"), "", `"Frontend"`},
		{"marketing", posting("Growth Marketing Sr. Associate", "Remote"), "", "doesn't start"},

		// Remote in the US.
		{"just Remote", posting("Software Engineer", "Remote"), "", ""},
		{"Remote (US)", withType(posting("Software Engineer", "Irvine, CA", "Remote (US)"), "Hybrid"), "", ""},
		{"remote, US city", posting("Software Engineer", "Irvine, CA"), "", ""},
		{"hybrid office", withType(posting("Software Engineer", "New York"), "Hybrid"), "", "not remote in the US: Hybrid"},
		{"remote, outside the US", posting("Software Engineer", "London, UK"), "", "not remote in the US"},
		{"remote, non-US", posting("Software Engineer", "Remote (non-US)"), "", "not remote in the US"},
		{"on site", withType(posting("Software Engineer", "Irvine, CA"), "OnSite"), "", "not remote in the US: OnSite"},

		// Employment type.
		{"contract", func() ashby.Job {
			j := posting("Software Engineer", "Remote")
			j.EmploymentType = "Contract"
			return j
		}(), "", `"Contract"`},
		{"part time", func() ashby.Job {
			j := posting("Software Engineer", "Remote")
			j.EmploymentType = "PartTime"
			return j
		}(), "", `"PartTime"`},

		// Years.
		{"5 years", posting("Software Engineer", "Remote"), "- 5+ years of software engineering experience", ""},
		{"8 years", posting("Software Engineer", "Remote"), "- 8+ years of software engineering experience", "8+ years"},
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

func TestPayRange(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"The pay range for this position at commencement of employment is expected to be between $150,000 and $180,000/year plus variable compensation; however, ...", "$150,000 – $180,000"},
		{"The pay range for this position is expected to be between $120,000-$140,000/year; however, ...", "$120,000 – $140,000"},
		{"The pay range for this position is expected to be between 90,000-110,500/year; however, ...", "$90,000 – $110,500"},
		{"The pay range for this position is expected to be between $90/hour and $110/hour.", ""},
		{"Competitive salary and stock options.", ""},
	} {
		if got := payRange(c.text); got != c.want {
			t.Errorf("payRange(%q) = %q, want %q", c.text, got, c.want)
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
		if r.URL.Path != "/posting-api/job-board/Acorns" {
			http.NotFound(w, r)
			return
		}
		w.Write(fixture)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func id(n int) string { return "00000000-0000-4000-c000-00000000000" + string(rune('0'+n)) }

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
	if a.CompanyName != "Acorns" || a.PostingID != id(1) || a.JobTitle != "Senior Full-Stack Software Engineer, Example Team" ||
		a.Link != "https://jobs.ashbyhq.com/Acorns/"+id(1) {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$150,000 – $180,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-01" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if b := jobs[1]; b.SalaryRange == nil || *b.SalaryRange != "$120,000 – $140,000" {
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
		{ID: 3, PostingID: id(7), Status: "NEW"},                                            // unlisted
		{ID: 4, PostingID: "00000000-0000-4000-c000-000000000099", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Acorns" {
		t.Errorf("checked company %q, want Acorns", e.company)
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
