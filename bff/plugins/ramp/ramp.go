// Package ramp scans Ramp's careers page (https://ramp.com/careers#jobs),
// whose postings come from Ashby (board "ramp"). A single request returns
// every posting with its description and pay.
//
// Most Ramp roles are Hybrid at the New York HQ, and the remote option shows
// up as another location: "New York, NY (HQ)" with "San Francisco, CA",
// "Remote (US)" and "Remote (Canada)". A posting is kept if one of its
// locations is remote in the US ("Remote (US)"), or it's marked Remote with
// a US location. Pay comes from the compensation field.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package ramp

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
	// team or focus may follow, e.g. "Software Engineer, Backend, Billing".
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
		// "Senior Engineer, Backend, Bill Pay".
		"Senior Engineer",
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

	// The posting must be open to remote work in the US: one of its
	// locations says Remote and names one of Places ("Remote (US)"), or its
	// workplace type is Remote and a location names one of Places. Hybrid
	// postings count when they list "Remote (US)". Its employment type must
	// be one of EmploymentTypes ("FullTime", "Intern", ...).
	EmploymentTypes: []string{"FullTime"},
	Places:          jobtext.USPlaces,

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Ramp"
	board       = "ramp"
)

func init() {
	plugins.Register("ramp", New(ashby.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Ramp postings.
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
	// "Remote (US)", or "New York, NY (HQ); San Francisco, CA; Remote (US)".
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
	if len(f.Places) > 0 && !f.remoteInPlaces(j) {
		wt := j.WorkplaceType
		if wt == "" {
			wt = "no workplace type"
		}
		return fmt.Sprintf("not remote in the US: %s, locations %q", wt, strings.Join(j.Locations(), "; "))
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

// remoteRe matches the word Remote in a location: "Remote (US)".
var remoteRe = regexp.MustCompile(`(?i)\bremote\b`)

// nonUS matches "non-US", "outside the US", which don't mean the US.
var nonUS = regexp.MustCompile(`(?i)\b(non[\s-]*|outside( of)?( the)?\s+)(US|USA|United States)\b`)

// remoteInPlaces reports whether the posting is open to remote work in one
// of Places: a location like "Remote (US)", or a Remote posting with a
// location in Places or a US city ("Seattle, WA").
func (f Filter) remoteInPlaces(j ashby.Job) bool {
	remote := strings.EqualFold(j.WorkplaceType, "Remote")
	for _, l := range j.Locations() {
		l = clean(l)
		inPlaces := jobtext.ContainsAnyWordFold(nonUS.ReplaceAllString(l, " "), f.Places...) != "" ||
			jobtext.NamesUSStateCode(l)
		if inPlaces && (remote || remoteRe.MatchString(l)) {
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
