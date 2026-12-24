// Package circleci scans CircleCI's careers page
// (https://circleci.com/careers/jobs/), whose postings come from Greenhouse
// (board "circleci"). A single request returns every posting with its
// description.
//
// CircleCI is mostly remote. The location field is free text listing the
// choices, in several styles: "Canada (Remote), United States (Remote)",
// "Remote, US OR Remote, Canada", "Remote (USA)", "Remote; Remote United
// States". Office roles just name a city ("San Francisco").
//
// Pay is listed per country, and in the US per metro zone ("US SF Bay Area
// (Metro Zone 3)", "US Metro Zone 2", "US General"). The saved salary spans
// the US zones: the lowest minimum to the highest maximum.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package circleci

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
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
	// specialty may follow, e.g. "Senior Software Engineer, Query".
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

	// The posting must be open to remote work in one of these countries: one
	// of the location's choices (separated by "OR" or ";") names the country
	// and says "Remote".
	Countries: []string{"United States", "US", "USA"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "CircleCI"
	board       = "circleci"
)

func init() {
	plugins.Register("circleci", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans CircleCI postings.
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
		// The careers page links each posting to its own page on circleci.com.
		Link: "https://circleci.com/careers/jobs/" + j.PostingID() + "/",
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	if loc := clean(j.Location.Name); loc != "" {
		out.Location = &loc
	}
	// Not jobtext.SalaryRange: the first dollar range is often the Canadian
	// one, in CAD.
	if s := USPay(text); s != "" {
		out.SalaryRange = &s
	}
	return out
}

// payRe matches a pay block as the description's text has it: a title line
// ("US Metro Zone 2", "United States Base Pay Range") and then the range
// ("$175,000 — $245,000 USD").
var payRe = regexp.MustCompile(`(?m)^([^\n$]*)\n\$\s*(\d[\d,]*)\s*(?:-|–|—|to)\s*\$?\s*(\d[\d,]*)\s*USD\b`)

// usLabelRe matches the titles of US pay blocks.
var usLabelRe = regexp.MustCompile(`^(?:US|USA|United States)\b`)

// USPay returns the span of the posting's US pay ranges, from the lowest
// minimum to the highest maximum ("$165,000 – $255,000"), or "" if it lists
// none. Ranges that look mistyped are skipped.
func USPay(text string) string {
	lo, hi := 0, 0
	for _, m := range payRe.FindAllStringSubmatch(text, -1) {
		if !usLabelRe.MatchString(clean(m[1])) {
			continue
		}
		a, okA := dollars(m[2])
		b, okB := dollars(m[3])
		if !okA || !okB || a < 1000 || b < a {
			continue
		}
		if lo == 0 || a < lo {
			lo = a
		}
		if b > hi {
			hi = b
		}
	}
	if lo == 0 {
		return ""
	}
	return jobtext.DollarRange(lo, hi)
}

func dollars(s string) (int, bool) {
	n, err := strconv.Atoi(strings.ReplaceAll(s, ",", ""))
	return n, err == nil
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
	if len(f.Countries) > 0 && !f.remoteIn(j.Location.Name) {
		return fmt.Sprintf("not remote in %s: location %q", f.Countries[0], clean(j.Location.Name))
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

// choiceSep splits a location into its choices: "Remote, US OR Remote,
// Canada", "Remote; Remote United States". Commas don't separate choices
// ("Remote, United States").
var choiceSep = regexp.MustCompile(`(?i);|\bor\b`)

// remoteIn reports whether one of the location's choices is remote work in
// one of Countries. A choice may name several countries ("Canada (Remote),
// United States (Remote), United Kingdom (Remote)").
func (f Filter) remoteIn(location string) bool {
	for _, c := range choiceSep.Split(location, -1) {
		if jobtext.ContainsAnyWordFold(c, "Remote") != "" && jobtext.ContainsAnyWordFold(c, f.Countries...) != "" {
			return true
		}
	}
	return false
}
