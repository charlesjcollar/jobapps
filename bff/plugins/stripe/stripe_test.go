package stripe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

func TestCheckTitle(t *testing.T) {
	cases := []struct {
		title      string
		wantReject string // substring of the reason; "" = kept
	}{
		{"Software Engineer, Example", ""},
		{"Staff Software Engineer, Example", ""},
		{"Backend Engineer, Example", ""},
		{"Full Stack Engineer, Example", ""},

		{"Staff Engineer, Example", "doesn't start"},
		{"Engineering Manager, Example", "doesn't start"},
		{"Principal Software Engineer", "doesn't start"},
		{"Software Engineer, Intern", `"Intern"`},
		{"Software Engineer, New Grad - Frontend", `"Frontend"`},
		{"Staff Software Engineer, Mobile Example", `"Mobile"`},
		{"Software Engineer, Security Example", `"Security"`},
	}
	for _, c := range cases {
		got := Criteria.CheckTitle(c.title)
		if c.wantReject == "" && got != "" {
			t.Errorf("%q: rejected (%s), want kept", c.title, got)
		}
		if c.wantReject != "" && !strings.Contains(got, c.wantReject) {
			t.Errorf("%q: got %q, want rejection containing %q", c.title, got, c.wantReject)
		}
	}
}

func TestCheckDetails(t *testing.T) {
	remoteUS := []string{"Remote in United States", "Seattle"}
	cases := []struct {
		d          Details
		wantReject string
	}{
		{Details{EmploymentType: "Full time", Locations: remoteUS}, ""},
		{Details{EmploymentType: "Full time", Locations: []string{"Remote in Canada", "Remote in United States"}}, ""},
		{Details{EmploymentType: "Full time", Locations: remoteUS, Description: "* 10+ years of professional software engineering experience"}, ""},
		{Details{EmploymentType: "Full time", Locations: remoteUS, Description: "* 2–12+ years of professional software development experience"}, ""},

		{Details{EmploymentType: "Full time", Locations: remoteUS, Description: "* 12+ years of software engineering experience"}, "12+ years"},
		{Details{EmploymentType: "Fixed term", Locations: remoteUS}, "employment type is Fixed term"},
		{Details{Locations: remoteUS}, "no employment type"},
		{Details{EmploymentType: "Full time", Locations: []string{"Seattle", "Remote in Canada"}}, "don't include"},
		{Details{EmploymentType: "Full time"}, "don't include"},
		{Details{EmploymentType: "Full time", Locations: remoteUS, Hidden: true}, "hidden"},
	}
	for _, c := range cases {
		got := Criteria.CheckDetails(c.d)
		if c.wantReject == "" && got != "" {
			t.Errorf("%+v: rejected (%s), want kept", c.d, got)
		}
		if c.wantReject != "" && !strings.Contains(got, c.wantReject) {
			t.Errorf("%+v: got %q, want rejection containing %q", c.d, got, c.wantReject)
		}
	}
}

func TestSlugify(t *testing.T) {
	for title, want := range map[string]string{
		"Software Engineer, Bridge":                         "software-engineer-bridge",
		"Full Stack Engineer, Support Experience (Example)": "full-stack-engineer-support-experience-example",
		"Software Engineer, Early Career — Immediate Start": "software-engineer-early-career-immediate-start",
		" ¿? ": "listing",
	} {
		if got := slugify(title); got != want {
			t.Errorf("slugify(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestUnescapeJS(t *testing.T) {
	for in, want := range map[string]string{
		`plain`:                 "plain",
		`a\nb`:                  "a\nb",
		`\x3Cp>`:                "<p>",
		`say \"hi\" \\ there`:   `say "hi" \ there`,
		`café`:                  "café",
		`bad \x3 and trailing\`: `bad x3 and trailing\`,
	} {
		if got := unescapeJS(in); got != want {
			t.Errorf("unescapeJS(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHydrationReferences(t *testing.T) {
	// Seroval writes a repeated object once and refers back to it by id.
	page := `<script id="__NAUTILUS_HYDRATION_DATA__" type="application/json">` +
		`{"t":10,"i":0,"p":{"k":["a","b"],"v":[{"t":10,"i":1,"p":{"k":["name"],"v":[{"t":1,"s":"x"}]},"o":0},{"t":4,"i":1}]},"o":0}` +
		`</script>`
	data, err := hydrationData(page)
	if err != nil {
		t.Fatal(err)
	}
	b, ok := findKey(data, "b", 0)
	if m, _ := b.(map[string]any); !ok || m["name"] != "x" {
		t.Errorf("b = %v, want the object a refers to", b)
	}
}

func fastWeb() *web.Client {
	w := web.New()
	w.MinInterval = 0
	w.BaseBackoff = time.Millisecond
	w.MaxRetries = 1
	return w
}

// fixtureServer serves the Greenhouse board and stripe.com posting pages by
// ID; fetched records the posting pages requested. Like stripe.com, a wrong
// slug redirects to the right one.
func fixtureServer(t *testing.T, fetched *[]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/boards/stripe/jobs":
			b, err := os.ReadFile("testdata/jobs.json")
			if err != nil {
				t.Error(err)
			}
			w.Write(b)
		case strings.HasPrefix(r.URL.Path, "/careers/listing/"):
			parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
			id := parts[len(parts)-1]
			if parts[2] == "wrong-slug" {
				http.Redirect(w, r, "/careers/listing/right-slug/"+id, http.StatusTemporaryRedirect)
				return
			}
			b, err := os.ReadFile("testdata/listing" + id + ".html")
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

func newPlugin(url string) *Plugin { return New(url, url, fastWeb(), Criteria) }

func TestScan(t *testing.T) {
	var fetched []string
	srv := fixtureServer(t, &fetched)
	jobs, err := newPlugin(srv.URL).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// 5 and 7 fail the title checks, so their pages aren't fetched.
	if got := strings.Join(fetched, ","); got != "9700001,9700002,9700003,9700004,9700006,9700008,9700009" {
		t.Errorf("fetched postings %v", got)
	}
	if len(jobs) != 2 {
		for _, j := range jobs {
			t.Logf("kept %s", j.JobTitle)
		}
		t.Fatalf("kept %d jobs, want 2", len(jobs))
	}

	a := jobs[0]
	if a.CompanyName != "Stripe" || a.PostingID != "9700001" || a.JobTitle != "Software Engineer, Example Payments" ||
		a.Link != srv.URL+"/careers/listing/software-engineer-example-payments/9700001" {
		t.Errorf("job 1 = %+v", a)
	}
	if a.Location == nil || *a.Location != "Remote in United States" {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange == nil || *a.SalaryRange != "$150,000 – $225,000" {
		t.Errorf("salary = %v", a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-20" {
		t.Errorf("posted = %v", a.PostedDate)
	}

	// Remote in Canada is listed first, but the saved location is the US one.
	b := jobs[1]
	if b.PostingID != "9700002" || b.SalaryRange != nil || b.Location == nil || *b.Location != "Remote in United States" {
		t.Errorf("job 2 = %+v", b)
	}
}

func TestDetailsFollowsSlugRedirect(t *testing.T) {
	srv := fixtureServer(t, nil)
	p := newPlugin(srv.URL)
	body, err := p.web.Get(context.Background(), p.ListingURL("wrong-slug", "9700001"))
	if err != nil || !strings.Contains(string(body), hydrationMarker) {
		t.Errorf("redirected page: err %v", err)
	}
}

// recordingExpirer returns fixed saved jobs and records what gets expired.
type recordingExpirer struct {
	saved   []store.Job
	company string
	openIDs []string
	expired []int64
}

func (e *recordingExpirer) CompanyJobs(_ context.Context, company string, openIDs []string) ([]store.Job, error) {
	e.company, e.openIDs = company, openIDs
	return e.saved, nil
}

func (e *recordingExpirer) MarkExpired(_ context.Context, ids []int64, _ []string) ([]store.Job, error) {
	e.expired = append(e.expired, ids...)
	return make([]store.Job, len(ids)), nil
}

func TestScanExpiresMissingPostings(t *testing.T) {
	e := &recordingExpirer{saved: []store.Job{
		{ID: 1, PostingID: "9700001", Status: "NEW"},        // listed and kept
		{ID: 2, PostingID: "9700004", Status: "INTERESTED"}, // listed but filtered out
		{ID: 3, PostingID: "9000000", Status: "NEW"},        // gone from Greenhouse
		{ID: 4, PostingID: "9700009", Status: "NEW"},        // on Greenhouse, but closed on stripe.com
	}}
	if _, err := newPlugin(fixtureServer(t, nil).URL).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "Stripe" {
		t.Errorf("checked company %q, want Stripe", e.company)
	}
	if len(e.expired) != 2 || e.expired[0] != 3 || e.expired[1] != 4 {
		t.Errorf("expired %v, want [3 4]", e.expired)
	}
}

func TestScanPostingPageFails(t *testing.T) {
	board, err := os.ReadFile("testdata/jobs.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/boards/stripe/jobs":
			w.Write(board)
		case strings.HasSuffix(r.URL.Path, "/9700001"):
			w.Write([]byte("<html><body>Redesigned</body></html>"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	// Saved postings whose pages couldn't be read stay open.
	e := &recordingExpirer{saved: []store.Job{{ID: 1, PostingID: "9700009", Status: "NEW"}}}
	jobs, err := newPlugin(srv.URL).Scan(scan.WithExpirer(context.Background(), e))
	if err == nil || !strings.Contains(err.Error(), "7 of 7 postings couldn't be checked") {
		t.Errorf("err = %v, want it to say 7 of 7 postings failed", err)
	}
	if len(jobs) != 0 || len(e.expired) != 0 {
		t.Errorf("jobs=%d expired=%v, want none", len(jobs), e.expired)
	}
}

func TestScanPageChanged(t *testing.T) {
	for _, c := range []struct{ name, body, wantErr string }{
		{"no data", "<html><body>Welcome</body></html>", "no __NAUTILUS_HYDRATION_DATA__"},
		{"unterminated", `<script id="__NAUTILUS_HYDRATION_DATA__" type="application/json">{"t":10`, "unterminated"},
		{"bad json", `<script id="__NAUTILUS_HYDRATION_DATA__" type="application/json">{oops</script>`, "couldn't read"},
		{"no listing", `<script id="__NAUTILUS_HYDRATION_DATA__" type="application/json">{"t":10,"i":0,"p":{"k":["x"],"v":[{"t":1,"s":"y"}]},"o":0}</script>`, "no listing in the page data"},
	} {
		t.Run(c.name, func(t *testing.T) {
			board, _ := os.ReadFile("testdata/jobs.json")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/boards/stripe/jobs" {
					w.Write(board)
					return
				}
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			_, err := newPlugin(srv.URL).Scan(context.Background())
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("err = %v, want it to mention %q", err, c.wantErr)
			}
		})
	}
}

func TestScanBoardErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "oops", http.StatusInternalServerError)
	}))
	defer srv.Close()
	e := &recordingExpirer{saved: []store.Job{{ID: 1, PostingID: "x", Status: "NEW"}}}
	jobs, err := newPlugin(srv.URL).Scan(scan.WithExpirer(context.Background(), e))
	if err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("err = %v, want a 500", err)
	}
	if len(jobs) != 0 || len(e.expired) != 0 {
		t.Errorf("jobs=%d expired=%v, want none", len(jobs), e.expired)
	}
}
