package zillow

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/plugins/shared/workday"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

func TestCheckTitle(t *testing.T) {
	for title, want := range map[string]string{
		"Software Development Engineer, Full Stack":               "",
		"Senior Software Development Engineer, Big Data":          "",
		"Senior Software Development Engineer - Big Data":         "",
		"Software Engineering, Full Stack":                        "",
		"Senior Software Development Engineer (Example Platform)": "",
		"Principal Software Development Engineer, Full Stack":     "doesn't start",
		"Senior Manager, Software Development Engineering":        "doesn't start",
		"Software Engineering Manager, Example":                   `"Manager"`,
		"Senior Software Development Engineer, FrontEnd":          `"Frontend"`,
		"Senior Software Development Engineer, iOS - Example":     `"iOS"`,
		"Senior Machine Learning Engineer, Example":               "doesn't start",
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

func TestCheckListedLocation(t *testing.T) {
	for loc, kept := range map[string]bool{
		"Remote-USA": true, "Remote-CA": true, "Remote-WA": true, "2 Locations": true,
		"Remote-Germany": false, "Bengaluru": false, "Mexico City": false, "Example City-WA-Main St": false,
	} {
		if got := Criteria.CheckListedLocation(loc) == ""; got != kept {
			t.Errorf("%q: kept=%v, want %v", loc, got, kept)
		}
	}
}

func TestCheckDetails(t *testing.T) {
	d := func(remote, loc, country, timeType string) workday.Posting {
		p := workday.Posting{Title: "Software Development Engineer", RemoteType: remote, Location: loc, TimeType: timeType}
		p.Country.Descriptor = country
		return p
	}
	us := "United States of America"
	for _, c := range []struct {
		name string
		p    workday.Posting
		text string
		want string
	}{
		{"remote US", d("Remote", "Remote-USA", us, "Full time"), "", ""},
		{"no remote type, Remote-USA", d("", "Remote-USA", us, "Full time"), "", ""},
		{"no remote type, Remote-OR", d("", "Remote-OR", us, "Full time"), "", ""},
		{"hybrid", d("Hybrid", "Example City-WA", us, "Full time"), "", "not remote: workplace type Hybrid"},
		{"office", d("Office", "Bengaluru", "India", "Full time"), "", "not remote"},
		{"remote abroad", d("Remote", "Remote-Germany", "Germany", "Full time"), "", `country is "Germany"`},
		{"part time", d("Remote", "Remote-USA", us, "Part time"), "", `"Part time"`},
		{"5 years", d("Remote", "Remote-USA", us, "Full time"), "- 5+ years of professional software engineering experience", ""},
		{"7 years", d("Remote", "Remote-USA", us, "Full time"), "- 7+ years of building and running production software", "7+ years"},
		{"8 years", d("Remote", "Remote-USA", us, "Full time"), "- 8+ years of experience in software engineering", "8+ years"},
		{"no years", d("Remote", "Remote-USA", us, "Full time"), "Experience building example systems.", ""},
	} {
		got := Criteria.CheckDetails(c.p, c.text)
		if c.want == "" && got != "" {
			t.Errorf("%s: rejected (%s), want kept", c.name, got)
		}
		if c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want rejection containing %q", c.name, got, c.want)
		}
	}
}

func TestSalary(t *testing.T) {
	for text, want := range map[string]string{
		"In A and B the standard base pay range for this role is $132,400.00 - $222,600.00 annually.\n\nIn C the standard base pay range for this role is $125,800.00 - $211,400.00 annually.": "$125,800 – $222,600 (by state)",
		"The base pay range for this role is $156,200.00 - $262,600.00 annually.":                                                                                                              "$156,200 – $262,600",
		"A $500 - $1,000 stipend.": "",
		"Made-up.":                 "",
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

var detailID = regexp.MustCompile(`_EX0*(\d+)-\d+$`)

// fixtureServer serves testdata/search.json through the search API and
// testdata/detail<N>.json as details; a missing detail file is a 404. It
// records which details were fetched.
func fixtureServer(t *testing.T, fetched *[]string) *httptest.Server {
	t.Helper()
	search, err := os.ReadFile("testdata/search.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []json.RawMessage
	if err := json.Unmarshal(search, &all); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	const api = "/wday/cxs/zillow/Zillow_Group_External"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == api+"/jobs":
			var req struct{ Limit, Offset int }
			json.NewDecoder(r.Body).Decode(&req)
			page := []json.RawMessage{}
			for i := req.Offset; i < len(all) && i < req.Offset+req.Limit; i++ {
				page = append(page, all[i])
			}
			total := 0
			if req.Offset == 0 {
				total = len(all)
			}
			json.NewEncoder(w).Encode(map[string]any{"total": total, "jobPostings": page})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, api+"/job/"):
			m := detailID.FindStringSubmatch(r.URL.Path)
			if m == nil {
				http.NotFound(w, r)
				return
			}
			mu.Lock()
			*fetched = append(*fetched, m[1])
			mu.Unlock()
			b, err := os.ReadFile("testdata/detail" + m[1] + ".json")
			if err != nil {
				http.NotFound(w, r)
				return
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
	jobs, err := New(fixtureServer(t, &fetched).URL, fastWeb(), Criteria).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 4 is in an office, 5 and 6 fail on title, 7 isn't engineering; 10's
	// details are gone (404) and skipped without an error; 1's second
	// location isn't fetched again.
	slices.Sort(fetched)
	if got := strings.Join(fetched, ","); got != "1,10,2,3,8,9" {
		t.Errorf("fetched details of %s, want 1,10,2,3,8,9", got)
	}
	var kept []string
	for _, j := range jobs {
		kept = append(kept, j.PostingID)
	}
	if strings.Join(kept, ",") != "EX0001,EX0002" {
		t.Fatalf("kept %v, want EX0001,EX0002", kept)
	}

	a := jobs[0]
	if a.CompanyName != "Zillow" || a.JobTitle != "Software Development Engineer, Example Full Stack" ||
		a.Link != "https://example.myworkdayjobs.com/Example_Site/job/Remote-USA/Example-1_EX0001-1" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote-USA" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$125,800 – $222,600 (by state)" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-12-21" {
		t.Errorf("posted = %v", a.PostedDate)
	}
	if b := jobs[1]; b.SalaryRange == nil || *b.SalaryRange != "$156,200 – $262,600" {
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
		{ID: 1, PostingID: "EX0001", Status: "NEW"},           // listed and kept
		{ID: 2, PostingID: "EX0004", Status: "INTERESTED"},    // listed but filtered out
		{ID: 3, PostingID: "EX0099", Status: "USER_REJECTED"}, // gone
	}}
	var fetched []string
	if _, err := New(fixtureServer(t, &fetched).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Zillow" {
		t.Errorf("checked company %q, want Zillow", e.company)
	}
	if len(e.expired) != 1 || e.expired[0] != 3 {
		t.Errorf("expired %v, want [3]", e.expired)
	}
}

func TestScanDetailErrors(t *testing.T) {
	var fetched []string
	good := fixtureServer(t, &fetched)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			// The search works; every detail fails.
			req, _ := http.NewRequest(r.Method, good.URL+r.URL.Path, r.Body)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			defer res.Body.Close()
			var v any
			json.NewDecoder(res.Body).Decode(&v)
			json.NewEncoder(w).Encode(v)
			return
		}
		http.Error(w, "oops", http.StatusInternalServerError)
	}))
	defer srv.Close()
	e := &recordingExpirer{saved: []store.Job{
		{ID: 1, PostingID: "EX0001", Status: "NEW"}, // listed; details failed
		{ID: 2, PostingID: "EX0099", Status: "NEW"}, // gone
	}}
	jobs, err := New(srv.URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e))
	if err == nil || !strings.Contains(err.Error(), "6 of 6 postings couldn't be checked") || !strings.Contains(err.Error(), "500") {
		t.Fatalf("err = %v", err)
	}
	if len(jobs) != 0 {
		t.Errorf("kept %d jobs, want none", len(jobs))
	}
	// The search was complete, so expiration still runs.
	if len(e.expired) != 1 || e.expired[0] != 2 {
		t.Errorf("expired %v, want [2]", e.expired)
	}
}

func TestScanSearchErrors(t *testing.T) {
	for _, c := range []struct {
		name, body, wantErr string
		status              int
	}{
		{"server error", "oops", "500", 500},
		{"no postings field", `{"total":3}`, `no "jobPostings" field`, 200},
		{"short list", `{"total":50,"jobPostings":[]}`, "may be incomplete", 200},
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
