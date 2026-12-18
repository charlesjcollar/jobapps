// Package figma scans Figma's careers page
// (https://www.figma.com/careers/#job-openings), whose postings come from
// Greenhouse (board "figma"). A single request returns every posting with
// its description.
//
// Figma titles leave the level out ("Software Engineer - Distributed
// Systems") and hire across levels on one posting, with one wide pay range.
// Locations name the hubs, but most US roles can also be held remotely:
// the location ends in "United States" ("San Francisco, CA • New York, NY •
// United States") and the description says "can be held from one of our US
// hubs or remotely in the United States". Some are remote only within a US
// time zone ("remotely within the Eastern US time zone"); those are kept too.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package figma

import (
	"context"
	"fmt"
	"regexp"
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
	// specialty may follow, e.g. "Software Engineer - Full Stack".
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

	// The posting must be open to remote work in one of these countries:
	// either one of the location's choices (separated by "•" or ";") is the
	// country, or the description says the role can be held "remotely in"
	// (or "within" or "on the East Coast of") the country.
	Countries: []string{"United States", "US", "U.S."},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Figma"
	board       = "figma"
)

func init() {
	plugins.Register("figma", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Figma postings.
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
		jobs = append(jobs, toJob(j, text))
		log.Debug("kept", "title", j.Title, "location", j.Location.Name)
	}
	log.Info("filtered postings", "postings", len(all), "kept", len(jobs))
	return jobs, expireErr
}

func toJob(j greenhouse.Job, text string) store.NewJob {
	out := store.NewJob{
		CompanyName: companyName,
		JobTitle:    clean(j.Title),
		PostingID:   j.PostingID(),
		// The careers page links each posting to its Greenhouse page.
		Link: "https://job-boards.greenhouse.io/figma/jobs/" + j.PostingID(),
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	if loc := clean(j.Location.Name); loc != "" {
		out.Location = &loc
	}
	// "Annual Base Salary Range: $153,000 — $376,000 USD", which spans every
	// level the posting hires for.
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
	Countries        []string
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
	if len(f.Countries) > 0 && !f.locationHasCountry(j.Location.Name) && !f.saysRemoteIn(text) {
		return fmt.Sprintf("not remote in %s: location %q, and the description doesn't say", f.Countries[0], clean(j.Location.Name))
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

// choiceSep splits a location into its choices: "San Francisco, CA • New
// York, NY • United States".
var choiceSep = regexp.MustCompile(`[•;]`)

func (f Filter) locationHasCountry(location string) bool {
	for _, c := range choiceSep.Split(location, -1) {
		c = clean(c)
		for _, country := range f.Countries {
			if strings.EqualFold(c, country) {
				return true
			}
		}
	}
	return false
}

// remotelyRe matches "remotely in the United States", "remotely within the
// Eastern US time zone", "remotely on the East Coast of the United States".
var remotelyRe = regexp.MustCompile(`(?i)\bremote(?:ly)?\s+(?:in|within|on|from|across)\b([^.;]{0,60})`)

// saysRemoteIn reports whether the description says the role can be held
// remotely in one of Countries.
func (f Filter) saysRemoteIn(text string) bool {
	for _, m := range remotelyRe.FindAllStringSubmatch(text, -1) {
		if jobtext.ContainsAnyWordFold(m[1], f.Countries...) != "" {
			return true
		}
	}
	return false
}
