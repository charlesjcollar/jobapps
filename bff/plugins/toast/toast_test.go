package toast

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
		// Titles.
		{job("Senior Software Engineer", "Remote, US"), "", ""},
		{job("Senior Software Engineer, Backend", "Remote, US"), "", ""},
		{job("Backend Software Engineer II, Example", "Remote, US"), "", ""},
		{job("Full Stack Software Engineer II, Example", "Remote, US"), "", ""},
		{job("Staff Software Engineer, Example", "Remote, US"), "", "doesn't start"},
		{job("Principal Software Engineer, Example", "Remote, US"), "", "doesn't start"},
		{job("Software Engineering Manager II, Example", "Remote, US"), "", "doesn't start"},
		{job("Senior Software Engineer, Android", "Remote, US"), "", `"Android"`},

		// Locations.
		{job("Software Engineer", "Remote - US"), "", ""},
		{job("Software Engineer", "Remote- US"), "", ""},
		{job("Software Engineer", "Remote USA "), "", ""},
		{job("Software Engineer", "Remote - USA"), "", ""},
		{job("Software Engineer", "Remote, United States"), "", ""},
		{job("Software Engineer", "Remote"), "", ""},
		{job("Software Engineer", "Remote - Canada"), "", "not remote"},
		{job("Software Engineer", "Canada Hybrid (Ontario)"), "", "not remote"},
		{job("Software Engineer", "Dublin, Ireland"), "", "not remote"},
		{job("Software Engineer", "Example City, MA"), "", "not remote"},
		{job("Software Engineer", "Example City, MA"), "Senior Software Engineer\nLocation:\nRemote, US\nMade-up.", ""},
		{job("Software Engineer", "Remote, US"), "Location(s):\nUS (remote), Example City (hybrid), or Sample Town (hybrid)\nWho We Are", ""},
		{job("Software Engineer", "Example City, MA"), "Location(s):\nUS (remote), Example City (hybrid), or Sample Town (hybrid)", ""},
		{job("Software Engineer", "Example City, MA"), "Location(s):\nCanada (remote), Example City, US (hybrid)", "not remote"},
		{job("Software Engineer", "Example City, MA"), "Location: Example City, MA (hybrid)", "not remote"},

		// Years.
		{job("Software Engineer", "Remote, US"), "5+ years of back-end experience with Java", ""},
		{job("Software Engineer", "Remote, US"), "8+ years of experience with object-oriented languages", "8+ years"},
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

func TestSalary(t *testing.T) {
	for text, want := range map[string]string{
		"Pay Zone Philosophy.\nZone A\n$150,000\n—\n$240,000 USD\nZone B\n$130,000\n—\n$210,000 USD\nZone C\n$120,000\n—\n$190,000 USD\nHow we hire": "Zone A: $150,000 – $240,000; Zone B: $130,000 – $210,000; Zone C: $120,000 – $190,000",
		"Zone A: $150,000 - $240,000 USD": "Zone A: $150,000 – $240,000",
		"Base pay: $100,000 - $120,000":   "$100,000 – $120,000",
		"Made-up.":                        "",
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
	fixture, err := os.ReadFile("testdata/jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/boards/toast/jobs" || r.URL.Query().Get("content") != "true" {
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
	if strings.Join(got, ",") != "9500001,9500002" {
		t.Fatalf("kept %v, want 9500001,9500002", got)
	}

	a := jobs[0]
	if a.CompanyName != "Toast" || a.JobTitle != "Senior Software Engineer, Example Payroll" ||
		a.Link != "https://careers.example.com/jobs?gh_jid=9500001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote, US" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "Zone A: $150,000 – $240,000; Zone B: $130,000 – $210,000; Zone C: $120,000 – $190,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-09-29" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	// Listed at an office, but the description says it's remote.
	if b := jobs[1]; b.Location == nil || *b.Location != "Remote, US" || b.SalaryRange != nil {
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
		{ID: 2, PostingID: "9500004", Status: "INTERESTED"},    // listed but filtered out
		{ID: 3, PostingID: "9000000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Toast" {
		t.Errorf("checked company %q, want Toast", e.company)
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
