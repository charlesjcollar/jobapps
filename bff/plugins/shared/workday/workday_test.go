package workday

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"jobapps/bff/plugins/shared/web"
)

func fastWeb() *web.Client {
	w := web.New()
	w.MinInterval = 0
	w.BaseBackoff = time.Millisecond
	w.MaxRetries = 1
	return w
}

// searchServer serves n made-up postings, PageSize at a time. Like Workday,
// only the first page reports the total. reportTotal overrides it.
func searchServer(t *testing.T, n, reportTotal int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/wday/cxs/exampleco/Example_Site/jobs" {
			http.NotFound(w, r)
			return
		}
		var req searchRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Limit != PageSize {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		page := []Summary{}
		for i := req.Offset; i < n && i < req.Offset+req.Limit; i++ {
			page = append(page, Summary{
				Title:         fmt.Sprintf("Example Role %d", i),
				ExternalPath:  fmt.Sprintf("/job/Remote-USA/Example-Role-%d_EX%04d-1", i, i),
				LocationsText: "Remote-USA",
				BulletFields:  []string{fmt.Sprintf("EX%04d", i)},
			})
		}
		total := 0
		if req.Offset == 0 {
			total = reportTotal
		}
		json.NewEncoder(w).Encode(map[string]any{"total": total, "jobPostings": page})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func client(base string) *Client {
	return &Client{BaseURL: base, Tenant: "exampleco", Site: "Example_Site", Web: fastWeb()}
}

func TestJobsPagesThroughEverything(t *testing.T) {
	for _, n := range []int{0, 7, PageSize, 45} {
		jobs, err := client(searchServer(t, n, n).URL).Jobs(context.Background())
		if err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		if len(jobs) != n {
			t.Errorf("n=%d: got %d postings", n, len(jobs))
		}
		if n > 0 && jobs[n-1].ReqID() != fmt.Sprintf("EX%04d", n-1) {
			t.Errorf("n=%d: last req id %q", n, jobs[n-1].ReqID())
		}
	}
}

func TestJobsRefusesAnIncompleteList(t *testing.T) {
	_, err := client(searchServer(t, 45, 60).URL).Jobs(context.Background())
	if err == nil || !strings.Contains(err.Error(), "got 45 postings but the site reported 60") {
		t.Fatalf("err = %v", err)
	}
}

func TestJobsErrors(t *testing.T) {
	for _, c := range []struct{ name, body, want string }{
		{"no postings field", `{"total":3}`, `no "jobPostings" field`},
		{"bad json", `{oops`, "decoding JSON"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(c.body)) }))
		_, err := client(srv.URL).Jobs(context.Background())
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestReqID(t *testing.T) {
	for _, c := range []struct {
		s    Summary
		want string
	}{
		{Summary{ExternalPath: "/job/Remote-USA/Senior-Engineer_P752293-1", BulletFields: []string{"P752293"}}, "P752293"},
		{Summary{ExternalPath: "/job/Remote-USA/Senior-Engineer_P752268"}, "P752268"},
		{Summary{ExternalPath: "/job/Remote-USA/Senior-Engineer_R12345-2", BulletFields: []string{"Remote-USA"}}, "R12345"},
		{Summary{ExternalPath: "/job/Somewhere/No-ID", BulletFields: []string{"JR-77"}}, "JR-77"},
		{Summary{ExternalPath: "/job/Somewhere/No-ID"}, ""},
	} {
		if got := c.s.ReqID(); got != c.want {
			t.Errorf("ReqID(%+v) = %q, want %q", c.s, got, c.want)
		}
	}
}

func TestPosting(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/wday/cxs/exampleco/Example_Site/job/Remote-USA/Example-Role_EX0001-1":
			w.Write([]byte(`{"jobPostingInfo":{"title":"Example Role","location":"Remote-USA","startDate":"2026-11-02","timeType":"Full time","remoteType":"Remote","jobReqId":"EX0001","country":{"descriptor":"United States of America"},"jobDescription":"<p>Made-up.</p>"}}`))
		case "/wday/cxs/exampleco/Example_Site/job/Changed":
			w.Write([]byte(`{"somethingElse":{}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := client(srv.URL)

	p, err := c.Posting(context.Background(), "/job/Remote-USA/Example-Role_EX0001-1")
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := p.Published(); !ok || d.Format("2006-01-02") != "2026-11-02" || p.Text() != "Made-up." || p.RemoteType != "Remote" {
		t.Errorf("posting = %+v", p)
	}
	if _, err := c.Posting(context.Background(), "/job/Changed"); err == nil || !strings.Contains(err.Error(), "jobPostingInfo") {
		t.Errorf("changed: err = %v", err)
	}
	if _, err := c.Posting(context.Background(), "/job/Gone"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("gone: err = %v", err)
	}
	if got := c.SiteURL("/job/Remote-USA/Example-Role_EX0001-1"); got != srv.URL+"/Example_Site/job/Remote-USA/Example-Role_EX0001-1" {
		t.Errorf("SiteURL = %q", got)
	}
}
