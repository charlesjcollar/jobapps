// Package tekmetric scans Tekmetric's careers page
// (https://www.tekmetric.com/careers#open-positions), whose postings come from
// Greenhouse (board "tekmetric"). A single request returns every posting with
// its description.
//
// Every Tekmetric posting lists the "Remote" office, even ones based only in
// Houston, so only the location field says whether a role is remote:
// "Remote", "Remote, US", "United States", "Houston, Texas or Remote".
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package tekmetric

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
	// specialty may follow, e.g. "Senior Software Engineer (Backend)".
	// "Software Engineer" also covers levels like "Software Engineer II".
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
	// mobile app roles are skipped, as is contract work ("... (Contract)").
	TitleExcludes: []string{
		"Staff", "Principal", "Manager", "Security", "Intern", "in Test", "Quality",
		"Frontend", "Front-End", "Front End",
		"Android", "iOS", "Mobile",
		"Contract", "Contractor",
	},

	// The location (Tekmetric joins choices with " or ") must offer remote
	// work in the US: a choice that says one of RemoteWords and either names
	// one of Places ("Remote, US") or names no place ("Remote"), or a choice
	// that is just one of Countries ("United States"). "Houston, Texas" alone
	// doesn't count.
	RemoteWords:   []string{"Remote"},
	Places:        jobtext.USPlaces,
	AnywhereWords: []string{"Anywhere", "Worldwide", "Global"},
	Countries:     []string{"United States", "United States of America", "USA", "US"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Tekmetric"
	board       = "tekmetric"
)

func init() {
	plugins.Register("tekmetric", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Tekmetric postings.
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
		// The careers page links each posting to its Greenhouse page.
		Link: "https://job-boards.greenhouse.io/tekmetric/jobs/" + j.PostingID(),
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	if loc := clean(j.Location.Name); loc != "" {
		out.Location = &loc
	}
	// Tekmetric postings usually don't state pay; save a range if one does.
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
	AnywhereWords    []string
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
	if len(f.RemoteWords) > 0 && !f.remoteInUS(j.Location.Name) {
		return fmt.Sprintf("location isn't remote in the US: %q", clean(j.Location.Name))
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

// notWord matches runs of characters that aren't letters or digits.
var notWord = regexp.MustCompile(`[^\pL\pN]+`)

// choiceSep splits a location into its choices: "Houston, Texas or Remote".
var choiceSep = regexp.MustCompile(`(?i)\s+or\s+|;`)

// remoteInUS reports whether one of the location's choices is remote in the
// US (see Criteria).
func (f Filter) remoteInUS(location string) bool {
	for _, c := range choiceSep.Split(location, -1) {
		c = clean(c)
		if c == "" {
			continue
		}
		if containsFold(f.Countries, c) {
			return true
		}
		if jobtext.ContainsAnyWordFold(c, f.RemoteWords...) == "" {
			continue
		}
		if len(f.Places) == 0 || jobtext.ContainsAnyWordFold(c, f.Places...) != "" || f.anywhere(c) {
			return true
		}
	}
	return false
}

// anywhere reports whether place has no words besides RemoteWords and
// AnywhereWords, e.g. "Remote" or "Remote (Worldwide)".
func (f Filter) anywhere(place string) bool {
	for _, w := range notWord.Split(place, -1) {
		if w == "" || containsFold(f.RemoteWords, w) || containsFold(f.AnywhereWords, w) {
			continue
		}
		return false
	}
	return true
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}
