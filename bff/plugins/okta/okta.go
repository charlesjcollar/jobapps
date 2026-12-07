// Package okta scans Okta's careers page
// (https://www.okta.com/company/careers/job-listing/), whose postings come from
// Greenhouse (board "okta"). A single request returns every posting with its
// description.
//
// Okta marks remote roles with remote "offices" named by state or region
// ("Oregon Remote", "US Remote West Coast", "Ireland Remote"), usually while
// the location itself names a hub city. Both are checked.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package okta

import (
	"context"
	"fmt"
	"strings"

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
	// team usually follows, e.g. "Senior Software Engineer - Core
	// Infrastructure". "Software Engineer" also covers "Software Engineer II".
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
	// mobile app roles are skipped, as is contract work. Frontend-only roles are
	// skipped.
	TitleExcludes: []string{
		"Staff", "Principal", "Manager", "Security", "Intern", "in Test", "Quality",
		"Frontend", "Front-End", "Front End",
		"Android", "iOS", "Mobile",
		"Contract", "Contractor",
	},

	// One of the posting's offices or locations must say one of RemoteWords
	// and name one of Places, e.g. "Oregon Remote" or "US Remote West Coast".
	RemoteWords: []string{"Remote"},
	Places:      jobtext.USPlaces,

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Okta"
	board       = "okta"
)

func init() {
	plugins.Register("okta", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Okta postings.
type Plugin struct {
	client *greenhouse.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &greenhouse.Client{BaseURL: base, Board: board, Web: w}, filter: f}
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
		openIDs[i] = j.PostingID()
	}
	_, expireErr := scan.ExpireMissing(ctx, companyName, openIDs)

	var jobs []store.NewJob
	for _, j := range all {
		text := j.Text()
		if reason := p.filter.Check(j, text); reason != "" {
			log.Debug("rejected", "title", j.Title, "location", j.Location.Name, "reason", reason)
			continue
		}
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", j.Title)
		}
		jobs = append(jobs, p.toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", j.Location.Name)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func (p *Plugin) toJob(j greenhouse.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.PostingID(),
		// Redirects to the posting's page on okta.com.
		Link: "https://www.okta.com/company/careers/opportunity/" + j.PostingID(),
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	// The remote places the posting is open to, e.g. "Oregon Remote; Texas
	// Remote"; the location field usually names a hub city instead.
	if loc := strings.Join(p.filter.remotePlaces(j), "; "); loc != "" {
		out.Location = &loc
	}
	// Okta states one range, for a named area (often the Bay Area).
	if s := jobtext.SalaryRange(text); s != "" {
		out.SalaryRange = &s
	}
	return out
}

func clean(s string) string { return strings.Join(strings.Fields(s), " ") }

// Filter holds the rules in Criteria.
type Filter struct {
	TitlePrefixes    []string
	TitleExcludes    []string
	RemoteWords      []string
	Places           []string
	MaxYearsRequired int
}

// Check returns why the posting was rejected, or "" to keep it. text is the
// description as plain text.
func (f Filter) Check(j greenhouse.Job, text string) string {
	title := clean(j.Title)

	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if len(f.RemoteWords) > 0 && len(f.remotePlaces(j)) == 0 {
		var offices []string
		for _, o := range j.Offices {
			offices = append(offices, o.Name)
		}
		return fmt.Sprintf("no allowed remote office or location: location %q, offices %q",
			clean(j.Location.Name), strings.Join(offices, "; "))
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

// remotePlaces returns the posting's offices and locations that say one of
// RemoteWords and name one of Places, without repeats. Okta joins several
// locations with ";", and each is checked on its own.
func (f Filter) remotePlaces(j greenhouse.Job) []string {
	var out []string
	for _, place := range j.Places() {
		for _, p := range strings.Split(place, ";") {
			p = clean(p)
			if p == "" || jobtext.ContainsAnyWordFold(p, f.RemoteWords...) == "" {
				continue
			}
			if len(f.Places) > 0 && jobtext.ContainsAnyWordFold(p, f.Places...) == "" {
				continue
			}
			if !containsFold(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
