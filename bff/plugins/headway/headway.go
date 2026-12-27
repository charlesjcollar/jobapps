// Package headway scans Headway's job board (https://jobs.ashbyhq.com/headway),
// hosted on Ashby. A single request returns every posting with its
// description and pay.
//
// Engineering roles are in the "Research & Development" team (the API calls
// the department "All Cost Centers" and the team "Engineering"). Most remote
// postings are marked Remote, with the hubs (San Francisco, Seattle, New York)
// as other locations. A few older, always-open postings ("Senior Fullstack
// Software Engineer") have no workplace type, a New York primary location and
// "Remote" among the others; those count as remote too. Pay comes from the
// compensation field ("$182,750 – $265,000"). Requirements sometimes state
// years without the word "experience" ("5 or more years in platform,
// infrastructure, or SRE roles"); those lines count.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package headway

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/ashby"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must start with one of these (case-insensitive, whole words). A
	// team or focus may follow, e.g. "Senior Software Engineer - Infrastructure".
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
		"Back-End Engineer",
		"Senior Back-End Engineer",
		"Full Stack Engineer",
		"Senior Full Stack Engineer",
		"Full-Stack Engineer",
		"Senior Full-Stack Engineer",
		"Full Stack Software Engineer",
		"Senior Full Stack Software Engineer",
		"Fullstack Engineer",
		"Senior Fullstack Engineer",
		"Fullstack Software Engineer",
		"Senior Fullstack Software Engineer",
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

	// The posting's workplace type must be one of these ("Remote", "Hybrid",
	// "OnSite"), and its employment type one of EmploymentTypes ("FullTime",
	// "PartTime", "Contract", ...). A posting with no workplace type counts
	// as Remote when one of its locations is just "Remote".
	WorkplaceTypes:  []string{"Remote"},
	EmploymentTypes: []string{"FullTime"},

	// One of the posting's locations must be just "Remote" (Headway hires in
	// the US) or name one of these (whole words; "non-US" doesn't count).
	Places: jobtext.USPlaces,

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Headway"
	board       = "headway"
)

func init() {
	plugins.Register("headway", New(ashby.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Headway postings.
type Plugin struct {
	client *ashby.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &ashby.Client{BaseURL: base, Board: board, Web: w}, filter: f}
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
		openIDs[i] = j.ID
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	var jobs []store.NewJob
	for _, j := range all {
		text := j.Text()
		if reason := p.filter.Check(j, text); reason != "" {
			log.Debug("rejected", "title", j.Title, "location", j.Location, "reason", reason)
			continue
		}
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", j.Title)
		}
		jobs = append(jobs, toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", j.Location)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func toJob(j ashby.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.ID,
		Link:        j.JobURL,
	}
	if out.Link == "" {
		out.Link = "https://jobs.ashbyhq.com/" + board + "/" + j.ID
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	// "Remote", or "New York, NY; San Francisco, CA; Seattle, WA; Remote".
	if loc := clean(strings.Join(j.Locations(), "; ")); loc != "" {
		out.Location = &loc
	}
	salary := j.SalaryRange("USD")
	if salary == "" {
		salary = jobtext.SalaryRange(text)
	}
	if salary != "" {
		out.SalaryRange = &salary
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	WorkplaceTypes   []string
	EmploymentTypes  []string
	Places           []string
	MaxYearsRequired int
}

// Check returns why the posting was rejected, or "" to keep it. text is the
// description as plain text.
func (f Filter) Check(j ashby.Job, text string) string {
	title := clean(j.Title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if len(f.EmploymentTypes) > 0 && !containsFold(f.EmploymentTypes, j.EmploymentType) {
		return fmt.Sprintf("employment type is %q", j.EmploymentType)
	}
	if len(f.WorkplaceTypes) > 0 {
		wt := j.WorkplaceType
		if wt == "" && (j.IsRemote || listsRemote(j)) {
			wt = "Remote"
		}
		if !containsFold(f.WorkplaceTypes, wt) {
			if wt == "" {
				return "no workplace type listed"
			}
			return "workplace type is " + wt
		}
	}
	if len(f.Places) > 0 && !f.inPlaces(j) {
		return fmt.Sprintf("locations %q aren't in the US", strings.Join(j.Locations(), "; "))
	}
	if f.MaxYearsRequired > 0 {
		if years, sentence, ok := jobtext.YearsRequiredInLines(text); ok && years > f.MaxYearsRequired {
			if len(sentence) > 160 {
				sentence = sentence[:160] + "…"
			}
			return fmt.Sprintf("asks for %d+ years of experience: %q", years, sentence)
		}
	}
	return ""
}

var (
	// A location that says nothing but "Remote".
	onlyRemote = regexp.MustCompile(`(?i)^\W*remote\W*$`)
	// "non-US", "outside the US" don't mean the US.
	nonUS = regexp.MustCompile(`(?i)\b(non[\s-]*|outside( of)?( the)?\s+)(US|USA|United States)\b`)
)

// inPlaces reports whether a location is just "Remote" or names one of
// Places.
func (f Filter) inPlaces(j ashby.Job) bool {
	if listsRemote(j) {
		return true
	}
	for _, l := range j.Locations() {
		if jobtext.ContainsAnyWordFold(nonUS.ReplaceAllString(clean(l), " "), f.Places...) != "" {
			return true
		}
	}
	return false
}

// listsRemote reports whether one of the posting's locations is just "Remote".
func listsRemote(j ashby.Job) bool {
	for _, l := range j.Locations() {
		if onlyRemote.MatchString(clean(l)) {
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
