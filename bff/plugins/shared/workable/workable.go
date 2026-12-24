// Package workable reads job postings from Workable job boards
// (https://apply.workable.com/<account>) through Workable's public widget
// API. One request returns every published posting with its description.
//
// A company's account is the name in its Workable URLs, e.g. "facetwealth" in
// https://apply.workable.com/facetwealth/j/845339A6E3.
package workable

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
)

// DefaultBaseURL is the widget API origin.
const DefaultBaseURL = "https://apply.workable.com"

type Client struct {
	// BaseURL defaults to DefaultBaseURL; tests point it at a local server.
	BaseURL string
	// Account is the company's account name, e.g. "facetwealth".
	Account string
	Web     *web.Client
}

// Job is one posting as the API returns it. Only the fields plugins use are
// decoded.
type Job struct {
	Title          string     `json:"title"`
	Shortcode      string     `json:"shortcode"`       // the posting's ID, e.g. "845339A6E3"
	EmploymentType string     `json:"employment_type"` // e.g. "Full-time"; may be ""
	Telecommuting  bool       `json:"telecommuting"`   // the posting is remote
	Department     string     `json:"department"`
	URL            string     `json:"url"`
	PublishedOn    string     `json:"published_on"` // "2006-01-02"
	Country        string     `json:"country"`
	State          string     `json:"state"`
	City           string     `json:"city"`
	Locations      []Location `json:"locations"`
	Experience     string     `json:"experience"` // e.g. "Mid-Senior level"
	// Description is HTML; use Text().
	Description string `json:"description"`
}

// Location is one place a posting lists.
type Location struct {
	Country     string `json:"country"`
	CountryCode string `json:"countryCode"` // e.g. "US"
	Region      string `json:"region"`
	City        string `json:"city"`
	Hidden      bool   `json:"hidden"`
}

// String joins the location's parts: "Denver, Colorado, United States".
func (l Location) String() string {
	var parts []string
	for _, p := range []string{l.City, l.Region, l.Country} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, ", ")
}

// Places returns the posting's visible locations, falling back to its
// top-level city, state and country when it lists none.
func (j Job) Places() []Location {
	var out []Location
	for _, l := range j.Locations {
		if !l.Hidden {
			out = append(out, l)
		}
	}
	if len(out) == 0 && (j.Country != "" || j.State != "" || j.City != "") {
		out = append(out, Location{Country: j.Country, Region: j.State, City: j.City})
	}
	return out
}

// Text returns the description as plain text.
func (j Job) Text() string { return jobtext.HTMLToText(j.Description) }

// Published returns the day the posting went up; ok is false if it doesn't
// parse.
func (j Job) Published() (time.Time, bool) {
	t, err := time.Parse("2006-01-02", j.PublishedOn)
	return t, err == nil
}

type widgetResponse struct {
	Name string `json:"name"`
	Jobs *[]Job `json:"jobs"`
}

// Jobs returns every published posting on the account, with descriptions.
func (c *Client) Jobs(ctx context.Context) ([]Job, error) {
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	u := fmt.Sprintf("%s/api/v1/widget/accounts/%s?details=true", strings.TrimRight(base, "/"), url.PathEscape(c.Account))

	var res widgetResponse
	if err := c.Web.GetJSON(ctx, u, &res); err != nil {
		return nil, fmt.Errorf("workable account %q: %w", c.Account, err)
	}
	if res.Jobs == nil {
		return nil, fmt.Errorf("workable account %q: response has no \"jobs\" field; the API may have changed", c.Account)
	}
	for i, j := range *res.Jobs {
		if strings.TrimSpace(j.Shortcode) == "" {
			return nil, fmt.Errorf("workable account %q: posting %d (%q) has no shortcode; the API may have changed", c.Account, i, j.Title)
		}
	}
	scan.Logger(ctx).Info("workable account", "account", c.Account, "jobs", len(*res.Jobs))
	return *res.Jobs, nil
}
