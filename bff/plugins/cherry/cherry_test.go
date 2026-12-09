package cherry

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

func listing(title, location, workplace string) ashby.Job {
	return ashby.Job{Title: title, Location: location, WorkplaceType: workplace}
}

func TestCheckListing(t *testing.T) {
	cases := []struct {
		j          ashby.Job
		wantReject string // substring of the reason; "" = kept
	}{
		{listing("Mid-Level Software Engineer", "Remote (US)", "Remote"), ""},
		{listing("Senior Software Engineer", "Remote (US)", "Remote"), ""},
		{listing("Software Engineer II", "Remote - United States", "Remote"), ""},
		{listing("Senior Backend Engineer", "Remote (USA)", "Remote"), ""},

		{listing("Staff Software Engineer", "Remote (US)", "Remote"), "doesn't start"},
		{listing("Senior IT Engineer", "Remote (US)", "Remote"), "doesn't start"},
		{listing("Senior Software Engineer, Frontend", "Remote (US)", "Remote"), `"Frontend"`},
		{listing("Senior Software Engineer, Mobile", "Remote (US)", "Remote"), `"Mobile"`},
		{listing("Software Engineer (Contract)", "Remote (US)", "Remote"), `"Contract"`},

		{listing("Software Engineer", "Istanbul", "Remote"), "aren't in the US"},
		{listing("Software Engineer", "Remote (US)", "Hybrid"), "workplace type is Hybrid"},
		{listing("Software Engineer", "Remote (US)", ""), "no workplace type"},
	}
	for _, c := range cases {
		got := Criteria.CheckListing(c.j)
		if c.wantReject == "" && got != "" {
			t.Errorf("%q @ %q: rejected (%s), want kept", c.j.Title, c.j.Location, got)
		}
		if c.wantReject != "" && !strings.Contains(got, c.wantReject) {
			t.Errorf("%q @ %q: got %q, want rejection containing %q", c.j.Title, c.j.Location, got, c.wantReject)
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

// fixtureServer serves the board page and posting pages; fetched records the
// posting pages requested.
func fixtureServer(t *testing.T, fetched *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if parts[0] != "withcherry" {
			http.NotFound(w, r)
			return
		}
		name := "board"
		if len(parts) == 2 {
			name = parts[1]
			if fetched != nil {
				*fetched = append(*fetched, name[len(name)-1:])
			}
		}
		b, err := os.ReadFile("testdata/" + name + ".html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const id1 = "00000000-0000-4000-8000-000000000001"

func TestScan(t *testing.T) {
	var fetched []string
	srv := fixtureServer(t, &fetched)
	jobs, err := New(srv.URL, fastWeb(), Criteria).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Only candidates' pages are fetched; 7 is remote in the US through its
	// secondary location, then dropped for asking 8+ years.
	if strings.Join(fetched, ",") != "1,2,7" {
		t.Errorf("fetched postings %v, want 1,2,7", fetched)
	}
	if len(jobs) != 2 {
		for _, j := range jobs {
			t.Logf("kept %s", j.JobTitle)
		}
		t.Fatalf("kept %d jobs, want 2", len(jobs))
	}

	a := jobs[0]
	if a.CompanyName != "Cherry" || a.PostingID != id1 || a.JobTitle != "Mid-Level Software Engineer" ||
		a.Link != srv.URL+"/withcherry/"+id1 {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote (US)" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$120,000 – $150,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate != nil {
		t.Errorf("posted = %v, want none (the pages don't say)", a.PostedDate)
	}

	if b := jobs[1]; b.JobTitle != "Senior Software Engineer" || b.SalaryRange != nil {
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
		{ID: 1, PostingID: id1, Status: "NEW"},                                              // listed and kept
		{ID: 2, PostingID: "00000000-0000-4000-8000-000000000005", Status: "INTERESTED"},    // listed but filtered out
		{ID: 3, PostingID: "00000000-0000-4000-8000-000000000099", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t, nil).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Cherry" {
		t.Errorf("checked company %q, want Cherry", e.company)
	}
	if len(e.expired) != 1 || e.expired[0] != 3 {
		t.Errorf("expired %v, want [3]", e.expired)
	}
}

func TestScanPostingPageFails(t *testing.T) {
	board, err := os.ReadFile("testdata/board.html")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/withcherry" {
			w.Write(board)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	jobs, err := New(srv.URL, fastWeb(), Criteria).Scan(context.Background())
	if err == nil || !strings.Contains(err.Error(), "3 of 3 postings couldn't be checked") || !strings.Contains(err.Error(), "404") {
		t.Errorf("err = %v, want it to say 3 of 3 postings failed with a 404", err)
	}
	if len(jobs) != 0 {
		t.Errorf("kept %d jobs, want none", len(jobs))
	}
}

func TestScanErrors(t *testing.T) {
	for _, c := range []struct {
		name, body, wantErr string
		status              int
	}{
		{"server error", "oops", "500", 500},
		{"no app data", "<html><body>Welcome</body></html>", "no window.__appData", 200},
		{"bad app data", "<script>window.__appData = {oops</script>", "couldn't read window.__appData", 200},
		{"no postings", `<script>window.__appData = {"jobBoard": null};</script>`, "no job postings", 200},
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
