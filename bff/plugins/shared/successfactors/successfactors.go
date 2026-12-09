// Package successfactors reads job postings from SAP SuccessFactors career
// sites (Recruiting Marketing, e.g. careers.avaya.com). These sites have no
// public JSON API; the search page and each posting's page are server-rendered
// HTML, read here with a few narrow patterns.
//
// Search results come 25 to a page ("Results 1 – 25 of 39"), paged with
// startrow. A posting's page holds the description and the date it was posted.
// robots.txt on these sites allows /search/ and /job/.
package successfactors

import (
	"context"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
)

// maxPages stops a search whose paging never ends (e.g. if the site ignores
// startrow).
const maxPages = 100

type Client struct {
	// BaseURL is the career site's origin, e.g. "https://careers.avaya.com".
	BaseURL string
	Web     *web.Client
}

// Listing is one row of search results.
type Listing struct {
	ID       string // the number in the posting's URL, e.g. "1456136033"
	Title    string
	Location string // e.g. "Virtual, US" or "Pune, IN"
	Path     string // the posting page's path, e.g. "/job/Virtual-Senior-Software-Engineer/1456136033/"
	Date     time.Time
	HasDate  bool
}

// Posting is what a posting's own page adds to its listing.
type Posting struct {
	Description string // HTML; see Text
	Posted      time.Time
	HasPosted   bool
}

// Text returns the description as plain text.
func (p Posting) Text() string { return jobtext.HTMLToText(p.Description) }

// URL returns the full link to a listing's page.
func (c *Client) URL(l Listing) string { return strings.TrimRight(c.BaseURL, "/") + l.Path }

// Search returns every posting matching facets (extra search parameters,
// e.g. optionsFacetsDD_location=...; nil for all postings), following the
// pages. A search with no matches returns nothing, not the suggestions the
// site shows instead. If paging fails partway, it returns what it read with an error;
// it also errors if it ends up with fewer postings than the site's count, so
// callers can tell when the list is complete.
func (c *Client) Search(ctx context.Context, facets url.Values) ([]Listing, error) {
	log := scan.Logger(ctx)
	var out []Listing
	seen := map[string]bool{}
	total := -1
	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		for k, v := range facets {
			q[k] = v
		}
		q.Set("q", "")
		// A fixed order keeps postings from moving between pages.
		q.Set("sortColumn", "referencedate")
		q.Set("sortDirection", "desc")
		q.Set("startrow", strconv.Itoa(len(out)))
		u := strings.TrimRight(c.BaseURL, "/") + "/search/?" + q.Encode()

		body, err := c.Web.Get(ctx, u)
		if err != nil {
			return out, fmt.Errorf("successfactors search page %d: %w", page+1, err)
		}
		rows, n, err := parseSearch(string(body))
		if err != nil {
			return out, fmt.Errorf("successfactors search page %d (%s): %w", page+1, u, err)
		}
		if total < 0 {
			total = n
		}
		added := 0
		for _, r := range rows {
			if !seen[r.ID] {
				seen[r.ID] = true
				out = append(out, r)
				added++
			}
		}
		if len(out) >= total || added == 0 {
			break
		}
	}
	log.Info("successfactors search", "site", c.BaseURL, "postings", len(out), "listed", total)
	if len(out) < total {
		return out, fmt.Errorf("successfactors search on %s: site lists %d postings but only %d were read", c.BaseURL, total, len(out))
	}
	return out, nil
}

// Posting fetches a listing's own page.
func (c *Client) Posting(ctx context.Context, l Listing) (Posting, error) {
	u := c.URL(l)
	body, err := c.Web.Get(ctx, u)
	if err != nil {
		return Posting{}, fmt.Errorf("successfactors posting %s: %w", l.ID, err)
	}
	p, err := parsePosting(string(body))
	if err != nil {
		return Posting{}, fmt.Errorf("successfactors posting %s (%s): %w", l.ID, u, err)
	}
	return p, nil
}

var (
	countRe = regexp.MustCompile(`(?s)class="paginationLabel"[^>]*>.*?of\s*<b>\s*([\d,]+)\s*</b>`)
	// With no matches the site says so, then lists other postings as
	// suggestions; those must not count as results.
	noRowRe = regexp.MustCompile(`(?i)There are currently no open positions matching`)
	rowRe   = regexp.MustCompile(`(?s)<tr class="data-row">(.*?)</tr>`)
	linkRe  = regexp.MustCompile(`(?s)<a [^>]*?href="(/job/[^"]*?/(\d+)/)"[^>]*class="jobTitle-link"[^>]*>(.*?)</a>|<a [^>]*class="jobTitle-link"[^>]*href="(/job/[^"]*?/(\d+)/)"[^>]*>(.*?)</a>`)
	locRe   = regexp.MustCompile(`(?s)class="colLocation[^"]*"[^>]*>.*?<span class="jobLocation">(.*?)</span>`)
	dateRe  = regexp.MustCompile(`(?s)class="colDate[^"]*"[^>]*>.*?<span class="jobDate">(.*?)</span>`)
	spaceRe = regexp.MustCompile(`\s+`)
)

func text(s string) string {
	return strings.TrimSpace(spaceRe.ReplaceAllString(html.UnescapeString(s), " "))
}

// parseSearch reads one page of search results and the site's total count.
func parseSearch(page string) ([]Listing, int, error) {
	if noRowRe.MatchString(page) {
		return nil, 0, nil
	}
	m := countRe.FindStringSubmatch(page)
	if m == nil {
		return nil, 0, fmt.Errorf("no result count (\"Results … of N\") on the page; the site's layout may have changed")
	}
	total, err := strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
	if err != nil {
		return nil, 0, fmt.Errorf("result count %q isn't a number", m[1])
	}
	var out []Listing
	for i, row := range rowRe.FindAllStringSubmatch(page, -1) {
		a := linkRe.FindStringSubmatch(row[1])
		if a == nil {
			return out, total, fmt.Errorf("result row %d has no posting link; the site's layout may have changed", i+1)
		}
		path, id, title := a[1], a[2], a[3]
		if path == "" {
			path, id, title = a[4], a[5], a[6]
		}
		l := Listing{ID: id, Title: text(title), Path: html.UnescapeString(path)}
		if m := locRe.FindStringSubmatch(row[1]); m != nil {
			l.Location = text(m[1])
		}
		if m := dateRe.FindStringSubmatch(row[1]); m != nil {
			if t, err := time.Parse("Jan 2, 2006", text(m[1])); err == nil {
				l.Date, l.HasDate = t, true
			}
		}
		out = append(out, l)
	}
	if total > 0 && len(out) == 0 {
		return nil, total, fmt.Errorf("site lists %d postings but the page has no result rows; the layout may have changed", total)
	}
	return out, total, nil
}

var (
	descStartRe  = regexp.MustCompile(`<span class="jobdescription">`)
	spanTagRe    = regexp.MustCompile(`(?i)<span\b|</span\s*>`)
	datePostedRe = regexp.MustCompile(`itemprop="datePosted" content="([^"]+)"`)
)

// parsePosting reads a posting's page.
func parsePosting(page string) (Posting, error) {
	loc := descStartRe.FindStringIndex(page)
	if loc == nil {
		return Posting{}, fmt.Errorf("no description on the page; the site's layout may have changed")
	}
	// The description is the content of that span, which holds other spans.
	start, end, depth := loc[1], -1, 1
	for _, t := range spanTagRe.FindAllStringIndex(page[start:], -1) {
		if strings.HasPrefix(page[start+t[0]:], "</") {
			depth--
		} else {
			depth++
		}
		if depth == 0 {
			end = start + t[0]
			break
		}
	}
	if end < 0 {
		return Posting{}, fmt.Errorf("description never ends; the page may be cut off")
	}
	p := Posting{Description: page[start:end]}
	if m := datePostedRe.FindStringSubmatch(page); m != nil {
		// e.g. "Wed Dec 09 02:01:00 UTC 2026"
		if t, err := time.Parse("Mon Jan 02 15:04:05 MST 2006", m[1]); err == nil {
			p.Posted, p.HasPosted = t, true
		}
	}
	return p, nil
}
