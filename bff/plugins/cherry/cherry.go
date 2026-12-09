// Package cherry scans Cherry's Ashby job board
// (https://jobs.ashbyhq.com/withcherry). Cherry has Ashby's posting API turned
// off, so the board is read from its hosted pages: the board page lists every
// posting with its team and location, and each candidate's own page gives its
// description. The pages don't show when a posting went up, and Cherry
// doesn't list pay, so the salary comes from the description if it says.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package cherry

import (
	"context"
	"errors"
	"fmt"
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
	// Title must start with one of these (case-insensitive, whole words).
	// Cherry writes levels first: "Mid-Level Software Engineer".
	TitlePrefixes: []string{
		"Software Engineer",
		"Mid-Level Software Engineer",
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
		"Contract", "Contractor",
	},

	// The posting's workplace type must be one of these ("Remote", "Hybrid",
	// "OnSite").
	WorkplaceTypes: []string{"Remote"},
	// One of the posting's locations must name one of these, e.g. "Remote
	// (US)". Cherry also hires engineers in Istanbul.
	Places: jobtext.USPlaces,

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Cherry"
	board       = "withcherry"
)

func init() {
	plugins.Register("cherry", New(ashby.DefaultHostedURL, web.New(), Criteria))
}

// Plugin scans Cherry postings.
type Plugin struct {
	client *ashby.HostedClient
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &ashby.HostedClient{BaseURL: base, Board: board, Web: w}, filter: f}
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

	// First pass on the board page: no extra requests needed.
	var candidates []ashby.Job
	for _, j := range all {
		if reason := p.filter.CheckListing(j); reason != "" {
			log.Debug("rejected", "title", j.Title, "location", j.Location, "reason", reason)
			continue
		}
		candidates = append(candidates, j)
	}
	log.Info("filtered board", "postings", len(all), "candidates", len(candidates))

	// Second pass needs each candidate's description.
	var jobs []store.NewJob
	var detailErrs []error
	for _, j := range candidates {
		if ctx.Err() != nil {
			detailErrs = append(detailErrs, ctx.Err())
			break
		}
		if err := p.client.Describe(ctx, &j); err != nil {
			log.Warn("couldn't fetch posting details; skipping it this scan", "title", j.Title, "err", err)
			detailErrs = append(detailErrs, err)
			continue
		}
		text := j.Text()
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", j.Title)
		}
		if reason := p.filter.CheckDetails(text); reason != "" {
			log.Debug("rejected", "title", j.Title, "location", j.Location, "reason", reason)
			continue
		}
		jobs = append(jobs, toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", j.Location)
	}

	err = expireErr
	if len(detailErrs) > 0 {
		err = errors.Join(err, fmt.Errorf("%d of %d postings couldn't be checked: %w", len(detailErrs), len(candidates), detailErrs[0]))
	}
	return jobs, err
}

func toJob(j ashby.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.ID,
		Link:        j.JobURL,
	}
	if loc := clean(j.Location); loc != "" {
		out.Location = &loc
	}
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
	WorkplaceTypes   []string
	Places           []string
	MaxYearsRequired int
}

// CheckListing applies the rules that need only the board page. It returns
// why the posting was rejected, or "" to keep it.
func (f Filter) CheckListing(j ashby.Job) string {
	title := clean(j.Title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if len(f.WorkplaceTypes) > 0 && !containsFold(f.WorkplaceTypes, j.WorkplaceType) {
		if j.WorkplaceType == "" {
			return "no workplace type listed"
		}
		return "workplace type is " + j.WorkplaceType
	}
	if len(f.Places) > 0 {
		ok := false
		for _, l := range j.Locations() {
			if jobtext.ContainsAnyWordFold(l, f.Places...) != "" {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Sprintf("locations %q aren't in the US", strings.Join(j.Locations(), "; "))
		}
	}
	return ""
}

// CheckDetails applies the rules that need the description (as plain text).
func (f Filter) CheckDetails(text string) string {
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

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
