package bantyr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

func TestCheckTitle(t *testing.T) {
	for title, want := range map[string]string{
		"Payment Processing Software Engineer":       "",
		"Founding Senior Backend Engineer":           "",
		"API Engineer":                               "",
		"Senior Full-Stack Engineer, Example":        "",
		"Frontend Engineer (React)":                  "doesn't name",
		"Senior Mobile Engineer (iOS, React Native)": "doesn't name",
		"Security Engineer":                          "doesn't name",
		"Site Reliability / DevOps Engineer":         "doesn't name",
		"Test Automation Engineer":                   "doesn't name",
		"Staff Software Engineer":                    `"Staff"`,
		"Frontend Software Engineer":                 `"Frontend"`,
		"Software Engineer (Contract)":               `"Contract"`,
	} {
		got := Criteria.CheckTitle(title)
		if want == "" && got != "" {
			t.Errorf("%q: rejected (%s), want kept", title, got)
		}
		if want != "" && !strings.Contains(got, want) {
			t.Errorf("%q: got %q, want rejection containing %q", title, got, want)
		}
	}
}

func TestCheckDetails(t *testing.T) {
	p := func(details string, quals ...string) Posting {
		return Posting{Title: "Example Software Engineer", Details: details, Qualifications: quals}
	}
	cases := []struct {
		name string
		d    Posting
		want string
	}{
		{"remote, full or part time", p("Intro.\n\nRemote · Full-time or part-time · $1–$2 per year"), ""},
		{"remote with in-person possible", p("Remote, with in-person possible depending on location · Full-time and part-time offered · $1–$2"), ""},
		{"no terms line", p("Made-up description."), ""},
		{"bullet with a dot isn't a terms line", p("- Build remote · example tools\n\nRemote · Full-time"), ""},
		{"on site", p("On-site in Example City · Full-time"), `workplace is "On-site in Example City"`},
		{"hybrid", p("Hybrid · Full-time"), `workplace is "Hybrid"`},
		{"part time only", p("Remote · Part-time · $80 per hour"), "not full time"},
		{"6 years", p("x", "6+ years building backend systems"), ""},
		{"8 years", p("x", "8+ years building backend systems"), "8+ years"},
		{"range counts by lower end", p("x", "5-8 years of backend work"), ""},
		{"first number counts", p("x", "4+ years building systems, including 7+ years on example code"), ""},
		{"nice to have skipped", p("x", "3+ years of example work", "Nice to have: 10+ years with example payouts"), ""},
		{"description fallback", p("You have 9+ years of professional experience."), "9+ years"},
	}
	for _, c := range cases {
		got := Criteria.CheckDetails(c.d)
		if c.want == "" && got != "" {
			t.Errorf("%s: rejected (%s), want kept", c.name, got)
		}
		if c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want rejection containing %q", c.name, got, c.want)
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

// fixtureServer serves testdata/jobs.json and testdata/job<N>.json, and
// records which details were fetched. Missing job files are 404s.
func fixtureServer(t *testing.T, fetched *[]string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/api/careers/jobs"
		var file string
		switch {
		case r.URL.Path == prefix:
			file = "testdata/jobs.json"
		case strings.HasPrefix(r.URL.Path, prefix+"/exjob"):
			id := strings.TrimPrefix(r.URL.Path, prefix+"/")
			mu.Lock()
			*fetched = append(*fetched, id[len(id)-1:])
			mu.Unlock()
			file = "testdata/job" + strings.TrimLeft(strings.TrimPrefix(id, "exjob"), "0") + ".json"
		default:
			http.NotFound(w, r)
			return
		}
		b, err := os.ReadFile(file)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"Job not found","statusCode":404}`))
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestScan(t *testing.T) {
	var fetched []string
	jobs, err := New(fixtureServer(t, &fetched).URL, fastWeb(), Criteria).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Titles 4 (Frontend) and 5 (Sales) are rejected without fetching details;
	// 8 is gone (404) and skipped without an error.
	if got := strings.Join(fetched, ","); got != "1,2,3,6,7,8" {
		t.Errorf("fetched details of %s, want 1,2,3,6,7,8", got)
	}
	var kept []string
	for _, j := range jobs {
		kept = append(kept, j.PostingID[len(j.PostingID)-1:])
	}
	if strings.Join(kept, ",") != "1,2" {
		t.Fatalf("kept %v, want 1,2", kept)
	}

	a := jobs[0]
	if a.CompanyName != "Bantyr" || a.PostingID != "exjob0000000000000000001" ||
		a.JobTitle != "Example Ledger Software Engineer" ||
		a.Link != "https://bantyr.io/careers/exjob0000000000000000001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$140,000 – $190,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate != nil {
		t.Errorf("posted = %v, want none", a.PostedDate)
	}
	if b := jobs[1]; b.Location != nil || b.SalaryRange != nil {
		t.Errorf("job 2 = %+v, want no location or salary", b)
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
		{ID: 1, PostingID: "exjob0000000000000000001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "exjob0000000000000000005", Status: "INTERESTED"},    // listed but filtered out
		{ID: 3, PostingID: "exjob0000000000000000099", Status: "USER_REJECTED"}, // gone
	}}
	var fetched []string
	if _, err := New(fixtureServer(t, &fetched).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Bantyr" {
		t.Errorf("checked company %q, want Bantyr", e.company)
	}
	if len(e.expired) != 1 || e.expired[0] != 3 {
		t.Errorf("expired %v, want [3]", e.expired)
	}
}

func TestScanDetailErrors(t *testing.T) {
	list, _ := os.ReadFile("testdata/jobs.json")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/careers/jobs" {
			w.Write(list)
			return
		}
		http.Error(w, "oops", http.StatusInternalServerError)
	}))
	defer srv.Close()
	e := &recordingExpirer{saved: []store.Job{
		{ID: 1, PostingID: "exjob0000000000000000001", Status: "NEW"}, // listed; details failed
		{ID: 2, PostingID: "exjob0000000000000000099", Status: "NEW"}, // gone
	}}
	jobs, err := New(srv.URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e))
	if err == nil || !strings.Contains(err.Error(), "6 of 6 postings couldn't be checked") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v", err)
	}
	if len(jobs) != 0 {
		t.Errorf("kept %d jobs, want none", len(jobs))
	}
	// The list was complete, so expiration still runs; failed details count as open.
	if len(e.expired) != 1 || e.expired[0] != 2 {
		t.Errorf("expired %v, want [2]", e.expired)
	}
}

func TestScanListErrors(t *testing.T) {
	for _, c := range []struct {
		name, body, wantErr string
		status              int
	}{
		{"server error", "oops", "500", 500},
		{"no jobs field", `{"items":[]}`, `no "jobs" field`, 200},
		{"bad json", "{oops", "decoding JSON", 200},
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
			if len(jobs) != 0 || len(e.expired) != 0 || e.company != "" {
				t.Errorf("jobs=%d expired=%v checked=%q, want none", len(jobs), e.expired, e.company)
			}
		})
	}
}
