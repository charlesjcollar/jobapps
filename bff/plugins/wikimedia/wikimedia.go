// Package wikimedia scans the Wikimedia Foundation's jobs page
// (https://wikimediafoundation.org/jobs/), whose postings come from Greenhouse
// (board "wikimedia"). A single request returns every posting with its
// description.
//
// The Foundation is remote-first and hires in many countries, including the
// US; most postings' location is just "Remote". Each description states the
// pay range for applicants based in the United States.
//
// To change which postings are kept, edit Criteria below. To remove this
// plugin, delete this folder and regenerate plugins/all (the Docker build does
// it automatically).
package wikimedia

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
	// team usually follows, e.g. "Senior Software Engineer, Android".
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

	// One of the posting's locations or offices must say one of RemoteWords
	// and either name one of Places ("Remote - US") or name no place at all
	// ("Remote", "Remote - Worldwide"). "Remote - Europe" doesn't count.
	RemoteWords:   []string{"Remote"},
	Places:        jobtext.USPlaces,
	AnywhereWords: []string{"Anywhere", "Worldwide", "Global"},

	// Drop postings asking for more years of experience than this. Kept when
	// the description doesn't say.
	MaxYearsRequired: 6,
}

const (
	companyName = "Wikimedia Foundation"
	board       = "wikimedia"
)

func init() {
	plugins.Register("wikimedia", New(greenhouse.DefaultBaseURL, web.New(), Criteria))
}

// Plugin scans Wikimedia Foundation postings.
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
		// The jobs page links to short grnh.se links that redirect here.
		Link: "https://job-boards.greenhouse.io/wikimedia/jobs/" + j.PostingID(),
	}
	if t, ok := j.Published(); ok {
		d := t.UTC()
		out.PostedDate = &d
	}
	if loc := strings.Join(p.filter.remotePlaces(j), "; "); loc != "" {
		out.Location = &loc
	}
	// The stated range is for applicants based in the United States. Hourly
	// rates ("US$56.07 to US$87.13") are too small to count as a salary and
	// are left out.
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
		return fmt.Sprintf("no allowed remote location: location %q, offices %q",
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

// notWord matches runs of characters that aren't letters or digits.
var notWord = regexp.MustCompile(`[^\pL\pN]+`)

// remotePlaces returns the posting's locations and offices that say one of
// RemoteWords and either name one of Places or name nothing besides
// RemoteWords and AnywhereWords, without repeats. Several locations may be
// joined with ";", and each is checked on its own.
func (f Filter) remotePlaces(j greenhouse.Job) []string {
	var out []string
	for _, place := range j.Places() {
		for _, p := range strings.Split(place, ";") {
			p = clean(p)
			if p == "" || jobtext.ContainsAnyWordFold(p, f.RemoteWords...) == "" {
				continue
			}
			if len(f.Places) > 0 && jobtext.ContainsAnyWordFold(p, f.Places...) == "" && !f.anywhere(p) {
				continue
			}
			if !containsFold(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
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
