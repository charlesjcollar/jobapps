package affirm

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

func TestCheck(t *testing.T) {
	cases := []struct {
		j          greenhouse.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		{job("Senior Software Engineer", "Remote US"), "", ""},
		{job("Senior Software Engineer, Backend (Example)", "Remote US"), "", ""},
		{job("Senior Software Engineer, Fullstack (Example)", "Remote US"), "", ""},
		{job("Software Engineer II, Backend", "Remote US"), "", ""},
		{job("Software Engineer II - Example", "Remote US"), "", ""},
		{job("Software Engineer II, Full Stack (Example)", "Remote US; San Francisco, California, United States"), "", ""},

		{job("Software Engineer I, Backend", "Remote US"), "", `"Software Engineer I"`},
		{job("Software Engineer, Early Career (NYC)", "New York, New York, United States"), "", `"Early Career"`},
		{job("Software Engineer Intern (Summer 2027)", "Remote US"), "", `"Intern"`},
		{job("Staff Software Engineer, Backend", "Remote US"), "", "doesn't start"},
		{job("Senior Staff Software Engineer, Backend", "Remote US"), "", "doesn't start"},
		{job("Manager, Software Engineering", "Remote US"), "", "doesn't start"},
		{job("Senior Machine Learning Engineer", "Remote US"), "", "doesn't start"},
		{job("Senior Software Engineer, Frontend (Example)", "Remote US"), "", `"Frontend"`},
		{job("Senior Software Engineer, Mobile (Example)", "Remote US"), "", `"Mobile"`},

		{job("Senior Software Engineer", "Remote Canada"), "", "isn't Remote US"},
		{job("Senior Software Engineer", "Remote Poland"), "", "isn't Remote US"},
		{job("Senior Software Engineer", "San Francisco, California, United States"), "", "isn't Remote US"},

		{job("Senior Software Engineer", "Remote US"), "You have 5+ years of experience as a software engineer", ""},
		{job("Senior Software Engineer", "Remote US"), "You have 8+ years of experience as a software engineer", "8+ years"},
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

func TestPayRanges(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"USA base pay range (CA, WA, NY, NJ, CT) per year: $190,000 - $240,000 USA base pay range (all other U.S. states) per year: $169,000 - $219,000",
			"$169,000 – $219,000 (CA, WA, NY, NJ, CT: $190,000 – $240,000)"},
		// The second "$" is sometimes missing.
		{"USA base pay range (CA, WA, NY, NJ, CT) per year: $ 195,000 - 255,000 USA base pay range (all other U.S. states) per year: $173,000-233,000",
			"$173,000 – $233,000 (CA, WA, NY, NJ, CT: $195,000 – $255,000)"},
		// A mistyped range ("$204,00") is skipped.
		{"USA base pay range (CA, WA, NY, NJ, CT) per year: $230,000 - $290,000 USA base pay range (all other U.S. states) per year: $204,00 - $264,000",
			"CA, WA, NY, NJ, CT: $230,000 – $290,000"},
		{"USA base pay range (all other U.S. states) per year: $150,000 - $200,000", "$150,000 – $200,000"},
		{"Get up to $60/month toward wellness.", ""},
	} {
		if got := PayRanges(c.text); got != c.want {
			t.Errorf("PayRanges(%q) = %q, want %q", c.text, got, c.want)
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
		if r.URL.Path != "/v1/boards/affirm/jobs" || r.URL.Query().Get("content") != "true" {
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
	if a.CompanyName != "Affirm" || a.PostingID != "9800001" || a.JobTitle != "Senior Software Engineer, Backend (Example Ledger)" ||
		a.Link != "https://job-boards.greenhouse.io/affirm/jobs/9800001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote US" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$170,000 – $230,000 (CA, WA, NY, NJ, CT: $190,000 – $250,000)" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-17" {
		t.Errorf("posted = %v", a.PostedDate)
	}

	// No absolute_url in the fixture: the link is built from the ID.
	b := jobs[1]
	if b.PostingID != "9800002" || b.SalaryRange != nil || b.Link != "https://job-boards.greenhouse.io/affirm/jobs/9800002" {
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
		{ID: 1, PostingID: "9800001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "9800003", Status: "INTERESTED"},    // listed but filtered out
		{ID: 3, PostingID: "9000000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Affirm" {
		t.Errorf("checked company %q, want Affirm", e.company)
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
