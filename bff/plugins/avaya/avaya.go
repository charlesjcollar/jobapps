// Package avaya scans Avaya's careers site (https://careers.avaya.com/search/),
// an SAP SuccessFactors site. The search pages list every posting with its
// title, location and date; each kept candidate's own page is then fetched for
// its description.
//
// Avaya writes remote US roles as "Virtual, US" or "Virtual, FL, US"; the
// last part is always the country code ("CA" is Canada, not California).
//
// The search page's "Category" filter has no categories on Avaya's site:
// filtering by one shows "no open positions matching" followed by the 10 most
// recent postings. So every posting is checked.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package avaya

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"jobapps/bff/plugins"
	"jobapps/bff/plugins/shared/jobtext"
	"jobapps/bff/plugins/shared/successfactors"
	"jobapps/bff/plugins/shared/web"
	"jobapps/bff/scan"
	"jobapps/bff/store"
)

// Criteria decides which postings are kept. All checks must pass.
var Criteria = Filter{
	// Title must start with one of these (case-insensitive, whole words). A
	// specialty may follow, e.g. "Senior Software Engineer (Architecture &
	// Innovation)". "Software Engineer" also covers "Software Engineer II".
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
		"Contract", "Contractor",
	},

	// The location must say one of RemoteWords and end in one of
	// CountryCodes, e.g. "Virtual, US" or "Virtual, FL, US".
	RemoteWords:  []string{"Virtual", "Remote"},
	CountryCodes: []string{"US"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say. Avaya's senior roles ask for 10+ years,
	// so this is higher than other plugins' 6.
	MaxYearsRequired: 10,
}

const (
	companyName = "Avaya"
	site        = "https://careers.avaya.com"
)

func init() {
	plugins.Register("avaya", New(site, web.New(), Criteria))
}

// Plugin scans Avaya postings.
type Plugin struct {
	client *successfactors.Client
	filter Filter
}

func New(base string, w *web.Client, f Filter) *Plugin {
	return &Plugin{client: &successfactors.Client{BaseURL: base, Web: w}, filter: f}
}

func (p *Plugin) Name() string { return companyName }

func (p *Plugin) Scan(ctx context.Context) ([]store.NewJob, error) {
	log := scan.Logger(ctx)

	listings, searchErr := p.client.Search(ctx, nil)
	if searchErr != nil && len(listings) == 0 {
		return nil, searchErr
	}

	// Saved postings missing from the full (unfiltered) results have come
	// down. Only trust the results if the search finished.
	var expireErr error
	if searchErr == nil {
		openIDs := make([]string, len(listings))
		for i, l := range listings {
			openIDs[i] = l.ID
		}
		_, expireErr = scan.ExpireMissing(ctx, companyName, openIDs)
	} else {
		log.Warn("skipping expiration check: search didn't finish")
	}

	// First pass on search results: no extra requests needed.
	var candidates []successfactors.Listing
	for _, l := range listings {
		if reason := p.filter.CheckListing(l); reason != "" {
			log.Debug("rejected", "title", l.Title, "location", l.Location, "reason", reason)
			continue
		}
		candidates = append(candidates, l)
	}
	log.Info("filtered search results", "results", len(listings), "candidates", len(candidates))

	// Second pass needs each candidate's description.
	var jobs []store.NewJob
	var detailErrs []error
	for _, c := range candidates {
		if ctx.Err() != nil {
			detailErrs = append(detailErrs, ctx.Err())
			break
		}
		post, err := p.client.Posting(ctx, c)
		if err != nil {
			log.Warn("couldn't fetch posting details; skipping it this scan", "title", c.Title, "err", err)
			detailErrs = append(detailErrs, err)
			continue
		}
		text := post.Text()
		if strings.TrimSpace(text) == "" {
			log.Warn("posting has an empty description; can't check years of experience", "title", c.Title)
		}
		if reason := p.filter.CheckDetails(text); reason != "" {
			log.Debug("rejected", "title", c.Title, "location", c.Location, "reason", reason)
			continue
		}
		jobs = append(jobs, p.toJob(c, post, text))
		log.Debug("kept", "title", c.Title, "location", c.Location)
	}

	err := expireErr
	if searchErr != nil {
		err = errors.Join(err, fmt.Errorf("search stopped early, so some postings weren't checked: %w", searchErr))
	}
	if len(detailErrs) > 0 {
		err = errors.Join(err, fmt.Errorf("%d of %d postings couldn't be checked: %w", len(detailErrs), len(candidates), detailErrs[0]))
	}
	return jobs, err
}

func (p *Plugin) toJob(l successfactors.Listing, post successfactors.Posting, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(l.Title),
		PostingID:   l.ID,
		Link:        p.client.URL(l),
	}
	switch {
	case l.HasDate:
		d := l.Date.UTC()
		out.PostedDate = &d
	case post.HasPosted:
		d := post.Posted.UTC()
		out.PostedDate = &d
	}
	if loc := clean(l.Location); loc != "" {
		out.Location = &loc
	}
	// "The pay range for this opportunity is from $179,127 to $234,100", which
	// Avaya says covers salary plus bonus.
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
	CountryCodes     []string
	MaxYearsRequired int
}

// CheckListing applies the rules that need only the search result. It
// returns why the posting was rejected, or "" to keep it.
func (f Filter) CheckListing(l successfactors.Listing) string {
	title := clean(l.Title)
	if jobtext.StartsWithAnyWordFold(title, f.TitlePrefixes...) == "" {
		return "title doesn't start with an allowed title"
	}
	if bad := jobtext.ContainsAnyWordFold(title, f.TitleExcludes...); bad != "" {
		return fmt.Sprintf("title contains %q", bad)
	}
	if !f.remoteInCountry(l.Location) {
		return fmt.Sprintf("location isn't remote in %s: %q", strings.Join(f.CountryCodes, ", "), clean(l.Location))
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

// remoteInCountry reports whether the location says a remote word and its
// last comma-separated part is one of CountryCodes.
func (f Filter) remoteInCountry(location string) bool {
	if len(f.RemoteWords) > 0 && jobtext.ContainsAnyWordFold(location, f.RemoteWords...) == "" {
		return false
	}
	if len(f.CountryCodes) == 0 {
		return true
	}
	parts := strings.Split(location, ",")
	last := strings.TrimSpace(parts[len(parts)-1])
	for _, c := range f.CountryCodes {
		if strings.EqualFold(last, c) {
			return true
		}
	}
	return false
}
