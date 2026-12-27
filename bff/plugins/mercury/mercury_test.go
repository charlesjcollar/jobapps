package mercury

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

const anyOffice = "San Francisco, CA, New York, NY, Portland, OR, or Remote within Canada or United States"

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
		{job("Senior Software Engineer - Example", anyOffice), "", ""},
		{job("Senior Backend Engineer - Example", anyOffice), "", ""},
		{job("Senior Full-Stack Engineer", anyOffice), "", ""},
		{job("Software Engineer - Example", anyOffice), "", ""},
		{job("Senior Engineering Manager - Example", anyOffice), "", "doesn't start"},
		{job("Senior Analytics Engineer - Example", anyOffice), "", "doesn't start"},
		{job("Senior Infrastructure Engineer", anyOffice), "", "doesn't start"},
		{job("Senior Software Engineer - Example Mobile", anyOffice), "", `"Mobile"`},
		{job("Senior Software Engineer - Example Frontend", anyOffice), "", `"Frontend"`},

		// Locations.
		{job("Software Engineer", "San Francisco, CA, New York, NY, Portland, OR, or Remote within United States"), "", ""},
		{job("Software Engineer", "Remote (US)"), "", ""},
		{job("Software Engineer", "New York, NY; San Francisco, CA"), "", "not remote"},
		{job("Software Engineer", "Boston, MA; San Francisco, CA"), "", "not remote"},
		{job("Software Engineer", "Toronto, ON, or Remote within Canada"), "", "not remote"},

		// Years.
		{job("Software Engineer", anyOffice), "Has 3-7 years of experience building example systems", ""},
		{job("Software Engineer", anyOffice), "- 8+ years of software engineering experience", "8+ years"},
		{job("Software Engineer", anyOffice), "- 8 or more years in backend roles", "8+ years"},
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
		"Our target ranges:\nUS employees (any location):\n$160,000\n—\n$200,000 USD\nCanadian employees (any location):\n$150,000\n—\n$190,000 CAD":                                                          "$160,000 – $200,000",
		"US employees in San Francisco:\n$210,000 — $260,000 USD\nUS employees (any location):\n$190,000 — $240,000 USD":                                                                                      "$190,000 – $240,000",
		"US employees in Example City or Sample Bay:\n$190,000 — $230,000 USD\nUS employees outside of Example City or Sample Bay:\n$170,000 — $210,000 USD\nCanadian employees (any location):\n$1 — $2 CAD": "$170,000 – $210,000 (in Example City or Sample Bay: $190,000 – $230,000)",
		"US employees in New York City:\n$210,000 — $260,000 USD\nCanadian employees:\n$1 — $2 CAD":                                                                                                           "$210,000 – $260,000",
		"Grew from $5M ARR to $100M ARR. Pay: $100,000 - $120,000":                                                                                                                                            "$100,000 – $120,000",
		"Made-up.": "",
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
		if r.URL.Path != "/v1/boards/mercury/jobs" || r.URL.Query().Get("content") != "true" {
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
	if strings.Join(got, ",") != "9600001,9600002" {
		t.Fatalf("kept %v, want 9600001,9600002", got)
	}

	a := jobs[0]
	if a.CompanyName != "Mercury" || a.JobTitle != "Senior Backend Engineer - Example Product" ||
		a.Link != "https://job-boards.greenhouse.io/mercury/jobs/9600001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != anyOffice {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$160,000 – $200,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-05" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	// The "any location" US range, not the San Francisco one listed first.
	if b := jobs[1]; b.SalaryRange == nil || *b.SalaryRange != "$190,000 – $240,000" {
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
		{ID: 1, PostingID: "9600001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "9600005", Status: "INTERESTED"},    // hidden on mercury.com, but still open
		{ID: 3, PostingID: "9000000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Mercury" {
		t.Errorf("checked company %q, want Mercury", e.company)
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
