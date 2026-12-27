package ramp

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

func hybrid(title, primary string, secondary ...string) ashby.Job {
	j := posting(title, primary, secondary...)
	j.WorkplaceType = "Hybrid"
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
		{"with team", hybrid("Software Engineer, Backend, Example", "New York, NY (HQ)", "Remote (US)"), "", ""},
		{"senior engineer", hybrid("Senior Engineer, Backend, Example", "New York, NY (HQ)", "Remote (US)"), "", ""},
		{"senior software engineer", posting("Senior Software Engineer, Example", "Remote (US)"), "", ""},
		{"engineering manager", posting("Senior Engineering Manager, Example", "Remote (US)"), "", "doesn't start"},
		{"tech lead manager", posting("Software Engineer, Tech Lead Manager, Example", "Remote (US)"), "", `"Manager"`},
		{"applied AI", posting("Applied AI Engineer, Fullstack", "Remote (US)"), "", "doesn't start"},
		{"security", posting("Software Engineer, Security, Example", "Remote (US)"), "", `"Security"`},
		{"frontend", posting("Software Engineer, Frontend", "Remote (US)"), "", `"Frontend"`},
		{"android", posting("Software Engineer, Android", "Remote (US)"), "", `"Android"`},
		{"intern", posting("Software Engineering Intern, Backend", "Remote (US)"), "", "doesn't start"},

		// Remote in the US.
		{"hybrid with Remote (US)", hybrid("Software Engineer", "New York, NY (HQ)", "Remote (Canada)", "San Francisco, CA", "Remote (US)"), "", ""},
		{"remote, US city", posting("Software Engineer", "Seattle, WA"), "", ""},
		{"hybrid, offices only", hybrid("Software Engineer", "New York, NY (HQ)", "San Francisco, CA"), "", "not remote in the US: Hybrid"},
		{"hybrid, Remote (Canada) only", hybrid("Software Engineer", "Toronto, ON", "Remote (Canada)"), "", "not remote in the US"},
		{"remote, outside the US", posting("Software Engineer", "London, UK"), "", "not remote in the US"},
		{"remote, non-US", posting("Software Engineer", "Remote (non-US)"), "", "not remote in the US"},
		{"on site", func() ashby.Job {
			j := posting("Software Engineer", "New York, NY (HQ)")
			j.WorkplaceType = "OnSite"
			return j
		}(), "", "not remote in the US: OnSite"},
		{"intern type", func() ashby.Job {
			j := posting("Software Engineer", "Remote (US)")
			j.EmploymentType = "Intern"
			return j
		}(), "", `"Intern"`},

		// Years.
		{"5 years", posting("Software Engineer", "Remote (US)"), " - 5+ years of software engineering experience", ""},
		{"8 years", posting("Software Engineer", "Remote (US)"), " - 8+ years of software engineering experience", "8+ years"},
		{"8 or more years in", posting("Software Engineer", "Remote (US)"), " - 8 or more years in backend roles", "8+ years"},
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
	fixture, err := os.ReadFile("testdata/board.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/posting-api/job-board/ramp" {
			http.NotFound(w, r)
			return
		}
		w.Write(fixture)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func id(n int) string { return "00000000-0000-4000-b000-00000000000" + string(rune('0'+n)) }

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
	if a.CompanyName != "Ramp" || a.PostingID != id(1) || a.JobTitle != "Software Engineer, Example Platform" ||
		a.Link != "https://jobs.ashbyhq.com/ramp/"+id(1) {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "New York, NY (HQ); Remote (Canada); San Francisco, CA; Remote (US)" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$170,000 – $320,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-10-27" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if b := jobs[1]; b.Location == nil || *b.Location != "Remote (US)" || b.SalaryRange != nil {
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
		{ID: 1, PostingID: id(1), Status: "NEW"},                                            // listed and kept
		{ID: 2, PostingID: id(3), Status: "INTERESTED"},                                     // listed but filtered out
		{ID: 3, PostingID: "00000000-0000-4000-b000-000000000099", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Ramp" {
		t.Errorf("checked company %q, want Ramp", e.company)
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
