package elevenlabs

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

func posting(title, workplace string, locations ...string) ashby.Job {
	j := ashby.Job{Title: title, WorkplaceType: workplace, EmploymentType: "FullTime"}
	if len(locations) > 0 {
		j.Location = locations[0]
		for _, l := range locations[1:] {
			j.SecondaryLocations = append(j.SecondaryLocations, struct {
				Location string `json:"location"`
			}{l})
		}
	}
	return j
}

const blurb = "HOW WE WORK\n- Global team: We prioritize your talent, not your location.\n\nWHAT WE OFFER\n- Offsite: we bring your team together in a new location in the US.\n"

func withLocation(section string) string {
	return blurb + "\nLOCATION\n" + section + "\n\n#LI-Remote\n\nWe are an equal opportunity employer."
}

func TestCheck(t *testing.T) {
	europe := []string{"Remote", "Europe", "United Kingdom"}
	cases := []struct {
		name       string
		j          ashby.Job
		text       string
		wantReject string // substring of the reason; "" = kept
	}{
		// Titles.
		{"backend leaning", posting("Full-Stack Engineer (Backend Leaning)", "Remote", europe...), withLocation("This role is remote and can be executed globally."), ""},
		{"front-end leaning", posting("Full-Stack Engineer (Front-End Leaning)", "Remote", europe...), withLocation("This role is remote and can be executed globally."), `"Front-End"`},
		{"mobile", posting("Mobile Engineer - Example", "Remote", europe...), "", "doesn't start"},
		{"forward deployed", posting("Forward Deployed Engineer - Software Engineer - USA", "Remote", "United States"), "", "doesn't start"},
		{"freelance", posting("Software Engineer (Freelance)", "Remote", "United States"), "", `"Freelance"`},

		// Location: the fields or the Location section.
		{"US in fields", posting("Software Engineer", "Remote", "United Kingdom", "New York"), "", ""},
		{"globally", posting("Software Engineer", "Remote", europe...), withLocation("This role is remote and can be executed globally. If you prefer, you can work from our offices in London and Warsaw."), ""},
		{"anywhere in the US", posting("Software Engineer", "Remote", "San Francisco"), withLocation("This role is remote-first, so it can be executed from anywhere in the United States."), ""},
		{"US East Coast", posting("Software Engineer", "Remote", europe...), withLocation("This role is remote-first, so it can be executed from anywhere in Europe and the US East Coast, with the ability to operate in GMT-5 to GMT+1 timezones required."), ""},
		{"UK, EU and US", posting("Software Engineer", "Remote", "Remote", "Ireland"), withLocation("Our team is based across the UK, EU and US, and this is our main focus. You can work remotely, or from our offices in Dublin and London."), ""},
		{"anywhere", posting("Software Engineer", "Remote", europe...), withLocation("This role is remote-first, so it can be executed from anywhere, with GMT to GMT+4 preferred."), ""},
		{"Location: inline", posting("Software Engineer", "Remote", europe...), blurb + "\nLocation: This role is remote and can be executed globally.\n", ""},
		{"Poland only", posting("Software Engineer", "Remote", "Poland", "Warsaw"), withLocation("This role is remote and can be executed in any location in Poland. If you prefer, you can work from our office in New York."), "not open to the US"},
		{"Mexico only", posting("Software Engineer", "Remote", "Mexico"), withLocation("This role is remote-first, so it can be executed from anywhere in Mexico, with a preference of Mexico City."), "not open to the US"},
		{"no section", posting("Software Engineer", "Remote", europe...), blurb, "not open to the US"},

		// Workplace and employment type.
		{"on site", posting("Software Engineer", "OnSite", "New York"), "", "workplace type is OnSite"},
		{"no workplace", posting("Software Engineer", "", "United States"), "", "no workplace type"},
		{"part time", func() ashby.Job {
			j := posting("Software Engineer", "Remote", "United States")
			j.EmploymentType = "PartTime"
			return j
		}(), "", `"PartTime"`},

		// Years.
		{"8 years", posting("Software Engineer", "Remote", "United States"), "- 8+ years of software engineering experience", "8+ years"},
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

func TestLocationSection(t *testing.T) {
	if got := LocationSection(blurb); got != "" {
		t.Errorf("blurb only: got %q, want none (\"not your location\" isn't a heading)", got)
	}
	if got := LocationSection(withLocation("Remote in Example.")); got != "Remote in Example." {
		t.Errorf("got %q", got)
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
		if r.URL.Path != "/posting-api/job-board/elevenlabs" {
			http.NotFound(w, r)
			return
		}
		w.Write(fixture)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func id(n int) string { return "00000000-0000-4000-8000-00000000000" + string(rune('0'+n)) }

func TestScan(t *testing.T) {
	jobs, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, j := range jobs {
		got = append(got, j.PostingID[len(j.PostingID)-1:])
	}
	if strings.Join(got, ",") != "1,2,9" {
		t.Fatalf("kept postings %v, want 1,2,9", got)
	}

	a := jobs[0]
	if a.CompanyName != "ElevenLabs" || a.PostingID != id(1) || a.JobTitle != "Full-Stack Engineer (Backend Leaning)" ||
		a.Link != "https://jobs.ashbyhq.com/ExampleCo/"+id(1) {
		t.Errorf("job 1 = %+v", a)
	}
	// The saved location is the Location section's first sentence.
	if a.Location == nil || *a.Location != "This role is remote and can be executed globally." {
		t.Errorf("location = %v", a.Location)
	}
	if a.SalaryRange != nil {
		t.Errorf("salary = %v, want none", *a.SalaryRange)
	}
	if a.PostedDate == nil || a.PostedDate.Format("2006-01-02") != "2026-11-02" {
		t.Errorf("posted = %v", a.PostedDate)
	}

	if c := jobs[2]; c.SalaryRange == nil || *c.SalaryRange != "$150,000 – $200,000" ||
		c.Location == nil || *c.Location != "This role is remote-first, so it can be executed from anywhere in the United States." {
		t.Errorf("job 9 = %+v", c)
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
		{ID: 3, PostingID: "00000000-0000-4000-8000-000000000099", Status: "USER_REJECTED"}, // gone
	}}
	if _, err := New(fixtureServer(t).URL, fastWeb(), Criteria).Scan(scan.WithExpirer(context.Background(), e)); err != nil {
		t.Fatal(err)
	}
	if e.company != "ElevenLabs" {
		t.Errorf("checked company %q, want ElevenLabs", e.company)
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
		{"no jobs field", `{"apiVersion":"1"}`, "no \"jobs\" field", 200},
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
