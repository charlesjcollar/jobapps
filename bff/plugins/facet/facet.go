// Package facet scans Facet's careers page (https://facet.com/careers/),
// whose open roles come from Workable (account "facetwealth",
// https://apply.workable.com/facetwealth). A single request returns every
// posting with its description.
//
// Facet hires remotely across the US: postings are marked remote and list
// "United States" as the location. Pay is in the description ("$110,000 -
// $130,000 base salary + bonus"). Facet's careers page itself blocks
// automated requests; the Workable API doesn't.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package facet

import (
	"context"
	"fmt"
	"strings"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/plugins/shared/workable"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must start with one of these (case-insensitive, whole words). A
	// team or focus may follow, e.g. "Senior Software Engineer, Planning".
	TitlePrefixes: []string{
		"Software Engineer",
		"Senior Software Engineer",
		"Sr. Software Engineer",
		"Software Developer",
		"Senior Software Developer",
		"Backend Software Engineer",
		"Senior Backend Software Engineer",
		"Back-End Software Engineer",
		"Senior Back-End Software Engineer",
		"Backend Engineer",
		"Senior Backend Engineer",
		"Full Stack Engineer",
		"Senior Full Stack Engineer",
		"Full-Stack Engineer",
		"Senior Full-Stack Engineer",
		"Full Stack Software Engineer",
		"Senior Full Stack Software Engineer",
		"Product Engineer",
		"Senior Product Engineer",
	},
	// Title must not contain any of these words or phrases (case-insensitive,
	// whole words: "Intern" doesn't match "Internal"). Frontend-only and
	// mobile app roles are skipped, as is contract work.
	TitleExcludes: []string{
		"Staff", "Principal", "Manager", "Security", "Intern", "in Test", "Quality",
		"Frontend", "Front-End", "Front End",
		"Android", "iOS", "Mobile",
		"Contract", "Contractor", "Freelance",
	},

	// The posting must be marked remote, and one of its locations must be in
	// one of these countries (Workable's two-letter country codes).
	RemoteOnly:   true,
	CountryCodes: []string{"US"},

	// The posting's employment type must be one of these ("Full-time",
	// "Part-time", "Contract", ...). Kept when the posting doesn't say.
	EmploymentTypes: []string{"Full-time"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Facet"
	account     = "facetwealth"
)

func init() {
	plugins.Register("facet", New(workable.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Facet postings.
type Plugin struct {
	client *workable.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &workable.Client{BaseURL: base, Account: account, Web: w}, filter: f}
}

func (p *Plugin) Name() string { return companyName }

func (p *Plugin) Scan(ctx context.Context) ([]store.NewJob, error) {
	log := scan.Logger(ctx)

	all, err := p.client.Jobs(ctx)
	if err != nil {
		return nil, err
	}

	// Saved postings missing from the full (unfiltered) list have come down.
	openIDs := make([]string, len(all))
	for i, j := range all {
		openIDs[i] = j.Shortcode
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	var jobs []store.NewJob
	for _, j := range all {
		text := j.Text()
		if reason := p.filter.Check(j, text); reason != "" {
			log.Debug("rejected", "title", j.Title, "location", locations(j), "reason", reason)
			continue
		}
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", j.Title)
		}
		jobs = append(jobs, toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", locations(j))
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func toJob(j workable.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.Shortcode,
		Link:        "https://apply.workable.com/" + account + "/j/" + j.Shortcode,
	}
	if t, ok := j.Published(); ok {
		out.PostedDate = &t
	}
	// "Remote, United States".
	loc := locations(j)
	if j.Telecommuting {
		if loc == "" {
			loc = "Remote"
		} else {
			loc = "Remote, " + loc
		}
	}
	if loc != "" {
		out.Location = &loc
	}
	if s := jobtext.SalaryRange(text); s != "" {
		out.SalaryRange = &s
	}
	return out
}

func locations(j workable.Job) string {
	var out []string
	for _, l := range j.Places() {
		if s := clean(l.String()); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "; ")
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	RemoteOnly       bool
	CountryCodes     []string
	EmploymentTypes  []string
	MaxYearsRequired int
}

// Check returns why the posting was rejected, or "" to keep it. text is the
// description as plain text.
func (f Filter) Check(j workable.Job, text string) string {
	title := clean(j.Title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if f.RemoteOnly && !j.Telecommuting {
		return "not marked remote"
	}
	if len(f.CountryCodes) > 0 && !f.inCountries(j) {
		return fmt.Sprintf("locations %q aren't in %s", locations(j), strings.Join(f.CountryCodes, ", "))
	}
	if et := strings.TrimSpace(j.EmploymentType); et != "" && len(f.EmploymentTypes) > 0 && !containsFold(f.EmploymentTypes, et) {
		return fmt.Sprintf("employment type is %q", et)
	}
	if f.MaxYearsRequired > 0 {
		if years, sentence, ok := jobtext.YearsRequiredWithSource(text); ok && years > f.MaxYearsRequired {
			if len(sentence) > 160 {
				sentence = sentence[:160] + "…"
			}
			return fmt.Sprintf("asks for %d+ years of experience: %q", years, sentence)
		}
	}
	return ""
}

func (f Filter) inCountries(j workable.Job) bool {
	for _, l := range j.Places() {
		code := l.CountryCode
		if code == "" && strings.EqualFold(l.Country, "United States") {
			code = "US"
		}
		if containsFold(f.CountryCodes, code) {
			return true
		}
	}
	return false
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
