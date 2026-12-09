package avaya

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/successfactors"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

func TestCheckListing(t *testing.T) {
	cases := []struct {
		title, location string
		wantReject      string // substring of the reason; "" = kept
	}{
		{"Senior Software Engineer (Architecture & Innovation)", "Virtual, US", ""},
		{"Sr. Software Engineer - Core Systems", "Virtual, US", ""},
		{"Software Engineer II", "Virtual, TX, US", ""},
		{"Senior Full-Stack Engineer", "Remote, US", ""},

		{"Principal Software Engineer (Analytics Platform)", "Virtual, US", "doesn't start"},
		{"Software Consulting Engineer - Core Systems", "Virtual, US", "doesn't start"},
		{"Senior Software Architect", "Virtual, US", "doesn't start"},
		{"Software Senior Engineer", "Virtual, US", "doesn't start"},
		{"Senior Software Engineer, Mobile", "Virtual, US", `"Mobile"`},
		{"Software Engineer (Frontend)", "Virtual, US", `"Frontend"`},
		{"Software Engineer (Contract)", "Virtual, US", `"Contract"`},

		{"Software Engineer IV", "Pune, IN", "isn't remote"},
		{"Senior Software Engineer", "Dulles, VA, US", "isn't remote"},
		{"Senior Software Engineer", "Virtual, CA", "isn't remote"}, // Canada
		{"Senior Software Engineer", "Virtual / Poland, PL", "isn't remote"},
		{"Senior Software Engineer", "Virtual Office Singapore, SG", "isn't remote"},
	}
	for _, c := range cases {
		got := Criteria.CheckListing(successfactors.Listing{Title: c.title, Location: c.location})
		if c.wantReject == "" && got != "" {
			t.Errorf("%q @ %q: rejected (%s), want kept", c.title, c.location, got)
		}
		if c.wantReject != "" && !strings.Contains(got, c.wantReject) {
			t.Errorf("%q @ %q: got %q, want rejection containing %q", c.title, c.location, got, c.wantReject)
		}
	}
}

func TestCheckDetails(t *testing.T) {
	if got := Criteria.CheckDetails("10+ years of relevant software engineering experience."); got != "" {
		t.Errorf("10 years: rejected (%s), want kept", got)
	}
	if got := Criteria.CheckDetails("12+ years of software engineering experience."); !strings.Contains(got, "12+ years") {
		t.Errorf("12 years: got %q, want rejection", got)
	}
}

func fastWeb() *web.Client {
	w := web.New()
	w.MinInterval = 0
	w.BaseBackoff = time.Millisecond
	w.MaxRetries = 1
	return w
}

// fixtureServer serves the search pages by startrow and posting pages by ID.
// Requests it doesn't know get 404s; posting pages are counted in fetched.
func fixtureServer(t *testing.T, fetched *[]string) *httptest.Server {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/search/":
			if r.URL.Query().Get("sortColumn") != "referencedate" {
				http.Error(w, "unsorted", http.StatusBadRequest)
				return
			}
			switch r.URL.Query().Get("startrow") {
			case "0":
				w.Write(read("search1.html"))
			case "3":
				w.Write(read("search2.html"))
			default:
				http.NotFound(w, r)
			}
		case strings.HasPrefix(r.URL.Path, "/job/"):
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			id := parts[len(parts)-1]
			b, err := os.ReadFile("testdata/job" + id + ".html")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			if fetched != nil {
				*fetched = append(*fetched, id)
			}
			w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestScan(t *testing.T) {
	var fetched []string
	srv := fixtureServer(t, &fetched)
	jobs, err := New(srv.URL, fastWeb(), Criteria).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 9600002 asks for 12+ years; the rest fail the listing checks, so their
	// pages aren't fetched.
	if strings.Join(fetched, ",") != "9600001,9600002,9600006" {
		t.Errorf("fetched postings %v", fetched)
	}
	if len(jobs) != 2 {
		for _, j := range jobs {
			t.Logf("kept %s", j.JobTitle)
		}
		t.Fatalf("kept %d jobs, want 2", len(jobs))
	}

	a := jobs[0]
	if a.CompanyName != "Avaya" || a.PostingID != "9600001" || a.JobTitle != "Senior Software Engineer (Example Platform)" ||
		a.Link != srv.URL+"/job/Virtual-Senior-Software-Engineer-%28Example-Platform%29/9600001/" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-12-09" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if a.Location == nil || *a.Location != "Virtual, US" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$179,000 – $234,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}

	if b := jobs[1]; b.PostingID != "9600006" || b.SalaryRange != nil || b.PostedDate == nil ||
		b.PostedDate.Format("2006-01-02") != "2026-11-13" {
		t.Errorf("job 2 = %+v", b)
	}
}

// recordingExpirer returns fixed saved jobs and records what gets expired.
type recordingExpirer struct {
	saved   []store.Job
	company string
	called  bool
	expired []int64
}

func (e *recordingExpirer) CompanyJobs(_ context.Context, company string, _ []string) ([]store.Job, error) {
	e.company, e.called = company, true
	return e.saved, nil
}

func (e *recordingExpirer) MarkExpired(_ context.Context, ids []int64, _ []string) ([]store.Job, error) {
	e.expired = append(e.expired, ids...)
	return make([]store.Job, len(ids)), nil
}

func TestScanExpiresMissingPostings(t *testing.T) {
	e := &recordingExpirer{saved: []store.Job{
		{ID: 1, PostingID: "9600001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "9600004", Status: "INTERESTED"},    // listed on page 2 but filtered out
		{ID: 3, PostingID: "9000000", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t, nil).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Avaya" {
		t.Errorf("checked company %q, want Avaya", e.company)
	}
	if len(e.expired) != 1 || e.expired[0] != 3 {
		t.Errorf("expired %v, want [3]", e.expired)
	}
}

func TestScanIncompleteSearchSkipsExpiration(t *testing.T) {
	page1, err := os.ReadFile("testdata/search1.html")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search/" && r.URL.Query().Get("startrow") == "0" {
			w.Write(page1)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/job/") {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "oops", http.StatusInternalServerError)
	}))
	defer srv.Close()
	e := &recordingExpirer{saved: []store.Job{{ID: 1, PostingID: "9000000", Status: "NEW"}}}
	_, err = New(srv.URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e))
	if err == nil || !strings.Contains(err.Error(), "search stopped early") || !strings.Contains(err.Error(), "500") {
		t.Errorf("err = %v, want it to say the search stopped early with the 500", err)
	}
	if e.called || len(e.expired) != 0 {
		t.Errorf("expiration ran on an incomplete list: expired %v", e.expired)
	}
}

func TestScanErrors(t *testing.T) {
	for _, c := range []struct {
		name, body, wantErr string
		status              int
	}{
		{"server error", "oops", "500", 500},
		{"layout changed", "<html><body>Welcome</body></html>", "layout may have changed", 200},
		{"no rows", `<span class="paginationLabel">Results <b>1 – 3</b> of <b>3</b></span>`, "no result rows", 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			e := &recordingExpirer{saved: []store.Job{{ID: 1, PostingID: "9000000", Status: "NEW"}}}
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

func TestNoResultsPageIsEmpty(t *testing.T) {
	// With nothing matching, the site lists other recent postings as
	// suggestions; they must not count.
	body, err := os.ReadFile("testdata/noresults.html")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	defer srv.Close()
	c := &successfactors.Client{BaseURL: srv.URL, Web: fastWeb()}
	got, err := c.Search(context.Background(), nil)
	if err != nil || len(got) != 0 {
		t.Errorf("got %d listings, err %v; want none", len(got), err)
	}
}
