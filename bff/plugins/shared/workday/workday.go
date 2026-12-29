// Package workday reads job postings from Workday career sites
// (https://<tenant>.<wdN>.myworkdayjobs.com/<site>) through the JSON API the
// site itself uses: a paged search (POST .../jobs, 20 per page) that returns
// titles and locations, and one request per posting for its description.
//
// The search API is a POST because it takes its filters as a JSON body; it
// only reads. Site robots.txt files allow /<site>/ and the API under
// /wday/cxs/.
package workday

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
)

// PageSize is the most postings the search API returns per page.
const PageSize = 20

// maxPages stops runaway pagination if the API misreports its total.
const maxPages = 200

type Client struct {
	// BaseURL is the site's origin, e.g. https://zillow.wd5.myworkdayjobs.com.
	BaseURL string
	// Tenant is the first part of the host, e.g. "zillow".
	Tenant string
	// Site is the career site's name in its URL, e.g. "Zillow_Group_External".
	Site string
	Web  *web.Client
}

// Summary is one posting in search results.
type Summary struct {
	Title         string   `json:"title"`
	ExternalPath  string   `json:"externalPath"`  // e.g. "/job/Remote-USA/Senior-Engineer_P752293-1"
	LocationsText string   `json:"locationsText"` // e.g. "Remote-USA", "2 Locations"
	PostedOn      string   `json:"postedOn"`      // e.g. "Posted 8 Days Ago"
	BulletFields  []string `json:"bulletFields"`  // usually the requisition ID first
}

// reqIDRe finds the requisition ID at the end of a posting's path:
// "..._P752293-1" is "P752293".
var reqIDRe = regexp.MustCompile(`_([A-Za-z]*\d+)(?:-\d+)?$`)

// ReqID returns the posting's requisition ID, the same for every location
// the requisition is posted in: the first bullet field, or the end of the
// path.
func (s Summary) ReqID() string {
	if m := reqIDRe.FindStringSubmatch(s.ExternalPath); m != nil {
		if len(s.BulletFields) > 0 && strings.EqualFold(strings.TrimSpace(s.BulletFields[0]), m[1]) {
			return strings.TrimSpace(s.BulletFields[0])
		}
		return m[1]
	}
	if len(s.BulletFields) > 0 {
		return strings.TrimSpace(s.BulletFields[0])
	}
	return ""
}

// Posting is one posting's details.
type Posting struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Location    string `json:"location"`   // e.g. "Remote-USA"
	StartDate   string `json:"startDate"`  // "2006-01-02", when the posting went up
	TimeType    string `json:"timeType"`   // e.g. "Full time"
	RemoteType  string `json:"remoteType"` // e.g. "Remote", "Hybrid"; may be ""
	JobReqID    string `json:"jobReqId"`
	ExternalURL string `json:"externalUrl"`
	Country     struct {
		Descriptor string `json:"descriptor"` // e.g. "United States of America"
	} `json:"country"`
	AdditionalLocations []string `json:"additionalLocations"`
	// JobDescription is HTML; use Text().
	JobDescription string `json:"jobDescription"`
}

// Text returns the description as plain text.
func (p Posting) Text() string { return jobtext.HTMLToText(p.JobDescription) }

// Published returns the day the posting went up; ok is false if it doesn't
// parse.
func (p Posting) Published() (time.Time, bool) {
	t, err := time.Parse("2006-01-02", p.StartDate)
	return t, err == nil
}

// Locations returns the posting's location followed by any others.
func (p Posting) Locations() []string {
	return append([]string{p.Location}, p.AdditionalLocations...)
}

func (c *Client) apiBase() string {
	return fmt.Sprintf("%s/wday/cxs/%s/%s", strings.TrimRight(c.BaseURL, "/"), url.PathEscape(c.Tenant), url.PathEscape(c.Site))
}

type searchRequest struct {
	AppliedFacets map[string][]string `json:"appliedFacets"`
	Limit         int                 `json:"limit"`
	Offset        int                 `json:"offset"`
	SearchText    string              `json:"searchText"`
}

type searchResponse struct {
	Total       int        `json:"total"`
	JobPostings *[]Summary `json:"jobPostings"`
}

// Jobs returns every posting on the site, unfiltered. It returns an error,
// and no postings, if any page fails or the pages don't add up to the total
// the first page reported, so callers can trust the list is complete.
func (c *Client) Jobs(ctx context.Context) ([]Summary, error) {
	u := c.apiBase() + "/jobs"
	var all []Summary
	total := -1
	for page := 0; page < maxPages; page++ {
		req := searchRequest{AppliedFacets: map[string][]string{}, Limit: PageSize, Offset: page * PageSize}
		var res searchResponse
		if err := c.Web.PostJSON(ctx, u, req, &res); err != nil {
			return nil, fmt.Errorf("workday %s search page %d: %w", c.Site, page+1, err)
		}
		if res.JobPostings == nil {
			return nil, fmt.Errorf("workday %s search page %d (POST %s): response has no \"jobPostings\" field; the API may have changed", c.Site, page+1, u)
		}
		// Only the first page reports the total; later ones say 0.
		if page == 0 {
			total = res.Total
		}
		all = append(all, *res.JobPostings...)
		if len(*res.JobPostings) < PageSize || len(all) >= total {
			break
		}
	}
	if len(all) != total {
		return nil, fmt.Errorf("workday %s search (POST %s): got %d postings but the site reported %d; the list may be incomplete", c.Site, u, len(all), total)
	}
	scan.Logger(ctx).Info("workday site", "site", c.Site, "jobs", len(all))
	return all, nil
}

// Posting fetches one posting's details by its path from search results.
func (c *Client) Posting(ctx context.Context, externalPath string) (Posting, error) {
	u := c.apiBase() + "/" + strings.TrimLeft(externalPath, "/")
	var res struct {
		Info *Posting `json:"jobPostingInfo"`
	}
	if err := c.Web.GetJSON(ctx, u, &res); err != nil {
		return Posting{}, fmt.Errorf("workday %s posting: %w", c.Site, err)
	}
	if res.Info == nil {
		return Posting{}, fmt.Errorf("workday %s posting (GET %s): response has no \"jobPostingInfo\" field; the API may have changed", c.Site, u)
	}
	return *res.Info, nil
}

// SiteURL returns a posting's page on the career site.
func (c *Client) SiteURL(externalPath string) string {
	return strings.TrimRight(c.BaseURL, "/") + "/" + c.Site + "/" + strings.TrimLeft(externalPath, "/")
}
