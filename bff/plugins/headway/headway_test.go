package headway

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
		{"senior", posting("Senior Software Engineer - Infrastructure", "Remote"), "", ""},
		{"fullstack", posting("Senior Fullstack Software Engineer", "Remote"), "", ""},
		{"backend", posting("Senior Backend Software Engineer", "Remote"), "", ""},
		{"staff", posting("Staff Software Engineer, Example", "Remote"), "", "doesn't start"},
		{"engineering manager", posting("Senior Engineering Manager (Example)", "Remote"), "", "doesn't start"},
		{"applied AI", posting("Senior Applied AI Engineer, Example", "Remote"), "", "doesn't start"},
		{"security", posting("Senior Security Engineer (Example)", "Remote"), "", "doesn't start"},
		{"frontend", posting("Senior Software Engineer, Frontend", "Remote"), "", `"Frontend"`},

		// Workplace and locations.
		{"remote with hubs", posting("Software Engineer", "Remote", "San Francisco, CA", "Seattle, WA", "New York City"), "", ""},
		{"no workplace type, Remote listed", func() ashby.Job {
			j := posting("Software Engineer", "New York, NY", "San Francisco, CA", "Remote")
			j.WorkplaceType = ""
			return j
		}(), "", ""},
		{"no workplace type, no Remote", func() ashby.Job {
			j := posting("Software Engineer", "New York, NY", "San Francisco, CA")
			j.WorkplaceType = ""
			return j
		}(), "", "no workplace type"},
		{"hybrid", func() ashby.Job {
			j := posting("Software Engineer", "New York City", "Seattle, WA")
			j.WorkplaceType = "Hybrid"
			return j
		}(), "", "workplace type is Hybrid"},
		{"remote outside the US", posting("Software Engineer", "Toronto, Canada"), "", "aren't in the US"},
		{"part time", func() ashby.Job {
			j := posting("Software Engineer", "Remote")
			j.EmploymentType = "PartTime"
			return j
		}(), "", `"PartTime"`},

		// Years.
		{"5 or more years", posting("Software Engineer", "Remote"), " - 5 or more years in platform, infrastructure, or SRE roles", ""},
		{"8 or more years", posting("Software Engineer", "Remote"), " - 8 or more years in platform, infrastructure, or SRE roles", "8+ years"},
		{"8 years of experience", posting("Software Engineer", "Remote"), "You have 8+ years of software engineering experience.", "8+ years"},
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
		if r.URL.Path != "/posting-api/job-board/headway" {
			http.NotFound(w, r)
			return
		}
		w.Write(fixture)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func id(n int) string { return "00000000-0000-4000-a000-00000000000" + string(rune('0'+n)) }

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
	if a.CompanyName != "Headway" || a.PostingID != id(1) || a.JobTitle != "Senior Software Engineer - Example Infrastructure" ||
		a.Link != "https://jobs.ashbyhq.com/headway/"+id(1) {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$180,000 – $260,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-10-02" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	// No workplace type, but "Remote" is among its locations.
	if b := jobs[1]; b.Location == nil || *b.Location != "New York, NY; San Francisco, CA; Remote" {
		t.Errorf("job 2 location = %v", b.Location)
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
		{ID: 3, PostingID: "00000000-0000-4000-a000-000000000099", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Headway" {
		t.Errorf("checked company %q, want Headway", e.company)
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
