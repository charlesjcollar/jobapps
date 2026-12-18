// Package stripe scans Stripe's open roles (https://stripe.com/careers/search),
// which include Bridge and Privy roles.
//
// Stripe's search page now loads results 20 at a time from a private search
// service, so the full list of open postings comes from Stripe's public
// Greenhouse board ("stripe") in one request. Greenhouse's location text is
// free-form ("N/A", "Seattle" for a remote role), so each posting whose title
// passes is then checked on its own stripe.com page, which gives its
// locations ("Remote in United States"), employment type, description,
// posted date and US base salary range.
//
// Stripe often leaves the level out of titles ("Software Engineer, Bridge"
// was hiring "SWE through Senior Staff"), so Staff titles are kept too.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/greenhouse"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must start with one of these (case-insensitive, whole words). A
	// team usually follows, e.g. "Software Engineer, Bridge".
	TitlePrefixes: []string{
		"Software Engineer",
		"Senior Software Engineer",
		"Sr. Software Engineer",
		"Staff Software Engineer",
		"Software Developer",
		"Senior Software Developer",
		"Backend Software Engineer",
		"Senior Backend Software Engineer",
		"Back-End Software Engineer",
		"Senior Back-End Software Engineer",
		"Backend Engineer",
		"Senior Backend Engineer",
		"Staff Backend Engineer",
		"Full Stack Engineer",
		"Senior Full Stack Engineer",
		"Staff Full Stack Engineer",
		"Full-Stack Engineer",
		"Senior Full-Stack Engineer",
		"Staff Full-Stack Engineer",
		"Full Stack Software Engineer",
		"Senior Full Stack Software Engineer",
		"Product Engineer",
		"Senior Product Engineer",
	},
	// Title must not contain any of these words or phrases (case-insensitive,
	// whole words: "Intern" doesn't match "Internal"). Unlike other plugins,
	// "Staff" isn't excluded here. Frontend-only and mobile app roles are
	// skipped, as is contract work.
	TitleExcludes: []string{
		"Principal", "Manager", "Security", "Intern", "in Test", "Quality",
		"Frontend", "Front-End", "Front End",
		"Android", "iOS", "Mobile",
		"Contract", "Contractor",
	},

	// One of the posting's locations must be one of these, as named on
	// stripe.com.
	Locations: []string{"Remote in United States"},
	// The employment type must be one of these ("Full time", "Fixed term",
	// "Intern").
	EmploymentTypes: []string{"Full time"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say. Stripe's Staff roles ask for 10+ years.
	MaxYearsRequired: 10,
}

const (
	companyName = "Stripe"
	site        = "https://stripe.com"
	board       = "stripe"
)

func init() {
	plugins.Register("stripe", New(site, greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Stripe postings.
type Plugin struct {
	site   string
	board  *greenhouse.Client
	web    *web.Client
	filter Filter
}

// New returns a plugin reading posting pages from siteURL and the posting
// list from the Greenhouse API at greenhouseURL.
func New(siteURL, greenhouseURL string, w *web.Client, f Filter) *Plugin {
	return &Plugin{
		site:   strings.TrimRight(siteURL, "/"),
		board:  &greenhouse.Client{BaseURL: greenhouseURL, Board: board, Web: w},
		web:    w,
		filter: f,
	}
}

func (p *Plugin) Name() string { return companyName }

// Details is what a posting's stripe.com page says.
type Details struct {
	Slug           string
	Locations      []string
	EmploymentType string
	Hidden         bool   // left out of Stripe's search results
	Description    string // Markdown
	Posted         time.Time
	HasPosted      bool
	Salary         string // "" when the page doesn't give a USD range
}

func (p *Plugin) Scan(ctx context.Context) ([]store.NewJob, error) {
	log := scan.Logger(ctx)

	all, err := p.board.Jobs(ctx)
	if err != nil {
		return nil, err
	}

	// First pass on titles: no extra requests needed.
	var candidates []greenhouse.Job
	for _, j := range all {
		if reason := p.filter.CheckTitle(j.Title); reason != "" {
			log.Debug("rejected", "title", j.Title, "reason", reason)
			continue
		}
		candidates = append(candidates, j)
	}
	log.Info("filtered titles", "postings", len(all), "candidates", len(candidates))

	// Second pass needs each candidate's stripe.com page.
	var jobs []store.NewJob
	var detailErrs []error
	closed := map[string]bool{} // on Greenhouse, but stripe.com says no longer open
	for _, j := range candidates {
		if ctx.Err() != nil {
			detailErrs = append(detailErrs, ctx.Err())
			break
		}
		d, listed, err := p.details(ctx, j)
		if err != nil {
			log.Warn("couldn't fetch posting details; skipping it this scan", "title", j.Title, "err", err)
			detailErrs = append(detailErrs, err)
			continue
		}
		if !listed {
			log.Debug("rejected", "title", j.Title, "reason", "stripe.com says the role is no longer open")
			closed[j.PostingID()] = true
			continue
		}
		if strings.TrimSpace(d.Description) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", j.Title)
		}
		if reason := p.filter.CheckDetails(d); reason != "" {
			log.Debug("rejected", "title", j.Title, "reason", reason)
			continue
		}
		jobs = append(jobs, p.toJob(j, d))
		log.Debug("kept", "title", j.Title)
	}

	// Saved postings missing from the full (unfiltered) Greenhouse list have
	// come down, as have ones stripe.com says are no longer open (Greenhouse
	// can lag). Postings whose page couldn't be fetched count as open.
	var openIDs []string
	for _, j := range all {
		if !closed[j.PostingID()] {
			openIDs = append(openIDs, j.PostingID())
		}
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	err = expireErr
	if len(detailErrs) > 0 {
		err = errors.Join(err, fmt.Errorf("%d of %d postings couldn't be checked: %w", len(detailErrs), len(candidates), detailErrs[0]))
	}
	return jobs, err
}

// ListingURL returns a posting's stripe.com page. Stripe redirects a wrong
// slug to the right one.
func (p *Plugin) ListingURL(slug, id string) string {
	return p.site + "/careers/listing/" + url.PathEscape(slug) + "/" + url.PathEscape(id)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// slugify guesses Stripe's slug for a title: "Software Engineer, Bridge" is
// "software-engineer-bridge".
func slugify(title string) string {
	s := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(title), "-"), "-")
	if s == "" {
		return "listing"
	}
	return s
}

func (p *Plugin) toJob(j greenhouse.Job, d Details) store.NewJob {
	slug := d.Slug
	if slug == "" {
		slug = slugify(j.Title)
	}
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.PostingID(),
		Link:        p.ListingURL(slug, j.PostingID()),
	}
	// Save the location that made it a match, e.g. "Remote in United States".
	for _, loc := range d.Locations {
		if containsFold(p.filter.Locations, loc) {
			out.Location = &loc
			break
		}
	}
	if d.HasPosted {
		t := d.Posted.UTC()
		out.PostedDate = &t
	} else if t, ok := j.Published(); ok {
		t = t.UTC()
		out.PostedDate = &t
	}
	salary := d.Salary
	if salary == "" {
		salary = jobtext.SalaryRange(d.Description)
	}
	if salary != "" {
		out.SalaryRange = &salary
	}
	return out
}

// pageListing is the posting in a stripe.com listing page's data.
type pageListing struct {
	Slug            string   `json:"slug"`
	ContentMarkdown string   `json:"contentMarkdown"`
	PostedAt        string   `json:"postedAt"`
	EmploymentType  string   `json:"employmentType"`
	HideFromSearch  bool     `json:"hideFromSearch"`
	SalaryCurrency  string   `json:"salaryCurrency"`
	SalaryMin       *float64 `json:"salaryMin"`
	SalaryMax       *float64 `json:"salaryMax"`
	Locations       []struct {
		Name string `json:"name"`
	} `json:"locations"`
}

// details fetches j's stripe.com page. listed is false when the page says the
// role is no longer open (Greenhouse can still list it).
func (p *Plugin) details(ctx context.Context, j greenhouse.Job) (d Details, listed bool, err error) {
	u := p.ListingURL(slugify(j.Title), j.PostingID())
	body, err := p.web.Get(ctx, u)
	if err != nil {
		return Details{}, false, fmt.Errorf("stripe posting %d: %w", j.ID, err)
	}
	data, err := hydrationData(string(body))
	if err != nil {
		return Details{}, false, fmt.Errorf("stripe posting %d (%s): %w", j.ID, u, err)
	}
	raw, ok := findKey(data, "listing", 0)
	if !ok {
		return Details{}, false, fmt.Errorf("stripe posting %d (%s): no listing in the page data; the page may have changed", j.ID, u)
	}
	if raw == nil {
		return Details{}, false, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return Details{}, false, fmt.Errorf("stripe posting %d (%s): %w", j.ID, u, err)
	}
	var l pageListing
	if err := json.Unmarshal(b, &l); err != nil {
		return Details{}, false, fmt.Errorf("stripe posting %d (%s): unexpected listing data: %w", j.ID, u, err)
	}

	d = Details{
		Slug:           l.Slug,
		EmploymentType: l.EmploymentType,
		Hidden:         l.HideFromSearch,
		Description:    l.ContentMarkdown,
	}
	for _, loc := range l.Locations {
		if loc.Name != "" {
			d.Locations = append(d.Locations, loc.Name)
		}
	}
	if t, err := time.Parse(time.RFC3339, l.PostedAt); err == nil {
		d.Posted, d.HasPosted = t, true
	}
	// The page calls this "the annual US base salary range".
	if strings.EqualFold(l.SalaryCurrency, "USD") && l.SalaryMin != nil && l.SalaryMax != nil &&
		*l.SalaryMin >= 1000 && *l.SalaryMax >= *l.SalaryMin {
		d.Salary = jobtext.DollarRange(int(*l.SalaryMin), int(*l.SalaryMax))
	}
	return d, true, nil
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	Locations        []string
	EmploymentTypes  []string
	MaxYearsRequired int
}

// CheckTitle applies the title rules. It returns why the posting was
// rejected, or "" to keep it.
func (f Filter) CheckTitle(title string) string {
	title = clean(title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	return ""
}

// CheckDetails applies the rules that need the posting's stripe.com page.
func (f Filter) CheckDetails(d Details) string {
	if d.Hidden {
		return "hidden from Stripe's search"
	}
	if len(f.EmploymentTypes) > 0 && !containsFold(f.EmploymentTypes, d.EmploymentType) {
		if d.EmploymentType == "" {
			return "no employment type listed"
		}
		return "employment type is " + d.EmploymentType
	}
	if len(f.Locations) > 0 {
		ok := false
		for _, loc := range d.Locations {
			if containsFold(f.Locations, loc) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Sprintf("locations %q don't include %s", strings.Join(d.Locations, "; "), strings.Join(f.Locations, " or "))
		}
	}
	if f.MaxYearsRequired > 0 {
		if years, sentence, ok := jobtext.YearsRequiredWithSource(d.Description); ok && years > f.MaxYearsRequired {
			if len(sentence) > 160 {
				sentence = sentence[:160] + "…"
			}
			return fmt.Sprintf("asks for %d+ years of experience: %q", years, sentence)
		}
	}
	return ""
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
